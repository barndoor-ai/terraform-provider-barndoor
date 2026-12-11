// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// --- schema tests --------------------------------------------------------------

func TestLlmGovernanceConfigResource_Metadata(t *testing.T) {
	var resp frameworkresource.MetadataResponse
	NewLlmGovernanceConfigResource().Metadata(context.Background(),
		frameworkresource.MetadataRequest{ProviderTypeName: "barndoor"}, &resp)

	if got, want := resp.TypeName, "barndoor_llm_governance_config"; got != want {
		t.Errorf("TypeName = %q, want %q", got, want)
	}
}

func TestLlmGovernanceConfigResource_Schema(t *testing.T) {
	var resp frameworkresource.SchemaResponse
	NewLlmGovernanceConfigResource().Schema(context.Background(), frameworkresource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %+v", resp.Diagnostics)
	}
	if diags := resp.Schema.ValidateImplementation(context.Background()); diags.HasError() {
		t.Fatalf("schema failed framework validation: %+v", diags)
	}

	for _, attr := range []string{"id", "require_pricing_for_mappings"} {
		if _, ok := resp.Schema.Attributes[attr]; !ok {
			t.Errorf("schema missing attribute %q", attr)
		}
	}
	if !resp.Schema.Attributes["require_pricing_for_mappings"].IsRequired() {
		t.Error("require_pricing_for_mappings should be Required")
	}
	if !resp.Schema.Attributes["id"].IsComputed() {
		t.Error("id should be Computed")
	}
	if msg := resp.Schema.Attributes["default_model_access"].GetDeprecationMessage(); msg == "" {
		t.Error("default_model_access should be deprecated: the platform is always deny from " +
			llmAlwaysDenyPlatformVersion)
	}
}

// --- lifecycle (real plan/apply against the fake) ---------------------------------

func TestLlmGovernanceConfigResource_lifecycle(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	const resourceName = "barndoor_llm_governance_config.test"

	offConfig := `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = false
}
`
	onConfig := `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = true
}
`

	governanceIs := func(want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.governance == nil {
				return fmt.Errorf("governance config row was never written")
			}
			if *fake.governance != want {
				return fmt.Errorf("platform require_pricing_for_mappings = %t, want %t", *fake.governance, want)
			}
			return nil
		}
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// Destroy from the final (true) step must reset the singleton to the
		// platform default (false), not delete anything.
		CheckDestroy: checkLlmGovernanceReset(fake),
		Steps: []resource.TestStep{
			{
				// Adopting with the default value still materializes the row.
				Config: offConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "id", fakeLlmOrgID),
					resource.TestCheckResourceAttr(resourceName, "require_pricing_for_mappings", "false"),
					// An unconfigured posture reports the platform's: always deny.
					resource.TestCheckResourceAttr(resourceName, "default_model_access", "deny"),
					governanceIs(false),
				),
			},
			{
				// A second plan over unchanged configuration must be empty.
				Config:   offConfig,
				PlanOnly: true,
			},
			{
				// In-place update through the same PUT upsert.
				Config: onConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "require_pricing_for_mappings", "true"),
					governanceIs(true),
				),
			},
			{
				Config:   onConfig,
				PlanOnly: true,
			},
			{
				// The singleton imports by organization ID.
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateId:     fakeLlmOrgID,
				ImportStateVerify: true,
			},
		},
	})
}

func TestLlmGovernanceConfigResource_outOfBandChangeIsReconciled(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	const resourceName = "barndoor_llm_governance_config.test"

	config := `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = true
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				// An admin flips the flag in the app; the refresh must surface
				// the drift and the apply must write the configuration back.
				PreConfig: func() { fake.setGovernanceValue(false) },
				Config:    config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "require_pricing_for_mappings", "true"),
					func(*terraform.State) error {
						fake.mu.Lock()
						defer fake.mu.Unlock()
						if fake.governance == nil || !*fake.governance {
							return fmt.Errorf("out-of-band change was not reconciled back to true")
						}
						return nil
					},
				),
			},
		},
	})
}

func TestLlmGovernanceConfigResource_permissionDeniedIs403(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	fake.setForbidden(true)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// A credential without the admin role fails the Cerbos check on
				// every handler; the 403 must surface as the actionable
				// permission diagnostic, not a generic HTTP error.
				Config: `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = true
}
`,
				ExpectError: regexp.MustCompile(`Permission denied by the LLM Gateway API`),
			},
		},
	})
}

// The PUT replaces the whole row, and an omitted field takes its default.
// A configuration that manages only require_pricing_for_mappings must still
// carry through a deny posture and a routing-policy requirement set in the
// app, on apply and on destroy alike. Otherwise every apply would reopen
// model access for the whole organization.
func TestLlmGovernanceConfigResource_preservesUnconfiguredSettings(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	const resourceName = "barndoor_llm_governance_config.test"

	fake.mu.Lock()
	fake.defaultModelAccess = "deny"
	fake.requireRoutingPolicy = true
	fake.mu.Unlock()

	postureKept := func(*terraform.State) error {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.defaultModelAccess != "deny" || !fake.requireRoutingPolicy {
			return fmt.Errorf("platform default_model_access = %q, require_routing_policy = %t; want deny, true",
				fake.defaultModelAccess, fake.requireRoutingPolicy)
		}
		return nil
	}

	config := func(pricing bool) string {
		return fmt.Sprintf(`
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = %t
}
`, pricing)
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: resource.ComposeAggregateTestCheckFunc(
			checkLlmGovernanceReset(fake),
			postureKept,
		),
		Steps: []resource.TestStep{
			{
				Config: config(true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "default_model_access", "deny"),
					resource.TestCheckResourceAttr(resourceName, "require_routing_policy", "true"),
					postureKept,
				),
			},
			{
				Config: config(false),
				Check:  postureKept,
			},
			{
				Config:   config(false),
				PlanOnly: true,
			},
		},
	})
}

func TestLlmGovernanceConfigResource_managesPostureAndRoutingRequirement(t *testing.T) {
	const resourceName = "barndoor_llm_governance_config.test"

	config := func(posture string, routing bool) string {
		return fmt.Sprintf(`
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = false
  default_model_access         = %q
  require_routing_policy       = %t
}
`, posture, routing)
	}
	stored := func(fake *fakeLlmGatewayServer, posture string, routing bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.defaultModelAccess != posture || fake.requireRoutingPolicy != routing {
				return fmt.Errorf("platform default_model_access = %q, require_routing_policy = %t; want %q, %t",
					fake.defaultModelAccess, fake.requireRoutingPolicy, posture, routing)
			}
			return nil
		}
	}

	// From v2.67.0: deny is accepted (and changes nothing), allow is refused
	// with the platform's reason, and the refused apply writes nothing.
	current := setupLlmGatewayTest(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config("deny", true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "default_model_access", "deny"),
					resource.TestCheckResourceAttr(resourceName, "require_routing_policy", "true"),
					stored(current, "deny", true),
				),
			},
			{
				Config:   config("deny", true),
				PlanOnly: true,
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateId:     fakeLlmOrgID,
				ImportStateVerify: true,
			},
			{
				Config:      config("allow", false),
				ExpectError: regexp.MustCompile(`default_model_access must be 'deny'`),
			},
			{
				// The refused write left the stored settings alone.
				Config: config("deny", true),
				Check:  stored(current, "deny", true),
			},
		},
	})

	// Before v2.67.0 the posture was an org choice, and the provider still
	// manages it in both directions there.
	older := setupLlmGatewayTest(t)
	older.predatesAlwaysDeny = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config("deny", true),
				Check:  stored(older, "deny", true),
			},
			{
				Config: config("allow", false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "default_model_access", "allow"),
					stored(older, "allow", false),
				),
			},
		},
	})

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = false
  default_model_access         = "closed"
}
`,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
		},
	})
}

// TestLlmGovernanceConfigResource_platformUpgradeToAlwaysDeny walks the
// upgrade an existing configuration goes through: managed as allow on an
// older platform, then the platform moves to always-deny and rewrites the
// stored posture. Following the deprecation (removing the attribute) must
// plan nothing and apply cleanly; keeping allow must fail with the reason.
func TestLlmGovernanceConfigResource_platformUpgradeToAlwaysDeny(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	fake.predatesAlwaysDeny = true
	const resourceName = "barndoor_llm_governance_config.test"

	withAllow := `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = true
  default_model_access         = "allow"
}
`
	withoutPosture := `
resource "barndoor_llm_governance_config" "test" {
  require_pricing_for_mappings = true
}
`
	upgrade := func() {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		// The platform release migrates every stored posture to deny.
		fake.predatesAlwaysDeny = false
		fake.defaultModelAccess = "deny"
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: withAllow,
				Check:  resource.TestCheckResourceAttr(resourceName, "default_model_access", "allow"),
			},
			{
				PreConfig:   upgrade,
				Config:      withAllow,
				ExpectError: regexp.MustCompile(`default_model_access must be 'deny'`),
			},
			{
				Config:   withoutPosture,
				PlanOnly: true,
			},
			{
				Config: withoutPosture,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "default_model_access", "deny"),
					resource.TestCheckResourceAttr(resourceName, "require_pricing_for_mappings", "true"),
				),
			},
		},
	})
}

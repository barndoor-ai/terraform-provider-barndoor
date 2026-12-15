// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// --- schema tests --------------------------------------------------------------

func TestDlpFieldControlPolicyResource_Metadata(t *testing.T) {
	var resp frameworkresource.MetadataResponse
	NewDlpFieldControlPolicyResource().Metadata(context.Background(),
		frameworkresource.MetadataRequest{ProviderTypeName: "barndoor"}, &resp)

	if got, want := resp.TypeName, "barndoor_dlp_field_control_policy"; got != want {
		t.Errorf("TypeName = %q, want %q", got, want)
	}
}

func TestDlpFieldControlPolicyResource_Schema(t *testing.T) {
	var resp frameworkresource.SchemaResponse
	NewDlpFieldControlPolicyResource().Schema(context.Background(), frameworkresource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %+v", resp.Diagnostics)
	}
	if diags := resp.Schema.ValidateImplementation(context.Background()); diags.HasError() {
		t.Fatalf("schema failed framework validation: %+v", diags)
	}

	for _, attr := range []string{
		"id", "org_id", "mcp_server_id", "name", "enabled", "rules", "version",
		"created_by", "updated_by", "created_at", "updated_at",
	} {
		if _, ok := resp.Schema.Attributes[attr]; !ok {
			t.Errorf("schema missing attribute %q", attr)
		}
	}
	for _, required := range []string{"mcp_server_id", "name"} {
		if !resp.Schema.Attributes[required].IsRequired() {
			t.Errorf("%s should be Required", required)
		}
	}
	for _, computed := range []string{"id", "org_id", "enabled", "version", "created_at", "updated_at"} {
		if !resp.Schema.Attributes[computed].IsComputed() {
			t.Errorf("%s should be Computed", computed)
		}
	}
}

// --- conversion tests ------------------------------------------------------------

func TestBuildDlpFieldControlPolicyUpdateRequest_ExplicitClears(t *testing.T) {
	// Convergence contract: the update body always carries rules (as [] when
	// unset), so removing them from configuration clears them server-side
	// under the API's presence-based partial-update semantics.
	plan := &dlpFieldControlPolicyResourceModel{
		Name:    types.StringValue("Policy"),
		Enabled: types.BoolValue(true),
		Rules:   jsontypes.NewNormalizedNull(),
	}
	body, err := buildDlpFieldControlPolicyUpdateRequest(plan, nil, false)
	if err != nil {
		t.Fatalf("buildDlpFieldControlPolicyUpdateRequest: %v", err)
	}

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if v, ok := keys["rules"]; !ok || string(v) != "[]" {
		t.Errorf("rules = %s, want [] (the API keeps the old rules when the key is absent)", v)
	}
	for _, key := range []string{"name", "enabled"} {
		if _, ok := keys[key]; !ok {
			t.Errorf("%s must be serialized on every update", key)
		}
	}
	// The API rejects unknown keys (deny_unknown_fields); the body must carry
	// exactly the documented set.
	if len(keys) != 3 {
		t.Errorf("update body carries %d keys (%v), want exactly name/enabled/rules", len(keys), keys)
	}
}

func TestApplyDlpFieldControlPolicyResponse_SettlesEmptyRulesToNull(t *testing.T) {
	prior := &dlpFieldControlPolicyResourceModel{Rules: jsontypes.NewNormalizedNull()}
	policy := &dlpFieldControlPolicyResponse{
		ID:          "abab0000-0000-0000-0000-000000000001",
		OrgID:       fakeDlpOrgID,
		McpServerID: "srv-1",
		Name:        "Policy",
		Enabled:     true,
		Version:     1,
		Rules:       json.RawMessage("[]"),
	}

	state := applyDlpFieldControlPolicyResponse(policy, prior)

	if !state.Rules.IsNull() {
		t.Error("empty rules with a null prior must settle to null, not []")
	}
	if got, want := state.Version.ValueInt64(), int64(1); got != want {
		t.Errorf("version = %d, want %d", got, want)
	}

	// With a configured prior, the same empty array must stay [] so an
	// explicit jsonencode([]) does not drift.
	prior.Rules = jsontypes.NewNormalizedValue("[]")
	state = applyDlpFieldControlPolicyResponse(policy, prior)
	if state.Rules.IsNull() {
		t.Error("empty rules with a configured [] prior must stay [], not settle to null")
	}
}

// --- lifecycle (real plan/apply against the fake) ---------------------------------

// fieldPolicyConfig renders a barndoor_dlp_field_control_policy block. extra
// is appended verbatim inside the block.
func fieldPolicyConfig(serverID, name, extra string) string {
	return fmt.Sprintf(`
resource "barndoor_dlp_field_control_policy" "test" {
  mcp_server_id = %q
  name          = %q
%s
}
`, serverID, name, extra)
}

const fieldPolicyRules = `
  rules = jsonencode([
    {
      tool      = "search_contacts"
      direction = "output"
      fields = [
        { path = "records.email", action = "redact" },
      ]
    },
  ])
`

func TestDlpFieldControlPolicyResource_lifecycle(t *testing.T) {
	fake := setupDlpTest(t)
	const resourceName = "barndoor_dlp_field_control_policy.test"

	var firstID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpFieldControlPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				// Minimal policy: enabled defaults to true, version starts at 1.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-field-policy", fieldPolicyRules),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(resourceName, "id"),
					resource.TestCheckResourceAttr(resourceName, "org_id", fakeDlpOrgID),
					resource.TestCheckResourceAttr(resourceName, "mcp_server_id", "srv-crm"),
					resource.TestCheckResourceAttr(resourceName, "enabled", "true"),
					resource.TestCheckResourceAttr(resourceName, "version", "1"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources[resourceName]
						if !ok {
							return fmt.Errorf("%s not in state", resourceName)
						}
						firstID = rs.Primary.ID
						return nil
					},
				),
			},
			{
				// A second plan over unchanged configuration must be empty.
				Config:   fieldPolicyConfig("srv-crm", "tf-dlp-field-policy", fieldPolicyRules),
				PlanOnly: true,
			},
			{
				// In-place update: rename, disable, change the rules; the
				// server bumps version.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-field-policy-renamed", `
  enabled = false
  rules = jsonencode([
    {
      tool      = "search_contacts"
      direction = "output"
      fields = [
        { path = "records.email", action = "block" },
      ]
      default_action = "pass"
    },
  ])
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "name", "tf-dlp-field-policy-renamed"),
					resource.TestCheckResourceAttr(resourceName, "enabled", "false"),
					resource.TestCheckResourceAttr(resourceName, "version", "2"),
				),
			},
			{
				// Dropping rules must clear them server-side (the update body
				// sends []) and settle state back to null — no perpetual diff.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-field-policy-renamed", "  enabled = false"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(resourceName, "rules"),
					resource.TestCheckResourceAttr(resourceName, "version", "3"),
				),
			},
			{
				Config:   fieldPolicyConfig("srv-crm", "tf-dlp-field-policy-renamed", "  enabled = false"),
				PlanOnly: true,
			},
			{
				// Changing mcp_server_id forces a replacement (the API's PUT
				// cannot move a policy between servers).
				Config: fieldPolicyConfig("srv-erp", "tf-dlp-field-policy-renamed", "  enabled = false"),
				Check: func(s *terraform.State) error {
					rs, ok := s.RootModule().Resources[resourceName]
					if !ok {
						return fmt.Errorf("%s not in state", resourceName)
					}
					if rs.Primary.ID == firstID {
						return fmt.Errorf("expected a new policy id after changing mcp_server_id, still %s", firstID)
					}
					return nil
				},
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// allExceptFieldPolicyRules covers three shapes: an EXCEPT agent scope, an
// EXCEPT principal (group) scope, and a rule with no principal_scope at all
// (the shape that predates it). The API stores and echoes rules verbatim, so
// none of these should drift on a subsequent plan.
const allExceptFieldPolicyRules = `
  rules = jsonencode([
    {
      tool        = "search_contacts"
      direction   = "output"
      agent_scope = { mode = "EXCEPT", agent_ids = ["11111111-1111-1111-1111-111111111111"] }
      fields = [
        { path = "records.email", action = "redact" },
      ]
    },
    {
      tool            = "search_contacts"
      direction       = "output"
      principals      = [{ type = "GROUP", id = "finance" }]
      principal_scope = { mode = "EXCEPT" }
      fields = [
        { path = "records.ssn", action = "block" },
      ]
    },
    {
      tool      = "export_ledger"
      direction = "output"
      fields = [
        { path = "entries.account_number", action = "redact" },
      ]
    },
  ])
`

func TestDlpFieldControlPolicyResource_allExceptScopesRoundTripWithoutDrift(t *testing.T) {
	setupDlpTest(t)
	const resourceName = "barndoor_dlp_field_control_policy.test"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-all-except", allExceptFieldPolicyRules),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestMatchResourceAttr(resourceName, "rules",
						regexp.MustCompile(`"agent_scope":\{"agent_ids":\["11111111-1111-1111-1111-111111111111"\],"mode":"EXCEPT"\}`)),
					resource.TestMatchResourceAttr(resourceName, "rules",
						regexp.MustCompile(`"principal_scope":\{"mode":"EXCEPT"\}`)),
				),
			},
			{
				// The fake (like the real API) echoes the stored rules
				// verbatim, so a second plan over the same configuration —
				// EXCEPT agent scope, EXCEPT principal scope, and the rule
				// with no principal_scope at all — must be empty.
				Config:   fieldPolicyConfig("srv-crm", "tf-dlp-all-except", allExceptFieldPolicyRules),
				PlanOnly: true,
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_existingPolicyBlocksCreate(t *testing.T) {
	fake := setupDlpTest(t)
	fake.seedFieldControlPolicy("srv-crm", "made out of band")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// The API's POST would silently adopt (and overwrite) the
				// existing policy; Create must refuse and direct to import.
				Config:      fieldPolicyConfig("srv-crm", "tf-dlp-field-policy", ""),
				ExpectError: regexp.MustCompile(`(?s)already has field control policy.*terraform import`),
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_outOfBandDeletePlansRecreate(t *testing.T) {
	fake := setupDlpTest(t)
	const resourceName = "barndoor_dlp_field_control_policy.test"

	var firstID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-oob", ""),
				Check: func(s *terraform.State) error {
					rs, ok := s.RootModule().Resources[resourceName]
					if !ok {
						return fmt.Errorf("%s not in state", resourceName)
					}
					firstID = rs.Primary.ID
					return nil
				},
			},
			{
				// Simulate an out-of-band delete; the refresh must drop the
				// resource and the apply must create a replacement.
				PreConfig: func() { fake.markFieldControlPolicyDeleted(t, firstID) },
				Config:    fieldPolicyConfig("srv-crm", "tf-dlp-oob", ""),
				Check: func(s *terraform.State) error {
					rs, ok := s.RootModule().Resources[resourceName]
					if !ok {
						return fmt.Errorf("%s not in state", resourceName)
					}
					if rs.Primary.ID == firstID {
						return fmt.Errorf("expected a new policy id after out-of-band delete, still %s", firstID)
					}
					return nil
				},
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_nonArrayRulesFailAtPlanTime(t *testing.T) {
	setupDlpTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// A JSON object is valid JSON but not a rules array; the
				// provider must reject it before any API call.
				Config:      fieldPolicyConfig("srv-crm", "tf-dlp-bad-rules", "  rules = jsonencode({})"),
				ExpectError: regexp.MustCompile(`must be a JSON array`),
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_malformedRuleIs409(t *testing.T) {
	setupDlpTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Rule contents are validated server-side (and answered with a
				// 409, not a 422); the message must surface verbatim.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-bad-rule", `
  rules = jsonencode([
    { direction = "output" },
  ])
`),
				// \s+ because the CLI hard-wraps the diagnostic text.
				ExpectError: regexp.MustCompile(`field control rule 0 must\s+specify\s+tool`),
			},
		},
	})
}

// --- rule ids and metadata rules -----------------------------------------------------

func TestDlpFieldControlPolicyResource_ruleIDsKeptOnEdit(t *testing.T) {
	fake := setupDlpTest(t)
	const name = "barndoor_dlp_field_control_policy.test"
	lastPut := func() json.RawMessage {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.lastFieldPolicyPutRules
	}

	var ruleID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpFieldControlPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				// The plan after this apply must be empty although the API
				// returns each rule with its rule_id.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-ids", fieldPolicyRules),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "1"),
					resource.TestMatchResourceAttr(name, "rule_ids.0", fakeLowerUUID),
					resource.TestCheckResourceAttrWith(name, "rules", func(v string) error {
						if regexp.MustCompile(`rule_id`).MatchString(v) {
							return fmt.Errorf("rules in state carry rule_id: %s", v)
						}
						return nil
					}),
					captureAttr(name, "rule_ids.0", &ruleID),
				),
			},
			{
				// Edit the rule in place and add one: the edit keeps its id.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-ids", `
  rules = jsonencode([
    {
      tool      = "search_contacts"
      direction = "output"
      fields    = [{ path = "records.email", action = "block" }]
    },
    {
      tool      = "export_ledger"
      direction = "output"
      fields    = [{ path = "entries.account_number", action = "redact" }]
    },
  ])
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "2"),
					checkAttrEquals(name, "rule_ids.0", &ruleID),
					checkLastPutRuleIDs(lastPut, &ruleID, nil),
				),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_leavesMetadataRulesAlone(t *testing.T) {
	fake := setupDlpTest(t)
	const name = "barndoor_dlp_field_control_policy.test"

	var policyID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fieldPolicyConfig("srv-drive", "tf-dlp-field-only", fieldPolicyRules),
				Check:  captureAttr(name, "id", &policyID),
			},
			{
				// A metadata rule added outside this resource is not drift.
				PreConfig: func() { fake.seedMetadataRule(t, "srv-drive") },
				Config:    fieldPolicyConfig("srv-drive", "tf-dlp-field-only", fieldPolicyRules),
				PlanOnly:  true,
			},
			{
				// An update to the field rules sends the metadata rule back
				// unchanged, id included.
				Config: fieldPolicyConfig("srv-drive", "tf-dlp-field-only-renamed", fieldPolicyRules),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "1"),
					func(*terraform.State) error {
						_, metadata := fake.storedRules(t, "srv-drive")
						if len(metadata) != 1 || fakeRuleID(metadata[0]) == "" {
							return fmt.Errorf("metadata rule not kept: %v", metadata)
						}
						return nil
					},
				),
			},
			{
				// Imported, the policy shows only its field rules too.
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_managesListedMetadataRules(t *testing.T) {
	fake := setupDlpTest(t)
	const name = "barndoor_dlp_field_control_policy.test"
	withMetadata := func(eq string) string {
		return fmt.Sprintf(`
  rules = jsonencode([
    {
      tool      = "search_contacts"
      direction = "output"
      fields    = [{ path = "records.email", action = "redact" }]
    },
    {
      tool      = "*"
      direction = "output"
      when      = [{ path = "@mcp.drive.file.labels", eq = %q, action = "redact", scope = "field" }]
    },
  ])
`, eq)
	}

	var metaID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Listing a metadata rule keeps the pre-existing behavior: the
				// resource manages every rule of the policy.
				Config: fieldPolicyConfig("srv-mixed", "tf-dlp-mixed", withMetadata("Secret")),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "2"),
					captureAttr(name, "rule_ids.1", &metaID),
				),
			},
			{
				Config: fieldPolicyConfig("srv-mixed", "tf-dlp-mixed", withMetadata("Restricted")),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAttrEquals(name, "rule_ids.1", &metaID),
					resource.TestMatchResourceAttr(name, "rules", regexp.MustCompile(`Restricted`)),
				),
			},
			{
				// Dropping the last metadata rule hands metadata rules over:
				// the apply keeps it on the server (with a warning).
				Config: fieldPolicyConfig("srv-mixed", "tf-dlp-mixed", fieldPolicyRules),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "1"),
					func(*terraform.State) error {
						_, metadata := fake.storedRules(t, "srv-mixed")
						if len(metadata) != 1 || fakeRuleID(metadata[0]) != metaID {
							return fmt.Errorf("metadata rule not kept with id %s: %v", metaID, metadata)
						}
						return nil
					},
				),
			},
			{
				Config:   fieldPolicyConfig("srv-mixed", "tf-dlp-mixed", fieldPolicyRules),
				PlanOnly: true,
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_ruleIDsHidden(t *testing.T) {
	fake := setupDlpTest(t)
	fake.hideRuleIDs()
	const name = "barndoor_dlp_field_control_policy.test"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// An organization without rule ids: one null entry per rule,
				// and an empty plan after apply.
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-no-ids", fieldPolicyRules),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "1"),
					resource.TestCheckNoResourceAttr(name, "rule_ids.0"),
				),
			},
			{
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-no-ids-renamed", fieldPolicyRules),
				Check:  resource.TestCheckResourceAttr(name, "name", "tf-dlp-no-ids-renamed"),
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_ruleIDInConfigFailsAtPlanTime(t *testing.T) {
	setupDlpTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fieldPolicyConfig("srv-crm", "tf-dlp-rule-id", `
  rules = jsonencode([
    { tool = "search", direction = "output", rule_id = "pii-1" },
  ])
`),
				ExpectError: regexp.MustCompile(`Rule 0 sets\s+.rule_id.`),
			},
		},
	})
}

func TestBuildDlpFieldControlPolicyUpdateRequest_KeepsConfiguredOrderAcrossKinds(t *testing.T) {
	plan := &dlpFieldControlPolicyResourceModel{
		Name:    types.StringValue("Policy"),
		Enabled: types.BoolValue(true),
		Rules: jsontypes.NewNormalizedValue(`[
			{"tool":"*","direction":"output","when":[{"path":"@x","eq":"b","action":"block","scope":"payload"}]},
			{"tool":"search","direction":"output","fields":[{"path":"a","action":"block"}]}
		]`),
	}
	stored := json.RawMessage(`[
		{"tool":"search","direction":"output","fields":[{"path":"a","action":"redact"}],"rule_id":"f"},
		{"tool":"*","direction":"output","when":[{"path":"@x","eq":"a","action":"block","scope":"payload"}],"rule_id":"m"}
	]`)
	body, err := buildDlpFieldControlPolicyUpdateRequest(plan, stored, true)
	if err != nil {
		t.Fatalf("buildDlpFieldControlPolicyUpdateRequest: %v", err)
	}
	rules, err := parseDlpRules(body.Rules)
	if err != nil {
		t.Fatalf("parse sent rules: %v", err)
	}
	if len(rules) != 2 || !isDlpMetadataRule(rules[0]) || isDlpMetadataRule(rules[1]) {
		t.Fatalf("sent rules lost the configured order: %s", body.Rules)
	}
	// Each edited rule keeps the id of the stored rule of its own kind.
	if got := dlpRuleID(rules[0]); got != "m" {
		t.Errorf("metadata rule id = %q, want m", got)
	}
	if got := dlpRuleID(rules[1]); got != "f" {
		t.Errorf("field rule id = %q, want f", got)
	}
}

func TestDlpFieldControlPolicyResource_ruleIDsHiddenManagesEveryRule(t *testing.T) {
	fake := setupDlpTest(t)
	fake.hideRuleIDs()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fieldPolicyConfig("srv-drive", "tf-dlp-no-ids", fieldPolicyRules),
			},
			{
				// Without metadata policies, a metadata rule the
				// configuration doesn't list is drift, removed as before.
				PreConfig: func() { fake.seedMetadataRule(t, "srv-drive") },
				Config:    fieldPolicyConfig("srv-drive", "tf-dlp-no-ids", fieldPolicyRules),
				Check: func(*terraform.State) error {
					if _, metadata := fake.storedRules(t, "srv-drive"); len(metadata) != 0 {
						return fmt.Errorf("metadata rule not removed: %v", metadata)
					}
					return nil
				},
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_importThenAdoptListedMetadataRules(t *testing.T) {
	fake := setupDlpTest(t)
	fake.seedFieldControlPolicy("srv-import", "tf-dlp-imported")
	fake.seedMetadataRule(t, "srv-import")
	const name = "barndoor_dlp_field_control_policy.test"
	const seededPolicyID = "abab0000-0000-0000-0000-000000000001"
	const seededRuleID = "00000000-0000-4000-8000-000000000001"
	config := fieldPolicyConfig("srv-import", "tf-dlp-imported", `
  rules = jsonencode([
    {
      tool      = "*"
      direction = "output"
      when      = [{ path = "@mcp.drive.file.labels", eq = "Secret", action = "redact", scope = "field" }]
    },
  ])
`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// An imported policy shows only its field rules (none here).
				Config:             config,
				ResourceName:       name,
				ImportState:        true,
				ImportStateId:      seededPolicyID,
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if got := states[0].Attributes["rule_ids.#"]; got != "0" {
						return fmt.Errorf("imported rule_ids.# = %s, want 0", got)
					}
					return nil
				},
			},
			{
				// The configuration lists the metadata rule, so the next
				// apply takes it back, keeping its id.
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "1"),
					resource.TestCheckResourceAttr(name, "rule_ids.0", seededRuleID),
				),
			},
			{
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}

func TestDlpFieldControlPolicyResource_ruleIDsHiddenDestroyDeletesEveryRule(t *testing.T) {
	fake := setupDlpTest(t)
	fake.hideRuleIDs()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// Without metadata policies, destroy deletes the whole policy, as
		// before, even with a metadata rule the configuration doesn't list.
		CheckDestroy: checkAllDlpFieldControlPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: fieldPolicyConfig("srv-drive", "tf-dlp-no-ids", fieldPolicyRules),
			},
			{
				PreConfig:          func() { fake.seedMetadataRule(t, "srv-drive") },
				Config:             fieldPolicyConfig("srv-drive", "tf-dlp-no-ids", fieldPolicyRules),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

// TestDlpFieldControlPolicyResource_metadataProbeErrorFailsDestroy: when the
// provider can't tell whether the server has a metadata policy, destroy fails
// instead of a DELETE that would take the metadata policy with it.
func TestDlpFieldControlPolicyResource_metadataProbeErrorFailsDestroy(t *testing.T) {
	fake := setupDlpTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpFieldControlPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{Config: fieldPolicyConfig("srv-probe", "tf-dlp-probe", fieldPolicyRules)},
			{
				PreConfig:   func() { fake.setMetadataListStatus(http.StatusInternalServerError) },
				Config:      `locals {}`,
				ExpectError: regexp.MustCompile(`(?s)Could not check for a metadata policy`),
			},
			{
				PreConfig: func() {
					if field, _ := fake.storedRules(t, "srv-probe"); len(field) != 1 {
						t.Fatalf("stored field rules %v after the failed destroy; want the policy kept", field)
					}
					fake.setMetadataListStatus(0)
				},
				Config: `locals {}`,
			},
		},
	})
}

// TestDlpFieldControlPolicyResource_createTakesOverOnlyAnEmptyMatchingPolicy:
// Create takes over a policy left behind for a metadata policy only when it
// has no field rules, the configuration lists no metadata rules, and
// `enabled` matches; otherwise it points to import as before.
func TestDlpFieldControlPolicyResource_createTakesOverOnlyAnEmptyMatchingPolicy(t *testing.T) {
	metadataRules := `
  rules = jsonencode([
    {
      tool      = "*"
      direction = "output"
      when      = [{ path = "@mcp.drive.file.labels", eq = "Internal", action = "redact", scope = "field" }]
    },
  ])
`
	importHint := regexp.MustCompile(`(?s)already has field control policy.*terraform import`)
	cases := map[string]struct {
		setup  func(t *testing.T, fake *fakeDlpServer)
		config string
		want   *regexp.Regexp
	}{
		"has field rules": {
			setup: func(t *testing.T, fake *fakeDlpServer) {
				fake.editFieldPolicy(t, "srv-guard", func(p *fakeDlpFieldControlPolicy) {
					p.Rules = json.RawMessage(`[{"tool":"files_list","direction":"output","fields":[{"path":"owner","action":"redact"}]}]`)
				})
				fake.seedMetadataRule(t, "srv-guard")
			},
			config: fieldPolicyRules,
			want:   importHint,
		},
		"config lists metadata rules": {
			setup:  func(t *testing.T, fake *fakeDlpServer) { fake.seedMetadataRule(t, "srv-guard") },
			config: metadataRules,
			want:   importHint,
		},
		"enabled differs": {
			setup: func(t *testing.T, fake *fakeDlpServer) {
				fake.seedMetadataRule(t, "srv-guard")
				fake.editFieldPolicy(t, "srv-guard", func(p *fakeDlpFieldControlPolicy) { p.Enabled = false })
			},
			config: fieldPolicyRules,
			want:   importHint,
		},
		"metadata probe fails": {
			setup: func(t *testing.T, fake *fakeDlpServer) {
				fake.seedMetadataRule(t, "srv-guard")
				fake.setMetadataListStatus(http.StatusInternalServerError)
			},
			config: fieldPolicyRules,
			want:   regexp.MustCompile(`(?s)Could not check for a metadata policy`),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fake := setupDlpTest(t)
			fake.seedFieldControlPolicy("srv-guard", "made in the app")
			tc.setup(t, fake)
			before, _ := json.Marshal(fake.fieldPolicyForServer("srv-guard"))

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config:      fieldPolicyConfig("srv-guard", "tf-dlp-guard", tc.config),
						ExpectError: tc.want,
					},
				},
			})
			if after, _ := json.Marshal(fake.fieldPolicyForServer("srv-guard")); string(after) != string(before) {
				t.Errorf("policy changed by a refused create:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// TestDlpFieldControlPolicyResource_destroyWithoutMetadataRoute: a platform
// without the metadata-policies route (404) has no metadata policies, so
// destroy deletes the policy.
func TestDlpFieldControlPolicyResource_destroyWithoutMetadataRoute(t *testing.T) {
	fake := setupDlpTest(t)
	fake.setMetadataListStatus(http.StatusNotFound)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpFieldControlPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{Config: fieldPolicyConfig("srv-old", "tf-dlp-old", fieldPolicyRules)},
		},
	})
}

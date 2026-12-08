// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// --- schema ----------------------------------------------------------------------

func TestDlpMetadataPolicyResource_Schema(t *testing.T) {
	var meta frameworkresource.MetadataResponse
	NewDlpMetadataPolicyResource().Metadata(context.Background(),
		frameworkresource.MetadataRequest{ProviderTypeName: "barndoor"}, &meta)
	if got, want := meta.TypeName, "barndoor_dlp_metadata_policy"; got != want {
		t.Errorf("TypeName = %q, want %q", got, want)
	}

	var resp frameworkresource.SchemaResponse
	NewDlpMetadataPolicyResource().Schema(context.Background(), frameworkresource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %+v", resp.Diagnostics)
	}
	if diags := resp.Schema.ValidateImplementation(context.Background()); diags.HasError() {
		t.Fatalf("schema failed framework validation: %+v", diags)
	}
	for _, required := range []string{"mcp_server_id", "rules"} {
		if !resp.Schema.Attributes[required].IsRequired() {
			t.Errorf("%s should be Required", required)
		}
	}
	for _, computed := range []string{"id", "org_id", "rule_ids", "enabled", "field_control_policy_id", "version"} {
		if !resp.Schema.Attributes[computed].IsComputed() {
			t.Errorf("%s should be Computed", computed)
		}
	}
}

// --- rule id pairing -------------------------------------------------------------

func mustRules(t *testing.T, s string) []dlpRule {
	t.Helper()
	rules, err := parseDlpRules(json.RawMessage(s))
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return rules
}

func TestAssignDlpRuleIDs(t *testing.T) {
	stored := mustRules(t, `[
		{"tool":"a","rule_id":"id-a"},
		{"tool":"b","rule_id":"id-b"},
		{"tool":"c","rule_id":"id-c"}
	]`)
	// b moved to the front unchanged; a's slot now holds an edited rule; c
	// is gone; a new rule follows.
	planned := mustRules(t, `[
		{"tool":"b"},
		{"tool":"a2"},
		{"tool":"new"},
		{"tool":"newer"}
	]`)

	got := assignDlpRuleIDs(planned, stored)
	// b keeps its id at its new position. Pairing by position then matches
	// only unclaimed slots: index 1's stored rule (b) is taken, so a2 gets a
	// new id; index 2 takes c's.
	want := []string{"id-b", "", "id-c", ""}
	for i, r := range got {
		if id := dlpRuleID(r); id != want[i] {
			t.Errorf("rule %d id = %q, want %q", i, id, want[i])
		}
	}
	if _, ok := planned[0][dlpRuleIDKey]; ok {
		t.Error("assignDlpRuleIDs must not modify the planned rules")
	}
}

func TestAssignDlpRuleIDs_EditInPlaceKeepsID(t *testing.T) {
	stored := mustRules(t, `[{"tool":"a","fields":[{"path":"x","action":"redact"}],"rule_id":"id-a"}]`)
	planned := mustRules(t, `[{"fields":[{"action":"block","path":"x"}],"tool":"a"}]`)
	if id := dlpRuleID(assignDlpRuleIDs(planned, stored)[0]); id != "id-a" {
		t.Errorf("edited rule id = %q, want id-a", id)
	}
}

func TestAssignDlpRuleIDs_IdenticalRulesMatchRegardlessOfKeyOrder(t *testing.T) {
	stored := mustRules(t, `[{"tool":"a","rule_id":"id-1"},{"tool":"a","rule_id":"id-2"}]`)
	planned := mustRules(t, `[{"tool":"x"},{"tool":"a"},{"tool":"a"}]`)
	got := assignDlpRuleIDs(planned, stored)
	want := []string{"", "id-1", "id-2"}
	for i, r := range got {
		if id := dlpRuleID(r); id != want[i] {
			t.Errorf("rule %d id = %q, want %q", i, id, want[i])
		}
	}
}

// --- lifecycle against the fake ----------------------------------------------------

const metadataDriveRule = `{
      tool           = "*"
      direction      = "output"
      default_action = "pass"
      when = [
        { path = "@mcp.drive.file.labels", in = ["Confidential"], action = "block", scope = "payload" },
      ]
    }`

const metadataDriveRuleEdited = `{
      tool           = "*"
      direction      = "output"
      default_action = "pass"
      when = [
        { path = "@mcp.drive.file.labels", in = ["Confidential", "Secret"], action = "block", scope = "payload" },
      ]
    }`

const metadataSlackRule = `{
      tool           = "*"
      direction      = "input"
      default_action = "block"
      when = [
        { path = "channel", in = ["shared"], action = "block", scope = "payload" },
      ]
    }`

func metadataPolicyConfig(serverID, extra string, rules ...string) string {
	list := ""
	for _, r := range rules {
		list += "    " + r + ",\n"
	}
	return fmt.Sprintf(`
resource "barndoor_dlp_metadata_policy" "test" {
  mcp_server_id = %q
%s
  rules = jsonencode([
%s  ])
}
`, serverID, extra, list)
}

// captureAttr stores an attribute's value from state.
func captureAttr(name, key string, into *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("%s not in state", name)
		}
		*into = rs.Primary.Attributes[key]
		if *into == "" {
			return fmt.Errorf("%s.%s is empty", name, key)
		}
		return nil
	}
}

// checkAttrEquals compares an attribute with a value captured earlier.
func checkAttrEquals(name, key string, want *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("%s not in state", name)
		}
		if got := rs.Primary.Attributes[key]; got != *want {
			return fmt.Errorf("%s.%s = %q, want %q", name, key, got, *want)
		}
		return nil
	}
}

// checkLastPutRuleIDs asserts the rule ids the provider sent in its last PUT.
func checkLastPutRuleIDs(get func() json.RawMessage, want ...*string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		var rules []dlpRule
		if err := json.Unmarshal(get(), &rules); err != nil {
			return fmt.Errorf("last PUT rules: %w", err)
		}
		if len(rules) != len(want) {
			return fmt.Errorf("last PUT sent %d rules, want %d", len(rules), len(want))
		}
		for i, r := range rules {
			w := ""
			if want[i] != nil {
				w = *want[i]
			}
			if got := dlpRuleID(r); got != w {
				return fmt.Errorf("last PUT rule %d rule_id = %q, want %q", i, got, w)
			}
		}
		return nil
	}
}

func TestDlpMetadataPolicyResource_lifecycle(t *testing.T) {
	fake := setupDlpTest(t)
	const name = "barndoor_dlp_metadata_policy.test"
	lastPut := func() json.RawMessage {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.lastMetadataPolicyPutRules
	}

	var driveID, slackID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpMetadataPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				// The plan after this apply must be empty: rule ids live in
				// rule_ids, not in rules.
				Config: metadataPolicyConfig("srv-drive", `  name = "Drive labels"`, metadataDriveRule),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(name, "id"),
					resource.TestCheckResourceAttr(name, "org_id", fakeDlpOrgID),
					resource.TestCheckResourceAttr(name, "name", "Drive labels"),
					resource.TestCheckResourceAttr(name, "enabled", "true"),
					resource.TestCheckResourceAttrSet(name, "field_control_policy_id"),
					resource.TestCheckResourceAttr(name, "rule_ids.#", "1"),
					resource.TestCheckResourceAttr(name, "version", "1"),
					resource.TestMatchResourceAttr(name, "rule_ids.0", fakeLowerUUID),
					resource.TestCheckNoResourceAttr(name, "rule_id"),
					captureAttr(name, "rule_ids.0", &driveID),
				),
			},
			{
				// Edit the rule in place and add another: the edited rule keeps
				// its id (sent back in the PUT), the new one gets its own.
				Config: metadataPolicyConfig("srv-drive", `  name = "Drive labels"`,
					metadataDriveRuleEdited, metadataSlackRule),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "rule_ids.#", "2"),
					checkAttrEquals(name, "rule_ids.0", &driveID),
					captureAttr(name, "rule_ids.1", &slackID),
					checkLastPutRuleIDs(lastPut, &driveID, nil),
					resource.TestMatchResourceAttr(name, "rules", regexp.MustCompile(`"Secret"`)),
				),
			},
			{
				// Reorder and drop the name: identical rules keep their ids
				// wherever they move, and the name is cleared.
				Config: metadataPolicyConfig("srv-drive", "", metadataSlackRule, metadataDriveRuleEdited),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "name"),
					checkAttrEquals(name, "rule_ids.0", &slackID),
					checkAttrEquals(name, "rule_ids.1", &driveID),
					checkLastPutRuleIDs(lastPut, &slackID, &driveID),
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

func TestDlpMetadataPolicyResource_existingPolicyBlocksCreate(t *testing.T) {
	fake := setupDlpTest(t)
	fake.seedFieldControlPolicy("srv-drive", "made in the app")
	fake.seedMetadataRule(t, "srv-drive")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      metadataPolicyConfig("srv-drive", "", metadataDriveRule),
				ExpectError: regexp.MustCompile(`(?s)already has a metadata\s+policy.*terraform import <address>\s+cdcd0000-0000-0000-0000-000000000001`),
			},
		},
	})
}

func TestDlpMetadataPolicyResource_notEnabledForOrganization(t *testing.T) {
	fake := setupDlpTest(t)
	fake.hideRuleIDs()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      metadataPolicyConfig("srv-slack", "", metadataDriveRule),
				ExpectError: regexp.MustCompile(`(?s)Metadata policies are not enabled.*barndoor_dlp_field_control_policy`),
			},
		},
	})
}

func TestDlpMetadataPolicyResource_planTimeChecks(t *testing.T) {
	setupDlpTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: metadataPolicyConfig("srv-drive", "", `{
      tool      = "search"
      direction = "output"
      fields    = [{ path = "x", action = "redact" }]
    }`),
				ExpectError: regexp.MustCompile(`Rule 0 is not a metadata rule`),
			},
			{
				Config: metadataPolicyConfig("srv-drive", "", `{
      tool    = "*"
      rule_id = "00000000-0000-4000-8000-000000000001"
      when    = [{ path = "channel", in = ["shared"], action = "block", scope = "payload" }]
    }`),
				ExpectError: regexp.MustCompile(`Rule 0 sets\s+.rule_id.`),
			},
			{
				Config: `
resource "barndoor_dlp_metadata_policy" "test" {
  mcp_server_id = "srv-drive"
  rules         = jsonencode({})
}
`,
				ExpectError: regexp.MustCompile(`must be a JSON array`),
			},
		},
	})
}

func TestDlpMetadataPolicyResource_outOfBandDeletePlansRecreate(t *testing.T) {
	fake := setupDlpTest(t)
	const name = "barndoor_dlp_metadata_policy.test"

	var firstID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: metadataPolicyConfig("srv-drive", "", metadataDriveRule),
				Check:  captureAttr(name, "id", &firstID),
			},
			{
				PreConfig: func() { fake.markMetadataPolicyDeleted(t, firstID) },
				Config:    metadataPolicyConfig("srv-drive", "", metadataDriveRule),
				Check: func(s *terraform.State) error {
					if id := s.RootModule().Resources[name].Primary.ID; id == firstID {
						return fmt.Errorf("expected a new policy after out-of-band delete, still %s", id)
					}
					return nil
				},
			},
		},
	})
}

// TestDlpMetadataPolicyResource_withFieldControlPolicy covers both resources
// on one MCP server: each keeps to its own kind of rule, so neither plans a
// change to the other's rules nor overwrites them, and edits keep rule ids.
func TestDlpMetadataPolicyResource_withFieldControlPolicy(t *testing.T) {
	fake := setupDlpTest(t)
	const fieldName = "barndoor_dlp_field_control_policy.test"
	const metaName = "barndoor_dlp_metadata_policy.test"

	config := func(fieldAction, driveRule string) string {
		return fmt.Sprintf(`
resource "barndoor_dlp_field_control_policy" "test" {
  mcp_server_id = "srv-drive"
  name          = "Drive field controls"
  rules = jsonencode([
    {
      tool      = "files_list"
      direction = "output"
      fields    = [{ path = "files.owner_email", action = %q }]
    },
  ])
}

resource "barndoor_dlp_metadata_policy" "test" {
  mcp_server_id = barndoor_dlp_field_control_policy.test.mcp_server_id
  name          = "Drive labels"
  rules         = jsonencode([%s])
}
`, fieldAction, driveRule)
	}

	var fieldRuleID, metaRuleID, fieldPolicyID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpMetadataPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: config("redact", metadataDriveRule),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(fieldName, "rule_ids.#", "1"),
					resource.TestCheckResourceAttr(metaName, "rule_ids.#", "1"),
					captureAttr(fieldName, "rule_ids.0", &fieldRuleID),
					captureAttr(metaName, "rule_ids.0", &metaRuleID),
					captureAttr(fieldName, "id", &fieldPolicyID),
					resource.TestCheckResourceAttrPair(metaName, "field_control_policy_id", fieldName, "id"),
				),
			},
			{
				// The field control policy's refresh sees the metadata rule
				// but leaves it out, so nothing is planned.
				Config:   config("redact", metadataDriveRule),
				PlanOnly: true,
			},
			{
				// Edit the field rule: the metadata rule stays on the server
				// with its id, and the field rule keeps its own.
				Config: config("block", metadataDriveRule),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAttrEquals(fieldName, "rule_ids.0", &fieldRuleID),
					checkAttrEquals(metaName, "rule_ids.0", &metaRuleID),
					func(*terraform.State) error {
						field, metadata := fake.storedRules(t, "srv-drive")
						if len(field) != 1 || len(metadata) != 1 {
							return fmt.Errorf("stored %d field and %d metadata rules, want 1 and 1", len(field), len(metadata))
						}
						if got := fakeRuleID(metadata[0]); got != metaRuleID {
							return fmt.Errorf("metadata rule id = %q, want %q", got, metaRuleID)
						}
						return nil
					},
				),
			},
			{
				// Edit the metadata rule: the field rule is untouched.
				Config: config("block", metadataDriveRuleEdited),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAttrEquals(metaName, "rule_ids.0", &metaRuleID),
					func(*terraform.State) error {
						field, _ := fake.storedRules(t, "srv-drive")
						if len(field) != 1 || fakeRuleID(field[0]) != fieldRuleID {
							return fmt.Errorf("field rules changed: %v", field)
						}
						return nil
					},
				),
			},
			{
				Config:   config("block", metadataDriveRuleEdited),
				PlanOnly: true,
			},
		},
	})
}

// TestDlpMetadataPolicyResource_fieldControlDestroyKeepsMetadataRules removes
// the field control policy while the metadata policy stays: its field rules
// go, the metadata rules stay with their ids.
func TestDlpMetadataPolicyResource_fieldControlDestroyKeepsMetadataRules(t *testing.T) {
	fake := setupDlpTest(t)
	const metaName = "barndoor_dlp_metadata_policy.test"

	both := `
resource "barndoor_dlp_field_control_policy" "test" {
  mcp_server_id = "srv-drive"
  name          = "Drive field controls"
  rules = jsonencode([
    { tool = "files_list", direction = "output", fields = [{ path = "files.owner_email", action = "redact" }] },
  ])
}
` + metadataPolicyConfig("srv-drive", "", metadataDriveRule)
	// As documented: take mcp_server_id from the field control policy, so
	// the two are created and updated one after the other.
	both = strings.Replace(both, `mcp_server_id = "srv-drive"
`+"\n  rules", `mcp_server_id = barndoor_dlp_field_control_policy.test.mcp_server_id
`+"\n  rules", 1)
	if !strings.Contains(both, "barndoor_dlp_field_control_policy.test.mcp_server_id") {
		t.Fatal("config does not reference the field control policy")
	}

	var metaRuleID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpMetadataPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: both,
				Check:  captureAttr(metaName, "rule_ids.0", &metaRuleID),
			},
			{
				// The plan after this apply must be empty: the metadata
				// policy survives the field control policy's destroy.
				Config: metadataPolicyConfig("srv-drive", "", metadataDriveRule),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAttrEquals(metaName, "rule_ids.0", &metaRuleID),
					func(*terraform.State) error {
						field, metadata := fake.storedRules(t, "srv-drive")
						if len(field) != 0 || len(metadata) != 1 || fakeRuleID(metadata[0]) != metaRuleID {
							return fmt.Errorf("stored field %v, metadata %v; want no field rules and the metadata rule %s",
								field, metadata, metaRuleID)
						}
						return nil
					},
				),
			},
		},
	})
}

// fieldAndMetadataConfig is a field control policy plus a metadata policy on
// srv-drive, the metadata policy taking mcp_server_id from the field control
// policy as the docs advise.
func fieldAndMetadataConfig(metadataExtra string, metadataRules ...string) string {
	cfg := `
resource "barndoor_dlp_field_control_policy" "test" {
  mcp_server_id = "srv-drive"
  name          = "Drive field controls"
  rules = jsonencode([
    { tool = "files_list", direction = "output", fields = [{ path = "files.owner_email", action = "redact" }] },
  ])
}
`
	return cfg + strings.Replace(metadataPolicyConfig("srv-drive", metadataExtra, metadataRules...),
		`"srv-drive"`, "barndoor_dlp_field_control_policy.test.mcp_server_id", 1)
}

// A metadata policy with only a name survives the field control policy's
// destroy too.
func TestDlpMetadataPolicyResource_fieldControlDestroyKeepsNamedOnlyPolicy(t *testing.T) {
	fake := setupDlpTest(t)
	const metaName = "barndoor_dlp_metadata_policy.test"
	extra := `  name = "Named only"`

	var policyID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpMetadataPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: fieldAndMetadataConfig(extra),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair(metaName, "mcp_server_id",
						"barndoor_dlp_field_control_policy.test", "mcp_server_id"),
					captureAttr(metaName, "id", &policyID),
				),
			},
			{
				// The plan after this apply must be empty.
				Config: metadataPolicyConfig("srv-drive", extra),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAttrEquals(metaName, "id", &policyID),
					resource.TestCheckResourceAttr(metaName, "name", "Named only"),
				),
			},
		},
	})
}

// Replacing the field control policy (taint, -replace) keeps the server's
// metadata policy: destroy leaves the policy to it, and create takes the
// policy back.
func TestDlpMetadataPolicyResource_fieldControlReplaceKeepsMetadataPolicy(t *testing.T) {
	fake := setupDlpTest(t)
	const fieldName = "barndoor_dlp_field_control_policy.test"
	const metaName = "barndoor_dlp_metadata_policy.test"
	config := fieldAndMetadataConfig("", metadataDriveRule)

	var metaRuleID, fieldPolicyID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllDlpMetadataPoliciesDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr(metaName, "rule_ids.0", &metaRuleID),
					captureAttr(fieldName, "id", &fieldPolicyID),
				),
			},
			{
				Taint:  []string{fieldName},
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					checkAttrEquals(fieldName, "id", &fieldPolicyID),
					resource.TestCheckResourceAttr(fieldName, "rule_ids.#", "1"),
					checkAttrEquals(metaName, "rule_ids.0", &metaRuleID),
					func(*terraform.State) error {
						field, metadata := fake.storedRules(t, "srv-drive")
						if len(field) != 1 || len(metadata) != 1 || fakeRuleID(metadata[0]) != metaRuleID {
							return fmt.Errorf("stored field %v, metadata %v", field, metadata)
						}
						return nil
					},
				),
			},
			{
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}

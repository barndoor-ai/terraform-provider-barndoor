// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// This file holds what barndoor_dlp_field_control_policy and
// barndoor_dlp_metadata_policy share about their JSON `rules`: telling
// metadata rules from field rules, and the server-made `rule_id` each rule
// carries.
//
// The API stores a rule's id as a `rule_id` key inside the rule object and
// echoes it on every read (for organizations that have rule ids). The id is
// not part of the configuration, so the provider strips it from `rules` in
// state, reports the ids in order in the computed `rule_ids`, and puts them
// back on the rules it sends in an update, so an edited rule keeps its id.

// dlpRuleIDKey is the key a rule's server-made id travels under.
const dlpRuleIDKey = "rule_id"

// dlpWildcardTool is the `tool` of a server-scoped rule.
const dlpWildcardTool = "*"

// dlpMaxMetadataRules is the API's cap on the rules of one metadata policy.
const dlpMaxMetadataRules = 50

// dlpRule is one rule object, its values kept as raw JSON so a rule's content
// is sent back exactly as it was read.
type dlpRule map[string]json.RawMessage

// parseDlpRules decodes a JSON array of rule objects. A missing value is an
// empty list.
func parseDlpRules(raw json.RawMessage) ([]dlpRule, error) {
	if len(raw) == 0 {
		return []dlpRule{}, nil
	}
	var rules []dlpRule
	if err := json.Unmarshal(raw, &rules); err != nil {
		return nil, fmt.Errorf("rules must be a JSON array of objects: %w", err)
	}
	if rules == nil {
		rules = []dlpRule{}
	}
	for i, r := range rules {
		if r == nil {
			return nil, fmt.Errorf("rule %d must be an object", i)
		}
	}
	return rules, nil
}

// marshalDlpRules encodes rules as a JSON array (`[]` when empty).
func marshalDlpRules(rules []dlpRule) json.RawMessage {
	if rules == nil {
		rules = []dlpRule{}
	}
	b, err := json.Marshal(rules)
	if err != nil {
		// Every value is already valid raw JSON, so this cannot happen.
		panic(fmt.Sprintf("marshal DLP rules: %v", err))
	}
	return b
}

// isDlpMetadataRule reports whether a rule belongs to its server's metadata
// policy, as the API decides it: `tool` is `"*"` and `when` lists at least
// one condition. Every other rule is a field rule.
func isDlpMetadataRule(r dlpRule) bool {
	var tool string
	if err := json.Unmarshal(r["tool"], &tool); err != nil || tool != dlpWildcardTool {
		return false
	}
	var when []json.RawMessage
	if err := json.Unmarshal(r["when"], &when); err != nil {
		return false
	}
	return len(when) > 0
}

// splitDlpRules splits rules by kind, each group in its original order.
func splitDlpRules(rules []dlpRule) (field, metadata []dlpRule) {
	field, metadata = []dlpRule{}, []dlpRule{}
	for _, r := range rules {
		if isDlpMetadataRule(r) {
			metadata = append(metadata, r)
		} else {
			field = append(field, r)
		}
	}
	return field, metadata
}

// dlpRuleID returns a rule's id, or "" when it has none.
func dlpRuleID(r dlpRule) string {
	var id string
	if err := json.Unmarshal(r[dlpRuleIDKey], &id); err != nil {
		return ""
	}
	return id
}

// withoutDlpRuleID returns a copy of the rule without its id.
func withoutDlpRuleID(r dlpRule) dlpRule {
	out := make(dlpRule, len(r))
	for k, v := range r {
		if k != dlpRuleIDKey {
			out[k] = v
		}
	}
	return out
}

// dlpRuleContentKey renders a rule's content (everything but its id) in a
// canonical form, so a planned rule can be compared with a stored one
// whatever the key order or whitespace.
func dlpRuleContentKey(r dlpRule) string {
	b, err := json.Marshal(withoutDlpRuleID(r))
	if err != nil {
		return ""
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return string(b)
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return string(b)
	}
	return string(canonical)
}

// assignDlpRuleIDs returns the planned rules with ids taken from the stored
// ones, so a save keeps the ids of the rules it doesn't remove. A planned rule
// identical to a stored one keeps that rule's id wherever it moved; a rule
// that changed keeps the id of the stored rule at its own position, if that
// one is still unclaimed. Anything left over is sent without an id, and the
// API gives it a new one. The same pairing as the MCP policy resources'
// assignDlpMcpRuleIDs.
func assignDlpRuleIDs(planned, stored []dlpRule) []dlpRule {
	out := make([]dlpRule, len(planned))
	for i := range planned {
		out[i] = withoutDlpRuleID(planned[i])
	}

	storedIDs := make([]string, len(stored))
	storedKeys := make([]string, len(stored))
	for j := range stored {
		storedIDs[j] = dlpRuleID(stored[j])
		storedKeys[j] = dlpRuleContentKey(stored[j])
	}
	used := make([]bool, len(stored))
	matched := make([]bool, len(planned))
	setID := func(i, j int) {
		id, _ := json.Marshal(storedIDs[j])
		out[i][dlpRuleIDKey] = id
		used[j], matched[i] = true, true
	}

	for i := range out {
		key := dlpRuleContentKey(out[i])
		for j := range stored {
			if !used[j] && storedIDs[j] != "" && storedKeys[j] == key {
				setID(i, j)
				break
			}
		}
	}
	// Pairing by position only: a different position could be an edit or a
	// delete plus an unrelated add, and a wrong pairing would carry one rule's
	// id over to an unrelated rule.
	for i := range out {
		if !matched[i] && i < len(stored) && !used[i] && storedIDs[i] != "" {
			setID(i, i)
		}
	}
	return out
}

// dlpRulesCarryIDs reports whether any rule has an id: the API shows them
// only to organizations with metadata policies.
func dlpRulesCarryIDs(rules []dlpRule) bool {
	for _, r := range rules {
		if dlpRuleID(r) != "" {
			return true
		}
	}
	return false
}

// stripDlpRuleIDs returns the rules without their ids, and the ids in the
// same order ("" for a rule without one).
func stripDlpRuleIDs(rules []dlpRule) ([]dlpRule, []string) {
	out := make([]dlpRule, len(rules))
	ids := make([]string, len(rules))
	for i, r := range rules {
		ids[i] = dlpRuleID(r)
		out[i] = withoutDlpRuleID(r)
	}
	return out, ids
}

// dlpRuleIDsValue renders rule ids for the computed `rule_ids` attribute: one
// entry per rule, null for a rule the API returned without an id.
func dlpRuleIDsValue(ids []string) types.List {
	elems := make([]attr.Value, len(ids))
	for i, id := range ids {
		if id == "" {
			elems[i] = types.StringNull()
		} else {
			elems[i] = types.StringValue(id)
		}
	}
	return types.ListValueMust(types.StringType, elems)
}

// knownDlpRules parses a configured rules value. ok is false when the value
// is null or unknown, or isn't a JSON array of objects (validateJSONArray
// reports that one).
func knownDlpRules(v jsontypes.Normalized) ([]dlpRule, bool) {
	s, ok := knownNormalized(v)
	if !ok {
		return nil, false
	}
	rules, err := parseDlpRules(json.RawMessage(s))
	if err != nil {
		return nil, false
	}
	return rules, true
}

// validateNoDlpRuleIDs rejects a configured rule that sets `rule_id`: the API
// makes rule ids and the provider sends them back itself, and an id the
// policy didn't return is refused.
func validateNoDlpRuleIDs(rules []dlpRule, p path.Path, diags *diag.Diagnostics) {
	for i, r := range rules {
		if _, ok := r[dlpRuleIDKey]; ok {
			diags.AddAttributeError(p, "Rule ids are set by the platform",
				fmt.Sprintf("Rule %d sets `%s`. Remove it: the platform gives each rule an id, and the provider "+
					"sends it back on every update, so an edited rule keeps its id. Read them from `rule_ids`.",
					i, dlpRuleIDKey))
		}
	}
}

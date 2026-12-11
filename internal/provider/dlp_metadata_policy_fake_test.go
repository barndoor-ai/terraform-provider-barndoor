// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// --- rule ids and metadata policies in the fake dlp-service --------------------
//
// The fake mirrors production's rule ids on field-control and metadata rules:
// ids live as a `rule_id` key inside each stored rule; an id sent back must be
// one of the policy's rules (409) and appear once (422); a rule sent without
// one takes the id of an identical stored rule, else a new one. With
// ruleIDsHidden (an organization without metadata policies) reads strip ids,
// ids sent are dropped, and the metadata-policy routes answer 409.
//
// A server's metadata policy is a record (id, name) next to the metadata
// rules held in its field control policy, where the platform also keeps
// them: a metadata write keeps the field rules first, then the metadata
// rules in the order sent; a field-control write syncs the record.

type fakeDlpMetadataPolicy struct {
	ID          string
	McpServerID string
	Name        *string
}

var fakeLowerUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// fakeParseRules decodes a rules array the fake has already validated.
func fakeParseRules(raw json.RawMessage) []map[string]json.RawMessage {
	var rules []map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rules)
	return rules
}

func fakeMarshalRules(rules []map[string]json.RawMessage) json.RawMessage {
	if rules == nil {
		rules = []map[string]json.RawMessage{}
	}
	b, _ := json.Marshal(rules)
	return b
}

func fakeRuleID(rule map[string]json.RawMessage) string {
	var id string
	_ = json.Unmarshal(rule["rule_id"], &id)
	return id
}

// fakeRuleContent is a rule without its id, in canonical form.
func fakeRuleContent(rule map[string]json.RawMessage) string {
	c := map[string]json.RawMessage{}
	for k, v := range rule {
		if k != "rule_id" {
			c[k] = v
		}
	}
	b, _ := json.Marshal(c)
	var v any
	_ = json.Unmarshal(b, &v)
	out, _ := json.Marshal(v)
	return string(out)
}

func fakeIsMetadataRule(rule map[string]json.RawMessage) bool {
	var tool string
	_ = json.Unmarshal(rule["tool"], &tool)
	var when []json.RawMessage
	_ = json.Unmarshal(rule["when"], &when)
	return tool == "*" && len(when) > 0
}

func fakeSplitRules(raw json.RawMessage) (field, metadata []map[string]json.RawMessage) {
	for _, r := range fakeParseRules(raw) {
		if fakeIsMetadataRule(r) {
			metadata = append(metadata, r)
		} else {
			field = append(field, r)
		}
	}
	return field, metadata
}

func fakeStripRuleIDs(raw json.RawMessage) json.RawMessage {
	rules := fakeParseRules(raw)
	if rules == nil {
		return raw
	}
	for _, r := range rules {
		delete(r, "rule_id")
	}
	return fakeMarshalRules(rules)
}

// assignRuleIDs gives every rule in sent an id against stored, as production's
// assign_rule_ids does, writing the error response and returning false when an
// id is refused. Callers hold f.mu.
func (f *fakeDlpServer) assignRuleIDs(w http.ResponseWriter, sent, stored json.RawMessage) (json.RawMessage, bool) {
	rules := fakeParseRules(sent)
	if f.ruleIDsHidden {
		for _, r := range rules {
			delete(r, "rule_id")
		}
	}
	storedIDs := map[string]bool{}
	byContent := map[string][]string{}
	for _, r := range fakeParseRules(stored) {
		if id := fakeRuleID(r); id != "" && !storedIDs[id] {
			storedIDs[id] = true
			key := fakeRuleContent(r)
			byContent[key] = append(byContent[key], id)
		}
	}
	claimed := map[string]bool{}
	for i, r := range rules {
		if _, ok := r["rule_id"]; !ok {
			continue
		}
		id := fakeRuleID(r)
		if !fakeLowerUUID.MatchString(id) {
			writeJSONMessage(w, http.StatusUnprocessableEntity,
				fmt.Sprintf("rule %d: rule_id must be one this policy returned, or left out for a new rule", i))
			return nil, false
		}
		if claimed[id] {
			writeJSONMessage(w, http.StatusUnprocessableEntity, fmt.Sprintf("rule_id %s appears more than once", id))
			return nil, false
		}
		if !storedIDs[id] {
			writeJSONMessage(w, http.StatusConflict, fmt.Sprintf("rule %s is not part of this policy", id))
			return nil, false
		}
		claimed[id] = true
	}
	for _, r := range rules {
		if fakeRuleID(r) != "" {
			continue
		}
		key := fakeRuleContent(r)
		id := ""
		for len(byContent[key]) > 0 && id == "" {
			next := byContent[key][0]
			byContent[key] = byContent[key][1:]
			if !claimed[next] {
				id = next
			}
		}
		if id == "" {
			f.nextRuleID++
			id = fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextRuleID)
		}
		claimed[id] = true
		r["rule_id"], _ = json.Marshal(id)
	}
	return fakeMarshalRules(rules), true
}

// syncMetadataPolicy keeps the server's metadata policy record in step with
// its field control policy after a write: a server has one while it has a
// metadata rule or a named record. Callers hold f.mu.
func (f *fakeDlpServer) syncMetadataPolicy(p *fakeDlpFieldControlPolicy) {
	_, metadata := fakeSplitRules(p.Rules)
	rec := f.metadataPolicies[p.McpServerID]
	switch {
	case rec == nil && len(metadata) > 0:
		f.nextMetadataPolicyID++
		f.metadataPolicies[p.McpServerID] = &fakeDlpMetadataPolicy{
			ID:          fmt.Sprintf("cdcd0000-0000-0000-0000-%012d", f.nextMetadataPolicyID),
			McpServerID: p.McpServerID,
		}
	case rec != nil && len(metadata) == 0 && rec.Name == nil:
		delete(f.metadataPolicies, p.McpServerID)
	}
}

func (f *fakeDlpServer) fieldPolicyForServer(mcpServerID string) *fakeDlpFieldControlPolicy {
	for _, p := range f.fieldPolicies {
		if p.McpServerID == mcpServerID {
			return p
		}
	}
	return nil
}

func (f *fakeDlpServer) findMetadataPolicy(id string) *fakeDlpMetadataPolicy {
	for _, rec := range f.metadataPolicies {
		if rec.ID == id {
			return rec
		}
	}
	return nil
}

func (f *fakeDlpServer) metadataPolicyJSON(rec *fakeDlpMetadataPolicy) map[string]any {
	row := f.fieldPolicyForServer(rec.McpServerID)
	_, metadata := fakeSplitRules(row.Rules)
	return map[string]any{
		"id":                      rec.ID,
		"org_id":                  fakeDlpOrgID,
		"mcp_server_id":           rec.McpServerID,
		"name":                    rec.Name,
		"enabled":                 row.Enabled,
		"rules":                   fakeMarshalRules(metadata),
		"version":                 row.Version,
		"field_control_policy_id": row.ID,
		"created_by":              "svc-test",
		"updated_by":              "svc-test",
		"created_at":              fakeDlpTime,
		"updated_at":              fakeDlpTime,
	}
}

func (f *fakeDlpServer) handleMetadataPolicies(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.ruleIDsHidden {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message": "Metadata policies aren't available for your organization yet. Keep editing them as " +
				"conditional rules in its field-control policies.",
			"code": "metadata_policies_not_enabled",
		})
		return
	}

	id := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/dlp/admin/v1/metadata-policies"), "/")
	if id == "" && r.Method == http.MethodGet && f.metadataListStatus != 0 {
		writeJSONMessage(w, f.metadataListStatus, http.StatusText(f.metadataListStatus))
		return
	}
	switch {
	case id == "" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, p := range f.fieldPolicies {
			if rec := f.metadataPolicies[p.McpServerID]; rec != nil {
				items = append(items, f.metadataPolicyJSON(rec))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case id == "" && r.Method == http.MethodPost:
		f.createMetadataPolicy(w, r)
	case id != "":
		rec := f.findMetadataPolicy(id)
		if rec == nil {
			writeJSONMessage(w, http.StatusNotFound, "This metadata policy no longer exists. Refresh the page and try again.")
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(f.metadataPolicyJSON(rec))
		case http.MethodPut:
			f.replaceMetadataPolicy(w, r, rec)
		case http.MethodDelete:
			row := f.fieldPolicyForServer(rec.McpServerID)
			field, _ := fakeSplitRules(row.Rules)
			delete(f.metadataPolicies, rec.McpServerID)
			if len(field) == 0 {
				for i, p := range f.fieldPolicies {
					if p == row {
						f.fieldPolicies = append(f.fieldPolicies[:i], f.fieldPolicies[i+1:]...)
						break
					}
				}
			} else {
				row.Rules = fakeMarshalRules(field)
				row.Version++
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

// fakeMetadataPolicyBody decodes a create or replace body. name is a double
// option: absent, null, or a string.
type fakeMetadataPolicyBody struct {
	McpServerID *string         `json:"mcp_server_id"`
	Name        json.RawMessage `json:"name"`
	Rules       json.RawMessage `json:"rules"`
}

func decodeFakeMetadataPolicyBody(w http.ResponseWriter, r *http.Request, create bool) (*fakeMetadataPolicyBody, bool) {
	raw := map[string]json.RawMessage{}
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeJSONMessage(w, http.StatusUnprocessableEntity, err.Error())
		return nil, false
	}
	allowed := map[string]bool{"name": true, "rules": true, "catalog_unlisted_table_action": true, "mcp_server_id": create}
	for k := range raw {
		if !allowed[k] {
			writeJSONMessage(w, http.StatusUnprocessableEntity, "unknown field `"+k+"`")
			return nil, false
		}
	}
	b, _ := json.Marshal(raw)
	dec := json.NewDecoder(bytes.NewReader(b))
	var body fakeMetadataPolicyBody
	if err := dec.Decode(&body); err != nil {
		writeJSONMessage(w, http.StatusUnprocessableEntity, err.Error())
		return nil, false
	}
	if _, ok := raw["name"]; !ok {
		body.Name = nil
	}
	var rules []map[string]json.RawMessage
	if err := json.Unmarshal(body.Rules, &rules); err != nil || rules == nil {
		writeJSONMessage(w, http.StatusUnprocessableEntity, "rules must be an array")
		return nil, false
	}
	if len(rules) > dlpMaxMetadataRules {
		writeJSONMessage(w, http.StatusUnprocessableEntity, "a metadata policy holds at most 50 rules")
		return nil, false
	}
	for i, rule := range rules {
		if !fakeIsMetadataRule(rule) {
			writeJSONMessage(w, http.StatusUnprocessableEntity, fmt.Sprintf("rule %d is not a metadata rule", i))
			return nil, false
		}
	}
	return &body, true
}

// fakeMetadataPolicyName resolves a body's name against the stored one:
// absent keeps it, null clears it.
func fakeMetadataPolicyName(w http.ResponseWriter, raw json.RawMessage, stored *string) (*string, bool) {
	if raw == nil {
		return stored, true
	}
	var name *string
	_ = json.Unmarshal(raw, &name)
	if name == nil {
		return nil, true
	}
	trimmed := strings.TrimSpace(*name)
	if trimmed == "" || len(trimmed) > 120 {
		writeJSONMessage(w, http.StatusUnprocessableEntity, "name must be 1 to 120 characters")
		return nil, false
	}
	return &trimmed, true
}

func (f *fakeDlpServer) createMetadataPolicy(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeFakeMetadataPolicyBody(w, r, true)
	if !ok {
		return
	}
	if body.McpServerID == nil || strings.TrimSpace(*body.McpServerID) == "" {
		writeJSONMessage(w, http.StatusUnprocessableEntity, "mcp_server_id must not be empty")
		return
	}
	serverID := strings.TrimSpace(*body.McpServerID)
	if rec := f.metadataPolicies[serverID]; rec != nil {
		writeJSONMessage(w, http.StatusConflict,
			fmt.Sprintf("This MCP server already has a metadata policy (%s). Edit that one instead.", rec.ID))
		return
	}
	name, ok := fakeMetadataPolicyName(w, body.Name, nil)
	if !ok {
		return
	}
	if len(fakeParseRules(body.Rules)) == 0 && name == nil {
		writeJSONMessage(w, http.StatusUnprocessableEntity,
			"A metadata policy needs at least one rule, a name or an unlisted-table override. Delete it instead.")
		return
	}
	row := f.fieldPolicyForServer(serverID)
	var storedLegacy json.RawMessage
	if row != nil {
		storedLegacy = row.Rules
	}
	rules, ok := f.writeMetadataRules(w, storedLegacy, body.Rules)
	if !ok {
		return
	}
	if row == nil {
		f.nextFieldPolicyID++
		row = &fakeDlpFieldControlPolicy{
			ID:          fmt.Sprintf("abab0000-0000-0000-0000-%012d", f.nextFieldPolicyID),
			McpServerID: serverID,
			Name:        serverID + " field controls",
			Enabled:     true,
		}
		f.fieldPolicies = append(f.fieldPolicies, row)
	}
	row.Rules = rules
	row.Version++
	f.nextMetadataPolicyID++
	rec := &fakeDlpMetadataPolicy{
		ID:          fmt.Sprintf("cdcd0000-0000-0000-0000-%012d", f.nextMetadataPolicyID),
		McpServerID: serverID,
		Name:        name,
	}
	f.metadataPolicies[serverID] = rec
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(f.metadataPolicyJSON(rec))
}

func (f *fakeDlpServer) replaceMetadataPolicy(w http.ResponseWriter, r *http.Request, rec *fakeDlpMetadataPolicy) {
	body, ok := decodeFakeMetadataPolicyBody(w, r, false)
	if !ok {
		return
	}
	f.lastMetadataPolicyPutRules = body.Rules
	name, ok := fakeMetadataPolicyName(w, body.Name, rec.Name)
	if !ok {
		return
	}
	if len(fakeParseRules(body.Rules)) == 0 && name == nil {
		writeJSONMessage(w, http.StatusUnprocessableEntity,
			"A metadata policy needs at least one rule, a name or an unlisted-table override. Delete it instead.")
		return
	}
	row := f.fieldPolicyForServer(rec.McpServerID)
	rules, ok := f.writeMetadataRules(w, row.Rules, body.Rules)
	if !ok {
		return
	}
	row.Rules = rules
	row.Version++
	rec.Name = name
	_ = json.NewEncoder(w).Encode(f.metadataPolicyJSON(rec))
}

// writeMetadataRules returns the legacy array after a metadata write: the
// stored field rules, then metadata with ids assigned against the stored
// metadata rules only.
func (f *fakeDlpServer) writeMetadataRules(w http.ResponseWriter, storedLegacy, metadata json.RawMessage) (json.RawMessage, bool) {
	field, storedMetadata := fakeSplitRules(storedLegacy)
	withIDs, ok := f.assignRuleIDs(w, metadata, fakeMarshalRules(storedMetadata))
	if !ok {
		return nil, false
	}
	all := append(field, fakeParseRules(withIDs)...)
	if !validateFieldControlRules(w, fakeMarshalRules(all)) {
		return nil, false
	}
	return fakeMarshalRules(all), true
}

// fakeSeededMetadataRule is the metadata rule seedMetadataRule adds.
const fakeSeededMetadataRule = `{"tool":"*","direction":"output","when":[{"path":"@mcp.drive.file.labels","eq":"Secret","action":"redact","scope":"field"}]}`

// seedMetadataRule appends fakeSeededMetadataRule (with a new id) to the
// server's field control policy out-of-band, as if added in the app.
func (f *fakeDlpServer) seedMetadataRule(t *testing.T, mcpServerID string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.fieldPolicyForServer(mcpServerID)
	if row == nil {
		t.Fatalf("fake has no field control policy for %q", mcpServerID)
	}
	rules := fakeParseRules(row.Rules)
	var r map[string]json.RawMessage
	if err := json.Unmarshal([]byte(fakeSeededMetadataRule), &r); err != nil {
		t.Fatalf("seed rule: %v", err)
	}
	f.nextRuleID++
	r["rule_id"], _ = json.Marshal(fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextRuleID))
	row.Rules = fakeMarshalRules(append(rules, r))
	row.Version++
	f.syncMetadataPolicy(row)
}

// setMetadataListStatus makes GET /metadata-policies answer status (0 lists
// as normal).
func (f *fakeDlpServer) setMetadataListStatus(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.metadataListStatus = status
}

// editFieldPolicy changes the server's field control policy out-of-band.
func (f *fakeDlpServer) editFieldPolicy(t *testing.T, mcpServerID string, edit func(p *fakeDlpFieldControlPolicy)) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.fieldPolicyForServer(mcpServerID)
	if row == nil {
		t.Fatalf("fake has no field control policy for %q", mcpServerID)
	}
	edit(row)
	row.Version++
}

// storedRules returns the stored rules (ids included) of the server's field
// control policy, split by kind.
func (f *fakeDlpServer) storedRules(t *testing.T, mcpServerID string) (field, metadata []map[string]json.RawMessage) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.fieldPolicyForServer(mcpServerID)
	if row == nil {
		return nil, nil
	}
	return fakeSplitRules(row.Rules)
}

// hideRuleIDs makes the fake an organization without metadata policies.
func (f *fakeDlpServer) hideRuleIDs() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ruleIDsHidden = true
}

// markMetadataPolicyDeleted deletes a metadata policy out-of-band, through
// the fake's own route semantics.
func (f *fakeDlpServer) markMetadataPolicyDeleted(t *testing.T, id string) {
	t.Helper()
	f.mu.Lock()
	rec := f.findMetadataPolicy(id)
	f.mu.Unlock()
	if rec == nil {
		t.Fatalf("fake has no metadata policy %q to delete", id)
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/dlp/admin/v1/metadata-policies/"+id, nil)
	f.handleMetadataPolicies(httptest.NewRecorder(), req)
}

// checkAllDlpMetadataPoliciesDeleted is the CheckDestroy for metadata policy
// tests.
func checkAllDlpMetadataPoliciesDeleted(fake *fakeDlpServer) resource.TestCheckFunc {
	return func(*terraform.State) error {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for _, rec := range fake.metadataPolicies {
			return fmt.Errorf("metadata policy %s (server %s) was not deleted on destroy", rec.ID, rec.McpServerID)
		}
		for _, p := range fake.fieldPolicies {
			return fmt.Errorf("field control policy %s (%s) was not deleted on destroy", p.ID, p.Name)
		}
		return nil
	}
}

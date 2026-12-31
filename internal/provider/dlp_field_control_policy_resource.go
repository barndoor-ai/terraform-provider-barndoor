// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/barndoor-ai/terraform-provider-barndoor/internal/client"
)

// Ensure the resource satisfies the framework interfaces it relies on.
var (
	_ resource.Resource                   = &dlpFieldControlPolicyResource{}
	_ resource.ResourceWithConfigure      = &dlpFieldControlPolicyResource{}
	_ resource.ResourceWithValidateConfig = &dlpFieldControlPolicyResource{}
	_ resource.ResourceWithImportState    = &dlpFieldControlPolicyResource{}
	_ resource.ResourceWithModifyPlan     = &dlpFieldControlPolicyResource{}
)

// NewDlpFieldControlPolicyResource returns a new barndoor_dlp_field_control_policy resource.
func NewDlpFieldControlPolicyResource() resource.Resource {
	return &dlpFieldControlPolicyResource{}
}

// dlpFieldControlPolicyResource manages a Data Protection field control
// policy through the dlp-service tenant admin REST API
// (`/api/dlp/admin/v1/field-control-policies`).
//
// The API keys one policy per (organization, MCP server) and its POST is an
// upsert against that key, always answering 201. Silently adopting — and
// overwriting — a policy someone else created for the same server would be
// surprising for a declarative tool, so Create treats an existing policy for
// the planned `mcp_server_id` as a conflict and directs the practitioner to
// `terraform import` instead.
type dlpFieldControlPolicyResource struct {
	client *client.Client
}

// dlpFieldControlPolicyResourceModel maps the resource schema to Go types.
type dlpFieldControlPolicyResourceModel struct {
	ID          types.String         `tfsdk:"id"`
	OrgID       types.String         `tfsdk:"org_id"`
	McpServerID types.String         `tfsdk:"mcp_server_id"`
	Name        types.String         `tfsdk:"name"`
	Enabled     types.Bool           `tfsdk:"enabled"`
	Rules       jsontypes.Normalized `tfsdk:"rules"`
	RuleIDs     types.List           `tfsdk:"rule_ids"`
	Version     types.Int64          `tfsdk:"version"`
	CreatedBy   types.String         `tfsdk:"created_by"`
	UpdatedBy   types.String         `tfsdk:"updated_by"`
	CreatedAt   types.String         `tfsdk:"created_at"`
	UpdatedAt   types.String         `tfsdk:"updated_at"`
}

func (r *dlpFieldControlPolicyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dlp_field_control_policy"
}

func (r *dlpFieldControlPolicyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages the Data Protection (DLP) field control policy of one MCP server: " +
			"per-tool rules that pass, redact, or block specific fields of tool **output** payloads.\n\n" +
			"The platform keeps at most one field control policy per MCP server and organization. Creating " +
			"this resource fails when a policy already exists for the server — `terraform import` it " +
			"instead of recreating it, so out-of-band rules are not silently overwritten.\n\n" +
			"In an organization with metadata policies (`barndoor_dlp_metadata_policy`), metadata rules (rules " +
			"with `tool = \"*\"` and at least one `when` condition) are managed here only when `rules` lists at " +
			"least one. Otherwise this resource leaves the server's metadata rules on the server and out of " +
			"state. When the server has a metadata policy, destroying this resource removes only its field " +
			"rules and keeps the policy that holds the metadata policy, and creating it takes over such a policy " +
			"(one with no field rules and the same `enabled`) instead of failing. " +
			"Don't list metadata rules here for a server that has a `barndoor_dlp_metadata_policy`: the two " +
			"resources would overwrite each other's rules. An imported policy shows only its field rules there, " +
			"so a configuration that lists metadata rules plans one update after the import. In an organization " +
			"without metadata policies, this resource manages every rule.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Policy UUID assigned by the API; also the `terraform import` key.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"org_id": schema.StringAttribute{
				MarkdownDescription: "Organization the policy belongs to, resolved from the provider " +
					"credential's token claims.",
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"mcp_server_id": schema.StringAttribute{
				MarkdownDescription: "MCP server the policy applies to. One policy per server and " +
					"organization; changing it forces a new policy.",
				Required: true,
				Validators: []validator.String{
					noSurroundingWhitespace,
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Policy name.",
				Required:            true,
				Validators: []validator.String{
					noSurroundingWhitespace,
				},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the policy is enforced. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"rules": schema.StringAttribute{
				MarkdownDescription: "Field control rules as a JSON array (`jsonencode([...])`). Each rule " +
					"is an object with `tool` (tool name), `direction` (only `\"output\"` is supported), " +
					"optional `fields` (`[{path, action}]` with `action` of `pass`/`redact`/`block`), " +
					"optional `when` predicates (`[{path, eq, action, scope}]`), optional `principals` " +
					"(`[{type: GROUP|ROLE, id}]`), optional `agent_scope` and `principal_scope` " +
					"(`{mode: ALL|SELECTED|EXCEPT, agent_ids: [...]}` for `agent_scope`; `{mode: " +
					"ALL|SELECTED|EXCEPT}` for `principal_scope`, next to `principals`) to restrict a rule " +
					"to, or exempt, specific agents or principals, and an optional `default_action` " +
					"(`pass`/`block`). Omitting `agent_scope` or `principal_scope` keeps the pre-existing " +
					"behavior. The API validates the shape and rejects malformed rules with a 409. Omit " +
					"for an empty rule set.\n\n" +
					"Don't set `rule_id`: the platform gives each rule an id, reported in `rule_ids`, and the " +
					"provider sends it back on every update, so an edited rule keeps its id. In an organization " +
					"with metadata policies, when `rules` lists no metadata rule (`tool = \"*\"` with a `when` " +
					"condition), the server's metadata rules are left as they are and don't show here.",
				Optional:   true,
				CustomType: jsontypes.NormalizedType{},
			},
			"rule_ids": schema.ListAttribute{
				MarkdownDescription: "The platform's id for each rule in `rules`, in the same order. An entry " +
					"is null when the organization's rules don't carry ids yet.",
				ElementType: types.StringType,
				Computed:    true,
			},
			"version": schema.Int64Attribute{
				MarkdownDescription: "Server-managed revision counter: starts at 1 and increments on every " +
					"content change.",
				Computed: true,
			},
			"created_by": schema.StringAttribute{
				MarkdownDescription: "Subject that created the policy (empty when the platform could not " +
					"attribute it).",
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"updated_by": schema.StringAttribute{
				MarkdownDescription: "Subject that last updated the policy.",
				Computed:            true,
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "When the policy was created (RFC 3339).",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"updated_at": schema.StringAttribute{
				MarkdownDescription: "When the policy was last updated (RFC 3339).",
				Computed:            true,
			},
		},
	}
}

func (r *dlpFieldControlPolicyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		// Configure is called before the provider is configured (e.g. during
		// schema validation); nothing to wire up yet.
		return
	}

	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected provider data type",
			fmt.Sprintf("Expected *client.Client, got %T. This is a bug in the provider.", req.ProviderData),
		)
		return
	}
	r.client = c
}

// ValidateConfig rejects a `rules` value that is valid JSON but not an array —
// the API requires a JSON array of rule objects, so catch a bare object,
// string, or number at plan time. Rule contents are validated server-side.
func (r *dlpFieldControlPolicyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg dlpFieldControlPolicyResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	validateJSONArray(cfg.Rules, path.Root("rules"), &resp.Diagnostics)
	if rules, ok := knownDlpRules(cfg.Rules); ok {
		validateNoDlpRuleIDs(rules, path.Root("rules"), &resp.Diagnostics)
	}
}

// ModifyPlan warns when the plan drops the last metadata rule from `rules` in
// an organization whose rules carry ids (the ones with metadata policies):
// from then on the resource leaves the server's metadata rules alone, so the
// apply keeps them rather than deleting them.
func (r *dlpFieldControlPolicyResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var state, plan dlpFieldControlPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.Rules.IsUnknown() {
		return
	}
	if dlpRulesListMetadata(state.Rules) && !dlpRulesListMetadata(plan.Rules) && dlpListHasValue(state.RuleIDs) {
		resp.Diagnostics.AddAttributeWarning(path.Root("rules"), "Metadata rules are kept",
			"`rules` no longer lists a metadata rule (`tool = \"*\"` with a `when` condition), so this resource "+
				"stops managing the server's metadata rules: the apply keeps them on the server instead of deleting "+
				"them. Manage or delete them with `barndoor_dlp_metadata_policy` (import the server's metadata "+
				"policy).")
	}
}

// dlpStoredRulesCarryIDs reports whether stored rules carry ids, which the API
// shows only to organizations with metadata policies.
func dlpStoredRulesCarryIDs(stored json.RawMessage) bool {
	rules, err := parseDlpRules(stored)
	return err == nil && dlpRulesCarryIDs(rules)
}

// dlpListHasValue reports whether a list holds a non-null element.
func dlpListHasValue(l types.List) bool {
	if l.IsNull() || l.IsUnknown() {
		return false
	}
	for _, e := range l.Elements() {
		if !e.IsNull() && !e.IsUnknown() {
			return true
		}
	}
	return false
}

// dlpRulesListMetadata reports whether a rules value lists a metadata rule,
// which makes the field control resource manage the server's metadata rules.
func dlpRulesListMetadata(v jsontypes.Normalized) bool {
	rules, ok := knownDlpRules(v)
	if !ok {
		return false
	}
	_, metadata := splitDlpRules(rules)
	return len(metadata) > 0
}

// validateJSONArray adds a diagnostic when v holds known JSON that is not an
// array.
func validateJSONArray(v jsontypes.Normalized, p path.Path, diags *diag.Diagnostics) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(v.ValueString()), &arr); err != nil || arr == nil {
		detail := "the value is JSON null"
		if err != nil {
			detail = err.Error()
		}
		diags.AddAttributeError(p, "Value must be a JSON array",
			fmt.Sprintf("Expected a JSON array of rule objects (e.g. `jsonencode([{...}])`): %s.", detail))
	}
}

// Create upserts the policy after confirming no policy already exists for the
// planned MCP server (see the resource doc comment for why adoption is a
// conflict, not a merge). The one exception is a policy that holds no field
// rules and only exists for the server's metadata policy (as this resource's
// own destroy leaves it): Create takes that one over, keeping its metadata
// rules.
func (r *dlpFieldControlPolicyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var plan dlpFieldControlPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Pre-flight: the API's POST is an upsert keyed on (org, mcp_server_id)
	// and answers 201 for update-of-existing too, so an existing policy must
	// be detected here — the status code will not tell.
	var existing dlpFieldControlPoliciesPage
	if err := doJSON(ctx, r.client, http.MethodGet, dlpAPIPrefix+"/field-control-policies", nil, &existing); err != nil {
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "list field control policies before create", err)
		return
	}
	mcpServerID := plan.McpServerID.ValueString()
	for i := range existing.Items {
		if existing.Items[i].McpServerID == mcpServerID {
			adopt, err := r.canAdopt(ctx, &existing.Items[i], &plan)
			if err != nil {
				addDlpMetadataProbeError(&resp.Diagnostics, "create", err)
				return
			}
			if adopt {
				r.adopt(ctx, &existing.Items[i], &plan, resp)
				return
			}
			resp.Diagnostics.AddError(
				"Field control policy already exists for this MCP server",
				fmt.Sprintf("MCP server %q already has field control policy %q (id %s), and the platform "+
					"keeps at most one per server. Import it instead of recreating it, so its current rules "+
					"are not silently overwritten:\n\n  terraform import <address> %s",
					mcpServerID, existing.Items[i].Name, existing.Items[i].ID, existing.Items[i].ID),
			)
			return
		}
	}

	body, err := buildDlpFieldControlPolicyUpsertRequest(&plan)
	if err != nil {
		resp.Diagnostics.AddError("Invalid field control policy configuration", err.Error())
		return
	}

	var policy dlpFieldControlPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodPost, dlpAPIPrefix+"/field-control-policies", body, &policy); err != nil {
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "create the field control policy", err)
		return
	}
	if policy.ID == "" {
		resp.Diagnostics.AddError("Malformed Data Protection API response", "Create returned no policy id.")
		return
	}

	state := applyDlpFieldControlPolicyResponse(&policy, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dlpFieldControlPolicyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var state dlpFieldControlPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var policy dlpFieldControlPolicyResponse
	err := doJSON(ctx, r.client, http.MethodGet,
		dlpAPIPrefix+"/field-control-policies/"+state.ID.ValueString(), nil, &policy)
	if err != nil {
		if isNotFound(err) {
			// Deleted out-of-band; drop the resource so Terraform plans a
			// recreate.
			resp.State.RemoveResource(ctx)
			return
		}
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "read the field control policy", err)
		return
	}

	newState := applyDlpFieldControlPolicyResponse(&policy, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

func (r *dlpFieldControlPolicyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var plan dlpFieldControlPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Read the stored rules first: kept rules go back with their ids, and
	// metadata rules this resource doesn't manage go back as they are.
	policyPath := dlpAPIPrefix + "/field-control-policies/" + plan.ID.ValueString()
	var stored dlpFieldControlPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodGet, policyPath, nil, &stored); err != nil {
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "read the field control policy before updating it", err)
		return
	}

	body, err := buildDlpFieldControlPolicyUpdateRequest(&plan, stored.Rules, dlpStoredRulesCarryIDs(stored.Rules))
	if err != nil {
		resp.Diagnostics.AddError("Invalid field control policy configuration", err.Error())
		return
	}

	var policy dlpFieldControlPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodPut, policyPath, body, &policy); err != nil {
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "update the field control policy", err)
		return
	}

	newState := applyDlpFieldControlPolicyResponse(&policy, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

// Delete removes the policy. A 404 means it is already gone — success for a
// destroy.
func (r *dlpFieldControlPolicyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var state dlpFieldControlPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	policyPath := dlpAPIPrefix + "/field-control-policies/" + state.ID.ValueString()

	// Deleting the policy deletes the server's metadata policy with it. When
	// this resource leaves metadata rules to barndoor_dlp_metadata_policy and
	// the server has a metadata policy, remove only the field rules and keep
	// the policy for it.
	keep := false
	if !dlpRulesListMetadata(state.Rules) {
		var err error
		if keep, err = r.hasMetadataPolicy(ctx, state.McpServerID.ValueString()); err != nil {
			// Unsure, don't delete: a DELETE would take the metadata policy
			// with it.
			addDlpMetadataProbeError(&resp.Diagnostics, "delete", err)
			return
		}
	}
	if keep {
		var stored dlpFieldControlPolicyResponse
		if err := doJSON(ctx, r.client, http.MethodGet, policyPath, nil, &stored); err != nil {
			if !isNotFound(err) {
				addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "read the field control policy before deleting it", err)
			}
			return
		}
		rules, err := parseDlpRules(stored.Rules)
		if err != nil {
			resp.Diagnostics.AddError("Malformed Data Protection API response", err.Error())
			return
		}
		_, metadata := splitDlpRules(rules)
		body := &dlpFieldControlPolicyUpdateRequest{Name: stored.Name, Enabled: stored.Enabled, Rules: marshalDlpRules(metadata)}
		if err := doJSON(ctx, r.client, http.MethodPut, policyPath, body, nil); err != nil && !isNotFound(err) {
			addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "remove the field rules of the field control policy", err)
		}
		return
	}

	err := doJSON(ctx, r.client, http.MethodDelete, policyPath, nil, nil)
	if err != nil && !isNotFound(err) {
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "delete the field control policy", err)
	}
}

// hasMetadataPolicy reports whether the server has a metadata policy. An
// organization without metadata policies (the API's 409
// metadata_policies_not_enabled) or a platform without the route (404) has
// none; any other error is returned.
func (r *dlpFieldControlPolicyResource) hasMetadataPolicy(ctx context.Context, mcpServerID string) (bool, error) {
	var page struct {
		Items []struct {
			McpServerID string `json:"mcp_server_id"`
		} `json:"items"`
	}
	if err := doJSON(ctx, r.client, http.MethodGet, dlpAPIPrefix+"/metadata-policies", nil, &page); err != nil {
		if apiErr, ok := asAPIError(err); ok && (apiErr.status == http.StatusNotFound ||
			apiErr.status == http.StatusConflict && dlpErrorCode(apiErr) == dlpMetadataPoliciesNotEnabledCode) {
			return false, nil
		}
		return false, err
	}
	for _, item := range page.Items {
		if item.McpServerID == mcpServerID {
			return true, nil
		}
	}
	return false, nil
}

// canAdopt reports whether Create may take over an existing policy: one with
// no field rules, for a server with a metadata policy, planned without
// metadata rules of its own (which would overwrite the metadata policy's) and
// with the same `enabled` (shared with the metadata policy, so a server
// switched off in the app isn't switched back on without an import first).
func (r *dlpFieldControlPolicyResource) canAdopt(ctx context.Context, existing *dlpFieldControlPolicyResponse, plan *dlpFieldControlPolicyResourceModel) (bool, error) {
	if dlpRulesListMetadata(plan.Rules) || existing.Enabled != plan.Enabled.ValueBool() {
		return false, nil
	}
	if !dlpRulesAllMetadata(existing.Rules) {
		return false, nil
	}
	return r.hasMetadataPolicy(ctx, existing.McpServerID)
}

// dlpRulesAllMetadata reports whether stored rules parse and hold no field
// rules.
func dlpRulesAllMetadata(stored json.RawMessage) bool {
	rules, err := parseDlpRules(stored)
	if err != nil {
		return false
	}
	field, _ := splitDlpRules(rules)
	return len(field) == 0
}

// adopt writes the plan onto an existing policy canAdopt accepted, keeping its
// metadata rules.
func (r *dlpFieldControlPolicyResource) adopt(ctx context.Context, existing *dlpFieldControlPolicyResponse, plan *dlpFieldControlPolicyResourceModel, resp *resource.CreateResponse) {
	body, err := buildDlpFieldControlPolicyUpdateRequest(plan, existing.Rules, true)
	if err != nil {
		resp.Diagnostics.AddError("Invalid field control policy configuration", err.Error())
		return
	}
	var policy dlpFieldControlPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodPut, dlpAPIPrefix+"/field-control-policies/"+existing.ID, body, &policy); err != nil {
		addDlpFieldControlPolicyAPIError(&resp.Diagnostics, "take over the field control policy", err)
		return
	}
	if policy.ID == "" {
		resp.Diagnostics.AddError("Malformed Data Protection API response", "Update returned no policy id.")
		return
	}
	state := applyDlpFieldControlPolicyResponse(&policy, plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dlpFieldControlPolicyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *dlpFieldControlPolicyResource) requireClient(diags *diag.Diagnostics) bool {
	if r.client == nil {
		diags.AddError(
			"Provider not configured",
			"The Barndoor client is not available. This usually means the provider failed to configure.",
		)
		return false
	}
	return true
}

// addDlpMetadataProbeError reports a failed check for the server's metadata
// policy, which stops a create or delete that could otherwise overwrite or
// remove it. verb is "create" or "delete".
func addDlpMetadataProbeError(diags *diag.Diagnostics, verb string, err error) {
	detail := err.Error()
	if apiErr, ok := asAPIError(err); ok {
		detail = fmt.Sprintf("status %d: %s", apiErr.status, apiErr.displayBody())
	}
	diags.AddError("Could not check for a metadata policy",
		fmt.Sprintf("Listing metadata policies failed, so the field control policy was not %sd: the server's "+
			"metadata policy shares it, and a %s without that check could remove or overwrite the metadata "+
			"rules. Try again.\n\n%s", verb, verb, detail))
}

// addDlpFieldControlPolicyAPIError turns a DLP admin API error into an
// actionable diagnostic. action is the failed verb phrase, e.g. "create the
// field control policy".
func addDlpFieldControlPolicyAPIError(diags *diag.Diagnostics, action string, err error) {
	apiErr, ok := asAPIError(err)
	if !ok {
		diags.AddError("Failed to "+action, err.Error())
		return
	}

	switch apiErr.status {
	case http.StatusConflict:
		// The API answers 409 for malformed rule contents (its store-level
		// shape validation), not for duplicates; the message names the exact
		// rule and field.
		diags.AddError(
			"Field control rules rejected by the Data Protection API",
			fmt.Sprintf("Failed to %s: %s\n\nEach `rules` entry must be an object with a non-empty `tool`, "+
				"`direction = \"output\"`, `fields`/`when` entries with dot-separated `path`s, and "+
				"`pass`/`redact`/`block` actions.", action, apiErr.displayBody()),
		)
	case http.StatusUnprocessableEntity:
		// The API's validation message (empty name or mcp_server_id, invalid
		// UUID, …) is the most specific thing we can show; surface it verbatim.
		diags.AddError("Field control policy rejected by the Data Protection API", apiErr.displayBody())
	case http.StatusUnauthorized, http.StatusForbidden:
		diags.AddError(
			"Permission denied by the Data Protection API",
			fmt.Sprintf("Failed to %s: the configured credential was not accepted. Confirm the "+
				"service-account credential's token carries the organization claim for the organization "+
				"that owns this policy.\n\nServer message: %s", action, apiErr.displayBody()),
		)
	default:
		diags.AddError("Failed to "+action, apiErr.Error())
	}
}

// --- request/response DTOs ---------------------------------------------------

// dlpFieldControlPolicyUpsertRequest mirrors the dlp-service
// UpsertFieldControlPolicyRequest body. enabled and rules are always sent so
// the stored row matches the plan exactly (the API would default them to
// true / [] anyway).
type dlpFieldControlPolicyUpsertRequest struct {
	McpServerID string          `json:"mcp_server_id"`
	Name        string          `json:"name"`
	Enabled     bool            `json:"enabled"`
	Rules       json.RawMessage `json:"rules"`
}

// dlpFieldControlPolicyUpdateRequest mirrors the dlp-service
// UpdateFieldControlPolicyRequest body (deny_unknown_fields: only these keys
// may appear). The API applies exactly the keys present, so Update sends
// every managed field — Terraform's plan is the full desired state, and an
// omitted rules key would leave removed rules behind (rules are sent as `[]`
// when unset).
type dlpFieldControlPolicyUpdateRequest struct {
	Name    string          `json:"name"`
	Enabled bool            `json:"enabled"`
	Rules   json.RawMessage `json:"rules"`
}

// dlpFieldControlPolicyResponse mirrors the dlp-service
// FieldControlPolicyResponse.
type dlpFieldControlPolicyResponse struct {
	ID          string          `json:"id"`
	OrgID       string          `json:"org_id"`
	McpServerID string          `json:"mcp_server_id"`
	Name        string          `json:"name"`
	Enabled     bool            `json:"enabled"`
	Version     int64           `json:"version"`
	Rules       json.RawMessage `json:"rules"`
	CreatedBy   string          `json:"created_by"`
	UpdatedBy   string          `json:"updated_by"`
	CreatedAt   string          `json:"created_at"`
	UpdatedAt   string          `json:"updated_at"`
}

// dlpFieldControlPoliciesPage mirrors the dlp-service
// FieldControlPoliciesResponse envelope (`{"items": [...]}`; the listing is
// not paginated).
type dlpFieldControlPoliciesPage struct {
	Items []dlpFieldControlPolicyResponse `json:"items"`
}

// dlpPlannedRules renders the planned rules for a request body: the
// configured JSON text, or `[]` when unset (never JSON null — the API's
// update handler would treat it as valid "no rules key" JSON but the upsert
// default only applies to an absent key, and the convergence contract wants
// an explicit clear).
func dlpPlannedRules(rules jsontypes.Normalized) (json.RawMessage, error) {
	v, ok := knownNormalized(rules)
	if !ok {
		return json.RawMessage("[]"), nil
	}
	if !json.Valid([]byte(v)) {
		return nil, fmt.Errorf("rules: not valid JSON")
	}
	return json.RawMessage(v), nil
}

// buildDlpFieldControlPolicyUpsertRequest converts the planned model to the
// create (upsert) body.
func buildDlpFieldControlPolicyUpsertRequest(plan *dlpFieldControlPolicyResourceModel) (*dlpFieldControlPolicyUpsertRequest, error) {
	rules, err := dlpPlannedRules(plan.Rules)
	if err != nil {
		return nil, err
	}
	return &dlpFieldControlPolicyUpsertRequest{
		McpServerID: plan.McpServerID.ValueString(),
		Name:        plan.Name.ValueString(),
		Enabled:     plan.Enabled.ValueBool(),
		Rules:       rules,
	}, nil
}

// buildDlpFieldControlPolicyUpdateRequest converts the planned model to the
// update body, carrying the full desired state (see the request type's doc
// comment for the convergence contract). stored is the policy's rules as the
// API holds them now:
//
//   - planned rules take the ids of the stored rules of the same kind
//     (assignDlpRuleIDs), so rules that survive the change keep their ids;
//   - when the plan lists no metadata rule and keepMetadata is set, the
//     stored metadata rules are sent back unchanged after the planned rules,
//     since this resource doesn't manage them then. Update sets it when the
//     stored rules carry ids (only organizations with metadata policies see
//     them); otherwise every rule is managed, as before.
func buildDlpFieldControlPolicyUpdateRequest(plan *dlpFieldControlPolicyResourceModel, stored json.RawMessage, keepMetadata bool) (*dlpFieldControlPolicyUpdateRequest, error) {
	raw, err := dlpPlannedRules(plan.Rules)
	if err != nil {
		return nil, err
	}
	planned, err := parseDlpRules(raw)
	if err != nil {
		return nil, err
	}
	storedRules, err := parseDlpRules(stored)
	if err != nil {
		// A stored value that isn't a rules array has nothing to keep.
		storedRules = nil
	}
	plannedField, plannedMetadata := splitDlpRules(planned)
	storedField, storedMetadata := splitDlpRules(storedRules)
	field := assignDlpRuleIDs(plannedField, storedField)

	var rules []dlpRule
	if len(plannedMetadata) == 0 {
		rules = field
		if keepMetadata {
			rules = append(rules, storedMetadata...)
		}
	} else {
		// Both kinds are managed: keep the configured order.
		metadata := assignDlpRuleIDs(plannedMetadata, storedMetadata)
		rules = make([]dlpRule, 0, len(planned))
		for _, r := range planned {
			if isDlpMetadataRule(r) {
				rules, metadata = append(rules, metadata[0]), metadata[1:]
			} else {
				rules, field = append(rules, field[0]), field[1:]
			}
		}
	}
	return &dlpFieldControlPolicyUpdateRequest{
		Name:    plan.Name.ValueString(),
		Enabled: plan.Enabled.ValueBool(),
		Rules:   marshalDlpRules(rules),
	}, nil
}

// applyDlpFieldControlPolicyResponse maps the server's view onto a state
// model. prior is the plan (Create/Update) or previous state (Read), used to
// settle an empty rules array back to null when the configuration said
// nothing, and to tell whether this resource manages the server's metadata
// rules: when prior lists one, or when the organization's rules carry no ids
// (it has no metadata policies). Otherwise they are left out of state. Rule
// ids move from `rules` to `rule_ids`.
func applyDlpFieldControlPolicyResponse(policy *dlpFieldControlPolicyResponse, prior *dlpFieldControlPolicyResourceModel) dlpFieldControlPolicyResourceModel {
	rules, ruleIDs := policy.Rules, types.ListValueMust(types.StringType, nil)
	if parsed, err := parseDlpRules(policy.Rules); err == nil {
		if !dlpRulesListMetadata(prior.Rules) && dlpRulesCarryIDs(parsed) {
			parsed, _ = splitDlpRules(parsed)
		}
		var ids []string
		parsed, ids = stripDlpRuleIDs(parsed)
		rules, ruleIDs = marshalDlpRules(parsed), dlpRuleIDsValue(ids)
	}
	return dlpFieldControlPolicyResourceModel{
		ID:          types.StringValue(policy.ID),
		OrgID:       types.StringValue(policy.OrgID),
		McpServerID: types.StringValue(policy.McpServerID),
		Name:        types.StringValue(policy.Name),
		Enabled:     types.BoolValue(policy.Enabled),
		Rules:       normalizedFromRules(rules, prior.Rules),
		RuleIDs:     ruleIDs,
		Version:     types.Int64Value(policy.Version),
		CreatedBy:   types.StringValue(policy.CreatedBy),
		UpdatedBy:   types.StringValue(policy.UpdatedBy),
		CreatedAt:   types.StringValue(policy.CreatedAt),
		UpdatedAt:   types.StringValue(policy.UpdatedAt),
	}
}

// normalizedFromRules maps the wire rules JSON to state, settling an empty
// array to null when the prior value was null/unknown — the server cannot
// distinguish "cleared" from "never set", and echoing `[]` where the config
// said nothing would be perpetual drift. Formatting differences against the
// config (the platform stores rules as JSONB, which normalizes key order and
// whitespace) are absorbed by jsontypes.Normalized semantic equality.
func normalizedFromRules(raw json.RawMessage, prior jsontypes.Normalized) jsontypes.Normalized {
	if len(raw) == 0 {
		raw = json.RawMessage("[]")
	}
	if prior.IsNull() || prior.IsUnknown() {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil && len(arr) == 0 {
			return jsontypes.NewNormalizedNull()
		}
	}
	return jsontypes.NewNormalizedValue(string(raw))
}

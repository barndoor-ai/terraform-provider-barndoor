// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/barndoor-ai/terraform-provider-barndoor/internal/client"
)

var (
	_ resource.Resource                   = &dlpMetadataPolicyResource{}
	_ resource.ResourceWithConfigure      = &dlpMetadataPolicyResource{}
	_ resource.ResourceWithValidateConfig = &dlpMetadataPolicyResource{}
	_ resource.ResourceWithImportState    = &dlpMetadataPolicyResource{}
)

const (
	// dlpMetadataPoliciesNotEnabledCode is the stable `code` of the API's 409
	// for an organization that doesn't have metadata policies yet.
	dlpMetadataPoliciesNotEnabledCode = "metadata_policies_not_enabled"

	// dlpMetadataPolicyExistsFragment identifies the API's 409 for a create on
	// a server that already has a metadata policy; the message names its id.
	dlpMetadataPolicyExistsFragment = "already has a metadata policy"

	dlpMetadataPolicyMaxNameChars = 120
)

// dlpMetadataPolicyExistsID picks the existing policy's id out of the API's
// "already has a metadata policy (<id>)" message.
var dlpMetadataPolicyExistsID = regexp.MustCompile(`\(([0-9a-f-]{36})\)`)

// NewDlpMetadataPolicyResource returns a new barndoor_dlp_metadata_policy resource.
func NewDlpMetadataPolicyResource() resource.Resource {
	return &dlpMetadataPolicyResource{}
}

// dlpMetadataPolicyResource manages an MCP server's Data Protection metadata
// policy through the dlp-service tenant admin REST API
// (`/api/dlp/admin/v1/metadata-policies`): the server's metadata rules, which
// act on connector signals such as a Drive label or a Slack channel.
//
// The platform keeps these rules in the server's field control policy too, so
// a write here shows there; barndoor_dlp_field_control_policy leaves them
// alone unless its own `rules` list one.
type dlpMetadataPolicyResource struct {
	client *client.Client
}

type dlpMetadataPolicyResourceModel struct {
	ID                   types.String         `tfsdk:"id"`
	OrgID                types.String         `tfsdk:"org_id"`
	McpServerID          types.String         `tfsdk:"mcp_server_id"`
	Name                 types.String         `tfsdk:"name"`
	Rules                jsontypes.Normalized `tfsdk:"rules"`
	RuleIDs              types.List           `tfsdk:"rule_ids"`
	Enabled              types.Bool           `tfsdk:"enabled"`
	FieldControlPolicyID types.String         `tfsdk:"field_control_policy_id"`
	Version              types.Int64          `tfsdk:"version"`
	CreatedBy            types.String         `tfsdk:"created_by"`
	UpdatedBy            types.String         `tfsdk:"updated_by"`
	CreatedAt            types.String         `tfsdk:"created_at"`
	UpdatedAt            types.String         `tfsdk:"updated_at"`
}

func (r *dlpMetadataPolicyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dlp_metadata_policy"
}

func (r *dlpMetadataPolicyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages the Data Protection (DLP) metadata policy of one MCP server: ordered rules " +
			"that act on connector signals, such as a Google Drive label or a Slack channel, rather than on a " +
			"tool's fields.\n\n" +
			"An MCP server has at most one metadata policy. Creating this resource fails when the server already " +
			"has one; `terraform import` it instead.\n\n" +
			"The platform also lists these rules in the server's field control policy. " +
			"`barndoor_dlp_field_control_policy` leaves them alone as long as its own `rules` list no metadata " +
			"rule, so manage a server's field rules there and its metadata rules here. When both resources cover " +
			"one server, set this resource's `mcp_server_id` from the field control policy's: that creates the " +
			"field control policy first and keeps the two from updating the server's rules at the same time.\n\n" +
			"Destroying this resource removes the server's metadata rules and name. Its field rules stay, but the " +
			"platform deletes a field control policy left with no rule, so a `barndoor_dlp_field_control_policy` " +
			"with no `rules` for the same server is planned for re-creation afterwards.\n\n" +
			"The metadata policy API must be enabled for the organization; until it is, the API refuses every " +
			"request with a 409, and metadata rules are managed in `barndoor_dlp_field_control_policy`'s `rules`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Metadata policy UUID assigned by the API; also the `terraform import` key.",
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
				MarkdownDescription: "MCP server the policy applies to. One metadata policy per server; " +
					"changing it forces a new policy.",
				Required: true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					noSurroundingWhitespace,
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: fmt.Sprintf("Policy name shown in the Barndoor app, up to %d characters. "+
					"Omit it for no name.", dlpMetadataPolicyMaxNameChars),
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, dlpMetadataPolicyMaxNameChars),
					noSurroundingWhitespace,
				},
			},
			"rules": schema.StringAttribute{
				MarkdownDescription: fmt.Sprintf("Metadata rules as a JSON array (`jsonencode([...])`), in the "+
					"order they apply; at most %d. Each rule has the shape of a field control rule (see "+
					"`barndoor_dlp_field_control_policy`) with `tool = \"*\"` and at least one `when` condition "+
					"(`[{path, eq, action, scope}]`). Use `jsonencode([])` for a policy with only a `name`. The "+
					"API validates rule contents and reports what is wrong.\n\n"+
					"Don't set `rule_id`: the platform gives each rule an id, reported in `rule_ids`, and the "+
					"provider sends it back on every update, so an edited rule keeps its id.",
					dlpMaxMetadataRules),
				Required:   true,
				CustomType: jsontypes.NormalizedType{},
			},
			"rule_ids": schema.ListAttribute{
				MarkdownDescription: "The platform's id for each rule in `rules`, in the same order. An entry " +
					"is null for a rule the platform hasn't given an id yet; it gets one on the next update.",
				ElementType: types.StringType,
				Computed:    true,
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the server's Data Protection controls are on. Shared with the " +
					"server's field control policy, which sets it (`barndoor_dlp_field_control_policy`'s " +
					"`enabled`).",
				Computed: true,
			},
			"field_control_policy_id": schema.StringAttribute{
				MarkdownDescription: "The server's field control policy, which also lists these rules. The " +
					"platform creates it when the server has none.",
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"version": schema.Int64Attribute{
				MarkdownDescription: "Server-managed revision counter; bumps on every write to the server's " +
					"rules.",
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

func (r *dlpMetadataPolicyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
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

// ValidateConfig checks what can be checked without the API: `rules` is a
// JSON array of at most dlpMaxMetadataRules metadata rules, none setting
// `rule_id`. Rule contents are validated server-side.
func (r *dlpMetadataPolicyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg dlpMetadataPolicyResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	p := path.Root("rules")
	validateJSONArray(cfg.Rules, p, &resp.Diagnostics)
	s, ok := knownNormalized(cfg.Rules)
	if !ok || resp.Diagnostics.HasError() {
		return
	}
	rules, err := parseDlpRules(json.RawMessage(s))
	if err != nil {
		resp.Diagnostics.AddAttributeError(p, "Invalid metadata rules", err.Error())
		return
	}
	if len(rules) > dlpMaxMetadataRules {
		resp.Diagnostics.AddAttributeError(p, "Too many metadata rules",
			fmt.Sprintf("A metadata policy holds at most %d rules; got %d.", dlpMaxMetadataRules, len(rules)))
	}
	for i, rule := range rules {
		if !isDlpMetadataRule(rule) {
			resp.Diagnostics.AddAttributeError(p, "Not a metadata rule",
				fmt.Sprintf("Rule %d is not a metadata rule: a metadata rule has `tool = \"*\"` and at least one "+
					"`when` condition. Put field rules in `barndoor_dlp_field_control_policy`'s `rules`.", i))
		}
	}
	validateNoDlpRuleIDs(rules, p, &resp.Diagnostics)
	if len(rules) == 0 && cfg.Name.IsNull() {
		resp.Diagnostics.AddAttributeError(p, "Empty metadata policy",
			"A metadata policy needs at least one rule or a `name`. To remove the server's metadata rules, "+
				"destroy this resource instead.")
	}
}

func (r *dlpMetadataPolicyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !requireDlpClient(r.client, &resp.Diagnostics) {
		return
	}

	var plan dlpMetadataPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rules, err := dlpPlannedRules(plan.Rules)
	if err != nil {
		resp.Diagnostics.AddError("Invalid metadata policy configuration", err.Error())
		return
	}
	body := dlpMetadataPolicyCreateRequest{
		McpServerID: plan.McpServerID.ValueString(),
		Name:        plan.Name.ValueStringPointer(),
		Rules:       rules,
	}

	var policy dlpMetadataPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodPost, dlpAPIPrefix+"/metadata-policies", body, &policy); err != nil {
		addDlpMetadataPolicyAPIError(&resp.Diagnostics, "create the metadata policy", err)
		return
	}
	if policy.ID == "" {
		resp.Diagnostics.AddError("Malformed Data Protection API response", "Create returned no policy id.")
		return
	}

	state, err := applyDlpMetadataPolicyResponse(&policy)
	if err != nil {
		resp.Diagnostics.AddError("Malformed Data Protection API response", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dlpMetadataPolicyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !requireDlpClient(r.client, &resp.Diagnostics) {
		return
	}

	var state dlpMetadataPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var policy dlpMetadataPolicyResponse
	err := doJSON(ctx, r.client, http.MethodGet, dlpAPIPrefix+"/metadata-policies/"+state.ID.ValueString(), nil, &policy)
	if err != nil {
		if isNotFound(err) {
			// Deleted out-of-band; drop it so Terraform plans a recreate.
			resp.State.RemoveResource(ctx)
			return
		}
		addDlpMetadataPolicyAPIError(&resp.Diagnostics, "read the metadata policy", err)
		return
	}

	newState, err := applyDlpMetadataPolicyResponse(&policy)
	if err != nil {
		resp.Diagnostics.AddError("Malformed Data Protection API response", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

// Update replaces the policy's name and rules. The stored policy is read first
// so rules that survive the change are sent back with their ids.
func (r *dlpMetadataPolicyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !requireDlpClient(r.client, &resp.Diagnostics) {
		return
	}

	var plan dlpMetadataPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	policyPath := dlpAPIPrefix + "/metadata-policies/" + plan.ID.ValueString()
	var stored dlpMetadataPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodGet, policyPath, nil, &stored); err != nil {
		addDlpMetadataPolicyAPIError(&resp.Diagnostics, "read the metadata policy before updating it", err)
		return
	}

	body, err := buildDlpMetadataPolicyReplaceRequest(&plan, stored.Rules)
	if err != nil {
		resp.Diagnostics.AddError("Invalid metadata policy configuration", err.Error())
		return
	}

	var policy dlpMetadataPolicyResponse
	if err := doJSON(ctx, r.client, http.MethodPut, policyPath, body, &policy); err != nil {
		addDlpMetadataPolicyAPIError(&resp.Diagnostics, "update the metadata policy", err)
		return
	}

	newState, err := applyDlpMetadataPolicyResponse(&policy)
	if err != nil {
		resp.Diagnostics.AddError("Malformed Data Protection API response", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

// Delete removes the server's metadata rules and name. Its field rules stay;
// the platform deletes a field control policy left with no rule. A 404 means
// it is already gone.
func (r *dlpMetadataPolicyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !requireDlpClient(r.client, &resp.Diagnostics) {
		return
	}

	var state dlpMetadataPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := doJSON(ctx, r.client, http.MethodDelete, dlpAPIPrefix+"/metadata-policies/"+state.ID.ValueString(), nil, nil)
	if err != nil && !isNotFound(err) {
		addDlpMetadataPolicyAPIError(&resp.Diagnostics, "delete the metadata policy", err)
	}
}

func (r *dlpMetadataPolicyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// --- request/response DTOs ---------------------------------------------------

// dlpMetadataPolicyCreateRequest mirrors the API's CreateMetadataPolicyRequest
// (deny_unknown_fields). The unlisted-table override is left out, so a new
// policy has none.
type dlpMetadataPolicyCreateRequest struct {
	McpServerID string          `json:"mcp_server_id"`
	Name        *string         `json:"name"`
	Rules       json.RawMessage `json:"rules"`
}

// dlpMetadataPolicyReplaceRequest mirrors the API's
// ReplaceMetadataPolicyRequest (deny_unknown_fields). name is always sent, so
// a name removed from the configuration is cleared (JSON null); the
// unlisted-table override is left out, which keeps the stored one.
type dlpMetadataPolicyReplaceRequest struct {
	Name  *string         `json:"name"`
	Rules json.RawMessage `json:"rules"`
}

// dlpMetadataPolicyResponse mirrors the API's MetadataPolicyResponse.
type dlpMetadataPolicyResponse struct {
	ID                   string          `json:"id"`
	OrgID                string          `json:"org_id"`
	McpServerID          string          `json:"mcp_server_id"`
	Name                 *string         `json:"name"`
	Enabled              bool            `json:"enabled"`
	Rules                json.RawMessage `json:"rules"`
	Version              int64           `json:"version"`
	FieldControlPolicyID string          `json:"field_control_policy_id"`
	CreatedBy            string          `json:"created_by"`
	UpdatedBy            string          `json:"updated_by"`
	CreatedAt            string          `json:"created_at"`
	UpdatedAt            string          `json:"updated_at"`
}

// buildDlpMetadataPolicyReplaceRequest converts the planned model to the
// replace body, with each planned rule given the id of the stored rule it
// keeps (assignDlpRuleIDs).
func buildDlpMetadataPolicyReplaceRequest(plan *dlpMetadataPolicyResourceModel, stored json.RawMessage) (*dlpMetadataPolicyReplaceRequest, error) {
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
		storedRules = nil
	}
	return &dlpMetadataPolicyReplaceRequest{
		Name:  plan.Name.ValueStringPointer(),
		Rules: marshalDlpRules(assignDlpRuleIDs(planned, storedRules)),
	}, nil
}

// applyDlpMetadataPolicyResponse maps the server's view onto a state model,
// moving rule ids from `rules` to `rule_ids`.
func applyDlpMetadataPolicyResponse(policy *dlpMetadataPolicyResponse) (dlpMetadataPolicyResourceModel, error) {
	parsed, err := parseDlpRules(policy.Rules)
	if err != nil {
		return dlpMetadataPolicyResourceModel{}, fmt.Errorf("metadata policy %s: %w", policy.ID, err)
	}
	rules, ids := stripDlpRuleIDs(parsed)
	return dlpMetadataPolicyResourceModel{
		ID:                   types.StringValue(policy.ID),
		OrgID:                types.StringValue(policy.OrgID),
		McpServerID:          types.StringValue(policy.McpServerID),
		Name:                 types.StringPointerValue(policy.Name),
		Rules:                jsontypes.NewNormalizedValue(string(marshalDlpRules(rules))),
		RuleIDs:              dlpRuleIDsValue(ids),
		Enabled:              types.BoolValue(policy.Enabled),
		FieldControlPolicyID: types.StringValue(policy.FieldControlPolicyID),
		Version:              types.Int64Value(policy.Version),
		CreatedBy:            types.StringValue(policy.CreatedBy),
		UpdatedBy:            types.StringValue(policy.UpdatedBy),
		CreatedAt:            types.StringValue(policy.CreatedAt),
		UpdatedAt:            types.StringValue(policy.UpdatedAt),
	}, nil
}

// --- errors -------------------------------------------------------------------

// addDlpMetadataPolicyAPIError turns a metadata-policy API error into an
// actionable diagnostic. action is the failed verb phrase, e.g. "create the
// metadata policy".
func addDlpMetadataPolicyAPIError(diags *diag.Diagnostics, action string, err error) {
	apiErr, ok := asAPIError(err)
	if !ok {
		diags.AddError("Failed to "+action, err.Error())
		return
	}

	switch apiErr.status {
	case http.StatusConflict:
		switch {
		case dlpErrorCode(apiErr) == dlpMetadataPoliciesNotEnabledCode:
			diags.AddError(
				"Metadata policies are not enabled for this organization",
				fmt.Sprintf("Failed to %s: %s\n\nThe metadata policy API is not enabled for this organization "+
					"yet. Until it is, manage metadata rules in `barndoor_dlp_field_control_policy`'s `rules`.",
					action, apiErr.displayBody()),
			)
		case strings.Contains(apiErr.displayBody(), dlpMetadataPolicyExistsFragment):
			id := "<id>"
			if m := dlpMetadataPolicyExistsID.FindStringSubmatch(apiErr.displayBody()); m != nil {
				id = m[1]
			}
			diags.AddError(
				"Metadata policy already exists for this MCP server",
				fmt.Sprintf("Failed to %s: %s\n\nAn MCP server has at most one metadata policy. Import it "+
					"instead of recreating it, so its current rules are not silently overwritten:\n\n"+
					"  terraform import <address> %s", action, apiErr.displayBody(), id),
			)
		default:
			// An unknown rule id, unavailable lookup metadata, or a catalog
			// rule for a server without a SQL tool: the message says which.
			diags.AddError("Metadata policy rejected by the Data Protection API",
				fmt.Sprintf("Failed to %s: %s", action, apiErr.displayBody()))
		}
	case http.StatusUnprocessableEntity:
		// The API's validation message names the rule and what is wrong.
		diags.AddError("Metadata policy rejected by the Data Protection API", apiErr.displayBody())
	case http.StatusServiceUnavailable:
		diags.AddError(
			"Platform service temporarily unavailable",
			fmt.Sprintf("Failed to %s: %s\n\nA service a rule needs to be checked against is unavailable. "+
				"Retry the apply.", action, apiErr.displayBody()),
		)
	case http.StatusUnauthorized, http.StatusForbidden:
		diags.AddError(
			"Permission denied by the Data Protection API",
			fmt.Sprintf("Failed to %s: the configured credential was not accepted. Confirm the "+
				"service-account credential has a tenant-admin role and its token carries the organization "+
				"claim for the organization that owns this policy.\n\nServer message: %s",
				action, apiErr.displayBody()),
		)
	default:
		diags.AddError("Failed to "+action, apiErr.Error())
	}
}

// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/barndoor-ai/terraform-provider-barndoor/internal/client"
)

// Ensure the resource satisfies the framework interfaces it relies on.
var (
	_ resource.Resource                   = &llmModelMappingResource{}
	_ resource.ResourceWithConfigure      = &llmModelMappingResource{}
	_ resource.ResourceWithImportState    = &llmModelMappingResource{}
	_ resource.ResourceWithModifyPlan     = &llmModelMappingResource{}
	_ resource.ResourceWithValidateConfig = &llmModelMappingResource{}
)

// NewLlmModelMappingResource returns a new barndoor_llm_model_mapping resource.
func NewLlmModelMappingResource() resource.Resource {
	return &llmModelMappingResource{}
}

// llmModelMappingResource manages an LLM Gateway model mapping (a route from
// a caller-facing model alias to an upstream model on a provider) through the
// llm-gateway-service admin REST API (`/api/llm-gateway/admin/model-mappings`).
type llmModelMappingResource struct {
	client *client.Client
}

// llmModelMappingResourceModel maps the resource schema to Go types.
type llmModelMappingResourceModel struct {
	ID                    types.String `tfsdk:"id"`
	ProviderID            types.String `tfsdk:"provider_id"`
	ModelAlias            types.String `tfsdk:"model_alias"`
	UpstreamModel         types.String `tfsdk:"upstream_model"`
	Kind                  types.String `tfsdk:"kind"`
	Enabled               types.Bool   `tfsdk:"enabled"`
	Priority              types.Int64  `tfsdk:"priority"`
	RetryOn429Count       types.Int64  `tfsdk:"retry_on_429_count"`
	RetryOn429MaxWaitSecs types.Int64  `tfsdk:"retry_on_429_max_wait_secs"`
	BareAlias             types.Bool   `tfsdk:"bare_alias"`
	StreamIdleTimeoutSecs types.Int64  `tfsdk:"stream_idle_timeout_secs"`
	RequestTimeoutSecs    types.Int64  `tfsdk:"request_timeout_secs"`

	ReasoningEffortSupport types.String `tfsdk:"reasoning_effort_support"`

	ContextWindowOverrideTokens types.Int64  `tfsdk:"context_window_override_tokens"`
	ContextWindowTokens         types.Int64  `tfsdk:"context_window_tokens"`
	ContextWindowSource         types.String `tfsdk:"context_window_source"`

	CooldownFailureThreshold types.Int64 `tfsdk:"cooldown_failure_threshold"`
	CooldownWindowSecs       types.Int64 `tfsdk:"cooldown_window_secs"`
	CooldownBaseSecs         types.Int64 `tfsdk:"cooldown_base_secs"`
	CooldownMaxSecs          types.Int64 `tfsdk:"cooldown_max_secs"`
	Cooldown429DefaultSecs   types.Int64 `tfsdk:"cooldown_429_default_secs"`
	CooldownOverloadedSecs   types.Int64 `tfsdk:"cooldown_overloaded_secs"`

	ChangeNote types.String `tfsdk:"change_note"`
}

func (r *llmModelMappingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_llm_model_mapping"
}

func (r *llmModelMappingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an LLM Gateway model mapping: the route from a caller-facing " +
			"`model_alias` to an `upstream_model` on a provider, with its failover priority and retry " +
			"policy.\n\n" +
			"Two shapes exist: a **1:1 enablement** (`model_alias == upstream_model`) enables the model " +
			"on the provider, and a **custom alias** (`model_alias != upstream_model`) routes an alias to " +
			"it. A custom alias requires the 1:1 enablement for its `(provider_id, upstream_model)` pair " +
			"to exist first — the API rejects orphan aliases with a 400. The create endpoint **upserts** " +
			"enablement rows (`kind = \"model\"`): creating one that already exists on the platform adopts and updates the " +
			"existing row instead of failing.\n\n" +
			"`priority` orders failover between routes serving the same alias (lower wins) and is " +
			"written through the per-mapping update endpoint. The platform's bulk " +
			"`PUT /model-mappings/reorder` endpoint is a UI convenience for atomic drag-reordering and " +
			"is not used by this resource — assign each mapping an explicit `priority` instead.\n\n" +
			"The `cooldown_*` attributes set the route's **passive cooldown** policy: after enough upstream " +
			"failures the gateway stops sending traffic to the route for a while and fails over to the next " +
			"one. Each takes the platform default when unset. The policy belongs to the route (the " +
			"`(provider, upstream model)` pair) and is shared by every caller.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Model mapping UUID assigned by the API; also the `terraform import` key.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_id": schema.StringAttribute{
				MarkdownDescription: "UUID of the `barndoor_llm_provider` the mapping routes to. Changing " +
					"it forces a new mapping.",
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"model_alias": schema.StringAttribute{
				MarkdownDescription: "Caller-facing model name (what API callers put in `model`).",
				Required:            true,
			},
			"upstream_model": schema.StringAttribute{
				MarkdownDescription: "Upstream model the route points at (the provider's model name).",
				Required:            true,
			},
			"kind": schema.StringAttribute{
				MarkdownDescription: "Row kind: `model` is a 1:1 enablement, named after its model and never " +
					"bare-callable; `route` is a route target, which may also carry the model's own name. Inferred " +
					"when unset, as the platform infers it: a `model_alias` equal to `upstream_model` without " +
					"`bare_alias = true` is a `model`, anything else a `route`. Set at create; changing it forces a new mapping.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.OneOf("model", "route"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the route serves traffic. Defaults to `true`. Disabling a " +
					"1:1 enablement row also darkens every custom alias of its upstream model.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"priority": schema.Int64Attribute{
				MarkdownDescription: "Failover order among routes serving the same alias — lower wins. " +
					"Defaults to `0`.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"retry_on_429_count": schema.Int64Attribute{
				MarkdownDescription: "Same-route retries on an upstream 429 before failing over to the " +
					"next route (0–10). `0` (the default) fails over immediately.",
				Optional: true,
				Computed: true,
				Validators: []validator.Int64{
					int64validator.Between(0, 10),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"retry_on_429_max_wait_secs": schema.Int64Attribute{
				MarkdownDescription: "Cap on honoring the upstream `Retry-After` header, in seconds " +
					"(0–180). `0` (the default) uses a small built-in default and ignores the header.",
				Optional: true,
				Computed: true,
				Validators: []validator.Int64{
					int64validator.Between(0, 180),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"bare_alias": schema.BoolAttribute{
				MarkdownDescription: "Whether the row participates in bare-name resolution (a request " +
					"naming the alias alone, without the `<provider>/` prefix). Inferred when unset: " +
					"custom aliases default to `true`, 1:1 enablements to `false`.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"stream_idle_timeout_secs": schema.Int64Attribute{
				MarkdownDescription: "Per-chunk idle timeout for streaming responses, in seconds (1–300). " +
					"The platform default is written when unset.",
				Optional: true,
				Computed: true,
				Validators: []validator.Int64{
					int64validator.Between(1, 300),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"request_timeout_secs": schema.Int64Attribute{
				MarkdownDescription: "Total-request timeout for non-streaming requests, in seconds " +
					"(1–600). The platform default is written when unset. On a 1:1 enablement row this " +
					"sets the model tier consulted by every alias of the model.",
				Optional: true,
				Computed: true,
				Validators: []validator.Int64{
					int64validator.Between(1, 600),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"reasoning_effort_support": schema.StringAttribute{
				MarkdownDescription: "Whether the gateway sends a client's reasoning-effort hint to this model as " +
					"`reasoning_effort`, on OpenAI-compatible providers. `auto` uses what the gateway detects from " +
					"the model name; `supported` always sends it (for a model the gateway does not recognise, such " +
					"as a self-hosted one); `unsupported` never sends it, removing a value the client sent too (for " +
					"a model that rejects the parameter). Only for `kind = \"model\"`: every route to the model " +
					"inherits it. Leave unset to not manage it, so a value set in the Barndoor app is kept; set " +
					"`auto` to return the model to detection.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.OneOf(reasoningEffortAuto, reasoningEffortSupported, reasoningEffortUnsupported),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"context_window_override_tokens": schema.Int64Attribute{
				MarkdownDescription: "The model's context window in tokens, declared by an admin (1–10,000,000). It " +
					"wins over the provider catalog, so it is how a custom model (a self-hosted or customer-named " +
					"deployment) gets a window. Only for `kind = \"model\"`: every route to the model inherits it. " +
					"Removing the attribute clears the override, so the window resolves from the catalog again; a " +
					"value set in the Barndoor app is reverted on the next apply unless it is in the configuration. " +
					"Requires Barndoor platform v2.63.0 or later.",
				Optional: true,
				Validators: []validator.Int64{
					int64validator.Between(1, llmMaxDeclaredContextWindowTokens),
				},
			},
			"context_window_tokens": schema.Int64Attribute{
				MarkdownDescription: "The model's resolved context window in tokens, from `context_window_source`. " +
					"A route reports its model's window. Null when the window is unknown (a custom model with no " +
					"override, or a model no source knows). Requires Barndoor platform v2.63.0 or later; null on " +
					"an older platform.",
				Computed: true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"context_window_source": schema.StringAttribute{
				MarkdownDescription: "Where `context_window_tokens` came from, in precedence order: `override` " +
					"(`context_window_override_tokens` on the model's enablement), `catalog` (the provider " +
					"catalog), or `provider_list` (the provider's public model list). Null exactly when " +
					"`context_window_tokens` is null. More sources may be added. Requires Barndoor platform " +
					"v2.63.0 or later.",
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cooldown_failure_threshold": llmCooldownAttribute(
				"Upstream failures within `cooldown_window_secs` that cool the route (0–100). Defaults to "+
					"`10`. `0` disables every cooldown of the shared route (rolling failures, 429 and 529); "+
					"per-user credential cooldowns on passthrough routes still apply.", 0, 100),
			"cooldown_window_secs": llmCooldownAttribute(
				"Rolling window, in seconds, over which failures are counted toward "+
					"`cooldown_failure_threshold` (1–3600). Defaults to `60`.", 1, 3600),
			"cooldown_base_secs": llmCooldownAttribute(
				"First cooldown once the threshold trips, in seconds (1–3600, and at most "+
					"`cooldown_max_secs`). Doubled on each failed recovery probe, up to `cooldown_max_secs`. "+
					"Defaults to `30`.", 1, 3600),
			"cooldown_max_secs": llmCooldownAttribute(
				"Cap on every cooldown, in seconds: the doubling, 429 and 529 cooldowns alike "+
					"(1–86400). Defaults to `300`.", 1, 86400),
			"cooldown_429_default_secs": llmCooldownAttribute(
				"Cooldown after an upstream 429 that carries no usable `Retry-After` header, in seconds "+
					"(1–3600, and at most `cooldown_max_secs`). Defaults to `30`.", 1, 3600),
			"cooldown_overloaded_secs": llmCooldownAttribute(
				"Flat cooldown after an upstream 529 (\"overloaded\") with no usable `Retry-After`, in "+
					"seconds (0–3600, and at most `cooldown_max_secs` unless `0`). Defaults to `10`. `0` "+
					"counts a 529 as an ordinary failure instead.", 0, 3600),
			"change_note": llmChangeNoteAttribute("model route"),
		},
	}
}

// llmCooldownAttribute builds one of the six cooldown policy attributes:
// optional, with the platform's column default materialized on create and the
// stored value kept when unset thereafter (the API treats an omitted field as
// "keep", and the columns are NOT NULL, so there is nothing to clear to).
func llmCooldownAttribute(description string, lower, upper int64) schema.Int64Attribute {
	return schema.Int64Attribute{
		MarkdownDescription: description,
		Optional:            true,
		Computed:            true,
		Validators: []validator.Int64{
			int64validator.Between(lower, upper),
		},
		PlanModifiers: []planmodifier.Int64{
			int64planmodifier.UseStateForUnknown(),
		},
	}
}

// ModifyPlan mirrors the cross-field rules of the platform's
// CooldownPolicy::validate on the planned values: every cooldown window is
// capped by cooldown_max_secs, with 0 exempting cooldown_overloaded_secs. The
// API enforces the same rules with a 400; checking here fails at plan instead.
// A rule is skipped while either side is still unknown (an omitted attribute
// on create), leaving the server as the backstop.
// ValidateConfig checks an explicit `kind = "model"` at plan time: an
// enablement is named after its model and is never bare-callable.
func (r *llmModelMappingResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var kind, alias, upstream, reasoning types.String
	var bare types.Bool
	var contextWindow types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("kind"), &kind)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("model_alias"), &alias)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("upstream_model"), &upstream)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("bare_alias"), &bare)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("reasoning_effort_support"), &reasoning)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("context_window_override_tokens"), &contextWindow)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// So is a declared context window; the platform refuses it on a route too.
	if _, ok := knownInt64(contextWindow); ok {
		if k, ok := configuredMappingKind(kind, alias, upstream, bare); ok && k != "model" {
			resp.Diagnostics.AddAttributeError(path.Root("context_window_override_tokens"),
				"context_window_override_tokens needs kind = \"model\"",
				"context_window_override_tokens is set on the model itself (kind = \"model\"), not on a route: "+
					"every route to the model inherits it. Set it on the model's enablement mapping instead.")
		}
	}
	// reasoning_effort_support is a property of the model, so only its own row
	// takes it; the platform refuses it on a route with a 400.
	if _, ok := knownString(reasoning); ok {
		if k, ok := configuredMappingKind(kind, alias, upstream, bare); ok && k != "model" {
			resp.Diagnostics.AddAttributeError(path.Root("reasoning_effort_support"),
				"reasoning_effort_support needs kind = \"model\"",
				"reasoning_effort_support is set on the model itself (kind = \"model\"), not on a route: every "+
					"route to the model inherits it. Set it on the model's enablement mapping instead.")
		}
	}
	if kind.IsNull() || kind.IsUnknown() || kind.ValueString() != "model" {
		return
	}
	if b, ok := bare.ValueBool(), !bare.IsNull() && !bare.IsUnknown(); ok && b {
		resp.Diagnostics.AddAttributeError(path.Root("bare_alias"), "Enablement cannot be bare-callable",
			"kind = \"model\" is a 1:1 enablement, which is never bare-callable. For a route that carries the "+
				"model's own name, use kind = \"route\".")
	}
	if a, ok := knownString(alias); ok {
		if u, ok := knownString(upstream); ok && a != u {
			resp.Diagnostics.AddAttributeError(path.Root("kind"), "Enablement must be named after its model",
				"kind = \"model\" requires model_alias to equal upstream_model. Use kind = \"route\" for a custom alias.")
		}
	}
}

// configuredMappingKind resolves the row kind from config the way
// llmMappingKind does at create: the stated kind, else inferred from the name
// and bare_alias. ok is false while anything it needs is still unknown.
func configuredMappingKind(kind, alias, upstream types.String, bare types.Bool) (string, bool) {
	if k, ok := knownString(kind); ok {
		return k, true
	}
	a, okA := knownString(alias)
	u, okU := knownString(upstream)
	if !okA || !okU || bare.IsUnknown() {
		return "", false
	}
	if a == u && !bare.ValueBool() {
		return "model", true
	}
	return "route", true
}

func (r *llmModelMappingResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}

	var plan llmModelMappingResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior *llmModelMappingResourceModel
	if !req.State.Raw.IsNull() {
		prior = &llmModelMappingResourceModel{}
		resp.Diagnostics.Append(req.State.Get(ctx, prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		// The update API cannot rename, repoint or make bare-callable an
		// enablement; surface that at plan time, not as a 400 at apply.
		if prior.Kind.ValueString() == "model" && (!plan.ModelAlias.Equal(prior.ModelAlias) ||
			!plan.UpstreamModel.Equal(prior.UpstreamModel) || !plan.BareAlias.Equal(prior.BareAlias)) {
			resp.Diagnostics.AddError("Enablement cannot change in place",
				"A `model` mapping (a 1:1 enablement) cannot have its model_alias, upstream_model or bare_alias "+
					"changed: the platform rejects the update. Route the alias with a `route` mapping instead, or "+
					"remove and recreate the enablement deliberately.")
			return
		}
	}
	if tokens, source, changed := plannedContextWindow(&plan, prior); changed {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("context_window_tokens"), tokens)...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("context_window_source"), source)...)
	}
	if plan.CooldownMaxSecs.IsNull() || plan.CooldownMaxSecs.IsUnknown() {
		return
	}
	maxSecs := plan.CooldownMaxSecs.ValueInt64()

	for _, c := range []struct {
		name      string
		value     types.Int64
		zeroIsOff bool
	}{
		{"cooldown_base_secs", plan.CooldownBaseSecs, false},
		{"cooldown_429_default_secs", plan.Cooldown429DefaultSecs, false},
		{"cooldown_overloaded_secs", plan.CooldownOverloadedSecs, true},
	} {
		if c.value.IsNull() || c.value.IsUnknown() {
			continue
		}
		v := c.value.ValueInt64()
		if v > maxSecs && (!c.zeroIsOff || v != 0) {
			resp.Diagnostics.AddAttributeError(path.Root(c.name), "Cooldown exceeds cooldown_max_secs",
				fmt.Sprintf("%s (%d) must be at most cooldown_max_secs (%d), which caps every cooldown "+
					"window. Lower it, or raise cooldown_max_secs.", c.name, v, maxSecs))
		}
	}
}

func (r *llmModelMappingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *llmModelMappingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var plan llmModelMappingResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	body := buildLlmModelMappingCreateRequest(&plan)

	var mapping llmModelMappingResponse
	if err := doJSON(ctx, r.client, http.MethodPost, llmGatewayAPIPrefix+"/model-mappings", body, &mapping); err != nil {
		addLlmGatewayAPIError(&resp.Diagnostics, "LLM model mapping", "create the LLM model mapping", err)
		return
	}
	if mapping.ID == "" {
		resp.Diagnostics.AddError("Malformed LLM Gateway API response", "Create returned no model mapping id.")
		return
	}

	// A create folding into an existing enablement keeps its stored setting
	// when the field is omitted, and `auto` is sent as omitted: bring it to
	// the planned value with the update endpoint, the one that can clear it.
	// The same holds for context_window_override_tokens: a null plan is sent as
	// omitted, which keeps a stored override.
	if !reasoningEffortMatches(plan.ReasoningEffortSupport, mapping.ReasoningEffortSupport) ||
		!contextWindowOverrideMatches(plan.ContextWindowOverrideTokens, mapping.ContextWindowOverrideTokens) {
		r.reconcileModelFields(ctx, &plan, &mapping, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	state := applyLlmModelMappingResponse(&mapping, plan.ChangeNote)
	r.settleContextWindow(ctx, &state, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// reconcileModelFields writes the planned reasoning_effort_support and
// context_window_override_tokens with the update endpoint, the one that can
// clear them, and reports a platform that does not apply them (one that
// predates a field ignores it). It carries change_note, which the update
// endpoint otherwise clears.
func (r *llmModelMappingResource) reconcileModelFields(ctx context.Context, plan *llmModelMappingResourceModel,
	mapping *llmModelMappingResponse, diags *diag.Diagnostics) {
	body := &llmModelMappingUpdateRequest{
		ReasoningEffortSupport:      reasoningEffortWire(plan.ReasoningEffortSupport),
		ContextWindowOverrideTokens: contextWindowOverrideWire(plan.ContextWindowOverrideTokens),
		ChangeNote:                  stringPtrIfKnown(plan.ChangeNote),
	}
	if err := doJSON(ctx, r.client, http.MethodPut,
		llmGatewayAPIPrefix+"/model-mappings/"+mapping.ID, body, mapping); err != nil {
		addLlmGatewayAPIError(diags, "LLM model mapping", "set the model's settings on the LLM model mapping", err)
		return
	}
	checkReasoningEffortApplied(plan.ReasoningEffortSupport, mapping, diags)
	checkContextWindowOverrideApplied(plan.ContextWindowOverrideTokens, mapping, diags)
}

// checkReasoningEffortApplied turns a platform that silently ignored the field
// into a clear error, rather than Terraform's generic inconsistent-result one.
func checkReasoningEffortApplied(planned types.String, mapping *llmModelMappingResponse, diags *diag.Diagnostics) {
	if reasoningEffortMatches(planned, mapping.ReasoningEffortSupport) {
		return
	}
	diags.AddAttributeError(path.Root("reasoning_effort_support"), "reasoning_effort_support was not applied",
		fmt.Sprintf("The Barndoor platform returned %q after the provider set %q. Your Barndoor platform version "+
			"may not support reasoning_effort_support yet; remove the attribute, or upgrade the platform.",
			reasoningEffortValue(mapping.ReasoningEffortSupport), planned.ValueString()))
}

// Read refreshes the mapping from the org-wide listing: the admin API has no
// get-by-id endpoint for model mappings.
func (r *llmModelMappingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var state llmModelMappingResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var mappings []llmModelMappingResponse
	if err := doJSON(ctx, r.client, http.MethodGet, llmGatewayAPIPrefix+"/model-mappings", nil, &mappings); err != nil {
		addLlmGatewayAPIError(&resp.Diagnostics, "LLM model mapping", "list LLM model mappings", err)
		return
	}

	for i := range mappings {
		if mappings[i].ID == state.ID.ValueString() {
			newState := applyLlmModelMappingResponse(&mappings[i], state.ChangeNote)
			resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
			return
		}
	}

	// Deleted out-of-band; drop the resource so Terraform plans a recreate.
	resp.State.RemoveResource(ctx)
}

func (r *llmModelMappingResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var plan llmModelMappingResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	body := buildLlmModelMappingUpdateRequest(&plan)

	var mapping llmModelMappingResponse
	if err := doJSON(ctx, r.client, http.MethodPut,
		llmGatewayAPIPrefix+"/model-mappings/"+plan.ID.ValueString(), body, &mapping); err != nil {
		addLlmGatewayAPIError(&resp.Diagnostics, "LLM model mapping", "update the LLM model mapping", err)
		return
	}

	checkReasoningEffortApplied(plan.ReasoningEffortSupport, &mapping, &resp.Diagnostics)
	checkContextWindowOverrideApplied(plan.ContextWindowOverrideTokens, &mapping, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	newState := applyLlmModelMappingResponse(&mapping, plan.ChangeNote)
	r.settleContextWindow(ctx, &newState, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

// Delete removes the mapping. A 404 means it is already gone — success for a
// destroy.
func (r *llmModelMappingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}

	var state llmModelMappingResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := doJSON(ctx, r.client, http.MethodDelete,
		llmGatewayAPIPrefix+"/model-mappings/"+state.ID.ValueString(), nil, nil)
	if err != nil && !isNotFound(err) {
		addLlmGatewayAPIError(&resp.Diagnostics, "LLM model mapping", "delete the LLM model mapping", err)
	}
}

func (r *llmModelMappingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *llmModelMappingResource) requireClient(diags *diag.Diagnostics) bool {
	if r.client == nil {
		diags.AddError(
			"Provider not configured",
			"The Barndoor client is not available. This usually means the provider failed to configure.",
		)
		return false
	}
	return true
}

// --- request/response DTOs ---------------------------------------------------

// llmModelMappingCreateRequest mirrors the llm-gateway CreateModelMappingRequest
// body.
type llmModelMappingCreateRequest struct {
	ProviderID            string  `json:"provider_id"`
	ModelAlias            string  `json:"model_alias"`
	UpstreamModel         string  `json:"upstream_model"`
	Kind                  *string `json:"kind,omitempty"`
	Enabled               *bool   `json:"enabled,omitempty"`
	Priority              *int32  `json:"priority,omitempty"`
	RetryOn429Count       *int32  `json:"retry_on_429_count,omitempty"`
	RetryOn429MaxWaitSecs *int32  `json:"retry_on_429_max_wait_secs,omitempty"`
	BareAlias             *bool   `json:"bare_alias,omitempty"`
	StreamIdleTimeoutSecs *int32  `json:"stream_idle_timeout_secs,omitempty"`
	RequestTimeoutSecs    *int32  `json:"request_timeout_secs,omitempty"`
	// Upsert semantics on create: a value sets it, omitted keeps it. Only
	// `supported`/`unsupported` are sent; Create reconciles the rest.
	ReasoningEffortSupport *bool `json:"reasoning_effort_support,omitempty"`
	// Upsert semantics too: a value sets it, omitted keeps it; Create
	// reconciles a null plan.
	ContextWindowOverrideTokens *int32  `json:"context_window_override_tokens,omitempty"`
	ChangeNote                  *string `json:"change_note,omitempty"`
	llmCooldownFields
}

// llmModelMappingUpdateRequest mirrors the llm-gateway UpdateModelMappingRequest
// body. Omitted keys leave the corresponding column unchanged, so Update sends
// every managed field — Terraform's plan is the full desired state (the
// values are always known post-create thanks to UseStateForUnknown).
type llmModelMappingUpdateRequest struct {
	ModelAlias            *string `json:"model_alias,omitempty"`
	UpstreamModel         *string `json:"upstream_model,omitempty"`
	Enabled               *bool   `json:"enabled,omitempty"`
	Priority              *int32  `json:"priority,omitempty"`
	RetryOn429Count       *int32  `json:"retry_on_429_count,omitempty"`
	RetryOn429MaxWaitSecs *int32  `json:"retry_on_429_max_wait_secs,omitempty"`
	BareAlias             *bool   `json:"bare_alias,omitempty"`
	StreamIdleTimeoutSecs *int32  `json:"stream_idle_timeout_secs,omitempty"`
	RequestTimeoutSecs    *int32  `json:"request_timeout_secs,omitempty"`
	// Tri-state: omitted keeps the stored value, JSON null returns the model to
	// detection (`auto`), a bool sets it. A RawMessage, because a nil pointer
	// cannot be told apart from an explicit null.
	ReasoningEffortSupport json.RawMessage `json:"reasoning_effort_support,omitempty"`
	// Tri-state as well: omitted keeps the stored override, JSON null clears
	// it, a number sets it.
	ContextWindowOverrideTokens json.RawMessage `json:"context_window_override_tokens,omitempty"`
	ChangeNote                  *string         `json:"change_note,omitempty"`
	llmCooldownFields
}

// llmCooldownFields is the route's cooldown policy on the create and update
// bodies. An omitted key takes the column default on create and keeps the
// stored value on update; an explicit null also keeps (the columns are NOT
// NULL), so omitempty loses nothing.
type llmCooldownFields struct {
	CooldownFailureThreshold *int32 `json:"cooldown_failure_threshold,omitempty"`
	CooldownWindowSecs       *int32 `json:"cooldown_window_secs,omitempty"`
	CooldownBaseSecs         *int32 `json:"cooldown_base_secs,omitempty"`
	CooldownMaxSecs          *int32 `json:"cooldown_max_secs,omitempty"`
	Cooldown429DefaultSecs   *int32 `json:"cooldown_429_default_secs,omitempty"`
	CooldownOverloadedSecs   *int32 `json:"cooldown_overloaded_secs,omitempty"`
}

// llmModelMappingResponse mirrors the llm-gateway ModelMapping response. The
// org-wide listing wraps it with annotations (`provider_name`,
// `budget_status`, `route_health_status`) that this resource ignores.
type llmModelMappingResponse struct {
	ID                    string `json:"id"`
	ProviderID            string `json:"provider_id"`
	ModelAlias            string `json:"model_alias"`
	UpstreamModel         string `json:"upstream_model"`
	Kind                  string `json:"kind"`
	Enabled               bool   `json:"enabled"`
	Priority              int32  `json:"priority"`
	RetryOn429Count       int32  `json:"retry_on_429_count"`
	RetryOn429MaxWaitSecs int32  `json:"retry_on_429_max_wait_secs"`
	BareAlias             bool   `json:"bare_alias"`
	StreamIdleTimeoutSecs *int32 `json:"stream_idle_timeout_secs"`
	RequestTimeoutSecs    *int32 `json:"request_timeout_secs"`
	// Absent from a platform that predates it, which reads as `auto`.
	ReasoningEffortSupport *bool `json:"reasoning_effort_support"`
	// Absent from a platform that predates them (before v2.63.0), which reads
	// as null. The resolved window and its source are filled in by the
	// org-wide listing only; a create or update response never carries them.
	ContextWindowOverrideTokens *int32  `json:"context_window_override_tokens"`
	ContextWindowTokens         *int64  `json:"context_window_tokens"`
	ContextWindowSource         *string `json:"context_window_source"`

	CooldownFailureThreshold int32 `json:"cooldown_failure_threshold"`
	CooldownWindowSecs       int32 `json:"cooldown_window_secs"`
	CooldownBaseSecs         int32 `json:"cooldown_base_secs"`
	CooldownMaxSecs          int32 `json:"cooldown_max_secs"`
	Cooldown429DefaultSecs   int32 `json:"cooldown_429_default_secs"`
	CooldownOverloadedSecs   int32 `json:"cooldown_overloaded_secs"`
}

// plannedCooldown converts the planned cooldown attributes to the wire
// fields; unknown/null values are omitted.
func plannedCooldown(plan *llmModelMappingResourceModel) llmCooldownFields {
	return llmCooldownFields{
		CooldownFailureThreshold: int32PtrFromInt64(plan.CooldownFailureThreshold),
		CooldownWindowSecs:       int32PtrFromInt64(plan.CooldownWindowSecs),
		CooldownBaseSecs:         int32PtrFromInt64(plan.CooldownBaseSecs),
		CooldownMaxSecs:          int32PtrFromInt64(plan.CooldownMaxSecs),
		Cooldown429DefaultSecs:   int32PtrFromInt64(plan.Cooldown429DefaultSecs),
		CooldownOverloadedSecs:   int32PtrFromInt64(plan.CooldownOverloadedSecs),
	}
}

// boolPtrFromBool converts a known types.Bool to a *bool wire value; a
// null/unknown value converts to nil (key omitted).
func boolPtrFromBool(v types.Bool) *bool {
	if b, ok := knownBool(v); ok {
		return &b
	}
	return nil
}

// llmMappingKind returns the kind to send on create: the configured kind, or
// the platform's inference when unset (a 1:1 name without bare_alias = true is
// an enablement, anything else a route).
func llmMappingKind(plan *llmModelMappingResourceModel) string {
	if v, ok := knownString(plan.Kind); ok {
		return v
	}
	if plan.ModelAlias.ValueString() == plan.UpstreamModel.ValueString() && !plan.BareAlias.ValueBool() {
		return "model"
	}
	return "route"
}

// buildLlmModelMappingCreateRequest converts the planned model to the create
// body. Unset optionals are omitted so the API's defaulting applies (enabled
// true, priority 0, bare-alias inference, platform timeout defaults).
func buildLlmModelMappingCreateRequest(plan *llmModelMappingResourceModel) *llmModelMappingCreateRequest {
	kind := llmMappingKind(plan)
	return &llmModelMappingCreateRequest{
		Kind:                        &kind,
		ProviderID:                  plan.ProviderID.ValueString(),
		ModelAlias:                  plan.ModelAlias.ValueString(),
		UpstreamModel:               plan.UpstreamModel.ValueString(),
		Enabled:                     boolPtrFromBool(plan.Enabled),
		Priority:                    int32PtrFromInt64(plan.Priority),
		RetryOn429Count:             int32PtrFromInt64(plan.RetryOn429Count),
		RetryOn429MaxWaitSecs:       int32PtrFromInt64(plan.RetryOn429MaxWaitSecs),
		BareAlias:                   boolPtrFromBool(plan.BareAlias),
		StreamIdleTimeoutSecs:       int32PtrFromInt64(plan.StreamIdleTimeoutSecs),
		RequestTimeoutSecs:          int32PtrFromInt64(plan.RequestTimeoutSecs),
		ReasoningEffortSupport:      reasoningEffortCreateWire(plan.ReasoningEffortSupport),
		ContextWindowOverrideTokens: int32PtrFromInt64(plan.ContextWindowOverrideTokens),
		ChangeNote:                  stringPtrIfKnown(plan.ChangeNote),
		llmCooldownFields:           plannedCooldown(plan),
	}
}

// buildLlmModelMappingUpdateRequest converts the planned model to the update
// body, carrying the full desired state.
func buildLlmModelMappingUpdateRequest(plan *llmModelMappingResourceModel) *llmModelMappingUpdateRequest {
	modelAlias := plan.ModelAlias.ValueString()
	upstreamModel := plan.UpstreamModel.ValueString()
	return &llmModelMappingUpdateRequest{
		ModelAlias:                  &modelAlias,
		UpstreamModel:               &upstreamModel,
		Enabled:                     boolPtrFromBool(plan.Enabled),
		Priority:                    int32PtrFromInt64(plan.Priority),
		RetryOn429Count:             int32PtrFromInt64(plan.RetryOn429Count),
		RetryOn429MaxWaitSecs:       int32PtrFromInt64(plan.RetryOn429MaxWaitSecs),
		BareAlias:                   boolPtrFromBool(plan.BareAlias),
		StreamIdleTimeoutSecs:       int32PtrFromInt64(plan.StreamIdleTimeoutSecs),
		RequestTimeoutSecs:          int32PtrFromInt64(plan.RequestTimeoutSecs),
		ReasoningEffortSupport:      reasoningEffortWire(plan.ReasoningEffortSupport),
		ContextWindowOverrideTokens: contextWindowOverrideWire(plan.ContextWindowOverrideTokens),
		ChangeNote:                  stringPtrIfKnown(plan.ChangeNote),
		llmCooldownFields:           plannedCooldown(plan),
	}
}

// applyLlmModelMappingResponse maps the server's view onto a state model.
// Every attribute is authoritative in the response (the server materializes
// defaults at insert), so no null settling against a prior is needed — except
// the write-only change_note, which settles from the plan or prior state.
func applyLlmModelMappingResponse(mapping *llmModelMappingResponse, changeNote types.String) llmModelMappingResourceModel {
	return llmModelMappingResourceModel{
		ID:                    types.StringValue(mapping.ID),
		ProviderID:            types.StringValue(mapping.ProviderID),
		ModelAlias:            types.StringValue(mapping.ModelAlias),
		UpstreamModel:         types.StringValue(mapping.UpstreamModel),
		Kind:                  types.StringValue(mapping.Kind),
		Enabled:               types.BoolValue(mapping.Enabled),
		Priority:              types.Int64Value(int64(mapping.Priority)),
		RetryOn429Count:       types.Int64Value(int64(mapping.RetryOn429Count)),
		RetryOn429MaxWaitSecs: types.Int64Value(int64(mapping.RetryOn429MaxWaitSecs)),
		BareAlias:             types.BoolValue(mapping.BareAlias),
		StreamIdleTimeoutSecs: int64FromInt32Ptr(mapping.StreamIdleTimeoutSecs),
		RequestTimeoutSecs:    int64FromInt32Ptr(mapping.RequestTimeoutSecs),

		ReasoningEffortSupport: types.StringValue(reasoningEffortValue(mapping.ReasoningEffortSupport)),

		ContextWindowOverrideTokens: int64FromInt32Ptr(mapping.ContextWindowOverrideTokens),
		ContextWindowTokens:         types.Int64PointerValue(mapping.ContextWindowTokens),
		ContextWindowSource:         types.StringPointerValue(mapping.ContextWindowSource),

		CooldownFailureThreshold: types.Int64Value(int64(mapping.CooldownFailureThreshold)),
		CooldownWindowSecs:       types.Int64Value(int64(mapping.CooldownWindowSecs)),
		CooldownBaseSecs:         types.Int64Value(int64(mapping.CooldownBaseSecs)),
		CooldownMaxSecs:          types.Int64Value(int64(mapping.CooldownMaxSecs)),
		Cooldown429DefaultSecs:   types.Int64Value(int64(mapping.Cooldown429DefaultSecs)),
		CooldownOverloadedSecs:   types.Int64Value(int64(mapping.CooldownOverloadedSecs)),

		ChangeNote: changeNote,
	}
}

// The three reasoning_effort_support values, which map onto the API's
// nullable bool: `auto` is null (the gateway's detection), the others
// true/false.
const (
	reasoningEffortAuto        = "auto"
	reasoningEffortSupported   = "supported"
	reasoningEffortUnsupported = "unsupported"
)

// reasoningEffortValue is the attribute value for the API's nullable bool.
func reasoningEffortValue(v *bool) string {
	switch {
	case v == nil:
		return reasoningEffortAuto
	case *v:
		return reasoningEffortSupported
	default:
		return reasoningEffortUnsupported
	}
}

// reasoningEffortBool is the API value for a known attribute value: nil for
// `auto`.
func reasoningEffortBool(v string) *bool {
	switch v {
	case reasoningEffortSupported:
		b := true
		return &b
	case reasoningEffortUnsupported:
		b := false
		return &b
	default:
		return nil
	}
}

// reasoningEffortWire is the update body's value: omitted while unknown (the
// attribute is unset and nothing is in state yet), else null or a bool.
func reasoningEffortWire(v types.String) json.RawMessage {
	s, ok := knownString(v)
	if !ok {
		return nil
	}
	raw, _ := json.Marshal(reasoningEffortBool(s))
	return raw
}

// reasoningEffortCreateWire is the create body's value. The create endpoint
// cannot clear the setting (omitted and null both keep it), so `auto` is
// omitted and left to Create's reconcile.
func reasoningEffortCreateWire(v types.String) *bool {
	s, ok := knownString(v)
	if !ok {
		return nil
	}
	return reasoningEffortBool(s)
}

// reasoningEffortMatches reports whether the response carries the planned
// value. An unknown plan (attribute unset) accepts whatever the platform has.
func reasoningEffortMatches(planned types.String, got *bool) bool {
	s, ok := knownString(planned)
	return !ok || s == reasoningEffortValue(got)
}

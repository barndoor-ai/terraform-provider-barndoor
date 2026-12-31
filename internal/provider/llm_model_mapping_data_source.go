// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/barndoor-ai/terraform-provider-barndoor/internal/client"
)

// Ensure the data source satisfies the framework interfaces it relies on.
var (
	_ datasource.DataSource                     = &llmModelMappingDataSource{}
	_ datasource.DataSourceWithConfigure        = &llmModelMappingDataSource{}
	_ datasource.DataSourceWithConfigValidators = &llmModelMappingDataSource{}
)

// NewLlmModelMappingDataSource returns a new barndoor_llm_model_mapping data
// source.
func NewLlmModelMappingDataSource() datasource.DataSource {
	return &llmModelMappingDataSource{}
}

// llmModelMappingDataSource looks up an existing LLM Gateway model mapping by
// id, or by provider and alias, over the org-wide listing (the admin API has
// no get-by-id endpoint for model mappings).
type llmModelMappingDataSource struct {
	client *client.Client
}

// llmModelMappingDataSourceModel mirrors the resource's server-authoritative
// attributes; the write-only change_note is not part of it.
type llmModelMappingDataSourceModel struct {
	ID                          types.String `tfsdk:"id"`
	ProviderID                  types.String `tfsdk:"provider_id"`
	ModelAlias                  types.String `tfsdk:"model_alias"`
	UpstreamModel               types.String `tfsdk:"upstream_model"`
	Kind                        types.String `tfsdk:"kind"`
	Enabled                     types.Bool   `tfsdk:"enabled"`
	Priority                    types.Int64  `tfsdk:"priority"`
	RetryOn429Count             types.Int64  `tfsdk:"retry_on_429_count"`
	RetryOn429MaxWaitSecs       types.Int64  `tfsdk:"retry_on_429_max_wait_secs"`
	BareAlias                   types.Bool   `tfsdk:"bare_alias"`
	StreamIdleTimeoutSecs       types.Int64  `tfsdk:"stream_idle_timeout_secs"`
	RequestTimeoutSecs          types.Int64  `tfsdk:"request_timeout_secs"`
	ReasoningEffortSupport      types.String `tfsdk:"reasoning_effort_support"`
	ContextWindowOverrideTokens types.Int64  `tfsdk:"context_window_override_tokens"`
	ContextWindowTokens         types.Int64  `tfsdk:"context_window_tokens"`
	ContextWindowSource         types.String `tfsdk:"context_window_source"`
}

func (d *llmModelMappingDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_llm_model_mapping"
}

func (d *llmModelMappingDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	computedInt := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{MarkdownDescription: description, Computed: true}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Looks up an existing LLM Gateway model mapping by `id`, or by `provider_id` and " +
			"`model_alias`. Use it to read a mapping that is not managed by this Terraform configuration, such " +
			"as a model enabled in the Barndoor app, including its resolved context window.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Model mapping UUID. Set either `id`, or `provider_id` with `model_alias`.",
				Optional:            true,
				Computed:            true,
			},
			"provider_id": schema.StringAttribute{
				MarkdownDescription: "UUID of the provider the mapping routes to. Set with `model_alias` to look " +
					"the mapping up by name.",
				Optional: true,
				Computed: true,
			},
			"model_alias": schema.StringAttribute{
				MarkdownDescription: "Caller-facing model name. Set with `provider_id` to look the mapping up by " +
					"name; matching is exact.",
				Optional: true,
				Computed: true,
			},
			"kind": schema.StringAttribute{
				MarkdownDescription: "Row kind: `model` (a 1:1 enablement) or `route`. Optional with a name " +
					"lookup, to choose between a model and a route that carries the model's own name.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.OneOf("model", "route"),
				},
			},
			"upstream_model": schema.StringAttribute{
				MarkdownDescription: "Upstream model the route points at.",
				Computed:            true,
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the route serves traffic.",
				Computed:            true,
			},
			"priority":           computedInt("Failover order among routes serving the same alias; lower wins."),
			"retry_on_429_count": computedInt("Same-route retries on an upstream 429 before failing over."),
			"retry_on_429_max_wait_secs": computedInt("Cap on honoring the upstream `Retry-After` header, " +
				"in seconds."),
			"bare_alias": schema.BoolAttribute{
				MarkdownDescription: "Whether the row participates in bare-name resolution.",
				Computed:            true,
			},
			"stream_idle_timeout_secs": computedInt("Per-chunk idle timeout for streaming responses, in seconds."),
			"request_timeout_secs":     computedInt("Total-request timeout for non-streaming requests, in seconds."),
			"reasoning_effort_support": schema.StringAttribute{
				MarkdownDescription: "Whether the gateway sends a client's reasoning-effort hint to the model: " +
					"`auto`, `supported` or `unsupported`.",
				Computed: true,
			},
			"context_window_override_tokens": computedInt("The context window an admin declared on the model, " +
				"in tokens; null when none. Always null on a route, which reports its model's override in " +
				"`context_window_tokens`. Requires Barndoor platform v2.63.0 or later."),
			"context_window_tokens": computedInt("The model's resolved context window in tokens, from " +
				"`context_window_source`; null when it is unknown. Requires Barndoor platform v2.63.0 or later."),
			"context_window_source": schema.StringAttribute{
				MarkdownDescription: "Where `context_window_tokens` came from: `override`, `catalog` or " +
					"`provider_list`; null exactly when `context_window_tokens` is null. More sources may be " +
					"added. Requires Barndoor platform v2.63.0 or later.",
				Computed: true,
			},
		},
	}
}

// ConfigValidators requires either id, or provider_id with model_alias.
func (d *llmModelMappingDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("model_alias")),
		datasourcevalidator.RequiredTogether(path.MatchRoot("provider_id"), path.MatchRoot("model_alias")),
		datasourcevalidator.Conflicting(path.MatchRoot("id"), path.MatchRoot("provider_id")),
		datasourcevalidator.Conflicting(path.MatchRoot("id"), path.MatchRoot("kind")),
	}
}

func (d *llmModelMappingDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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
	d.client = c
}

func (d *llmModelMappingDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError(
			"Provider not configured",
			"The Barndoor client is not available. This usually means the provider failed to configure.",
		)
		return
	}

	var data llmModelMappingDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only the org-wide listing resolves the context window.
	var mappings []llmModelMappingResponse
	if err := doJSON(ctx, d.client, http.MethodGet, llmGatewayAPIPrefix+"/model-mappings", nil, &mappings); err != nil {
		addLlmGatewayAPIError(&resp.Diagnostics, "LLM model mapping", "list LLM model mappings", err)
		return
	}

	var matches []*llmModelMappingResponse
	for i := range mappings {
		m := &mappings[i]
		if id, ok := knownString(data.ID); ok {
			if m.ID == id {
				matches = append(matches, m)
			}
			continue
		}
		if m.ProviderID != data.ProviderID.ValueString() || m.ModelAlias != data.ModelAlias.ValueString() {
			continue
		}
		if kind, ok := knownString(data.Kind); ok && m.Kind != kind {
			continue
		}
		matches = append(matches, m)
	}

	lookup := fmt.Sprintf("id %q", data.ID.ValueString())
	if data.ID.IsNull() {
		lookup = fmt.Sprintf("model_alias %q on provider %q", data.ModelAlias.ValueString(), data.ProviderID.ValueString())
		if kind, ok := knownString(data.Kind); ok {
			lookup += fmt.Sprintf(" with kind %q", kind)
		}
	}
	switch len(matches) {
	case 0:
		resp.Diagnostics.AddError("LLM model mapping not found",
			fmt.Sprintf("No LLM model mapping with %s exists in the organization.", lookup))
		return
	case 1:
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.ID+" ("+m.Kind+")")
		}
		resp.Diagnostics.AddError("LLM model mapping lookup is ambiguous",
			fmt.Sprintf("%d LLM model mappings matched %s: %s. Set `kind`, or look the mapping up by `id`.",
				len(matches), lookup, strings.Join(ids, ", ")))
		return
	}

	// Map through the resource's response mapping so the two shapes stay in
	// step.
	s := applyLlmModelMappingResponse(matches[0], types.StringNull())
	resp.Diagnostics.Append(resp.State.Set(ctx, &llmModelMappingDataSourceModel{
		ID:                          s.ID,
		ProviderID:                  s.ProviderID,
		ModelAlias:                  s.ModelAlias,
		UpstreamModel:               s.UpstreamModel,
		Kind:                        s.Kind,
		Enabled:                     s.Enabled,
		Priority:                    s.Priority,
		RetryOn429Count:             s.RetryOn429Count,
		RetryOn429MaxWaitSecs:       s.RetryOn429MaxWaitSecs,
		BareAlias:                   s.BareAlias,
		StreamIdleTimeoutSecs:       s.StreamIdleTimeoutSecs,
		RequestTimeoutSecs:          s.RequestTimeoutSecs,
		ReasoningEffortSupport:      s.ReasoningEffortSupport,
		ContextWindowOverrideTokens: s.ContextWindowOverrideTokens,
		ContextWindowTokens:         s.ContextWindowTokens,
		ContextWindowSource:         s.ContextWindowSource,
	})...)
}

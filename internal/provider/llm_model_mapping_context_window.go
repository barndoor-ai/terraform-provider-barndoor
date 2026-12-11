// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Context windows on barndoor_llm_model_mapping (platform v2.63.0 and later):
// an admin override on a model's enablement, and the resolved window with
// where it came from (override > provider catalog > provider's public list).

// llmMaxDeclaredContextWindowTokens is the largest context window an admin may
// declare on a model; the platform refuses anything outside 1..this with a 400.
const llmMaxDeclaredContextWindowTokens = 10_000_000

// contextWindowSourceOverride is the context_window_source an override wins
// with.
const contextWindowSourceOverride = "override"

// plannedContextWindow decides the planned context_window_tokens and
// context_window_source. changed is false when nothing they depend on in this
// resource changed, so the prior state values (kept by UseStateForUnknown)
// stand. Otherwise a planned override is the window; anything else is left
// unknown for the apply to read back.
func plannedContextWindow(plan, prior *llmModelMappingResourceModel) (types.Int64, types.String, bool) {
	if prior != nil && plan.ContextWindowOverrideTokens.Equal(prior.ContextWindowOverrideTokens) &&
		plan.UpstreamModel.Equal(prior.UpstreamModel) && plan.ProviderID.Equal(prior.ProviderID) &&
		plan.Kind.Equal(prior.Kind) {
		return types.Int64{}, types.String{}, false
	}
	if tokens, ok := knownInt64(plan.ContextWindowOverrideTokens); ok {
		return types.Int64Value(tokens), types.StringValue(contextWindowSourceOverride), true
	}
	return types.Int64Unknown(), types.StringUnknown(), true
}

// settleContextWindow fills the resolved window into state after a write. A
// create or update response does not carry it (only the org-wide listing
// resolves it), so a window the plan already knows is kept and an unknown one
// is read from the listing. The write has already happened, so a listing that
// fails is a warning and the window is read on the next refresh.
func (r *llmModelMappingResource) settleContextWindow(ctx context.Context, state, plan *llmModelMappingResourceModel,
	diags *diag.Diagnostics) {
	if !plan.ContextWindowTokens.IsUnknown() && !plan.ContextWindowSource.IsUnknown() {
		state.ContextWindowTokens = plan.ContextWindowTokens
		state.ContextWindowSource = plan.ContextWindowSource
		return
	}
	state.ContextWindowTokens = types.Int64Null()
	state.ContextWindowSource = types.StringNull()

	var mappings []llmModelMappingResponse
	if err := doJSON(ctx, r.client, http.MethodGet, llmGatewayAPIPrefix+"/model-mappings", nil, &mappings); err != nil {
		diags.AddWarning("Could not read the model's context window",
			fmt.Sprintf("The model mapping was saved, but listing model mappings to read its resolved context "+
				"window failed: %s. context_window_tokens and context_window_source are read on the next refresh.", err))
		return
	}
	for i := range mappings {
		if mappings[i].ID == state.ID.ValueString() {
			state.ContextWindowTokens = types.Int64PointerValue(mappings[i].ContextWindowTokens)
			state.ContextWindowSource = types.StringPointerValue(mappings[i].ContextWindowSource)
			return
		}
	}
}

// contextWindowOverrideWire is the update body's value: omitted while unknown,
// else JSON null (clears the override) or the number.
func contextWindowOverrideWire(v types.Int64) json.RawMessage {
	if v.IsUnknown() {
		return nil
	}
	if v.IsNull() {
		return json.RawMessage("null")
	}
	return json.RawMessage(strconv.FormatInt(v.ValueInt64(), 10))
}

// contextWindowOverrideMatches reports whether the response carries the
// planned override. An unknown plan accepts whatever the platform has.
func contextWindowOverrideMatches(planned types.Int64, got *int32) bool {
	switch {
	case planned.IsUnknown():
		return true
	case planned.IsNull():
		return got == nil
	default:
		return got != nil && int64(*got) == planned.ValueInt64()
	}
}

// checkContextWindowOverrideApplied turns a platform that silently ignored the
// field into a clear error, rather than Terraform's generic
// inconsistent-result one.
func checkContextWindowOverrideApplied(planned types.Int64, mapping *llmModelMappingResponse, diags *diag.Diagnostics) {
	if contextWindowOverrideMatches(planned, mapping.ContextWindowOverrideTokens) {
		return
	}
	got := "null"
	if mapping.ContextWindowOverrideTokens != nil {
		got = strconv.Itoa(int(*mapping.ContextWindowOverrideTokens))
	}
	want := "null"
	if !planned.IsNull() {
		want = strconv.FormatInt(planned.ValueInt64(), 10)
	}
	diags.AddAttributeError(path.Root("context_window_override_tokens"),
		"context_window_override_tokens was not applied",
		fmt.Sprintf("The Barndoor platform returned %s after the provider set %s. context_window_override_tokens "+
			"needs Barndoor platform v2.63.0 or later; remove the attribute, or upgrade the platform.", got, want))
}

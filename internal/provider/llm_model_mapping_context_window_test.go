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

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Context windows: context_window_override_tokens (settable, kind = "model"
// only) and the read-only context_window_tokens / context_window_source.

// contextWindowModel is the enablement the tests here manage.
const contextWindowModel = "internal-llm"

func contextWindowConfig(providerID string, override string) string {
	attr := ""
	if override != "" {
		attr = "context_window_override_tokens = " + override
	}
	return fmt.Sprintf(`
resource "barndoor_llm_model_mapping" "enable" {
  provider_id    = %q
  model_alias    = %[2]q
  upstream_model = %[2]q
  %[3]s
}
`, providerID, contextWindowModel, attr)
}

// fakeContextWindowOverride is the fake's stored override on the enablement
// for upstream, or "null".
func fakeContextWindowOverride(fake *fakeLlmGatewayServer, upstream string) string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, m := range fake.mappings {
		if m.Kind == "model" && m.UpstreamModel == upstream {
			if m.ContextWindowOverrideTokens == nil {
				return "null"
			}
			return fmt.Sprint(*m.ContextWindowOverrideTokens)
		}
	}
	return "<missing>"
}

func checkFakeContextWindowOverride(fake *fakeLlmGatewayServer, want string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := fakeContextWindowOverride(fake, contextWindowModel); got != want {
			return fmt.Errorf("platform context_window_override_tokens for %s = %s, want %s",
				contextWindowModel, got, want)
		}
		return nil
	}
}

func setFakeCatalogWindow(fake *fakeLlmGatewayServer, providerID, upstream string, tokens int64) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.catalogContextWindows == nil {
		fake.catalogContextWindows = map[string]int64{}
	}
	fake.catalogContextWindows[fakeContextWindowKey(providerID, upstream)] = tokens
}

func setFakeProviderListWindow(fake *fakeLlmGatewayServer, providerID, upstream string, tokens int64) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.providerListContextWindows == nil {
		fake.providerListContextWindows = map[string]int64{}
	}
	fake.providerListContextWindows[fakeContextWindowKey(providerID, upstream)] = tokens
}

// Set on create, change, then clear by removing the attribute: the window
// falls back to the catalog.
func TestLlmModelMappingResource_contextWindowOverrideLifecycle(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()
	setFakeCatalogWindow(fake, provider.ID, contextWindowModel, 200000)
	const name = "barndoor_llm_model_mapping.enable"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllLlmMappingsDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: contextWindowConfig(provider.ID, "128000"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "context_window_override_tokens", "128000"),
					resource.TestCheckResourceAttr(name, "context_window_tokens", "128000"),
					resource.TestCheckResourceAttr(name, "context_window_source", "override"),
					checkFakeContextWindowOverride(fake, "128000"),
				),
			},
			{
				Config:   contextWindowConfig(provider.ID, "128000"),
				PlanOnly: true,
			},
			{
				Config: contextWindowConfig(provider.ID, "1000000"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "context_window_override_tokens", "1000000"),
					resource.TestCheckResourceAttr(name, "context_window_tokens", "1000000"),
					resource.TestCheckResourceAttr(name, "context_window_source", "override"),
					checkFakeContextWindowOverride(fake, "1000000"),
				),
			},
			{
				// Removing the attribute sends null, which clears the override.
				Config: contextWindowConfig(provider.ID, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "context_window_override_tokens"),
					resource.TestCheckResourceAttr(name, "context_window_tokens", "200000"),
					resource.TestCheckResourceAttr(name, "context_window_source", "catalog"),
					checkFakeContextWindowOverride(fake, "null"),
				),
			},
			{
				Config:   contextWindowConfig(provider.ID, ""),
				PlanOnly: true,
			},
		},
	})
}

// The computed window resolves from each source in precedence order, and is
// null when no source knows the model. A route reports its model's window
// while its own override stays null.
func TestLlmModelMappingResource_contextWindowComputed(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()
	setFakeCatalogWindow(fake, provider.ID, "cataloged", 400000)
	setFakeProviderListWindow(fake, provider.ID, "listed", 131072)
	// The catalog wins over the public list.
	setFakeProviderListWindow(fake, provider.ID, "cataloged", 1)

	config := fmt.Sprintf(`
resource "barndoor_llm_model_mapping" "cataloged" {
  provider_id    = %[1]q
  model_alias    = "cataloged"
  upstream_model = "cataloged"
}

resource "barndoor_llm_model_mapping" "listed" {
  provider_id    = %[1]q
  model_alias    = "listed"
  upstream_model = "listed"
}

resource "barndoor_llm_model_mapping" "unknown" {
  provider_id    = %[1]q
  model_alias    = "unknown"
  upstream_model = "unknown"
}

resource "barndoor_llm_model_mapping" "declared" {
  provider_id                    = %[1]q
  model_alias                    = "declared"
  upstream_model                 = "declared"
  context_window_override_tokens = 32768
}

resource "barndoor_llm_model_mapping" "route" {
  provider_id    = %[1]q
  model_alias    = "fast"
  upstream_model = "declared"
  depends_on     = [barndoor_llm_model_mapping.declared]
}
`, provider.ID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllLlmMappingsDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.cataloged", "context_window_tokens", "400000"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.cataloged", "context_window_source", "catalog"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.listed", "context_window_tokens", "131072"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.listed", "context_window_source", "provider_list"),
					resource.TestCheckNoResourceAttr("barndoor_llm_model_mapping.unknown", "context_window_tokens"),
					resource.TestCheckNoResourceAttr("barndoor_llm_model_mapping.unknown", "context_window_source"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.declared", "context_window_tokens", "32768"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.declared", "context_window_source", "override"),
					resource.TestCheckNoResourceAttr("barndoor_llm_model_mapping.route", "context_window_override_tokens"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.route", "context_window_tokens", "32768"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.route", "context_window_source", "override"),
				),
			},
			{
				Config:   config,
				PlanOnly: true,
			},
			{
				// An unrelated update keeps the known window without a diff
				// on the computed attributes.
				Config: strings.Replace(config, `model_alias    = "listed"`,
					"model_alias    = \"listed\"\n  priority       = 3", 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.listed", "priority", "3"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.listed", "context_window_tokens", "131072"),
					resource.TestCheckResourceAttr("barndoor_llm_model_mapping.listed", "context_window_source", "provider_list"),
				),
			},
		},
	})
}

// An override set in the Barndoor app is not in the configuration, so the
// next apply clears it.
func TestLlmModelMappingResource_contextWindowAppValueReverted(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()
	config := contextWindowConfig(provider.ID, "")
	const name = "barndoor_llm_model_mapping.enable"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllLlmMappingsDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "context_window_override_tokens"),
					resource.TestCheckNoResourceAttr(name, "context_window_tokens"),
					resource.TestCheckNoResourceAttr(name, "context_window_source"),
				),
			},
			{
				PreConfig: func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					tokens := int64(64000)
					for _, m := range fake.mappings {
						if m.UpstreamModel == contextWindowModel {
							m.ContextWindowOverrideTokens = &tokens
						}
					}
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "context_window_override_tokens"),
					resource.TestCheckNoResourceAttr(name, "context_window_tokens"),
					checkFakeContextWindowOverride(fake, "null"),
				),
			},
		},
	})
}

// A create that folds into an existing enablement keeps its stored override
// when the field is omitted, and the create endpoint cannot clear it: a null
// plan is applied with the update endpoint, without losing change_note.
func TestLlmModelMappingResource_contextWindowClearedOnFold(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()
	stored := int64(500000)
	fake.mu.Lock()
	fake.mappings = append(fake.mappings, &fakeLlmModelMapping{
		Kind: "model", ID: fake.newID("bbbb"), ProviderID: provider.ID,
		ModelAlias: contextWindowModel, UpstreamModel: contextWindowModel, Enabled: true,
		StreamIdleTimeoutSecs: fakeLlmStreamIdleDefault, RequestTimeoutSecs: fakeLlmRequestDefault,
		ContextWindowOverrideTokens: &stored, Cooldown: fakeLlmCooldownDefaults,
	})
	fake.mu.Unlock()
	const name = "barndoor_llm_model_mapping.enable"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkAllLlmMappingsDeleted(fake),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "barndoor_llm_model_mapping" "enable" {
  provider_id    = %[1]q
  model_alias    = %[2]q
  upstream_model = %[2]q
  change_note    = "adopt without an override"
}
`, provider.ID, contextWindowModel),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "context_window_override_tokens"),
					resource.TestCheckNoResourceAttr(name, "context_window_tokens"),
					checkFakeContextWindowOverride(fake, "null"),
					func(*terraform.State) error {
						fake.mu.Lock()
						defer fake.mu.Unlock()
						for _, m := range fake.mappings {
							if m.UpstreamModel == contextWindowModel {
								if m.LastChangeNote == nil || *m.LastChangeNote != "adopt without an override" {
									return fmt.Errorf("change_note lost by the reconcile write: %v", m.LastChangeNote)
								}
								return nil
							}
						}
						return fmt.Errorf("enablement missing")
					},
				),
			},
		},
	})
}

func TestLlmModelMappingResource_contextWindowRejectedOnRoute(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()

	for _, tc := range []struct{ name, extra string }{
		{"custom alias", `model_alias = "fast"`},
		{"route named after the model", "model_alias = \"internal-llm\"\n  kind = \"route\""},
		{"bare-callable route", "model_alias = \"internal-llm\"\n  bare_alias = true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: fmt.Sprintf(`
resource "barndoor_llm_model_mapping" "route" {
  provider_id                    = %q
  upstream_model                 = "internal-llm"
  %s
  context_window_override_tokens = 128000
}
`, provider.ID, tc.extra),
						PlanOnly:    true,
						ExpectError: regexp.MustCompile(`context_window_override_tokens needs kind = "model"`),
					},
				},
			})
		})
	}
}

func TestLlmModelMappingResource_contextWindowOutOfRange(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()

	for _, value := range []string{"0", "-1", "10000001"} {
		t.Run(value, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config:      contextWindowConfig(provider.ID, value),
						PlanOnly:    true,
						ExpectError: regexp.MustCompile(`(?s)must be between 1 and\s+10000000`),
					},
				},
			})
		})
	}
	// Both ends of the range are accepted.
	for _, value := range []string{"1", "10000000"} {
		t.Run(value, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				CheckDestroy:             checkAllLlmMappingsDeleted(fake),
				Steps: []resource.TestStep{
					{
						Config: contextWindowConfig(provider.ID, value),
						Check:  checkFakeContextWindowOverride(fake, value),
					},
				},
			})
		})
	}
}

// A platform release before v2.63.0 ignores the field; that must surface as
// a clear error, not Terraform's generic inconsistent-result one.
func TestLlmModelMappingResource_contextWindowOnOlderPlatform(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	fake.predatesContextWindow = true
	provider := fake.seedProvider()
	const name = "barndoor_llm_model_mapping.enable"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Unset works: the computed attributes are null.
				Config: contextWindowConfig(provider.ID, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "context_window_tokens"),
					resource.TestCheckNoResourceAttr(name, "context_window_source"),
				),
			},
			{
				Config:      contextWindowConfig(provider.ID, "128000"),
				ExpectError: regexp.MustCompile(`needs Barndoor platform v2\.63\.0 or later`),
			},
		},
	})
}

// The fake must refuse what the platform refuses, so the provider's plan-time
// checks are not the only thing the tests exercise.
func TestFakeLlmGateway_contextWindowValidation(t *testing.T) {
	fake := newFakeLlmGatewayServer()
	srv := httptest.NewServer(fake.handler())
	t.Cleanup(srv.Close)
	provider := fake.seedProvider()

	call := func(method, path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, srv.URL+"/api/llm-gateway/admin/model-mappings"+path, bytes.NewReader(raw))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	status, model := call(http.MethodPost, "", map[string]any{
		"provider_id": provider.ID, "model_alias": "m", "upstream_model": "m", "kind": "model",
		"context_window_override_tokens": 1000,
	})
	if status != http.StatusOK || model["context_window_override_tokens"] != float64(1000) {
		t.Fatalf("create model with override: %d %v", status, model)
	}
	if _, ok := model["context_window_tokens"]; ok {
		t.Errorf("create response must not resolve the window: %v", model)
	}
	modelID, _ := model["id"].(string)

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   map[string]any
		want   string
	}{
		{"create route", http.MethodPost, "", map[string]any{"provider_id": provider.ID, "model_alias": "r",
			"upstream_model": "m", "kind": "route", "context_window_override_tokens": 1000}, fakeContextWindowRouteError},
		{"create too small", http.MethodPost, "", map[string]any{"provider_id": provider.ID, "model_alias": "n",
			"upstream_model": "n", "context_window_override_tokens": 0}, fakeContextWindowRangeError},
		{"update too large", http.MethodPut, "/" + modelID,
			map[string]any{"context_window_override_tokens": 10_000_001}, fakeContextWindowRangeError},
	} {
		status, out := call(tc.method, tc.path, tc.body)
		if status != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out), tc.want) {
			t.Errorf("%s: got %d %v, want 400 %q", tc.name, status, out, tc.want)
		}
	}

	// Omitted keeps, null clears.
	if _, out := call(http.MethodPut, "/"+modelID, map[string]any{"priority": 1}); out["context_window_override_tokens"] != float64(1000) {
		t.Errorf("omitted must keep the override: %v", out)
	}
	if _, out := call(http.MethodPut, "/"+modelID, map[string]any{"context_window_override_tokens": nil}); out["context_window_override_tokens"] != nil {
		t.Errorf("null must clear the override: %v", out)
	}

	// A null on a route is accepted (the merged value is null); a value is not.
	_, route := call(http.MethodPost, "", map[string]any{"provider_id": provider.ID, "model_alias": "r",
		"upstream_model": "m", "kind": "route"})
	routeID, _ := route["id"].(string)
	if status, out := call(http.MethodPut, "/"+routeID, map[string]any{"context_window_override_tokens": nil}); status != http.StatusOK {
		t.Errorf("null on a route: %d %v", status, out)
	}
	if status, _ := call(http.MethodPut, "/"+routeID, map[string]any{"context_window_override_tokens": 5}); status != http.StatusBadRequest {
		t.Errorf("value on a route: got %d, want 400", status)
	}
}

func TestContextWindowOverrideWire(t *testing.T) {
	for _, tc := range []struct {
		in   types.Int64
		want string
	}{
		{types.Int64Value(128000), "128000"},
		{types.Int64Null(), "null"},
		{types.Int64Unknown(), ""},
	} {
		if got := string(contextWindowOverrideWire(tc.in)); got != tc.want {
			t.Errorf("wire(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
	body, _ := json.Marshal(buildLlmModelMappingCreateRequest(&llmModelMappingResourceModel{
		ModelAlias: types.StringValue("m"), UpstreamModel: types.StringValue("m"),
		ContextWindowOverrideTokens: types.Int64Null(),
	}))
	if strings.Contains(string(body), "context_window_override_tokens") {
		t.Errorf("create must omit a null override: %s", body)
	}
	body, _ = json.Marshal(buildLlmModelMappingUpdateRequest(&llmModelMappingResourceModel{
		ContextWindowOverrideTokens: types.Int64Null(),
	}))
	if !strings.Contains(string(body), `"context_window_override_tokens":null`) {
		t.Errorf("update must send an explicit null to clear: %s", body)
	}
}

func TestPlannedContextWindow(t *testing.T) {
	prior := &llmModelMappingResourceModel{
		ProviderID: types.StringValue("p"), UpstreamModel: types.StringValue("m"), Kind: types.StringValue("model"),
		ContextWindowOverrideTokens: types.Int64Null(),
	}
	same := *prior
	if _, _, changed := plannedContextWindow(&same, prior); changed {
		t.Error("nothing changed: the prior window must stand")
	}
	set := *prior
	set.ContextWindowOverrideTokens = types.Int64Value(9)
	if tokens, source, changed := plannedContextWindow(&set, prior); !changed ||
		tokens.ValueInt64() != 9 || source.ValueString() != "override" {
		t.Errorf("a planned override is the window: %v %v %v", tokens, source, changed)
	}
	cleared := *prior
	prior2 := set
	if tokens, source, changed := plannedContextWindow(&cleared, &prior2); !changed ||
		!tokens.IsUnknown() || !source.IsUnknown() {
		t.Errorf("clearing leaves the window to the apply: %v %v %v", tokens, source, changed)
	}
	repointed := *prior
	repointed.UpstreamModel = types.StringValue("other")
	if tokens, _, changed := plannedContextWindow(&repointed, prior); !changed || !tokens.IsUnknown() {
		t.Errorf("a repointed route reads its new window: %v %v", tokens, changed)
	}
	if tokens, _, changed := plannedContextWindow(&same, nil); !changed || !tokens.IsUnknown() {
		t.Errorf("create without an override reads the window: %v %v", tokens, changed)
	}
}

// --- data source -----------------------------------------------------------------

func TestLlmModelMappingDataSource_lookups(t *testing.T) {
	fake := setupLlmGatewayTest(t)
	provider := fake.seedProvider()
	setFakeCatalogWindow(fake, provider.ID, "gpt-x", 400000)
	override := int64(64000)
	fake.mu.Lock()
	model := &fakeLlmModelMapping{
		Kind: "model", ID: fake.newID("bbbb"), ProviderID: provider.ID,
		ModelAlias: "gpt-x", UpstreamModel: "gpt-x", Enabled: true,
		StreamIdleTimeoutSecs: fakeLlmStreamIdleDefault, RequestTimeoutSecs: fakeLlmRequestDefault,
		ContextWindowOverrideTokens: &override, Cooldown: fakeLlmCooldownDefaults,
	}
	sameName := &fakeLlmModelMapping{
		Kind: "route", ID: fake.newID("bbbb"), ProviderID: provider.ID,
		ModelAlias: "gpt-x", UpstreamModel: "gpt-x", Enabled: true, BareAlias: true,
		StreamIdleTimeoutSecs: fakeLlmStreamIdleDefault, RequestTimeoutSecs: fakeLlmRequestDefault,
		Cooldown: fakeLlmCooldownDefaults,
	}
	plain := &fakeLlmModelMapping{
		Kind: "model", ID: fake.newID("bbbb"), ProviderID: provider.ID,
		ModelAlias: "other", UpstreamModel: "other", Enabled: true,
		StreamIdleTimeoutSecs: fakeLlmStreamIdleDefault, RequestTimeoutSecs: fakeLlmRequestDefault,
		Cooldown: fakeLlmCooldownDefaults,
	}
	fake.mappings = append(fake.mappings, model, sameName, plain)
	fake.mu.Unlock()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
data "barndoor_llm_model_mapping" "by_id" {
  id = %[1]q
}

data "barndoor_llm_model_mapping" "route" {
  provider_id = %[2]q
  model_alias = "gpt-x"
  kind        = "route"
}

data "barndoor_llm_model_mapping" "plain" {
  provider_id = %[2]q
  model_alias = "other"
}
`, model.ID, provider.ID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.by_id", "kind", "model"),
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.by_id", "context_window_override_tokens", "64000"),
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.by_id", "context_window_tokens", "64000"),
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.by_id", "context_window_source", "override"),
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.route", "id", sameName.ID),
					resource.TestCheckNoResourceAttr("data.barndoor_llm_model_mapping.route", "context_window_override_tokens"),
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.route", "context_window_tokens", "64000"),
					resource.TestCheckResourceAttr("data.barndoor_llm_model_mapping.plain", "id", plain.ID),
					resource.TestCheckNoResourceAttr("data.barndoor_llm_model_mapping.plain", "context_window_tokens"),
					resource.TestCheckNoResourceAttr("data.barndoor_llm_model_mapping.plain", "context_window_source"),
				),
			},
			{
				Config: fmt.Sprintf(`
data "barndoor_llm_model_mapping" "ambiguous" {
  provider_id = %q
  model_alias = "gpt-x"
}
`, provider.ID),
				ExpectError: regexp.MustCompile(`lookup is ambiguous`),
			},
			{
				Config: `
data "barndoor_llm_model_mapping" "missing" {
  id = "00000000-0000-0000-0000-000000000000"
}
`,
				ExpectError: regexp.MustCompile(`LLM model mapping not found`),
			},
			{
				Config: `
data "barndoor_llm_model_mapping" "bad" {
  model_alias = "gpt-x"
}
`,
				ExpectError: regexp.MustCompile(`provider_id`),
			},
			{
				// End on a valid configuration for the post-test destroy.
				Config: fmt.Sprintf(`
data "barndoor_llm_model_mapping" "by_id" {
  id = %q
}
`, model.ID),
			},
		},
	})
}

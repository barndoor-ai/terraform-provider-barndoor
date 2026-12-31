# Changelog

## Unreleased

FEATURES:

* **New Resource:** `barndoor_dlp_metadata_policy` manages an MCP server's Data Protection metadata policy: an optional `name` and ordered metadata `rules` (JSON, each with `tool = "*"` and at least one `when` condition) that act on connector signals such as a Google Drive label or a Slack channel. A server has at most one; creating one for a server that already has one fails and names the id to import. Rules other than metadata rules, more than 50 rules, and a `rule_id` are rejected at plan time. Read-only `rule_ids` lists each rule's id, and an update sends ids back so an edited rule keeps its id. Import is by id. The metadata policy API must be enabled for the organization; until it is, the API refuses every request with a 409 and the provider says so. Requires platform v2.59.0 or later.
* **New Data Source:** `barndoor_policy_revisions` — lists the revision history of the policies that govern an MCP server (`mcp_server_id`), newest first: for each revision its id, policy, version number, when it was made (`revised_at`, RFC 3339 in UTC), who made and triggered it, its categories, one-line change summaries, and the full `changes` object as compact JSON in `changes_json`. The optional `since` (RFC 3339, inclusive) bounds a long history; the data source follows the API's cursor pagination to the end and fails rather than loop if the API repeats a cursor. Read-only, over the platform's REST API. Requires a Barndoor platform release that includes the `/api/policy/v2/policy-revisions` endpoint (bdai-platform BCP-4458 / #8152) (BCP-4516).

ENHANCEMENTS:

* resource/`barndoor_dlp_field_control_policy`: in an organization with metadata policies, the resource manages metadata rules (`tool = "*"` with a `when` condition) only when its `rules` list at least one. When they list none, it leaves the server's metadata rules on the server and out of state, so `barndoor_dlp_metadata_policy` can manage them without the two overwriting each other. For a server with a metadata policy, destroying it removes only its field rules, and creating it takes over the policy left behind (one with no field rules and the same `enabled`) instead of failing, so a replace keeps the metadata policy. In other organizations it manages every rule, as before. Requires platform v2.59.0 or later.
* resource/`barndoor_connection`: new read-only `connected_by_user_id` and `account_email` attributes on the tenant-wide service connection. `connected_by_user_id` is the internal Barndoor user id of whoever completed the most recent successful connect/reconnect; `account_email` is a best-effort email address of the upstream account authorized, populated only for Slack and PKCE connectors. Both are commonly null, are not pinned across refresh since either can change on an out-of-band reconnect, and read null (never an error) on a platform older than the release that added them (bdai-platform BCP-4420).

BUG FIXES:

* resource/`barndoor_dlp_field_control_policy`: for organizations whose rules carry a platform-made `rule_id`, every apply failed with "Provider produced inconsistent result". Ids are kept out of `rules` and listed, in order, in the new read-only `rule_ids`; an update sends each kept rule's id back, so an edited rule keeps its id. A `rule_id` set in `rules` is now rejected at plan time (the platform sets it); remove it from configurations that used it as a rule key of their own. Requires platform v2.59.0 or later.
* resource/`barndoor_notification_channel`: changing `email_address`, `url` or `slack_channel_id` now replaces the channel. The API can't change those on an existing channel, so the update used to fail with "Provider produced inconsistent result after apply". A replaced `webhook` channel gets a new id and a new `signing_secret`. `enabled`, `label`, `teams_workflow_url` and `subscriptions` still change in place. Terraform deletes the old channel before creating the new one unless you set `lifecycle { create_before_destroy = true }`.
* resource/`barndoor_notification_channel`: creating a channel whose `email_address`, `url` or `slack_channel_id` already has a channel, for example one set up in the Barndoor app, now fails before anything is changed, and gives the existing channel's id to import. It used to take over that channel, replacing its `enabled` flag, `label` and subscriptions, so a later `terraform destroy` deleted it. Webhook channels already failed, but only after those settings had been replaced. A `teams` channel can't be checked beforehand, because the platform never returns its workflow URL; creating one with an existing channel's `teams_workflow_url` still takes that channel over, and the provider now warns when the channel it gets back was created more than five minutes earlier.

NOTES:

* resource/`barndoor_dlp_field_control_policy`: in an organization with metadata policies, removing the last metadata rule from `rules` no longer deletes it; the plan warns and the apply keeps it on the server. Manage or delete it with `barndoor_dlp_metadata_policy`.

## 0.13.0 (2026-12-14)

FEATURES:

* **New Resource:** `barndoor_llm_api_key_lifetime_role_override` overrides the API key lifetime default for users with one IdP role (a role synced from the identity provider, the same kind Model Access matches, not the platform admin role). Role overrides count alongside group overrides: a user covered by several gets the strictest, and a user override still wins over both. An override with no limits exempts the role. Changing `role_name` forces a new override; import is by id. Rejects `fixed_lifetime` without `max_lifetime_days` at plan time. Requires Barndoor platform v2.61.0 or later.
* **New Data Source:** `barndoor_llm_model_mapping` looks up a model mapping by `id`, or by `provider_id` and `model_alias` (with an optional `kind` when a route carries the model's own name), including its resolved context window. Useful for a model enabled in the Barndoor app.

ENHANCEMENTS:

* resource/`barndoor_llm_governance_config`: `default_model_access` is deprecated. From Barndoor platform v2.67.0 model access is deny-by-default for every organization: a model or route is usable only where a `barndoor_llm_model_access` allowlist grants it, the setting has no toggle in the app, and the API rejects `allow`. Remove the attribute from configuration; the computed value keeps reporting `deny`, and an upgraded organization plans no change. A configuration that still sets `allow` fails to apply with the platform's reason. On an older platform the attribute keeps working as before.
* resource/`barndoor_llm_model_access`: the docs now explain deny-by-default access and how allowlists combine: any applicable allowlist granting is enough, so an organization-scoped allowlist of everything also lifts every narrower one.
* resource/`barndoor_llm_model_mapping`: new `context_window_override_tokens` attribute declares the model's context window in tokens (1 to 10,000,000), winning over the provider catalog, for example for a self-hosted model. Only for `kind = "model"`, which every route to the model inherits; a route or an out-of-range value is rejected at plan time. Removing the attribute clears the override, including one set in the Barndoor app. New read-only `context_window_tokens` and `context_window_source` (`override`, `catalog` or `provider_list`) report the resolved window and where it came from; both are null when the window is unknown. Requires Barndoor platform v2.63.0 or later: on an older platform the computed attributes are null and setting the override fails with a clear error.
* resource/`barndoor_dlp_mcp_policy` and `barndoor_dlp_mcp_baseline_policy`: new `status` and `version` attributes (read-only on `barndoor_dlp_mcp_baseline_policy`; `status` is settable on `barndoor_dlp_mcp_policy`, see below). `status` is the policy's lifecycle state (`ACTIVE`, `DRAFT` or `INACTIVE`); `version` is its revision number, null until its first recorded change.
* resource/`barndoor_dlp_mcp_policy`: `status` can now be set to `DRAFT`, `ACTIVE` or `INACTIVE`. Only an `ACTIVE` policy governs traffic; a `DRAFT` or `INACTIVE` policy owns no servers. A new policy is created `ACTIVE` unless `status = "DRAFT"` is set (`INACTIVE` can't be a create-time value, so create the policy `ACTIVE` first). When `status` is unset, Terraform leaves it alone, and a status changed in the app is not reverted. Changing the status sends it on its own request, after the other edits when activating and before them when deactivating. `mcp_server_ids` may now be `[]` when `status` is `DRAFT` or `INACTIVE`; an `ACTIVE` policy, including one with `status` unset, still needs at least one server, which is now checked at plan time. Setting `status` needs policy lifecycle to be enabled for the organization; `status = "ACTIVE"` is not sent on create, so it keeps working without it. A policy whose status is not `ACTIVE` raises a warning when `status` is unset.
* resource/`barndoor_dlp_mcp_policy`: the docs now say that destroying a policy archives it, which frees its name and servers for reuse.

BUG FIXES:

* resource/`barndoor_dlp_mcp_policy` and `barndoor_dlp_mcp_baseline_policy`: a rule `label` with leading or trailing whitespace, or only whitespace, is rejected at plan time. The API trims it, so it used to fail with "Provider produced inconsistent result".
* resource/`barndoor_dlp_mcp_policy`: a policy that was archived outside Terraform is dropped from state and recreated on the next apply, whether the API reports it as not found or as archived.
* resource/`barndoor_dlp_mcp_policy`: updating a policy that was archived or deleted since the last refresh now says so and asks you to run `terraform plan` again, as does a policy whose status changed between plan and apply. A 409 `policy_archived` or `policies_v2_not_enabled` is reported as such instead of as a name conflict.

## 0.12.0 (2026-11-13)

FEATURES:

* **New Resource:** `barndoor_dlp_mcp_policy` manages a Data Protection MCP server policy: a `name`, the `mcp_server_ids` it covers, and ordered `rules`. Each rule sets a `runtime_boundary` (`TOOL_INPUT`, `TOOL_OUTPUT` or `BOTH`), an `action`, its `detection_engine_ids`, and optionally a `label`, `dry_run`, a `mask_format` for `POLICY_ACTION_MASK`, and `agent_scope` / `principal_scope` (`ALL`, `ONLY` or `EXCEPT`). Each server belongs to at most one policy; destroying a policy hands its servers back to the Baseline policy. Import is by id.
* **New Resource:** `barndoor_dlp_mcp_baseline_policy` manages the organization's Baseline MCP policy, whose `rules` cover every MCP server without its own policy. It is a singleton; creating it takes over the existing Baseline policy, and `terraform destroy` clears its rules, since the Baseline policy itself can't be deleted.
* Both keep rules you didn't change when you edit others, so their ids and agent checks carry over. Scope and mask pairings are checked at plan time. Both need an organization on MCP server policies: on one that isn't, the API refuses writes with a 409 and the provider says so.

ENHANCEMENTS:

* resource/`barndoor_dlp_enforcement_policy`: new `agent_scope` attribute limits a policy to selected AI agents instead of every agent. It combines with `principals` (a request must match both). Omit it, or set `mode = "ALL"`, to apply to every agent, including agents created later; `mode = "SELECTED"` requires 1-200 `agent_ids`. Selecting agents can be unavailable for an organization, in which case the API refuses it with a 403. Requires platform v2.45.0 or later.
* resource/`barndoor_dlp_field_control_policy`: `rules` supports "all except" scopes — `agent_scope.mode = "EXCEPT"` and `principal_scope.mode = "EXCEPT"` (next to `principals`) apply a rule to every agent or principal other than the ones listed. The API stores and echoes rules verbatim, so these (and the pre-existing shape with no `principal_scope`) round-trip without drift. Requires platform v2.49.2 or later.
* resource/`barndoor_llm_model_mapping`: new `reasoning_effort_support` attribute (`auto`, `supported` or `unsupported`) sets whether the gateway sends a client's reasoning-effort hint to the model as `reasoning_effort`, on OpenAI-compatible providers: `supported` for a model the gateway doesn't recognise by name, such as a self-hosted one, `unsupported` for a model that rejects the parameter. Only for `kind = "model"`, checked at plan time; every route to the model inherits it. Leave it unset to keep a value set in the Barndoor app. Requires a platform release with per-model reasoning-effort support; an older platform ignores it, and the provider reports that as an error.
* resource/`barndoor_llm_routing_policy` and `barndoor_llm_routing_rule`: the docs now say that removing or reordering slots changes what existing rules' slot numbers mean, and that editing a policy in the Barndoor app saves its whole rule set, so Terraform-managed rules can show as drift.

NOTES:

* resource/`barndoor_dlp_enforcement_policy`: organizations on MCP server policies (every organization since November 2026) can no longer create, update or delete `MCP_SERVER` enforcement policies; the API refuses with a 409. Move MCP protection to the new resources, and remove existing `MCP_SERVER` enforcement policies from state rather than destroying them. `MODEL_PROVIDER` policies are unaffected.
* resource/`barndoor_llm_routing_policy`: the `context_breakpoints` attribute is removed. The platform no longer routes on request size (a large request is not a harder one, and moving a conversation to another slot part-way through discards its prompt cache); it keeps a request off any slot whose model's context window is too small to hold it. Remove `context_breakpoints` from configurations; existing state that holds it upgrades without error. Requires platform v2.57.0 or later; an older platform applies its own default floor to policies this version creates.

## 0.11.0 (2026-10-28)

FEATURES:

* **New Resource:** `barndoor_llm_api_key_lifetime_policy` sets the organization's default limit on how long API keys that users create for themselves may live: a maximum in days, a required expiry, or a fixed lifetime users don't choose. Keys created by admins are exempt, and existing keys keep their expiry. It is a singleton; `terraform destroy` clears the default. Requires platform v2.52.0 or later.
* **New Resource:** `barndoor_llm_api_key_lifetime_group_override` overrides the default for members of one IdP group. An override with no limits exempts the group; a user in several overridden groups gets the strictest. Changing `group_name` forces a new override.
* **New Resource:** `barndoor_llm_api_key_lifetime_user_override` overrides the policy for one user, and wins over that user's group overrides and the default, so it can be looser or stricter. Changing `user_id` forces a new override.
* All three reject `fixed_lifetime` without `max_lifetime_days`, and a `max_lifetime_days` outside 1-3650, at plan time.
* **New Resource:** `barndoor_llm_api_key` manages an LLM Gateway API key: a service key, a key bound to an IdP group, or a key assigned to a user. Requires platform v2.52.0 or later.
  * **The key's secret is stored in Terraform state** (sensitive), because the platform returns it only when the key is created or rotated. Protect your state.
  * Changing `rotation_trigger` rotates the secret in place, keeping the key's id, agent binding and usage history; `grace_period_secs` (up to 7 days) keeps the previous secret working meanwhile. Removing the trigger doesn't rotate.
  * `expires_at` and `disabled` change in place without a new secret; extending an expired key reactivates it. `name`, `user_id`, `group_name` and `scopes` force a new key. Destroy revokes the key.
  * A key revoked outside Terraform is planned for re-creation. Import is by id; the imported key's secret stays null until the next rotation.

ENHANCEMENTS:

* resource/`barndoor_mcp_server`: new `credential_mode` attribute (`auto`, `managed`, `cimd`, `dcr`, `manual`) names where the server's OAuth client comes from. `cimd` uses Barndoor's OAuth client ID metadata document, and `dcr` has Barndoor register a client with the provider. Requires platform support for credential modes.
  * Changing it to `managed` or `manual`, or from `cimd` to `dcr`, updates the server in place. Changing it to `cimd`, or to `dcr` from any other mode, forces a new server. Changing it to `auto`, or removing it, leaves the server's mode as it is.
  * Combinations the platform would resolve to a different mode are rejected at plan time: a `client_id` with a mode other than `manual`, `manual` without a `client_id`, and a `uses_managed_credentials` that contradicts the mode.
* resource/`barndoor_mcp_server`: new read-only `resolved_credential_mode` reports the mode the server actually uses, including `static_client` and `none`. A mode changed outside Terraform shows there and is not planned back, because switching modes deletes the server's user connections.
* resource/`barndoor_mcp_server`: `uses_managed_credentials` is deprecated in favor of `credential_mode = "managed"`. When it is not configured, its state follows configuration: a server made managed outside Terraform no longer plans a change that would clear the flag.
* data-source/`barndoor_mcp_server`: new read-only `credential_mode`.

## 0.10.0 (2026-10-13)

ENHANCEMENTS:

* resource/`barndoor_llm_model_mapping`: new `kind` attribute (`model` for a 1:1 enablement, `route` for a route target). It is inferred when unset, as the platform infers it, and sent explicitly on create. A route that carries the model's own name is now its own row, separate from the enablement, and is bare-callable by default. Changing `kind` forces a new mapping. Requires platform support for route kinds.
* resource/`barndoor_llm_model_mapping`: an enablement (`kind = "model"`) that sets `bare_alias = true` is rejected at plan time. So is one whose `model_alias` differs from its `upstream_model`, and one whose `model_alias`, `upstream_model` or `bare_alias` changes in place: the platform rejects those updates.
* resource/`barndoor_llm_model_access`: new `scope_ids` and `scope_values` attributes bind one policy to every user, project, API key, agent, role or group it applies to; it applies when any listed entity matches. Previously a policy edited in the Barndoor app with several entities showed up in state as only its first one. Requires platform support for multi-entity model-access scopes.
* resource/`barndoor_llm_model_access`: `scope_id` and `scope_value` are deprecated in favour of `scope_ids` and `scope_values`. They cannot represent a multi-entity binding, and a read shows only the first entity with a warning. Setting both forms of one binding is rejected at plan time.

## 0.9.0 (2026-10-02)

FEATURES:

* **New Resource:** `barndoor_llm_model_route_group` manages a model route group: a named set of route aliases that a `barndoor_llm_model_access` policy can target as one.
  * Each apply replaces the platform's membership with `model_aliases`.
  * Membership is read back, so changes the platform makes on its own show as a diff. It makes two: renaming a route's alias moves the alias's memberships, and deleting a route's last mapping removes the alias from every group.
  * Import is by id (BCP-4681).
* **New Resource:** `barndoor_llm_routing_policy` manages a routing policy: a caller-facing alias that picks one of several model slots per request.
  * The platform's slot, breakpoint and default-slot rules are checked at plan time. One example: leaving `context_breakpoints` unset with other than three slots fails, because the default fits only three.
  * A `/` in the alias is rejected. The platform would accept it, but would read the alias as `provider/model` and never select the policy.
  * Every optional setting has the platform default as its schema default, so removing one resets it.
  * Pair it with `require_routing_policy` on `barndoor_llm_governance_config` (BCP-4682).
* **New Resource:** `barndoor_llm_routing_rule` manages a plain-English rule on a routing policy: a minimum slot (`floor_slot`) and/or banned slots (`deny_slots`).
  * Conflicts the platform reports with other rules appear as warnings and don't fail the apply.
  * `policy_id` cannot change.
  * Import with `<policy_id>/<rule_id>` (BCP-4682).

BUG FIXES:

* resource/`barndoor_llm_model_pricing`: a price change made through Terraform silently removed any long-context tier the rule had, for example one set in the app.
  * The cause: every price change appends a new pricing version, the platform copies nothing from the version it replaces, and the resource never sent the tier.
  * The tier is now managed as `long_context` (see ENHANCEMENTS) and is sent with every version. A tier set in the app now shows as a diff instead of being dropped (BCP-4685).

ENHANCEMENTS:

* resource/`barndoor_llm_model_access`: targets accept `kind = "route_group"` with a `group_id`.
  * The platform does not check that the group exists, so an allowlist whose only target is an empty or deleted group denies every model.
  * Target shapes, meaning missing fields or fields from another kind, now fail at plan time instead of at apply (BCP-4681).
* resource/`barndoor_llm_token_budget`, resource/`barndoor_llm_rate_limit`: four new optional target attributes narrow a rule to some of its scope's traffic. `target_provider_id` (optionally with `target_upstream_model`) narrows to one provider or one of its models. `target_model_alias` narrows to one caller alias. `target_mcp_server_id` narrows to one MCP server's tool traffic.
  * The platform's shape rules are checked at plan time, including how targets combine with `traffic_type`. That check matters for budgets: the budget update runs no shape check, so a contradicting `traffic_type` change failed with an opaque 500.
  * A budget's targets cannot be updated, so changing one replaces the budget.
  * A rate limit's targets change in place, and removing one clears it (BCP-4683).
* resource/`barndoor_llm_token_budget`: new `cost_limit` and `currency` attributes, and `token_limit` is now optional. A budget can cap spend, tokens or both, and at least one is required.
  * `cost_limit` must have at most four decimal places, matching the platform's `DECIMAL(12, 4)` column. A value the column would round now fails at plan time instead of drifting on every plan.
  * Removing either limit clears it in place.
  * Changing `currency` replaces the budget.
  * The resource keeps its name (BCP-4684).
* resource/`barndoor_llm_model_pricing`: new `long_context` attribute. It holds the higher rates a vendor charges once a prompt passes `threshold_prompt_tokens`. A request over the threshold bills all its tokens at those rates (BCP-4685).
* resource/`barndoor_llm_provider`, data-source/`barndoor_llm_provider`: new `catalog_id`, `model_sync_mode`, `request_timeout_secs` and `stream_idle_timeout_secs` attributes.
  * `catalog_id` can only be set on create, and an imported catalog provider keeps it.
  * `model_sync_mode` (`off`, `additive` or `full`) needs a catalog entry, which is checked at plan time.
  * The two timeouts are provider-wide overrides, and removing one clears it (BCP-4685).
* New `change_note` attribute on the connection, provider, model mapping, model access, route group, budget and rate-limit resources. It is a note the platform records with each write and in the audit trail, at most 500 characters.
  * It describes the change Terraform makes, not the object: the platform clears the note on any update that doesn't send one.
  * It is never read back, so a note left by an edit in the app is not drift (BCP-4685).

## 0.8.0 (2026-10-02)

FEATURES:

* **New Resource:** `barndoor_llm_connection` manages an LLM Gateway connection: a named, shareable credential for a model vendor that providers reference with `connection_id`. It is now the only place an upstream secret can live, because the platform stopped accepting keys on providers in v2.40.0 (BCP-3647).
  * `api_key` (API-key auth types) and `credentials` (structured secrets for `aws_static_credentials`, `azure_entra_client_secret` or `google_service_account`) are sensitive and write-only. Terraform keeps the configured value, re-sends it on every update, and reports only `key_last4`.
  * `settings` holds the resource settings, such as a Bedrock `region` and `iam_role_arn`. The platform adds derived keys on write, and those produce no diff. `effective_settings` shows the stored object, including the generated `external_id` an `aws_role` trust policy must require.
  * Changing `base_url` moves every provider that follows the connection's endpoint.
  * Destroying a connection that a provider managed outside this configuration still uses fails with the platform's 409.
  * Import is by id.

BUG FIXES:

* resource/`barndoor_llm_provider`: since platform v2.40.0, creating any provider whose auth type stores a secret has failed, as has any update that re-sent `api_key`. The platform now rejects inline keys and requires `connection_id`, and the resource had no way to supply one. It now takes a `connection_id` (see ENHANCEMENTS), and `api_key` is deprecated.
* resource/`barndoor_llm_provider`, resource/`barndoor_llm_connection`: a `base_url` ending in `/v1` for the OpenAI-compatible families (`openai`, `anthropic`, `groq`, `together`, `mistral`, `cohere`, `xai`, `fireworks`, `perplexity`, `openrouter`, `deepseek`, `custom`) now fails at plan time, with the corrected URL. The platform rejects it because the gateway appends the version itself. The previous documentation example `https://api.openai.com/v1` was one of these URLs.
* resource/`barndoor_llm_governance_config`: every apply, and `terraform destroy`, reset settings the resource did not manage to their platform defaults. The platform's update replaces the whole configuration row, and the resource sent only `require_pricing_for_mappings`. As a result, an organization switched to `default_model_access = "deny"` in the app went back to `allow`, reopening model access to every model, and `require_routing_policy` was turned off. The resource now reads the current configuration and changes only what it manages, and destroy resets only `require_pricing_for_mappings`.
* resource/`barndoor_llm_model_mapping`: `stream_idle_timeout_secs` accepted only 1–120, but the platform allows 1–300 and writes 180 by default. A mapping created with the platform default therefore held a value its own configuration could not express. The validator now matches the platform.
* resource/`barndoor_llm_provider`, resource/`barndoor_llm_connection`: `model_provider` accepts `typesafe` (TypeSafe Jev, a classifier served on `/v1/systemone`; bdai-platform BCP-4530 / #8199). As with the other API-key families, its `base_url` stops at the host (`https://api.typesafe.ai`), because the gateway appends the whole path. `require_routing_policy` exempts `/v1/systemone`, and the attribute's documentation now says so.
* resource/`barndoor_llm_provider`: `model_provider` now accepts `azure_foundry`, which the platform supports, and the `auth_type` documentation lists the real per-provider defaults (`bedrock` → `aws_role`, `vertex` → `google_adc`, `azure_foundry` → `azure_foundry_api_key`).
* resource/`barndoor_mcp_server`: after an in-place update, `attention_tier` and `publish_blockers` were null in state until the next refresh. The registry's update response omits both fields, which it computes only on read, so the resource now re-reads the server after an update, as it already did after create.
* docs: the `barndoor_agent`, `barndoor_policy` and `barndoor_mcp_server_publication` examples used `actions = ["*"]` on rules without a `condition`, which the platform now rejects (bdai-platform BCP-3369). They now enumerate tools, and the `actions` documentation states the rule.

ENHANCEMENTS:

* resource/`barndoor_llm_provider`, data-source/`barndoor_llm_provider`: new `connection_id` attribute, the `barndoor_llm_connection` the provider reads its upstream secret from.
  * The connection supplies the provider's `auth_type`, its resource settings and, when the provider's `base_url` is unset (now optional), its endpoint. Setting `auth_type` or `api_key` together with `connection_id` is a plan-time error.
  * Changing `connection_id` rebinds the provider in place. Removing it forces replacement, because the platform cannot detach a provider from its credential.
  * Providers with a request-scoped OAuth passthrough (`claude_oauth`, `codex_oauth`) still need no connection.
  * `settings` no longer has to be written in the platform's normalized form. While every configured key keeps its value, keys the platform merges in or derives produce no diff.
* resource/`barndoor_llm_governance_config`: new optional `default_model_access` (`allow` or `deny`) and `require_routing_policy` attributes. Each keeps its stored value when unset. Setting `deny` requires an enabled allowlist, and the API rejects it otherwise. Neither is changed by destroy, so removing the resource never loosens model access. Requires platform support for the deny posture (bdai-platform BCP-3887) and routing-policy enforcement (BCP-4037).
* resource/`barndoor_llm_token_budget`, resource/`barndoor_llm_rate_limit`: new optional `member_of_group` attribute, which narrows a broad per-user rule to one IdP group's members. Each member gets their **own** allowance from the single rule, and someone who joins the group picks it up on their next request. That is the opposite of `scope_type = "group"`, which is **one** allowance pooled across the group. Only valid with `scope_type = "user"` and neither `scope_id` nor `scope_value` set. Those shapes are now rejected at plan time instead of at apply. Neither update API accepts the field, so changing or removing it forces replacement. Before this change, a filtered rule could be managed only from the Barndoor app. Requires platform support for `member_of_group` (bdai-platform BCP-3814 / #7195) (BCP-3897).
* resource/`barndoor_llm_model_mapping`: six new optional attributes set the route's passive cooldown policy. That policy decides when the gateway stops sending traffic to a failing route and fails over to the next one. `cooldown_failure_threshold` (0–100, default 10; `0` disables the route's cooldowns) and `cooldown_window_secs` (1–3600, default 60) set when a route cools down. `cooldown_base_secs` (1–3600, default 30; doubled on each failed recovery probe), `cooldown_max_secs` (1–86400, default 300; caps every cooldown), `cooldown_429_default_secs` (1–3600, default 30) and `cooldown_overloaded_secs` (0–3600, default 10; `0` treats a 529 as an ordinary failure) set how long it lasts. Unset attributes take the platform default on create and keep the stored value afterwards. Base, 429 and non-zero 529 cooldowns above `cooldown_max_secs` now fail at plan time. Before this change, replacing a mapping silently reset a policy tuned in the app to the defaults. Requires platform v2.43.0 or later (bdai-platform BCP-2671 / #8119) (BCP-4488).
* resource/`barndoor_llm_provider`, data-source/`barndoor_llm_provider`: new `billing_mode` (`per_token`, the default, or `not_metered`), `billing_reason` (`subscription`, `local`, `external`, `other`) and `billing_note` (200 characters at most) attributes. A `not_metered` provider still reports token usage, but records its token cost as $0. It requires a `billing_reason`, and that rule is now checked at plan time. A reason is also allowed on `per_token`, for a subscription that bills overages per token: the two attributes are independent. The resource leaves these attributes alone unless they are configured, so a configuration that never mentions billing does not disturb billing set in the app. Removing `billing_reason` or `billing_note` from a configuration that set it clears it. Removing `billing_mode` keeps the stored mode. Changing `billing_mode` is not retroactive: usage already recorded keeps its cost. Requires platform support for provider billing attributes (bdai-platform BCP-3876 / #7301) (BCP-3949).

## 0.7.0 (2026-09-21)

ENHANCEMENTS:

* resource/`barndoor_mcp_server`, data-source/`barndoor_mcp_server`: new read-only `attention_tier` attribute — what the server needs from an administrator next, as a single value (`pending_publish`, `connection_error`, `pending_credentials`, `pending_connection`, or `available`). It is computed per read rather than stored, and resolved against the organization's `mcp-server-publishing` feature flag: with that flag off, a server that is otherwise ready but unpublished reads `available` rather than `pending_publish`. Treat it as a reporting signal, not a publish precondition — `publish_blockers` is the attribute to assert on for that. Requires platform support for `attention_tier` on the server response (bdai-platform BCP-3815) (BCP-4012).
* resource/`barndoor_mcp_server`, data-source/`barndoor_mcp_server`: new read-only `publish_blockers` attribute — why a publish would be rejected right now, listed in the order the registry's publish gate evaluates them (`not_operationally_available` and/or `no_active_policy`, the same two preconditions `barndoor_mcp_server_publication` retries on during create). Empty and null mean different things and both round-trip: `[]` is "the gate was evaluated and nothing blocks a publish", while null is "undetermined" — the registry could not evaluate the gate, so null is not evidence that publishing will succeed. Requires platform support for `publish_blockers` on the server response (bdai-platform BCP-3815) (BCP-4012).
* Nightly acceptance coverage now asserts that the registry actually sends both fields on a real server read, on the resource and the data source alike — the unit tests construct the response themselves, so they would stay green if the API dropped either field. `attention_tier` must be present and one of the two tiers a ready, unpublished server can report (`available` with the `mcp-server-publishing` flag off, `pending_publish` with it on); `publish_blockers` is asserted by vocabulary rather than by presence, because null is a legitimate value for it with the flag off and is indistinguishable from an absent key (BCP-4012).

## 0.6.0 (2026-09-21)

FEATURES:

* **New Resource:** `barndoor_mcp_server_publication` — publishes an MCP server, the one-way, admin-initiated step that makes it discoverable to end users. It is a separate resource (not a flag on `barndoor_mcp_server`) because publishing requires an ACTIVE policy, and policies reference the server's id — so the publication is ordered after them by referencing their ids in the optional, ordering-only `policy_ids` attribute (no `depends_on`; editing the list later is an in-place state write, and it imports as null). Creation retries the two precondition rejections (server not operationally available / no ACTIVE policy) for up to two minutes, so a configuration expressing no ordering still converges when the policy lands during the same apply; every other error fails at once. Re-applying is an idempotent no-op; removing the declaration does **not** unpublish (unpublishing does not exist) and never touches the server; import by server id. Requires platform support for the server publish endpoint (bdai-platform BCP-3659 / #6611) (BCP-3734).

ENHANCEMENTS:

* resource/`barndoor_mcp_server`, data-source/`barndoor_mcp_server`: new read-only `published_at` attribute (RFC 3339; null while unpublished), so operators can see and assert whether a server is published. Requires platform support for `published_at` on the server response (bdai-platform BCP-3659 / #6611) (BCP-3734).
* Nightly acceptance coverage now asserts publish-driven discoverability: a server's row in the registry listing carries `published_at` after publishing and not before. It deliberately avoids the `availability_status` filter, whose meaning is switched by an org feature flag and falls back to operational availability — an assertion built on it would be unsound in both directions. The end-user audience-scoped listing cannot be asserted by the provider's machine credential (it has no user record) and is covered by the platform's own e2e suite (BCP-3734).

## 0.5.0 (2026-08-31)

FEATURES:

* **New Resource:** `barndoor_notification_channel` — manages an organization notification channel, the destination Barndoor admin alerts are delivered to. Covers the four organization-wide types: `email` (any deliverable address), `webhook` (an HTTPS endpoint you own, signed with a Standard Webhooks secret), `slack` (a channel in the organization's connected workspace), and `teams` (a Workflows incoming-webhook URL). The `subscriptions` set names the alert types delivered, and is **replaced** rather than merged by the API, so it is the complete desired state. Per-type destination rules are enforced at plan time rather than surfacing as an apply-time 422. The personal channel types (`in_app`, `user_email`) are deliberately not manageable: they are per-user preferences whose owner the API derives from the caller's token, so a Terraform credential could only ever manage its own. Requires platform support for the public notification API (bdai-platform BCP-3758 / #7293).

  A `webhook` channel's signing secret is generated by the platform and revealed **exactly once**, on creation or rotation — it cannot be read back. Following the convention set by `google_service_account_key.private_key` and `azuread_application_password`, `signing_secret` is a computed, sensitive attribute persisted in Terraform state (protect your remote state accordingly) and is never refreshed from the API. Rotation is driven by the `rotate_when_changed` keeper map — and unlike those providers, which must destroy and recreate to rotate, this rotates **in place**: the channel id, subscriptions and delivery configuration are all preserved, because the API exposes a dedicated rotate endpoint. `has_signing_secret` and `has_workflow_url` are refreshed on read and are the reliable signals that a secret exists (BCP-3760).

* resource/`barndoor_log_export`: the `destination` block now supports **Azure Blob Storage** alongside S3, selected with the new `destination.provider` attribute (`s3` — the default — or `azure_blob`). An Azure destination takes the blob service root URL in `endpoint`, the container name in `bucket`, an optional `path_prefix`, and authenticates with the new `account_key` or `sas_token` — sensitive, config-only attributes that the API never returns (and which, like the S3 access keys, are stored in Terraform state); `auth_method` is required for Azure and must be `account_key` or `sas_token` (the `access_keys` default applies to S3 only). The two providers accept disjoint attribute sets, and the mismatches are caught at plan time rather than by an apply-time API error: `region`, `use_ssl`, `use_path_style`, `iam_role_arn`, `access_key_id`, and `secret_access_key` are rejected on an `azure_blob` destination, and `account_key`/`sas_token` on an `s3` one. Existing S3 configurations are unaffected — `provider` defaults to `s3`, and destinations configured before the API had the field read back as `s3`. Requires platform support for Azure destinations, which is gated per organization by a feature flag (bdai-platform BCP-3714 / #7042, #7043).

ENHANCEMENTS:

* data-source/`barndoor_log_export_aws_trust_info`: reading trust info for an export whose destination is Azure Blob Storage now fails with an explanation that the data source only applies to S3 destinations using the `iam_role` auth method, instead of surfacing the API's raw HTTP 400 (BCP-3714).

## 0.4.0 (2026-08-14)

FEATURES:

* **New Resource:** `barndoor_dlp_detection_engine` — manages a Data Protection detection engine (a "Protection Profile" in the platform app): the binding of a detection provider (`provider_type`) to the detection types it scans for, plus an optional provider connection and JSON config. Engines are unique per organization by (`name`, `provider_type`) and every attribute updates in place; deleting an engine that is the only one on an enforcement policy fails with a pointer at the referencing `detection_engine_ids`. Closes the bootstrap gap where `barndoor_dlp_enforcement_policy.detection_engine_ids` could only be filled with UUIDs copied from the app (BCP-3630).
* **New Data Source:** `barndoor_dlp_detection_engine` — looks up an existing detection engine (Protection Profile) by `id` or by `name`, optionally narrowed by `provider_type` (the same name may exist for several provider types — one merged profile in the app); ambiguous names fail loudly with the candidate ids and their provider types (BCP-3630).
* **New Data Source:** `barndoor_llm_provider` — looks up an existing LLM Gateway upstream provider by `id` or `name` (matched case-insensitively, mirroring the API's uniqueness rule), so a provider created in the Barndoor app can be referenced — e.g. to attach model mappings, model-access policies, or pricing rules — without hand-copying its UUID. The provider's credential is never returned by the API and is not part of the data source (BCP-3630).
* **New Data Source:** `barndoor_mcp_server_directory` — looks up an MCP server directory (catalog) entry by `id`, `slug`, or `name`, so `barndoor_mcp_server.mcp_server_directory_id` no longer needs a hand-copied UUID. Neither slugs nor names are unique across the visible catalog (an organization-owned entry may reuse a public connector's slug); ambiguous lookups fail loudly with the candidate ids. Only identification and descriptive metadata is exposed — the entry's OAuth/connection configuration is not. Requires platform support for the public directory endpoints (bdai-platform BCP-3630 / #6794).
* **New Data Source:** `barndoor_agent_directory` — looks up an agent directory entry (the OAuth client definition an agent registration binds to) by `id` or `name`, to feed `barndoor_agent.application_directory_id`. Names carry no uniqueness rule; ambiguous lookups fail loudly with the candidate ids. OAuth client configuration (callbacks, logout URLs) is not exposed, and client secrets are never readable. Requires platform support for the public directory endpoints (bdai-platform BCP-3630 / #6794).

ENHANCEMENTS:

* resource/`barndoor_policy`: rule `actions` entries are now validated at plan time — each must be `*` or a `tools/call:`-prefixed tool name, mirroring the API's format check. Previously a bare tool name passed the plan and failed at apply (BCP-3630).
* provider: transient API failures are now retried with exponential backoff and jitter (up to 4 attempts, honoring `Retry-After`). REST: HTTP 429 retries for every method; 502/503/504 and transport errors retry for idempotent methods (GET/PUT/DELETE), plus dial-phase connection failures for every method. The OAuth token grant retries the same way. gRPC (`barndoor_policy`): `UNAVAILABLE` retries via the channel's retry policy. Previously every request was a single attempt, so a blip mid-apply failed the run (BCP-3630).

NOTES:

* data-source/`barndoor_policy`: the `actions` attribute description now documents the `tools/call:` action format (the resource side was fixed earlier, the data source was missed) (BCP-3630).

* docs/resource/barndoor_connection: documented `terraform import` — the import key is the **server's** UUID or slug (an organization holds at most one tenant-wide connection per server). Previously this was the only resource page without an Import section.
* resource/`barndoor_policy`: the `actions` schema description and the examples now spell out the platform's action format — each entry is `*` or a `tools/call:`-prefixed tool name. The published examples showed bare tool names (e.g. `search`, `create_*`), which the API rejects.
* docs: every configuration under `examples/` is now validated with `terraform validate` in CI (`make validate-examples` runs the same check locally), so invalid example HCL can no longer ship in the published docs. The examples that referenced undeclared variables or resources are now self-contained.

## 0.3.1 (2026-07-15)

BUG FIXES:

* resource/`barndoor_log_export`: `terraform import` now hydrates the `settings` block (`batch_size`, `flush_interval_seconds`, `max_retries`) from the server. Previously import left `settings` null, producing incomplete state and a spurious in-place diff on the next plan.

## 0.3.0 (2026-07-06)

FEATURES:

* **New Resource:** `barndoor_connection` — manages the organization's tenant-wide (service-account-owned) credential connection to an MCP server, for non-OAuth credential providers (`api_key`, `bearer_token`, `basic_auth`, `generic`). Credentials are write-only and any change forces a new connection. OAuth providers are rejected with an explanatory error — their interactive browser consent cannot be performed by a declarative apply. Requires platform support for `as_service` on the connection read endpoint (bdai-platform BCP-3256).
* **New Data Source:** `barndoor_policy` — looks up an existing access policy by `id` or `name` (exact match among non-archived policies) and exposes its full attribute set, including rules.
* **New Data Source:** `barndoor_agent` — looks up an existing AI Agent registration by `id` or display `name`; ambiguous display names fail loudly with the candidate ids.
* **New Data Source:** `barndoor_mcp_server` — looks up an existing MCP server by `id`, `name` (matched case- and whitespace-insensitively, mirroring the API's uniqueness rule), or `slug`. Credential attributes are never part of the data source.
* **New Resource:** `barndoor_dlp_org_config` — manages the organization's singleton Data Protection configuration (`enabled`, `global_dry_run`) over the dlp-service tenant admin REST API. The platform provisions the row per organization, so the resource adopts and configures it; `terraform destroy` resets both settings to the platform defaults (`enabled = true`, `global_dry_run = false`) rather than deleting anything (BCP-3257).
* **New Resource:** `barndoor_dlp_enforcement_policy` — manages a Data Protection enforcement policy: MCP-server or model-provider targeting (with API-side `target_kind` inference), runtime stage, action, priority (API-assigned when unset), dry-run flag, principal scoping, and the detection engines that evaluate the traffic (BCP-3257).
* **New Resource:** `barndoor_dlp_allow_list_entry` — manages one Data Protection allow-list entry (literal or regex pattern, optional detection-type scoping, audit reason). The platform API has no update endpoint and no get-by-id, so every attribute change replaces the entry and reads walk the paginated list (BCP-3257).
* **New Resource:** `barndoor_dlp_custom_detection_type` — manages an organization-defined Data Protection detection type: an ordered list of literal/regex patterns plus default severity and confidence. The platform assigns the type's wire name, exposed as `detection_type` for cross-referencing from allow-list entries (BCP-3257).
* **New Resource:** `barndoor_dlp_field_control_policy` — manages the Data Protection field control policy of one MCP server: per-tool rules (JSON, `jsonencode([...])`) that pass, redact, or block fields of tool output payloads, plus the enabled flag and the server-managed `version` counter. The platform keeps one policy per MCP server and its create endpoint is an upsert, so Create refuses to adopt a pre-existing policy and directs to `terraform import` instead (BCP-3257).
* **New Resource:** `barndoor_llm_provider` — manages an LLM Gateway upstream provider: model-provider family, base URL, auth type, provider settings, the enabled toggle, and the health-check routing gate. The `api_key` credential is write-only (stored in the platform secret store, never echoed); changing it rotates the credential in place. Shared connections and structured non-API-key credentials are out of scope for now (BCP-3259).
* **New Resource:** `barndoor_llm_model_mapping` — manages an LLM Gateway model route from a caller-facing alias to an upstream model on a provider, with failover `priority`, 429 retry policy, bare-name resolution, and per-route timeouts. Priorities are written through the per-mapping update endpoint; the platform's bulk reorder endpoint is not used (BCP-3259).
* **New Resource:** `barndoor_llm_model_access` — manages an LLM Gateway model-access policy: an allowlist/denylist of targets (model aliases, upstream models, providers, or provider+model pairs) applied to an identity scope and traffic lane (BCP-3259).
* **New Resource:** `barndoor_llm_rate_limit` — manages an LLM Gateway rate-limit policy: per-minute request and/or token ceilings on an identity scope. Removing a metric from configuration clears it on the platform (the update API's explicit-null semantics) (BCP-3259).
* **New Resource:** `barndoor_llm_token_budget` — manages an LLM Gateway token budget: a daily/weekly/monthly token ceiling on an identity scope, with alert thresholds and a block/throttle/warn exhaustion action. Scope attributes are immutable and force replacement; cost limits and route-target dimensions are out of scope for now (BCP-3259).
* **New Resource:** `barndoor_idp` — manages the organization's **singleton** enterprise SSO connection over the identity-service public REST API: OIDC IdP federation (issuer, endpoints, write-only client credentials, scopes, SSO email domain) plus the optional IdP-group-to-admin-role mapping (`admin_group`). Create refuses to adopt a pre-existing connection (the API answers 409) and directs to `terraform import`; every attribute updates in place — nothing recreates the connection. SSO enforcement, break-glass accounts, OIDC discovery, and SCIM stay portal-only. Requires platform support for the public IdP surface (bdai-platform BCP-3260 / #5440) (BCP-3261).
* **New Data Source:** `barndoor_idp_settings` — reads the organization's IdP flags (`idp_role_binding_only`, `enforce_sso`, and the break-glass account), which are read-only on the public API surface (BCP-3261).
* **New Resource:** `barndoor_llm_governance_config` — manages the organization's singleton LLM Gateway governance configuration (`require_pricing_for_mappings`). The resource adopts and configures the singleton; `terraform destroy` resets it to the platform defaults rather than deleting anything (BCP-3259).
* **New Resource:** `barndoor_llm_model_pricing` — manages an LLM Gateway model pricing rule over the platform's append-only **versioned** pricing store: the resource owns a rule's current pricing intent identified by `(model_provider, model_pattern)`, updates append new versions (`id` follows the current version row), a future-dated `effective_from` schedules the change (edited in place while still pending), and `terraform destroy` archives the rule (restorable tombstone, full history preserved). Rules default to `sync_mode = "pinned"` so the platform's default-pricing syncs never override Terraform. Imports go by logical identity (`model_provider|model_pattern`). The org-bulk `import-defaults`/`sync-defaults` endpoints are intentionally not bound (BCP-3259).

## 0.2.0 (2026-07-02)

BREAKING CHANGES:

* provider: `base_url` is now the Barndoor platform **host root** (e.g. `https://platform.barndoor.ai`) instead of the system-management public API URL; the provider appends each service's API prefix itself. Configuration fails with an explicit migration error when `base_url` still carries a path. Migration: drop the `/api/system-management/public/v1` suffix from `base_url` / `BARNDOOR_BASE_URL`.

FEATURES:

* **New Resource:** `barndoor_policy` — manages an MCP-server access policy over the `barndoor.policy.v2` gRPC contract: AI Agent bindings, tags, lifecycle status (`DRAFT`/`ACTIVE`/`INACTIVE`), and rules with effects, actions, roles, and JSON condition trees. `terraform destroy` archives the policy (the platform's terminal lifecycle state).
* **New Resource:** `barndoor_mcp_server` — manages an MCP server instance over the registry public REST API: the directory entry it instantiates, tenant OAuth or pre-populated credentials (write-only), and scope overrides. `terraform destroy` soft-deletes the server (the platform tears down its connections and stored credentials).
* **New Resource:** `barndoor_agent` — manages an AI Agent registration over the registry public REST API: binds an agent directory entry to the organization (attaching its machine-to-machine service account) and manages the per-agent `write_confirmations_required` / `llm_gateway_enabled` toggles. `terraform destroy` unregisters the agent; the platform archives dependent policies.

ENHANCEMENTS:

* provider: gRPC transport — the provider now maintains a lazily-created, shared gRPC channel to the platform host (TLS with system roots on port 443 unless `base_url` carries an explicit port) with per-RPC bearer-token credentials minted from the same `client_credentials` grant used for REST.

BUG FIXES:

* data-source/barndoor_log_export_aws_trust_info: the published example used HCL block syntax (`destination { … }`) for the `destination` attribute of `barndoor_log_export`, which is a nested attribute and requires assignment syntax (`destination = { … }`); copying the example produced invalid configuration. The acceptance-test HCL had the same bug.

## 0.1.0 (2026-07-01)

FEATURES:

* **New Resource:** `barndoor_log_export` — manages an organization's audit-log export: the customer-owned S3-compatible destination, delivery settings, and whether streaming is enabled.
* **New Data Source:** `barndoor_log_export_aws_trust_info` — reads Barndoor's AWS principal ARN and the per-destination external ID so a customer can build the `aws_iam_role` trust policy for the export's `iam_role` auth method in one `terraform apply`.

ENHANCEMENTS:

* provider: API error diagnostics now bound the response body shown in `terraform plan`/`apply` output and, when the body is a JSON object, surface its `message`/`error`/`detail` field instead of dumping the whole object. The full response body is logged at `DEBUG` level for troubleshooting.

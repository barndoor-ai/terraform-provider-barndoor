// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// channelsPath is the collection endpoint; byID builds the per-channel paths.
var channelsPath = notificationAPIPrefix + "/channels"

func channelIDPath(id, suffix string) string {
	return fmt.Sprintf("%s/%s%s", channelsPath, id, suffix)
}

// buildChannelWriteRequest maps the plan to the upsert body, emitting only the
// destination fields that belong to the channel's type.
func buildChannelWriteRequest(plan *notificationChannelResourceModel, withID bool) *notificationChannelWriteRequest {
	body := &notificationChannelWriteRequest{
		Type:          plan.Type.ValueString(),
		Enabled:       plan.Enabled.ValueBool(),
		Subscriptions: []notificationSubscriptionBody{},
	}
	if withID {
		if id, ok := knownString(plan.ID); ok {
			body.ID = &id
		}
	}
	if v, ok := knownString(plan.EmailAddress); ok {
		body.EmailAddress = &v
	}
	if v, ok := knownString(plan.URL); ok {
		body.URL = &v
	}
	if v, ok := knownString(plan.Label); ok {
		body.Label = &v
	}
	if v, ok := knownString(plan.SlackChannelID); ok {
		body.SlackChannelID = &v
	}
	if v, ok := knownString(plan.TeamsWorkflowURL); ok {
		body.TeamsWorkflowURL = &v
	}
	for _, s := range sortedSubscriptions(plan.Subscriptions) {
		body.Subscriptions = append(body.Subscriptions, notificationSubscriptionBody{AlertType: s})
	}
	return body
}

// applyChannelResponse projects an API response onto state.
//
// Two attributes deliberately do NOT come from the response, because the API
// cannot return them:
//
//   - signing_secret: revealed exactly once. `revealed` carries a fresh value
//     when this response IS the reveal (create, or rotate); otherwise the prior
//     state value is preserved verbatim. Nulling it here would produce a
//     permanent diff on every plan, and refreshing it is impossible.
//   - teams_workflow_url: write-only, so state follows configuration.
func applyChannelResponse(
	ch *notificationChannelResponse,
	prior *notificationChannelResourceModel,
	revealed *string,
) *notificationChannelResourceModel {
	subs := make([]string, 0, len(ch.Subscriptions))
	for _, s := range ch.Subscriptions {
		subs = append(subs, s.AlertType)
	}
	subsValue := types.SetNull(types.StringType)
	// An absent config set and an empty server set are both "delivers nothing";
	// echoing an empty set where the config said nothing would be perpetual drift.
	if len(subs) > 0 || (!prior.Subscriptions.IsNull() && !prior.Subscriptions.IsUnknown()) {
		set, _ := types.SetValueFrom(context.Background(), types.StringType, subs)
		subsValue = set
	}

	secret := nullIfUnknownString(prior.SigningSecret)
	if revealed != nil && *revealed != "" {
		secret = types.StringValue(*revealed)
	}

	return &notificationChannelResourceModel{
		ID:             types.StringValue(ch.ID),
		Type:           types.StringValue(ch.Type),
		Enabled:        types.BoolValue(ch.Enabled),
		EmailAddress:   optionalStringFromPtr(ch.EmailAddress, prior.EmailAddress),
		URL:            optionalStringFromPtr(ch.URL, prior.URL),
		Label:          optionalStringFromPtr(ch.Label, prior.Label),
		SlackChannelID: optionalStringFromPtr(ch.SlackChannelID, prior.SlackChannelID),

		// Write-only: state follows configuration.
		TeamsWorkflowURL: nullIfUnknownString(prior.TeamsWorkflowURL),

		Subscriptions:     subsValue,
		RotateWhenChanged: prior.RotateWhenChanged,
		SigningSecret:     secret,
		HasSigningSecret:  types.BoolValue(ch.HasSigningSecret),
		HasWorkflowURL:    types.BoolValue(ch.HasWorkflowURL),
		CreatedAt:         types.StringValue(ch.CreatedAt),
		UpdatedAt:         types.StringValue(ch.UpdatedAt),
	}
}

func addChannelAPIError(diags *diag.Diagnostics, action string, err error) {
	diags.AddError(fmt.Sprintf("Unable to %s", action), err.Error())
}

// findChannelByID lists the org's channels and returns the one with id.
// The API has no GET-by-id, so read is a filtered list.
func (r *notificationChannelResource) findChannelByID(
	ctx context.Context, id string, diags *diag.Diagnostics,
) (*notificationChannelResponse, bool) {
	var list notificationChannelListResponse
	if err := doJSON(ctx, r.client, http.MethodGet, channelsPath, nil, &list); err != nil {
		addChannelAPIError(diags, "read notification channels", err)
		return nil, false
	}
	for i := range list.Data {
		if list.Data[i].ID == id {
			return &list.Data[i], true
		}
	}
	return nil, false
}

// creationClockSkew is how far a channel's created_at may predate the create
// response before it counts as an existing channel, allowing for a difference
// between the clocks involved.
const creationClockSkew = 5 * time.Minute

// channelCreatedBeforeRequest reports whether createdAt is clearly earlier
// than requestTime, i.e. the create returned a channel that already existed.
// A timestamp without an offset, or one that doesn't parse, reports false.
func channelCreatedBeforeRequest(createdAt string, requestTime time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return false
	}
	return t.Before(requestTime.Add(-creationClockSkew))
}

// responseTime is the platform's clock at the time of a response, from its
// Date header, so comparing it with a created_at doesn't depend on this
// machine's clock. It falls back to fallback when the header is missing.
func responseTime(h http.Header, fallback time.Time) time.Time {
	if t, err := http.ParseTime(h.Get("Date")); err == nil {
		return t
	}
	return fallback
}

// teamsTakeoverWarning returns a warning when a teams create returned a
// channel created well before the response: the platform matched the
// workflow URL to an existing channel. A teams channel can't be checked before
// the create, because the API never returns its workflow URL.
func teamsTakeoverWarning(ch *notificationChannelResponse, responseAt time.Time) (diag.Diagnostic, bool) {
	if ch.Type != channelTypeTeams || !channelCreatedBeforeRequest(ch.CreatedAt, responseAt) {
		return nil, false
	}
	return diag.NewWarningDiagnostic(
		"Took over an existing notification channel",
		fmt.Sprintf("A teams channel with this teams_workflow_url already existed (id %s, created %s), and "+
			"the platform returned it instead of creating a new one. Terraform now manages it: this apply "+
			"set its label, enabled flag and subscriptions, and destroying this resource deletes it. If it "+
			"shouldn't be managed here, run `terraform state rm <address>` and use a different workflow URL.",
			ch.ID, ch.CreatedAt),
	), true
}

// plannedDestination is the attribute a create is deduplicated on, or null for
// teams, whose workflow URL the API never returns and so can't be matched.
func plannedDestination(plan *notificationChannelResourceModel) types.String {
	switch plan.Type.ValueString() {
	case channelTypeEmail:
		return plan.EmailAddress
	case channelTypeWebhook:
		return plan.URL
	case channelTypeSlack:
		return plan.SlackChannelID
	}
	return types.StringNull()
}

func responseDestination(ch *notificationChannelResponse) *string {
	switch ch.Type {
	case channelTypeEmail:
		return ch.EmailAddress
	case channelTypeWebhook:
		return ch.URL
	case channelTypeSlack:
		return ch.SlackChannelID
	}
	return nil
}

// roleMailboxes are the RFC 2142 mailbox names whose case the API ignores: it
// stores an address with one of these local parts lowercased.
var roleMailboxes = map[string]bool{
	"info": true, "marketing": true, "sales": true, "support": true,
	"abuse": true, "noc": true, "security": true,
	"postmaster": true, "hostmaster": true, "usenet": true, "news": true,
	"webmaster": true, "www": true, "uucp": true, "ftp": true,
}

// normalizeEmailForMatch approximates how the API normalizes an email address
// before matching it: surrounding whitespace and a `Name <...>` wrapper are
// dropped, the domain is lowercased, a role mailbox's local part is lowercased,
// and any other local part keeps its case.
func normalizeEmailForMatch(addr string) string {
	addr = strings.TrimFunc(addr, unicode.IsSpace)
	if strings.HasSuffix(addr, ">") {
		if i := strings.LastIndexByte(addr, '<'); i >= 0 {
			addr = strings.TrimFunc(addr[i+1:len(addr)-1], unicode.IsSpace)
		}
	}
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return addr
	}
	local, domain := addr[:at], strings.ToLower(addr[at+1:])
	if roleMailboxes[strings.ToLower(local)] {
		local = strings.ToLower(local)
	}
	return local + "@" + domain
}

// sameChannelDestination reports whether the API treats two destinations of
// chType as the same channel. Email addresses are compared after
// normalizeEmailForMatch; URLs and Slack channel ids exactly, as the API does.
func sameChannelDestination(chType, a, b string) bool {
	if chType != channelTypeEmail {
		return a == b
	}
	return normalizeEmailForMatch(a) == normalizeEmailForMatch(b)
}

// findChannelByDestination returns the channel that a create of plan would be
// matched to, if one exists. Teams channels are never found (see
// plannedDestination).
func (r *notificationChannelResource) findChannelByDestination(
	ctx context.Context, plan *notificationChannelResourceModel, diags *diag.Diagnostics,
) (*notificationChannelResponse, bool) {
	want, ok := knownString(plannedDestination(plan))
	if !ok {
		return nil, false
	}
	chType := plan.Type.ValueString()
	var list notificationChannelListResponse
	if err := doJSON(ctx, r.client, http.MethodGet, channelsPath, nil, &list); err != nil {
		addChannelAPIError(diags, "read notification channels", err)
		return nil, false
	}
	for i := range list.Data {
		ch := &list.Data[i]
		if ch.Type != chType {
			continue
		}
		if got := responseDestination(ch); got != nil && sameChannelDestination(chType, want, *got) {
			return ch, true
		}
	}
	return nil, false
}

func importInstructions(id string) string {
	return fmt.Sprintf("To manage it with Terraform, import it:\n\n  terraform import <address> %s", id)
}

func (r *notificationChannelResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}
	var plan notificationChannelResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The API answers a create whose destination already has a channel with
	// that channel, after overwriting its enabled flag, label and
	// subscriptions. Check first, so nothing is changed and Terraform doesn't
	// take over (and later delete) a channel it didn't create.
	if existing, found := r.findChannelByDestination(ctx, &plan, &resp.Diagnostics); found {
		resp.Diagnostics.AddError(
			"Notification channel already exists",
			fmt.Sprintf("An existing %s channel already has this destination (id %s). Creating it again "+
				"would take over that channel and replace its settings, so nothing was changed.\n\n%s\n\n"+
				"Or use a different destination, or delete the existing channel first. If this resource "+
				"was renamed or moved in this configuration, add a `moved` block, or run apply again once "+
				"the old resource is destroyed.",
				existing.Type, existing.ID, importInstructions(existing.ID)),
		)
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}

	var ch notificationChannelResponse
	headers, err := doJSONWithHeaders(ctx, r.client, http.MethodPut, channelsPath,
		buildChannelWriteRequest(&plan, false), &ch)
	if err != nil {
		addChannelAPIError(&resp.Diagnostics, "create the notification channel", err)
		return
	}
	if ch.ID == "" {
		resp.Diagnostics.AddError("Malformed notification API response", "Create returned no channel id.")
		return
	}

	// A webhook channel created between the check above and this request is
	// still matched, and comes back with no signing_secret. Refuse it rather
	// than take it over without the secret the user may rely on.
	if ch.Type == channelTypeWebhook && ch.SigningSecret == nil {
		resp.Diagnostics.AddError(
			"Notification channel already exists",
			fmt.Sprintf("A webhook channel with this URL already exists (id %s). It was created while this "+
				"apply ran, and the platform returned it instead of creating a new one, without a signing "+
				"secret. Its enabled flag and subscriptions are now set from this configuration.\n\n%s",
				ch.ID, importInstructions(ch.ID)),
		)
		return
	}

	if warning, ok := teamsTakeoverWarning(&ch, responseTime(headers, time.Now())); ok {
		resp.Diagnostics.Append(warning)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, applyChannelResponse(&ch, &plan, ch.SigningSecret))...)
}

func (r *notificationChannelResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}
	var state notificationChannelResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ch, found := r.findChannelByID(ctx, state.ID.ValueString(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !found {
		// Deleted out-of-band.
		resp.State.RemoveResource(ctx)
		return
	}

	// revealed is nil: a read is never the one-time reveal, so the prior
	// signing_secret is preserved.
	resp.Diagnostics.Append(resp.State.Set(ctx, applyChannelResponse(ch, &state, nil))...)
}

func (r *notificationChannelResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}
	var plan, state notificationChannelResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Carry the server-assigned id from state; it is not in the plan when the
	// practitioner never set it.
	plan.ID = state.ID

	var ch notificationChannelResponse
	if err := doJSON(ctx, r.client, http.MethodPut, channelsPath,
		buildChannelWriteRequest(&plan, true), &ch); err != nil {
		addChannelAPIError(&resp.Diagnostics, "update the notification channel", err)
		return
	}

	// Rotate in place when the keeper map changed. Done AFTER the upsert so a
	// failed upsert does not burn a secret, and so the rotated value is the one
	// written to state.
	revealed := ch.SigningSecret
	if rotationTriggered(&plan, &state) {
		var rotated notificationWebhookSecretResponse
		if err := doJSON(ctx, r.client, http.MethodPost,
			channelIDPath(ch.ID, "/regenerate-secret"), nil, &rotated); err != nil {
			addChannelAPIError(&resp.Diagnostics, "rotate the webhook signing secret", err)
			// The upsert already landed; persist it so the next apply retries
			// only the rotation rather than re-applying everything.
			resp.Diagnostics.Append(resp.State.Set(ctx, applyChannelResponse(&ch, &state, revealed))...)
			return
		}
		revealed = &rotated.SigningSecret
	}

	// prior = state, so signing_secret falls back to the stored value when this
	// update was not a reveal.
	next := applyChannelResponse(&ch, &state, revealed)
	next.RotateWhenChanged = plan.RotateWhenChanged
	next.TeamsWorkflowURL = nullIfUnknownString(plan.TeamsWorkflowURL)
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *notificationChannelResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.requireClient(&resp.Diagnostics) {
		return
	}
	var state notificationChannelResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := doJSON(ctx, r.client, http.MethodDelete, channelIDPath(state.ID.ValueString(), ""), nil, nil)
	if err != nil && !isNotFound(err) {
		addChannelAPIError(&resp.Diagnostics, "delete the notification channel", err)
	}
}

// ImportState adopts an existing channel by id.
//
// signing_secret cannot be recovered on import — the platform reveals it once
// and this resource was not the recipient — so it stays null until the next
// rotation. has_signing_secret still reports whether one exists.
func (r *notificationChannelResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

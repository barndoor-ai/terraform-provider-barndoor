// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- in-process fake notification-service ------------------------------------
//
// fakeChannelServer emulates the notification-service public channel surface
// (`/api/notification/public/v1/channels` plus `/{id}` and
// `/{id}/regenerate-secret`) faithfully enough to drive real plan/apply cycles
// through the terraform-plugin-testing harness.
//
// It exists for the things the pure mapping tests structurally cannot prove:
//
//   - that a full plan → apply → re-plan cycle is CLEAN. "Provider produced
//     inconsistent result after apply" is raised by Terraform core when the
//     applied value differs from the planned one, and only a real apply driven
//     by real Terraform can catch it. `signing_secret` is the hazard: it is
//     Computed, never refreshable, and ModifyPlan pins it from state — exactly
//     the shape that produces that error when it is subtly wrong.
//   - that a rotation is an in-place UPDATE (not a replacement) AND changes the
//     secret in state.
//   - that a non-rotating update leaves the secret untouched with no diff.
//
// Behaviours modelled from the BCP-3758 contract, chosen as the ones the
// provider can get wrong:
//
//   - the write path is an idempotent UPSERT on natural identity (email by
//     address, webhook by url, slack by channel id, teams by workflow URL), so
//     a create against an existing destination returns the existing channel,
//     with its enabled flag, label and subscriptions overwritten, and NO
//     signing_secret;
//   - an upsert that carries an id edits that channel, but only its enabled,
//     label, Teams URL and subscriptions: email_address, url and
//     slack_channel_id are ignored, so the response echoes the old value;
//   - signing_secret is revealed exactly once, on the create that generated it
//     and on regenerate-secret — never on a list read;
//   - subscriptions are REPLACED, not merged;
//   - a field that does not belong to the channel's type is a 422 (checked on
//     key presence in the request body, which is what makes a stray serialized
//     field fail here exactly as in production);
//   - DELETE answers 204 with no body.
type fakeChannelServer struct {
	mu       sync.Mutex
	channels map[string]*notificationChannelResponse
	nextID   int
	secretN  int

	// putBodies records every upsert body so a test can assert what actually
	// went over the wire.
	putBodies []map[string]json.RawMessage
	// rotateCalls counts regenerate-secret calls, so a test can prove a
	// rotation happened (or did not).
	rotateCalls int

	// teamsURLs holds each teams channel's workflow URL. The API never returns
	// it, but dedups a create on it.
	teamsURLs map[string]string
	// hiddenFromList leaves channels out of list responses, so a test can make
	// a channel appear between the provider's list and its create.
	hiddenFromList map[string]bool
}

const fakeChannelOrgID = "11111111-1111-1111-1111-111111111111"

func newFakeChannelServer() *fakeChannelServer {
	return &fakeChannelServer{
		channels:       map[string]*notificationChannelResponse{},
		teamsURLs:      map[string]string{},
		hiddenFromList: map[string]bool{},
	}
}

func setupChannelTest(t *testing.T) *fakeChannelServer {
	t.Helper()

	fake := newFakeChannelServer()
	srv := httptest.NewServer(fake.handler())
	t.Cleanup(srv.Close)

	t.Setenv("BARNDOOR_BASE_URL", srv.URL)
	t.Setenv("BARNDOOR_TOKEN_URL", srv.URL+"/token")
	t.Setenv("BARNDOOR_CLIENT_ID", "test-client")
	t.Setenv("BARNDOOR_CLIENT_SECRET", "test-secret")
	t.Setenv("BARNDOOR_ORGANIZATION_ID", fakeChannelOrgID)

	return fake
}

// permittedChannelFields mirrors the API's polymorphic identity rules. Keyed on
// PRESENCE in the request body, so a stray serialized field is a 422 here just
// as it is in production.
var permittedChannelFields = map[string]map[string]bool{
	channelTypeEmail:   {"email_address": true},
	channelTypeWebhook: {"url": true},
	channelTypeSlack:   {"slack_channel_id": true, "label": true},
	channelTypeTeams:   {"label": true, "teams_workflow_url": true},
}

var allChannelDestinationFields = []string{
	"email_address", "url", "label", "slack_channel_id", "teams_workflow_url",
}

func (f *fakeChannelServer) nextSecret() string {
	f.secretN++
	return fmt.Sprintf("whsec_fake%d", f.secretN)
}

// naturalIdentity returns the dedup key for a channel type, mirroring the API.
func naturalIdentity(chType string, body map[string]json.RawMessage) string {
	field := map[string]string{
		channelTypeEmail:   "email_address",
		channelTypeWebhook: "url",
		channelTypeSlack:   "slack_channel_id",
		channelTypeTeams:   "teams_workflow_url",
	}[chType]
	if field == "" {
		return ""
	}
	// Decode rather than compare raw JSON: the encoder escapes characters
	// such as & in URLs.
	var key string
	_ = json.Unmarshal(body[field], &key)
	return chType + "|" + key
}

func (f *fakeChannelServer) handler() http.HandlerFunc {
	base := "/" + notificationAPIPrefix + "/channels"

	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			writeToken(w)
			return
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		rest := strings.TrimPrefix(r.URL.Path, base)

		switch {
		case rest == "" && r.Method == http.MethodPut:
			f.upsert(w, r)
		case rest == "" && r.Method == http.MethodGet:
			f.list(w)
		case strings.HasSuffix(rest, "/regenerate-secret") && r.Method == http.MethodPost:
			id := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/regenerate-secret")
			f.rotate(w, id)
		case rest != "" && r.Method == http.MethodDelete:
			f.remove(w, strings.TrimPrefix(rest, "/"))
		default:
			http.NotFound(w, r)
		}
	}
}

func (f *fakeChannelServer) upsert(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	f.putBodies = append(f.putBodies, body)

	var chType string
	_ = json.Unmarshal(body["type"], &chType)
	permitted, ok := permittedChannelFields[chType]
	if !ok {
		http.Error(w, fmt.Sprintf("unsupported channel type %q", chType), http.StatusUnprocessableEntity)
		return
	}
	// Reject a field that does not belong to this type, by presence.
	for _, field := range allChannelDestinationFields {
		if _, present := body[field]; present && !permitted[field] {
			http.Error(w, fmt.Sprintf("%s channel takes no %s", chType, field), http.StatusUnprocessableEntity)
			return
		}
	}
	if _, present := body["subscriptions"]; !present {
		http.Error(w, "subscriptions must be sent explicitly", http.StatusUnprocessableEntity)
		return
	}

	var enabled bool
	_ = json.Unmarshal(body["enabled"], &enabled)

	var subs []notificationSubscriptionBody
	_ = json.Unmarshal(body["subscriptions"], &subs)

	// Edit-by-id when an id is supplied; 404 when unknown.
	if raw, present := body["id"]; present {
		var id string
		_ = json.Unmarshal(raw, &id)
		ch, found := f.channels[id]
		if !found {
			http.Error(w, "channel not found", http.StatusNotFound)
			return
		}
		ch.Enabled = enabled
		ch.Subscriptions = subs
		// Like the API, an edit by id changes only enabled, label, the Teams
		// URL and subscriptions. email_address, url and slack_channel_id are
		// accepted but ignored, so the response still carries the old value.
		applyEditableFields(ch, body)
		if raw, present := body["teams_workflow_url"]; present && ch.Type == channelTypeTeams {
			var v string
			_ = json.Unmarshal(raw, &v)
			f.teamsURLs[ch.ID] = v
		}
		// An edit is never a reveal.
		f.writeChannel(w, ch, nil)
		return
	}

	// Create-or-dedup on natural identity.
	if key := naturalIdentity(chType, body); key != "" {
		for _, ch := range f.channels {
			if f.naturalIdentityOf(ch) == key {
				// Like the API, the matched channel takes the request's
				// enabled flag, label and subscriptions.
				ch.Enabled = enabled
				ch.Subscriptions = subs
				ch.Label = nil
				if raw, present := body["label"]; present {
					var v string
					_ = json.Unmarshal(raw, &v)
					ch.Label = &v
				}
				// Dedup path: existing channel, NO secret reveal.
				f.writeChannel(w, ch, nil)
				return
			}
		}
	}

	f.nextID++
	now := time.Now().UTC().Format(time.RFC3339Nano)
	ch := &notificationChannelResponse{
		ID:            fmt.Sprintf("chan-%d", f.nextID),
		Type:          chType,
		Enabled:       enabled,
		Subscriptions: subs,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	applyDestinationFields(ch, body)
	f.channels[ch.ID] = ch

	var revealed *string
	if chType == channelTypeWebhook {
		s := f.nextSecret()
		ch.HasSigningSecret = true
		revealed = &s
	}
	if chType == channelTypeTeams {
		if raw, present := body["teams_workflow_url"]; present {
			var v string
			_ = json.Unmarshal(raw, &v)
			f.teamsURLs[ch.ID] = v
			ch.HasWorkflowURL = true
		}
	}
	f.writeChannel(w, ch, revealed)
}

func applyDestinationFields(ch *notificationChannelResponse, body map[string]json.RawMessage) {
	assign := func(field string, dst **string) {
		raw, present := body[field]
		if !present {
			return
		}
		var v string
		_ = json.Unmarshal(raw, &v)
		*dst = &v
	}
	assign("email_address", &ch.EmailAddress)
	assign("url", &ch.URL)
	assign("label", &ch.Label)
	assign("slack_channel_id", &ch.SlackChannelID)
}

// applyEditableFields applies the fields an edit by id can change: label, and
// a new Teams URL (stored as a secret, so only has_workflow_url shows it). The
// API sets label from the body even when absent, which only happens for types
// that have no label.
func applyEditableFields(ch *notificationChannelResponse, body map[string]json.RawMessage) {
	ch.Label = nil
	if raw, present := body["label"]; present {
		var v string
		_ = json.Unmarshal(raw, &v)
		ch.Label = &v
	}
	if _, present := body["teams_workflow_url"]; present && ch.Type == channelTypeTeams {
		ch.HasWorkflowURL = true
	}
}

func (f *fakeChannelServer) naturalIdentityOf(ch *notificationChannelResponse) string {
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	switch ch.Type {
	case channelTypeEmail:
		return ch.Type + "|" + deref(ch.EmailAddress)
	case channelTypeWebhook:
		return ch.Type + "|" + deref(ch.URL)
	case channelTypeSlack:
		return ch.Type + "|" + deref(ch.SlackChannelID)
	case channelTypeTeams:
		if u, ok := f.teamsURLs[ch.ID]; ok {
			return ch.Type + "|" + deref(&u)
		}
	}
	return ""
}

// writeChannel serializes a channel, including signing_secret ONLY when this
// response is the one-time reveal.
func (f *fakeChannelServer) writeChannel(w http.ResponseWriter, ch *notificationChannelResponse, revealed *string) {
	out := *ch
	out.SigningSecret = revealed
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(&out)
}

func (f *fakeChannelServer) list(w http.ResponseWriter) {
	resp := notificationChannelListResponse{Data: make([]notificationChannelResponse, 0, len(f.channels))}
	for id, ch := range f.channels {
		if f.hiddenFromList[id] {
			continue
		}
		out := *ch
		// A list read is NEVER the reveal.
		out.SigningSecret = nil
		resp.Data = append(resp.Data, out)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(&resp)
}

func (f *fakeChannelServer) rotate(w http.ResponseWriter, id string) {
	ch, found := f.channels[id]
	if !found {
		http.Error(w, "channel not found", http.StatusNotFound)
		return
	}
	if ch.Type != channelTypeWebhook {
		http.Error(w, "only webhook channels have a signing secret", http.StatusUnprocessableEntity)
		return
	}
	f.rotateCalls++
	secret := f.nextSecret()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(notificationWebhookSecretResponse{SigningSecret: secret})
}

func (f *fakeChannelServer) remove(w http.ResponseWriter, id string) {
	if _, found := f.channels[id]; !found {
		http.Error(w, "channel not found", http.StatusNotFound)
		return
	}
	delete(f.channels, id)
	// 204 with no body, matching the API.
	w.WriteHeader(http.StatusNoContent)
}

// lastPutBody returns the most recent upsert body, for wire-level assertions.
func (f *fakeChannelServer) lastPutBody(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.putBodies) == 0 {
		t.Fatal("no upsert body recorded")
	}
	return f.putBodies[len(f.putBodies)-1]
}

func (f *fakeChannelServer) rotations() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rotateCalls
}

// putCount returns how many upsert requests the fake has received.
func (f *fakeChannelServer) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.putBodies)
}

// snapshot returns a copy of a stored channel, or nil when it does not exist.
func (f *fakeChannelServer) snapshot(id string) *notificationChannelResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.channels[id]
	if !ok {
		return nil
	}
	out := *ch
	out.Subscriptions = append([]notificationSubscriptionBody(nil), ch.Subscriptions...)
	return &out
}

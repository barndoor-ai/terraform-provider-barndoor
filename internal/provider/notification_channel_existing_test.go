// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// existingChannelID is the id of a channel seeded as if created outside
// Terraform, e.g. in the Barndoor app.
const existingChannelID = "chan-existing"

func seedExistingChannel(f *fakeChannelServer, ch notificationChannelResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch.ID = existingChannelID
	ch.CreatedAt = "2026-01-01T00:00:00Z"
	ch.UpdatedAt = "2026-01-01T00:00:00Z"
	f.channels[ch.ID] = &ch
}

// assertChannelUnchanged fails unless the stored channel still equals want.
func assertChannelUnchanged(t *testing.T, f *fakeChannelServer, want *notificationChannelResponse) {
	t.Helper()
	got := f.snapshot(existingChannelID)
	if got == nil {
		t.Fatalf("channel %s no longer exists", existingChannelID)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("existing channel was modified:\n got  %+v\n want %+v", got, want)
	}
}

// Creating a channel whose destination already exists must fail before
// anything is sent to the create endpoint. The API would otherwise return the
// existing channel, overwrite its enabled flag, label and subscriptions with
// this configuration, and Terraform would take it over (so a later destroy
// would delete a channel it never created).
func TestNotificationChannelResource_existingDestinationRefusedBeforeCreate(t *testing.T) {
	subs := []notificationSubscriptionBody{{AlertType: "policy_changed"}, {AlertType: "break_glass_used"}}

	cases := []struct {
		name     string
		existing notificationChannelResponse
		config   string
	}{
		{
			name: "email",
			existing: notificationChannelResponse{
				Type: channelTypeEmail, Enabled: false, EmailAddress: strPtr("ops@example.com"), Subscriptions: subs,
			},
			config: `
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = "ops@example.com"
  subscriptions = ["connection_broken"]
}
`,
		},
		{
			// The API lowercases an address's domain, so a different domain
			// case is the same destination.
			name: "email with a differently cased domain",
			existing: notificationChannelResponse{
				Type: channelTypeEmail, Enabled: false, EmailAddress: strPtr("ops@example.com"), Subscriptions: subs,
			},
			config: `
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = "ops@EXAMPLE.com"
  subscriptions = ["connection_broken"]
}
`,
		},
		{
			// The API lowercases a role mailbox such as security@.
			name: "email with a differently cased role mailbox",
			existing: notificationChannelResponse{
				Type: channelTypeEmail, Enabled: false, EmailAddress: strPtr("security@example.com"), Subscriptions: subs,
			},
			config: `
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = "Security@example.com"
  subscriptions = ["connection_broken"]
}
`,
		},
		{
			name: "slack",
			existing: notificationChannelResponse{
				Type: channelTypeSlack, Enabled: false, Label: strPtr("#ops (set in the app)"),
				SlackChannelID: strPtr("C0000000001"), Subscriptions: subs,
			},
			config: `
resource "barndoor_notification_channel" "test" {
  type             = "slack"
  label            = "#alerts"
  slack_channel_id = "C0000000001"
  subscriptions    = ["connection_broken"]
}
`,
		},
		{
			name: "webhook",
			existing: notificationChannelResponse{
				Type: channelTypeWebhook, Enabled: false, URL: strPtr("https://hooks.example.com/barndoor"),
				HasSigningSecret: true, Subscriptions: subs,
			},
			config: webhookChannelConfig(`["connection_broken"]`, ""),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := setupChannelTest(t)
			seedExistingChannel(fake, tc.existing)
			before := fake.snapshot(existingChannelID)

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: tc.config,
						ExpectError: regexp.MustCompile(
							`(?s)Notification channel already exists.*terraform import <address>\s+` + existingChannelID),
					},
				},
			})

			if n := fake.putCount(); n != 0 {
				t.Errorf("%d create/update requests were sent; want none", n)
			}
			assertChannelUnchanged(t, fake, before)
		})
	}
}

// A destination that doesn't match an existing channel creates a new one as
// usual, leaving the other channel alone.
func TestNotificationChannelResource_differentDestinationStillCreates(t *testing.T) {
	fake := setupChannelTest(t)
	seedExistingChannel(fake, notificationChannelResponse{
		Type: channelTypeEmail, Enabled: false, EmailAddress: strPtr("ops@example.com"),
		Subscriptions: []notificationSubscriptionBody{{AlertType: "policy_changed"}},
	})
	before := fake.snapshot(existingChannelID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = "security@example.com"
  subscriptions = ["connection_broken"]
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(channelResourceName, "email_address", "security@example.com"),
					func(s *terraform.State) error {
						if id := s.RootModule().Resources[channelResourceName].Primary.ID; id == existingChannelID {
							return fmt.Errorf("took over the existing channel %s", id)
						}
						return nil
					},
				),
			},
		},
	})

	assertChannelUnchanged(t, fake, before)
}

// When a webhook channel appears between the provider's list and its create,
// the API still returns the existing channel, without a signing secret. The
// provider must refuse it rather than take it over.
func TestNotificationChannelResource_webhookCreatedConcurrentlyIsRefused(t *testing.T) {
	fake := setupChannelTest(t)
	seedExistingChannel(fake, notificationChannelResponse{
		Type: channelTypeWebhook, Enabled: true, URL: strPtr("https://hooks.example.com/barndoor"), HasSigningSecret: true,
	})
	// The list doesn't show it yet, as if it were created after the list ran.
	fake.hiddenFromList[existingChannelID] = true

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      webhookChannelConfig(`["break_glass_used"]`, ""),
				ExpectError: regexp.MustCompile(`(?s)already exists.*terraform import <address>\s+` + existingChannelID),
			},
		},
	})

	if n := fake.putCount(); n != 1 {
		t.Errorf("%d create requests were sent; want 1", n)
	}
}

// A teams channel's workflow URL is never returned, so it can't be matched
// before the create, and the API takes over an existing channel with the same
// URL. The provider can only tell afterwards, from the channel's creation
// time, and warns. This pins the documented limit: the create succeeds and
// the existing channel is managed from then on.
func TestNotificationChannelResource_teamsExistingURLIsTakenOver(t *testing.T) {
	fake := setupChannelTest(t)
	const url = "https://example.webhook.office.com/workflows/x/triggers/manual/paths/invoke?api-version=1&sp=%2Ftriggers%2Fmanual%2Frun&sig=abc"
	seedExistingChannel(fake, notificationChannelResponse{
		Type: channelTypeTeams, Enabled: true, Label: strPtr("Ops"), HasWorkflowURL: true,
	})
	fake.teamsURLs[existingChannelID] = url

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type               = "teams"
  label              = "Security Ops"
  teams_workflow_url = %q
  subscriptions      = ["break_glass_used"]
}
`, url),
				Check: resource.TestCheckResourceAttr(channelResourceName, "id", existingChannelID),
			},
		},
	})
}

func TestChannelCreatedBeforeRequest(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		createdAt string
		want      bool
	}{
		{"2026-01-01T00:00:00Z", true},             // long before: an existing channel
		{"2026-12-23T11:50:00.123456+00:00", true}, // beyond the clock-skew allowance
		{"2026-12-23T11:58:00Z", false},            // within the allowance: could be skew
		{"2026-12-23T12:00:01.5Z", false},          // created by this request
		{"2026-12-23T14:00:00+02:00", false},       // same instant, other offset
		{"", false},                                // missing
		{"not a time", false},                      // unparseable
		{"2026-12-23T11:00:00", false},             // no offset: ambiguous, don't guess
	}
	for _, tc := range cases {
		if got := channelCreatedBeforeRequest(tc.createdAt, start); got != tc.want {
			t.Errorf("channelCreatedBeforeRequest(%q) = %v, want %v", tc.createdAt, got, tc.want)
		}
	}
}

func TestSameChannelDestination(t *testing.T) {
	cases := []struct {
		chType, a, b string
		want         bool
	}{
		{channelTypeEmail, "ops@example.com", "ops@example.com", true},
		{channelTypeEmail, "ops@EXAMPLE.com", "ops@example.com", true},
		{channelTypeEmail, " ops@example.com\t", "ops@example.com", true},
		{channelTypeEmail, "Ops Team <ops@example.com>", "ops@example.com", true},
		// Role mailboxes are case-insensitive.
		{channelTypeEmail, "Security@example.com", "security@example.com", true},
		{channelTypeEmail, "NOC@example.com", "noc@example.com", true},
		// Any other local part keeps its case, so these are different channels.
		{channelTypeEmail, "Ops@example.com", "ops@example.com", false},
		{channelTypeEmail, "Securityteam@example.com", "securityteam@example.com", false},
		{channelTypeEmail, "ops@example.com", "security@example.com", false},
		{channelTypeWebhook, "https://hooks.example.com/a", "https://hooks.example.com/a", true},
		// URLs and Slack channel ids are compared exactly, as the API does.
		{channelTypeWebhook, "https://HOOKS.example.com/a", "https://hooks.example.com/a", false},
		{channelTypeSlack, "C0000000001", "C0000000001", true},
		{channelTypeSlack, "c0000000001", "C0000000001", false},
	}
	for _, tc := range cases {
		if got := sameChannelDestination(tc.chType, tc.a, tc.b); got != tc.want {
			t.Errorf("sameChannelDestination(%s, %q, %q) = %v, want %v", tc.chType, tc.a, tc.b, got, tc.want)
		}
	}
}

func TestTeamsTakeoverWarning(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		ch   notificationChannelResponse
		want bool
	}{
		{"existing teams channel", notificationChannelResponse{Type: channelTypeTeams, CreatedAt: "2026-01-01T00:00:00Z"}, true},
		{"new teams channel", notificationChannelResponse{Type: channelTypeTeams, CreatedAt: "2026-12-23T11:59:59.5Z"}, false},
		{"old channel of another type", notificationChannelResponse{Type: channelTypeSlack, CreatedAt: "2026-01-01T00:00:00Z"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, got := teamsTakeoverWarning(&tc.ch, now)
			if got != tc.want {
				t.Fatalf("warning = %v, want %v", got, tc.want)
			}
			if got && d.Severity() != diag.SeverityWarning {
				t.Errorf("severity = %v, want a warning", d.Severity())
			}
		})
	}
}

func TestResponseTime(t *testing.T) {
	fallback := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	h := http.Header{}
	h.Set("Date", "Wed, 23 Dec 2026 12:00:00 GMT")
	if got, want := responseTime(h, fallback), time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("responseTime = %v, want the Date header %v", got, want)
	}
	if got := responseTime(http.Header{}, fallback); !got.Equal(fallback) {
		t.Errorf("responseTime without Date = %v, want the fallback %v", got, fallback)
	}
}

// Changing a destination replaces the channel, and the replacement's create
// goes through the same check: moving onto a destination another channel
// already has is refused, without sending a create and without touching the
// other channel. With create_before_destroy the old channel also survives;
// with the default order Terraform has already destroyed it.
func TestNotificationChannelResource_replaceOntoExistingDestinationRefused(t *testing.T) {
	config := func(address, lifecycle string) string {
		return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = %q
  subscriptions = ["connection_broken"]
%s}
`, address, lifecycle)
	}

	for _, tc := range []struct {
		name        string
		lifecycle   string
		oldSurvives bool
	}{
		{name: "destroy before create", lifecycle: ""},
		{name: "create before destroy", lifecycle: "  lifecycle {\n    create_before_destroy = true\n  }\n", oldSurvives: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := setupChannelTest(t)
			seedExistingChannel(fake, notificationChannelResponse{
				Type: channelTypeEmail, Enabled: false, EmailAddress: strPtr("security@example.com"),
				Subscriptions: []notificationSubscriptionBody{{AlertType: "policy_changed"}},
			})
			before := fake.snapshot(existingChannelID)
			var ownID string

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: config("ops@example.com", tc.lifecycle),
						Check: func(s *terraform.State) error {
							ownID = s.RootModule().Resources[channelResourceName].Primary.ID
							return nil
						},
					},
					{
						Config: config("security@example.com", tc.lifecycle),
						ExpectError: regexp.MustCompile(
							`(?s)Notification channel already exists.*terraform import <address>\s+` + existingChannelID),
					},
					{
						// Inspect the server right after the refused apply,
						// before anything else runs.
						PreConfig: func() {
							if n := fake.putCount(); n != 1 {
								t.Errorf("%d create/update requests were sent; want only the first create", n)
							}
							assertChannelUnchanged(t, fake, before)
							if survived := fake.snapshot(ownID) != nil; survived != tc.oldSurvives {
								t.Errorf("old channel %s survived = %v, want %v", ownID, survived, tc.oldSurvives)
							}
						},
						Config: config("ops@example.com", tc.lifecycle),
					},
				},
			})
		})
	}
}

// Copyright Barndoor AI, Inc. 2026
// SPDX-License-Identifier: MIT

package provider

import (
	"encoding/json"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const channelResourceName = "barndoor_notification_channel.test"

func webhookChannelConfig(subs string, rotate string) string {
	rotateBlock := ""
	if rotate != "" {
		rotateBlock = fmt.Sprintf("\n  rotate_when_changed = { rotated_at = %q }\n", rotate)
	}
	return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type          = "webhook"
  url           = "https://hooks.example.com/barndoor"
  subscriptions = %s
%s}
`, subs, rotateBlock)
}

// The central regression test for the signing-secret design.
//
// signing_secret is Computed and can NEVER be refreshed — the platform reveals
// it once. ModifyPlan therefore pins it from prior state on any plan that is
// not a rotation. Whether that actually satisfies Terraform core is decided by
// the framework's plan pipeline, not by reading the mapper: if the pinned value
// and the applied value disagree, core raises "Provider produced inconsistent
// result after apply". This test is what settles it, and what keeps it settled.
func TestNotificationChannelResource_secretStableAcrossUpdates(t *testing.T) {
	fake := setupChannelTest(t)

	var firstSecret string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Create: the reveal lands in state.
				Config: webhookChannelConfig(`["break_glass_used"]`, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(channelResourceName, "type", channelTypeWebhook),
					resource.TestCheckResourceAttr(channelResourceName, "has_signing_secret", "true"),
					resource.TestCheckResourceAttrSet(channelResourceName, "signing_secret"),
					resource.TestCheckResourceAttrSet(channelResourceName, "id"),
					resource.TestCheckResourceAttr(channelResourceName, "subscriptions.#", "1"),
				),
			},
			{
				// Re-plan with no change must be empty. A refresh cannot return
				// the secret, so an unpinned Computed attribute would show a
				// perpetual "(known after apply)" diff here.
				Config:   webhookChannelConfig(`["break_glass_used"]`, ""),
				PlanOnly: true,
			},
			{
				// Capture the secret so the next step can prove it survived an
				// unrelated update.
				Config: webhookChannelConfig(`["break_glass_used"]`, ""),
				Check: func(s *terraform.State) error {
					rs, ok := s.RootModule().Resources[channelResourceName]
					if !ok {
						return fmt.Errorf("resource not in state")
					}
					firstSecret = rs.Primary.Attributes["signing_secret"]
					if firstSecret == "" {
						return fmt.Errorf("signing_secret empty after create")
					}
					return nil
				},
			},
			{
				// A non-rotating update: subscriptions change, secret must not.
				Config: webhookChannelConfig(`["break_glass_used", "policy_changed"]`, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionUpdate),
						// The assertion that actually exercises ModifyPlan's pin.
						// Without it, a Computed attribute plans as unknown —
						// "(known after apply)" on a sensitive value during an
						// unrelated edit, and unreferenceable in the same plan.
						plancheck.ExpectKnownValue(channelResourceName,
							tfjsonpath.New("signing_secret"), knownvalue.NotNull()),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(channelResourceName, "subscriptions.#", "2"),
					func(s *terraform.State) error {
						rs := s.RootModule().Resources[channelResourceName]
						if got := rs.Primary.Attributes["signing_secret"]; got != firstSecret {
							return fmt.Errorf("signing_secret changed on a non-rotating update: %q -> %q", firstSecret, got)
						}
						return nil
					},
				),
			},
			{
				Config:   webhookChannelConfig(`["break_glass_used", "policy_changed"]`, ""),
				PlanOnly: true,
			},
		},
	})

	if got := fake.rotations(); got != 0 {
		t.Errorf("regenerate-secret called %d times with no rotation configured; want 0", got)
	}
}

// Rotation must be an in-place UPDATE that changes the secret — not a
// replacement. Every reference provider (google_service_account_key,
// aws_iam_access_key, azuread_application_password) must destroy and recreate
// to rotate; this API has a dedicated rotate endpoint, so the channel id must
// survive.
func TestNotificationChannelResource_rotateInPlace(t *testing.T) {
	fake := setupChannelTest(t)

	var beforeID, beforeSecret string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: webhookChannelConfig(`["break_glass_used"]`, "2026-08-01"),
				Check: func(s *terraform.State) error {
					rs := s.RootModule().Resources[channelResourceName]
					beforeID = rs.Primary.Attributes["id"]
					beforeSecret = rs.Primary.Attributes["signing_secret"]
					if beforeID == "" || beforeSecret == "" {
						return fmt.Errorf("id/secret empty after create")
					}
					return nil
				},
			},
			{
				// Bump the keeper: rotate.
				Config: webhookChannelConfig(`["break_glass_used"]`, "2026-09-01"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						// In place — NOT a replacement.
						plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionUpdate),
						// A rotation genuinely cannot know the new secret until
						// apply, so here it MUST plan as unknown. Paired with the
						// known-value assertion on the non-rotating update, this
						// pins both branches of ModifyPlan.
						plancheck.ExpectUnknownValue(channelResourceName,
							tfjsonpath.New("signing_secret")),
					},
				},
				Check: func(s *terraform.State) error {
					rs := s.RootModule().Resources[channelResourceName]
					if got := rs.Primary.Attributes["id"]; got != beforeID {
						return fmt.Errorf("rotation replaced the channel: id %q -> %q", beforeID, got)
					}
					if got := rs.Primary.Attributes["signing_secret"]; got == beforeSecret {
						return fmt.Errorf("rotation did not change the secret (still %q)", got)
					}
					return nil
				},
			},
			{
				Config:   webhookChannelConfig(`["break_glass_used"]`, "2026-09-01"),
				PlanOnly: true,
			},
		},
	})

	if got := fake.rotations(); got != 1 {
		t.Errorf("regenerate-secret called %d times; want exactly 1", got)
	}
}

// Changing `type` has no in-place transition server-side, so it must force a
// replacement rather than attempting an impossible update.
func TestNotificationChannelResource_typeChangeForcesReplace(t *testing.T) {
	setupChannelTest(t)

	emailConfig := `
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = "ops@example.com"
  subscriptions = ["connection_broken"]
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: webhookChannelConfig(`["break_glass_used"]`, ""),
			},
			{
				Config: emailConfig,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(channelResourceName, "type", channelTypeEmail),
					resource.TestCheckResourceAttr(channelResourceName, "email_address", "ops@example.com"),
					// An email channel has no signing secret.
					resource.TestCheckResourceAttr(channelResourceName, "has_signing_secret", "false"),
				),
			},
		},
	})
}

// The wire body must carry only the fields belonging to the type, and must
// always carry `subscriptions` — the fake rejects both violations exactly as
// the API does, so a regression fails the apply rather than passing silently.
func TestNotificationChannelResource_wireBodyShape(t *testing.T) {
	fake := setupChannelTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = "ops@example.com"
  subscriptions = []
}
`,
			},
		},
	})

	body := fake.lastPutBody(t)
	for _, forbidden := range []string{"url", "label", "slack_channel_id", "teams_workflow_url"} {
		if _, present := body[forbidden]; present {
			t.Errorf("%q must not be sent for an email channel", forbidden)
		}
	}
	raw, present := body["subscriptions"]
	if !present {
		t.Fatal("subscriptions must always be sent")
	}
	var subs []any
	if err := json.Unmarshal(raw, &subs); err != nil {
		t.Fatalf("subscriptions not a list: %v", err)
	}
	if len(subs) != 0 {
		t.Errorf("subscriptions = %v, want an empty list", subs)
	}
}

// A create whose destination already exists hits the API's upsert-dedup path
// and returns the existing channel with NO secret. Adopting it silently would
// leave the practitioner without a secret they may depend on, so it must be an
// actionable error directing them to import.
func TestNotificationChannelResource_existingChannelSurfacesImportError(t *testing.T) {
	fake := setupChannelTest(t)

	// Pre-seed a webhook channel on the same URL.
	url := "https://hooks.example.com/barndoor"
	fake.channels["chan-existing"] = &notificationChannelResponse{
		ID: "chan-existing", Type: channelTypeWebhook, Enabled: true,
		URL: &url, HasSigningSecret: true,
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      webhookChannelConfig(`["break_glass_used"]`, ""),
				ExpectError: regexp.MustCompile(`already exists|terraform import`),
			},
		},
	})
}

// Deleting out-of-band must be detected on refresh and re-created, not error.
func TestNotificationChannelResource_recreatesAfterOutOfBandDelete(t *testing.T) {
	fake := setupChannelTest(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: webhookChannelConfig(`["break_glass_used"]`, ""),
			},
			{
				PreConfig: func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					for id := range fake.channels {
						delete(fake.channels, id)
					}
				},
				Config: webhookChannelConfig(`["break_glass_used"]`, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionCreate),
					},
				},
				Check: resource.TestCheckResourceAttrSet(channelResourceName, "signing_secret"),
			},
		},
	})
}

// The API ignores email_address, url and slack_channel_id on an edit by id, so
// changing one can't happen in place: the provider must plan a replacement.
// An in-place update would leave the old destination on the server and fail
// the apply with "Provider produced inconsistent result after apply". The fake
// ignores those fields on an edit exactly as the API does, so this test fails
// if the replacement is ever dropped.
func TestNotificationChannelResource_destinationChangeForcesReplace(t *testing.T) {
	cases := []struct {
		name     string
		attr     string
		before   string
		after    string
		config   func(dest string) string
		isSecret bool
	}{
		{
			name:   "webhook url",
			attr:   "url",
			before: "https://hooks.example.com/before",
			after:  "https://hooks.example.com/after",
			config: func(dest string) string {
				return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type          = "webhook"
  url           = %q
  subscriptions = ["break_glass_used"]
}
`, dest)
			},
			isSecret: true,
		},
		{
			name:   "email address",
			attr:   "email_address",
			before: "ops@example.com",
			after:  "security@example.com",
			config: func(dest string) string {
				return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type          = "email"
  email_address = %q
  subscriptions = ["connection_broken"]
}
`, dest)
			},
		},
		{
			name:   "slack channel id",
			attr:   "slack_channel_id",
			before: "C0000000001",
			after:  "C0000000002",
			config: func(dest string) string {
				return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type             = "slack"
  label            = "#alerts"
  slack_channel_id = %q
  subscriptions    = ["break_glass_used"]
}
`, dest)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupChannelTest(t)

			var beforeID, beforeSecret string

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: tc.config(tc.before),
						Check: func(s *terraform.State) error {
							rs := s.RootModule().Resources[channelResourceName]
							beforeID = rs.Primary.Attributes["id"]
							beforeSecret = rs.Primary.Attributes["signing_secret"]
							return nil
						},
					},
					{
						Config: tc.config(tc.after),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionDestroyBeforeCreate),
							},
						},
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr(channelResourceName, tc.attr, tc.after),
							func(s *terraform.State) error {
								rs := s.RootModule().Resources[channelResourceName]
								if got := rs.Primary.Attributes["id"]; got == beforeID {
									return fmt.Errorf("%s change kept channel id %q; want a new channel", tc.attr, got)
								}
								if !tc.isSecret {
									return nil
								}
								// The new webhook channel gets its own signing secret.
								got := rs.Primary.Attributes["signing_secret"]
								if got == "" || got == beforeSecret {
									return fmt.Errorf("replacement webhook signing_secret = %q, want a new secret (old %q)", got, beforeSecret)
								}
								return nil
							},
						),
					},
					{
						Config:   tc.config(tc.after),
						PlanOnly: true,
					},
				},
			})
		})
	}
}

// The fields the API does edit by id keep updating in place: a Slack label,
// and a Teams label and workflow URL. Rotating the Teams URL in place matters,
// since that URL is a secret users rotate.
func TestNotificationChannelResource_editableFieldsUpdateInPlace(t *testing.T) {
	slackConfig := func(label string) string {
		return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type             = "slack"
  label            = %q
  slack_channel_id = "C0000000001"
  subscriptions    = ["break_glass_used"]
}
`, label)
	}
	teamsConfig := func(label, workflowURL string) string {
		return fmt.Sprintf(`
resource "barndoor_notification_channel" "test" {
  type               = "teams"
  label              = %q
  teams_workflow_url = %q
  subscriptions      = ["break_glass_used"]
}
`, label, workflowURL)
	}

	t.Run("slack label", func(t *testing.T) {
		setupChannelTest(t)
		var beforeID string
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: slackConfig("#alerts"),
					Check: func(s *terraform.State) error {
						beforeID = s.RootModule().Resources[channelResourceName].Primary.Attributes["id"]
						return nil
					},
				},
				{
					Config: slackConfig("#security-alerts"),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr(channelResourceName, "label", "#security-alerts"),
						func(s *terraform.State) error {
							if got := s.RootModule().Resources[channelResourceName].Primary.Attributes["id"]; got != beforeID {
								return fmt.Errorf("label change replaced the channel: id %q -> %q", beforeID, got)
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("teams label and workflow url", func(t *testing.T) {
		fake := setupChannelTest(t)
		const newURL = "https://example.webhook.office.com/workflows/rotated"
		var beforeID string
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: teamsConfig("Security Ops", "https://example.webhook.office.com/workflows/original"),
					Check: func(s *terraform.State) error {
						beforeID = s.RootModule().Resources[channelResourceName].Primary.Attributes["id"]
						return nil
					},
				},
				{
					Config: teamsConfig("Security Operations", newURL),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction(channelResourceName, plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr(channelResourceName, "label", "Security Operations"),
						resource.TestCheckResourceAttr(channelResourceName, "has_workflow_url", "true"),
						func(s *terraform.State) error {
							if got := s.RootModule().Resources[channelResourceName].Primary.Attributes["id"]; got != beforeID {
								return fmt.Errorf("teams edit replaced the channel: id %q -> %q", beforeID, got)
							}
							var sent string
							_ = json.Unmarshal(fake.lastPutBody(t)["teams_workflow_url"], &sent)
							if sent != newURL {
								return fmt.Errorf("teams_workflow_url sent on update = %q, want %q", sent, newURL)
							}
							return nil
						},
					),
				},
				{
					Config:   teamsConfig("Security Operations", newURL),
					PlanOnly: true,
				},
			},
		})
	})
}

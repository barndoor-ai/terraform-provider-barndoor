# A server's metadata rules act on connector signals, such as a Google Drive
# label, instead of a tool's fields. Each rule has tool = "*" and at least one
# `when` condition. A server has at most one metadata policy; creating this
# resource fails if the server already has one (import it instead).
resource "barndoor_dlp_metadata_policy" "drive_labels" {
  mcp_server_id = "22222222-2222-2222-2222-222222222222"
  name          = "Drive labels"

  rules = jsonencode([
    {
      tool           = "*"
      direction      = "output"
      default_action = "pass"
      when = [
        { path = "@mcp.drive.file.labels", in = ["Confidential"], action = "block", scope = "payload" },
      ]
    },
  ])
}

# Field rules and metadata rules for one server: the field control policy
# manages the field rules and leaves metadata rules to this resource, as long
# as its own rules list none. Taking mcp_server_id from the field control
# policy creates that policy first.
resource "barndoor_dlp_field_control_policy" "slack" {
  mcp_server_id = "33333333-3333-3333-3333-333333333333"
  name          = "Slack field controls"

  rules = jsonencode([
    {
      tool      = "conversations_history"
      direction = "output"
      fields = [
        { path = "messages.user_email", action = "redact" },
      ]
    },
  ])
}

resource "barndoor_dlp_metadata_policy" "slack" {
  mcp_server_id = barndoor_dlp_field_control_policy.slack.mcp_server_id
  name          = "Slack external channels"

  rules = jsonencode([
    {
      tool           = "*"
      direction      = "output"
      default_action = "pass"
      when = [
        { path = "@mcp.slack.channel.type", in = ["shared"], action = "block", scope = "payload" },
      ]
    },
  ])
}

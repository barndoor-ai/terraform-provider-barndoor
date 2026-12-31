# Read a model mapping that is not managed by this configuration, such as a
# model enabled in the Barndoor app, by provider and alias (or by id).
data "barndoor_llm_provider" "openai" {
  name = "OpenAI Production"
}

data "barndoor_llm_model_mapping" "gpt_4o" {
  provider_id = data.barndoor_llm_provider.openai.id
  model_alias = "gpt-4o"
  kind        = "model" # only needed when a route carries the model's own name
}

# The model's resolved context window and where it came from (`override`,
# `catalog` or `provider_list`). Needs Barndoor platform v2.63.0 or later;
# null on an older platform.
output "gpt_4o_context_window" {
  value = {
    tokens = data.barndoor_llm_model_mapping.gpt_4o.context_window_tokens
    source = data.barndoor_llm_model_mapping.gpt_4o.context_window_source
  }
}

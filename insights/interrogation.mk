# Interrogation feature developer targets (included from Makefile).
#
# The JSON Schema of the model's reply (LiteLLM strict mode) is generated from
# the Reply Go type (jsonschema struct tags). Regenerate after changing
# interrogation/reply.go or the Recommendation it holds.

REPLY_DIR := internal/interrogation
REPLY_SCHEMA_JSON := $(REPLY_DIR)/reply.schema.json

.PHONY: schema-gen schema-verify

## schema-gen: regenerate reply.schema.json.
schema-gen:
	cd $(REPLY_DIR) && GOWORK=off go generate .

## schema-verify: fail if reply.schema.json drifts from its Go types (CI guard).
schema-verify: schema-gen
	git diff --exit-code -- $(REPLY_SCHEMA_JSON)

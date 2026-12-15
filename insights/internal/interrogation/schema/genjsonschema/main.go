// Command genjsonschema generates the JSON schema of the interrogation
// model's reply (interrogation.Reply) for LiteLLM strict mode.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/invopop/jsonschema"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
)

func main() {
	outJSON := flag.String("json", "reply.schema.json", "output JSON Schema path")
	flag.Parse()

	r := &jsonschema.Reflector{
		RequiredFromJSONSchemaTags: true,
		AllowAdditionalProperties:  false,
		DoNotReference:             false,
	}

	root := flattenRootSchema(r.Reflect(&interrogation.Reply{}))
	root.Version = ""
	root.ID = ""

	raw, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal schema: %v\n", err)
		os.Exit(1)
	}
	raw = append(raw, '\n')

	if err := os.WriteFile(*outJSON, raw, 0o644); err != nil { //nolint:gosec // a source file of the repository, not a secret
		fmt.Fprintf(os.Stderr, "write %s: %v\n", *outJSON, err)
		os.Exit(1)
	}
}

// flattenRootSchema inlines the root type's $defs entry for OpenAI json_schema (root must be an object schema).
func flattenRootSchema(root *jsonschema.Schema) *jsonschema.Schema {
	if root == nil || root.Ref == "" || root.Definitions == nil {
		return root
	}
	key := strings.TrimPrefix(root.Ref, "#/$defs/")
	def, ok := root.Definitions[key]
	if !ok {
		return root
	}
	out := *def
	out.Definitions = root.Definitions
	return &out
}

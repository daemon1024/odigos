package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A regex reaches the collector verbatim and is compiled there while the processor is built.
// Collector config is loaded all-or-nothing, so anything RE2 rejects must be caught here, before
// a Processor CR is written, or the whole gateway stops exporting.
func TestBuildExtractAttributeProcessorConfigRejectsAnUncompilableRegex(t *testing.T) {
	for _, tc := range []struct {
		name  string
		regex string
	}{
		{"lookbehind", `(?<=user_id=)(\d+)`},
		{"lookahead", `(\d+)(?=;)`},
		{"unbalanced parenthesis", `(user_id=(\d+)`},
		{"unclosed character class", `user_id=([0-9`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildExtractAttributeProcessorConfig(&ExtractAttributeConfig{
				Extractions: []Extraction{{TargetAttributeName: "user.id", Regex: tc.regex}},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "extractions[0]: invalid regex")
		})
	}
}

// The processor reads capture group 1, so a regex without one can never extract anything.
// The sibling pii masking processor enforces the same rule on its own custom regex.
func TestBuildExtractAttributeProcessorConfigRejectsARegexWithoutACaptureGroup(t *testing.T) {
	_, err := BuildExtractAttributeProcessorConfig(&ExtractAttributeConfig{
		Extractions: []Extraction{{TargetAttributeName: "user.id", Regex: `user_id=\d+`}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "extractions[0]: regex must contain at least one capture group")
}

func TestBuildExtractAttributeProcessorConfigAcceptsAValidRegex(t *testing.T) {
	config, err := BuildExtractAttributeProcessorConfig(&ExtractAttributeConfig{
		Extractions: []Extraction{
			{TargetAttributeName: "user.id", Regex: `user_id=(\d+)`},
			{TargetAttributeName: "order.id", LookupKey: "orders", DataFormat: FormatResourcePath},
		},
	})
	require.NoError(t, err)
	require.Len(t, config.Extractions, 2)
	assert.Equal(t, `user_id=(\d+)`, config.Extractions[0].Regex)
	assert.Equal(t, "orders", config.Extractions[1].LookupKey)
	assert.Equal(t, string(FormatResourcePath), config.Extractions[1].DataFormat)
}

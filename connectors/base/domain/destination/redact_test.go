package destination

import (
	"strings"
	"testing"

	"github.com/odigos-io/agents-api/go/server/graph/model"
)

const storedHTTPHeaders = `[{"key":"api-key","value":"nr-secret-123"},{"key":"x-team","value":"payments"}]`

func otlphttpConfig() map[string]any {
	return map[string]any{
		configOTLPHTTPEndpoint:          "https://otlp.nr-data.net",
		configOTLPHTTPHeaders:           storedHTTPHeaders,
		"OTLP_HTTP_BASIC_AUTH_PASSWORD": "basic-pass",
	}
}

func TestToDestinationModelRedactsHeaderValuesAndSecretFields(t *testing.T) {
	d := Destination{Name: "newrelic", Type: "otlphttp", Config: otlphttpConfig()}
	out := d.ToDestinationModel()

	headers, _ := out.Config[configOTLPHTTPHeaders].(string)
	want := `[{"key":"api-key","value":"••••••••"},{"key":"x-team","value":"••••••••"}]`
	if headers != want {
		t.Fatalf("headers = %s, want %s", headers, want)
	}
	if got := out.Config["OTLP_HTTP_BASIC_AUTH_PASSWORD"]; got != RedactedValue {
		t.Fatalf("secret field = %v, want the mask", got)
	}
	if got := out.Config[configOTLPHTTPEndpoint]; got != "https://otlp.nr-data.net" {
		t.Fatalf("endpoint = %v, want it unchanged", got)
	}
	if d.Config[configOTLPHTTPHeaders] != storedHTTPHeaders {
		t.Fatal("redacting the response changed the stored destination")
	}
}

func TestRedactConfigLeavesEmptyValuesEmpty(t *testing.T) {
	out := RedactConfig("otlphttp", map[string]any{configOTLPHTTPHeaders: "", "OTLP_HTTP_BASIC_AUTH_PASSWORD": ""})
	if out[configOTLPHTTPHeaders] != "" || out["OTLP_HTTP_BASIC_AUTH_PASSWORD"] != "" {
		t.Fatalf("empty values must stay empty so the UI shows them as unset, got %v", out)
	}
}

func TestRedactConfigMasksUnparsableHeadersWhole(t *testing.T) {
	out := RedactConfig("otlp", map[string]any{configOTLPGRPCHeaders: "Authorization=Bearer abc"})
	if out[configOTLPGRPCHeaders] != RedactedValue {
		t.Fatalf("unparsable headers = %v, want the mask", out[configOTLPGRPCHeaders])
	}
}

// Saving what the API returned, unchanged, must write exactly what is stored, so nothing downstream sees a
// change and no workload re-rolls.
func TestRestoreRedactedConfigUnchangedSaveKeepsStoredConfig(t *testing.T) {
	stored := otlphttpConfig()
	returned := RedactConfig("otlphttp", stored)

	got, err := RestoreRedactedConfig("otlphttp", returned, stored)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range stored {
		if got[k] != v {
			t.Fatalf("%s = %v, want the stored %v", k, got[k], v)
		}
	}
}

func TestRestoreRedactedConfigKeepsMaskedHeadersAndTakesNewOnes(t *testing.T) {
	stored := otlphttpConfig()
	in := map[string]any{
		configOTLPHTTPHeaders: `[{"key":"api-key","value":"••••••••"},{"key":"x-team","value":"checkout"},{"key":"x-new","value":"v"}]`,
	}
	got, err := RestoreRedactedConfig("otlphttp", in, stored)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"key":"api-key","value":"nr-secret-123"},{"key":"x-team","value":"checkout"},{"key":"x-new","value":"v"}]`
	if got[configOTLPHTTPHeaders] != want {
		t.Fatalf("headers = %v, want %s", got[configOTLPHTTPHeaders], want)
	}
}

func TestRestoreRedactedConfigRefusesMaskWithoutStoredValue(t *testing.T) {
	cases := map[string]struct {
		in     map[string]any
		stored map[string]any
	}{
		"renamed header": {
			in:     map[string]any{configOTLPHTTPHeaders: `[{"key":"x-api-key","value":"••••••••"}]`},
			stored: otlphttpConfig(),
		},
		"header on create": {
			in: map[string]any{configOTLPHTTPHeaders: `[{"key":"api-key","value":"••••••••"}]`},
		},
		"secret field on create": {
			in: map[string]any{"OTLP_HTTP_BASIC_AUTH_PASSWORD": RedactedValue},
		},
		"whole unparsable list on create": {
			in: map[string]any{configOTLPHTTPHeaders: RedactedValue},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := RestoreRedactedConfig("otlphttp", tc.in, tc.stored); err == nil {
				t.Fatal("want an error: the mask must never be stored as a credential")
			}
		})
	}
}

func TestRestoreRedactedConfigKeepsUnparsableStoredHeaders(t *testing.T) {
	stored := map[string]any{configOTLPGRPCHeaders: "Authorization=Bearer abc"}
	got, err := RestoreRedactedConfig("otlp", RedactConfig("otlp", stored), stored)
	if err != nil {
		t.Fatal(err)
	}
	if got[configOTLPGRPCHeaders] != "Authorization=Bearer abc" {
		t.Fatalf("headers = %v, want the stored value", got[configOTLPGRPCHeaders])
	}
}

func TestRestoreRedactedConfigClearsAField(t *testing.T) {
	got, err := RestoreRedactedConfig("otlphttp", map[string]any{"OTLP_HTTP_BASIC_AUTH_PASSWORD": ""}, otlphttpConfig())
	if err != nil {
		t.Fatal(err)
	}
	if got["OTLP_HTTP_BASIC_AUTH_PASSWORD"] != "" {
		t.Fatal("an emptied secret field must be cleared, not restored")
	}
}

// The managed-Collector route marker is not in the Odigos catalog; it has nothing to redact.
func TestRedactConfigToleratesTypesOutsideTheCatalog(t *testing.T) {
	out := RedactConfig(CatalogTypeManagedCollector, map[string]any{"REGION": "eu-west-1"})
	if out["REGION"] != "eu-west-1" {
		t.Fatalf("config = %v", out)
	}
}

func TestEncodeHeadersKeepsHTMLCharacters(t *testing.T) {
	got := encodeHeaders([]headerEntry{{Key: "x-a&b", Value: "<v>"}})
	if !strings.Contains(got, `"x-a&b"`) || !strings.Contains(got, `"<v>"`) {
		t.Fatalf("encoded = %s", got)
	}
}

func TestCreateInputRoundTripRedactsTheResponse(t *testing.T) {
	dest := DestinationFromCreateInput(model.CreateDestinationInput{
		Name: "nr", Type: "otlphttp", Config: otlphttpConfig(),
		Signals: []model.TelemetrySignal{model.TelemetrySignalTraces},
	})
	if strings.Contains(dest.ToDestinationModel().Config[configOTLPHTTPHeaders].(string), "nr-secret-123") {
		t.Fatal("create response returned the header value")
	}
}

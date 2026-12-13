package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
)

// TestGoogleCloudTimeoutIsValidated pins that an unusable GCP_TIMEOUT is rejected by the
// configer rather than copied into the gateway config. The collector parses the exporter's
// "timeout" as a Go duration, so a value without a unit fails the whole config load and
// crash-loops the gateway for every destination, while the Destination reports success.
// GoogleManagedPrometheus validates the very same key; this is the other half of that pair.
func TestGoogleCloudTimeoutIsValidated(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout string
		wantErr bool
	}{
		{name: "duration with unit", timeout: "30s"},
		{name: "sub second duration", timeout: "500ms"},
		// The field tooltip asks for a timeout "in seconds", so a bare number is the value a
		// user is most likely to type, and it is not a Go duration.
		{name: "bare number", timeout: "30", wantErr: true},
		{name: "not a duration", timeout: "ten seconds", wantErr: true},
		{name: "zero", timeout: "0s", wantErr: true},
		{name: "negative", timeout: "-5s", wantErr: true},
		{name: "empty", timeout: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signals := []common.ObservabilitySignal{common.TracesObservabilitySignal, common.LogsObservabilitySignal}
			cfg := &Config{Exporters: GenericMap{}, Service: Service{Pipelines: map[string]Pipeline{}}}
			dest := &mockDestination{id: "test-id", signals: signals, config: map[string]string{
				"GCP_PROJECT_ID": "my-project",
				"GCP_TIMEOUT":    tc.timeout,
			}}

			names, err := (&GoogleCloud{}).ModifyConfig(dest, cfg)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, names, len(signals))

			exporter := cfg.Exporters["googlecloud/test-id"].(GenericMap)
			if tc.timeout == "" {
				require.NotContains(t, exporter, "timeout")
				return
			}
			require.Equal(t, tc.timeout, exporter["timeout"])
		})
	}
}

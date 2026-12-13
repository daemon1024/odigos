package config

import (
	"testing"

	"github.com/odigos-io/odigos/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogzioNormalizeRegion(t *testing.T) {
	tests := []struct {
		name   string
		region string
		want   string
	}{
		// every value the LOGZIO_REGION dropdown in destinations/data/logzio.yaml offers
		{name: "dropdown us", region: "listener.logz.io", want: "us"},
		{name: "dropdown au", region: "listener-au.logz.io", want: "au"},
		{name: "dropdown ca", region: "listener-ca.logz.io", want: "ca"},
		{name: "dropdown eu", region: "listener-eu.logz.io", want: "eu"},
		{name: "dropdown nl", region: "listener-nl.logz.io", want: "nl"},
		{name: "dropdown uk", region: "listener-uk.logz.io", want: "uk"},
		{name: "dropdown wa", region: "listener-wa.logz.io", want: "wa"},
		// a hand written Destination may carry the two letter code the docs describe
		{name: "legacy two letter code", region: "eu", want: "eu"},
		{name: "upper case hostname", region: "Listener-EU.logz.io", want: "eu"},
		{name: "surrounding whitespace", region: " listener-uk.logz.io ", want: "uk"},
		{name: "unrecognized value is passed through", region: "listener-xx.logz.io", want: "listener-xx.logz.io"},
		{name: "empty", region: "", want: ""},
	}

	l := &Logzio{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, l.normalizeRegion(tt.region))
		})
	}
}

func TestLogzioModifyConfigRegion(t *testing.T) {
	tests := []struct {
		name             string
		region           string
		wantExporterCode string
		wantMetricsUrl   string
	}{
		{
			name:             "eu dropdown value reaches the eu listener",
			region:           "listener-eu.logz.io",
			wantExporterCode: "eu",
			wantMetricsUrl:   "https://listener-eu.logz.io:8053",
		},
		{
			name:             "uk dropdown value reaches the uk listener",
			region:           "listener-uk.logz.io",
			wantExporterCode: "uk",
			wantMetricsUrl:   "https://listener-uk.logz.io:8053",
		},
		{
			name:             "us dropdown value keeps the us listener",
			region:           "listener.logz.io",
			wantExporterCode: "us",
			wantMetricsUrl:   "https://listener.logz.io:8053",
		},
		{
			name:             "legacy two letter code still works",
			region:           "au",
			wantExporterCode: "au",
			wantMetricsUrl:   "https://listener-au.logz.io:8053",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dest := &mockDestination{
				id:     "test-id",
				config: map[string]string{"LOGZIO_REGION": tt.region},
				signals: []common.ObservabilitySignal{
					common.TracesObservabilitySignal,
					common.MetricsObservabilitySignal,
					common.LogsObservabilitySignal,
				},
			}

			currentConfig := &Config{
				Exporters:  GenericMap{},
				Processors: GenericMap{},
				Service:    Service{Pipelines: map[string]Pipeline{}},
			}

			pipelines, err := (&Logzio{}).ModifyConfig(dest, currentConfig)
			require.NoError(t, err)
			require.Len(t, pipelines, 3)

			// the logzio exporter only understands two letter region codes, anything
			// else silently falls back to the US listener
			traces, ok := currentConfig.Exporters["logzio/tracing-test-id"].(GenericMap)
			require.True(t, ok)
			assert.Equal(t, tt.wantExporterCode, traces["region"])

			logs, ok := currentConfig.Exporters["logzio/logs-test-id"].(GenericMap)
			require.True(t, ok)
			assert.Equal(t, tt.wantExporterCode, logs["region"])

			metrics, ok := currentConfig.Exporters["prometheusremotewrite/logzio-test-id"].(GenericMap)
			require.True(t, ok)
			assert.Equal(t, tt.wantMetricsUrl, metrics["endpoint"])
		})
	}
}

// upstreamRegionFallback is getListenerURL from the pinned logzio exporter
// (exporter/logzioexporter/factory.go @ v0.159.0), which is what resolves the
// traces and logs endpoint when only "region" is set. It maps four region codes
// and sends everything else to the US listener.
func upstreamRegionFallback(region string, signal string) string {
	switch region {
	case "ca", "eu", "uk", "au":
		return "https://otlp-listener-" + region + ".logz.io/v1/" + signal
	default:
		return "https://otlp-listener.logz.io/v1/" + signal
	}
}

func TestLogzioOtlpListenerEndpoint(t *testing.T) {
	tests := []struct {
		name string
		// the value the LOGZIO_REGION dropdown stores
		region string
		// the regional OTLP listener Logz.io documents for that region, empty
		// when the region is not one we recognize
		wantHost string
		// whether the pinned exporter would reach wantHost from "region" alone
		coveredUpstream bool
	}{
		{name: "us", region: "listener.logz.io", wantHost: "https://otlp-listener.logz.io", coveredUpstream: true},
		{name: "au", region: "listener-au.logz.io", wantHost: "https://otlp-listener-au.logz.io", coveredUpstream: true},
		{name: "ca", region: "listener-ca.logz.io", wantHost: "https://otlp-listener-ca.logz.io", coveredUpstream: true},
		{name: "eu", region: "listener-eu.logz.io", wantHost: "https://otlp-listener-eu.logz.io", coveredUpstream: true},
		{name: "uk", region: "listener-uk.logz.io", wantHost: "https://otlp-listener-uk.logz.io", coveredUpstream: true},
		// nl and wa are offered by the dropdown and mapped by GetListenerUrl for
		// metrics, but the exporter has no mapping for them
		{name: "nl", region: "listener-nl.logz.io", wantHost: "https://otlp-listener-nl.logz.io", coveredUpstream: false},
		{name: "wa", region: "listener-wa.logz.io", wantHost: "https://otlp-listener-wa.logz.io", coveredUpstream: false},
		// a value neither half recognizes is left to the exporter exactly as before
		{name: "unrecognized region", region: "listener-xx.logz.io", wantHost: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dest := &mockDestination{
				id:     "test-id",
				config: map[string]string{"LOGZIO_REGION": tt.region},
				signals: []common.ObservabilitySignal{
					common.TracesObservabilitySignal,
					common.LogsObservabilitySignal,
				},
			}

			currentConfig := &Config{
				Exporters:  GenericMap{},
				Processors: GenericMap{},
				Service:    Service{Pipelines: map[string]Pipeline{}},
			}

			_, err := (&Logzio{}).ModifyConfig(dest, currentConfig)
			require.NoError(t, err)

			traces, ok := currentConfig.Exporters["logzio/tracing-test-id"].(GenericMap)
			require.True(t, ok)
			logs, ok := currentConfig.Exporters["logzio/logs-test-id"].(GenericMap)
			require.True(t, ok)

			if tt.wantHost == "" {
				assert.NotContains(t, traces, "endpoint")
				assert.NotContains(t, logs, "endpoint")
				return
			}

			assert.Equal(t, tt.wantHost+"/v1/traces", traces["endpoint"])
			assert.Equal(t, tt.wantHost+"/v1/logs", logs["endpoint"])

			code := (&Logzio{}).normalizeRegion(tt.region)
			if tt.coveredUpstream {
				// the explicit endpoint must not move a region the exporter
				// already resolved correctly
				assert.Equal(t, upstreamRegionFallback(code, "traces"), traces["endpoint"])
				assert.Equal(t, upstreamRegionFallback(code, "logs"), logs["endpoint"])
			} else {
				// without the explicit endpoint these two land on the US listener
				assert.NotEqual(t, upstreamRegionFallback(code, "traces"), traces["endpoint"])
				assert.NotEqual(t, upstreamRegionFallback(code, "logs"), logs["endpoint"])
			}
		})
	}
}

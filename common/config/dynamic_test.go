package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
)

func TestDynamicProfilesPipeline(t *testing.T) {
	tests := []struct {
		name      string
		signals   []common.ObservabilitySignal
		pipelines []string
	}{
		{
			name:      "profiles",
			signals:   []common.ObservabilitySignal{common.ProfilesObservabilitySignal},
			pipelines: []string{"profiles/d1"},
		},
		{
			name: "all signals",
			signals: []common.ObservabilitySignal{
				common.TracesObservabilitySignal, common.MetricsObservabilitySignal,
				common.LogsObservabilitySignal, common.ProfilesObservabilitySignal,
			},
			pipelines: []string{"traces/d1", "metrics/d1", "logs/d1", "profiles/d1"},
		},
		{
			name:      "no profiles",
			signals:   []common.ObservabilitySignal{common.TracesObservabilitySignal},
			pipelines: []string{"traces/d1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dest := &mockDestination{
				id: "d1",
				config: map[string]string{
					destinationTypeKey:   "otlp",
					configurationDataKey: "endpoint: collector.example.com:4317\n",
				},
				signals: tt.signals,
			}
			cfg := Config{Exporters: GenericMap{}, Service: Service{Pipelines: map[string]Pipeline{}}}
			pipelines, err := (&Dynamic{}).ModifyConfig(dest, &cfg)
			require.NoError(t, err)
			assert.Equal(t, tt.pipelines, pipelines)
			assert.Len(t, cfg.Service.Pipelines, len(tt.pipelines))
			for _, name := range tt.pipelines {
				assert.Equal(t, []string{"otlp/d1"}, cfg.Service.Pipelines[name].Exporters)
			}
		})
	}
}

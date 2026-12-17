package pipelinegen

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/config"
)

func TestInsertK8sClusterMetricsResources(t *testing.T) {
	cases := []struct {
		name              string
		k8sClusterMetrics *common.K8sClusterMetricsConfiguration
		want              config.GenericMap
	}{
		{
			name: "no toggles keeps receiver defaults",
			want: config.GenericMap{"k8s_leader_elector": "k8s_leader_elector"},
		},
		{
			name:              "empty maps keep receiver defaults",
			k8sClusterMetrics: &common.K8sClusterMetricsConfiguration{Metrics: map[string]bool{}},
			want:              config.GenericMap{"k8s_leader_elector": "k8s_leader_elector"},
		},
		{
			name: "toggles are written per name",
			k8sClusterMetrics: &common.K8sClusterMetricsConfiguration{
				Metrics: map[string]bool{
					"k8s.container.status.reason": true,
					"k8s.container.cpu_limit":     false,
				},
				ResourceAttributes: map[string]bool{
					"k8s.container.status.last_terminated_reason": true,
				},
			},
			want: config.GenericMap{
				"k8s_leader_elector": "k8s_leader_elector",
				"metrics": config.GenericMap{
					"k8s.container.status.reason": config.GenericMap{"enabled": true},
					"k8s.container.cpu_limit":     config.GenericMap{"enabled": false},
				},
				"resource_attributes": config.GenericMap{
					"k8s.container.status.last_terminated_reason": config.GenericMap{"enabled": true},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootPipeline := GetTelemetryRootPipelineName(common.MetricsObservabilitySignal)
			cfg := &config.Config{
				Receivers:  config.GenericMap{},
				Extensions: config.GenericMap{},
				Service: config.Service{
					Pipelines: map[string]config.Pipeline{rootPipeline: {}},
				},
			}

			insertK8sClusterMetricsResources(cfg, "odigos-system", tc.k8sClusterMetrics)

			assert.Equal(t, tc.want, cfg.Receivers["k8s_cluster"])
			assert.Contains(t, cfg.Service.Pipelines[rootPipeline].Receivers, "k8s_cluster")
		})
	}
}

type debugDestination struct {
	signals []common.ObservabilitySignal
}

func (d debugDestination) GetID() string                                 { return "debug" }
func (d debugDestination) GetType() common.DestinationType               { return "debug" }
func (d debugDestination) GetConfig() map[string]string                  { return map[string]string{} }
func (d debugDestination) GetExporterSettings() *config.ExporterSettings { return nil }
func (d debugDestination) GetSignals() []common.ObservabilitySignal      { return d.signals }

func TestK8sEventsReceiver(t *testing.T) {
	enabled := true
	logsRoot := GetTelemetryRootPipelineName(common.LogsObservabilitySignal)
	metricsRoot := GetTelemetryRootPipelineName(common.MetricsObservabilitySignal)

	cases := []struct {
		name              string
		signals           []common.ObservabilitySignal
		k8sEvents         *common.K8sEventsConfiguration
		k8sClusterMetrics *common.K8sClusterMetricsConfiguration
		wantEvents        bool
	}{
		{
			name:    "not configured",
			signals: []common.ObservabilitySignal{common.LogsObservabilitySignal},
		},
		{
			name:      "enabled is unset",
			signals:   []common.ObservabilitySignal{common.LogsObservabilitySignal},
			k8sEvents: &common.K8sEventsConfiguration{},
		},
		{
			name:      "enabled without a logs destination",
			signals:   []common.ObservabilitySignal{common.MetricsObservabilitySignal},
			k8sEvents: &common.K8sEventsConfiguration{Enabled: &enabled},
		},
		{
			name:       "enabled with a logs destination",
			signals:    []common.ObservabilitySignal{common.LogsObservabilitySignal},
			k8sEvents:  &common.K8sEventsConfiguration{Enabled: &enabled},
			wantEvents: true,
		},
		{
			name:              "enabled with cluster metrics shares one leader elector",
			signals:           []common.ObservabilitySignal{common.LogsObservabilitySignal, common.MetricsObservabilitySignal},
			k8sEvents:         &common.K8sEventsConfiguration{Enabled: &enabled},
			k8sClusterMetrics: &common.K8sClusterMetricsConfiguration{Enabled: &enabled},
			wantEvents:        true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err, _, _ := CalculateGatewayConfig(
				[]config.ExporterConfigurer{debugDestination{signals: tc.signals}},
				[]config.ProcessorConfigurer{},
				nil, nil,
				&GatewayConfigOptions{OdigosNamespace: "odigos-system", K8sEvents: tc.k8sEvents, K8sClusterMetrics: tc.k8sClusterMetrics},
			)
			require.NoError(t, err)

			if !tc.wantEvents {
				assert.NotContains(t, cfg.Receivers, "k8s_events")
				assert.NotContains(t, cfg.Service.Pipelines[logsRoot].Receivers, "k8s_events")
				return
			}

			assert.Equal(t, config.GenericMap{"k8s_leader_elector": "k8s_leader_elector"}, cfg.Receivers["k8s_events"])
			assert.Contains(t, cfg.Service.Pipelines[logsRoot].Receivers, "k8s_events")
			assert.Equal(t, 1, countOf(cfg.Service.Extensions, "k8s_leader_elector"))
			if tc.k8sClusterMetrics != nil {
				assert.Contains(t, cfg.Service.Pipelines[metricsRoot].Receivers, "k8s_cluster")
			}
		})
	}
}

func countOf(items []string, item string) int {
	n := 0
	for _, i := range items {
		if i == item {
			n++
		}
	}
	return n
}

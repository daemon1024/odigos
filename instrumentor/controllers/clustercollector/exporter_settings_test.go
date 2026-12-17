package clustercollector

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/config"
	pipelinegen "github.com/odigos-io/odigos/common/pipelinegen"
	"github.com/odigos-io/odigos/destinations"
)

// settingsDest is a destination with exporter settings, like a Destination applied
// straight to the cluster, which the API never checked.
type settingsDest struct {
	id       string
	t        common.DestinationType
	config   map[string]string
	signal   common.ObservabilitySignal
	settings *config.ExporterSettings
}

func (d settingsDest) GetID() string                                 { return d.id }
func (d settingsDest) GetType() common.DestinationType               { return d.t }
func (d settingsDest) GetConfig() map[string]string                  { return d.config }
func (d settingsDest) GetExporterSettings() *config.ExporterSettings { return d.settings }
func (d settingsDest) GetSignals() []common.ObservabilitySignal {
	return []common.ObservabilitySignal{d.signal}
}

// A setting the destination type doesn't offer leaves that destination out with an error, checked
// against the catalog, instead of rendering a key the collector rejects with the whole config.
func TestGatewayConfig_ExporterSettingNotOffered(t *testing.T) {
	require.NoError(t, destinations.Load())
	queue := &config.ExporterSettings{Sizer: &config.Sizer{ByMiB: &config.SizerMiB{QueueSizeMiB: 64}}}
	jaeger := map[string]string{config.JaegerUrlKey: "jaeger.example.com:4317"}
	// Prometheus remote write has its own queue, so its catalog entry doesn't offer one.
	require.NotContains(t, offeredExporterSettings(common.PrometheusDestinationType), config.ExporterSettingQueue)
	require.Contains(t, offeredExporterSettings(common.JaegerDestinationType), config.ExporterSettingQueue)

	gatewayOptions := pipelinegen.GatewayConfigOptions{OdigosNamespace: "odigos-system", OfferedExporterSettings: offeredExporterSettings}
	cfg, err, statuses, _ := pipelinegen.CalculateGatewayConfig(
		[]config.ExporterConfigurer{
			settingsDest{id: "p1", t: common.PrometheusDestinationType, signal: common.MetricsObservabilitySignal, config: map[string]string{"PROMETHEUS_REMOTEWRITE_URL": "http://prometheus.example.com/api/v1/write"}, settings: queue},
			settingsDest{id: "j1", t: common.JaegerDestinationType, signal: common.TracesObservabilitySignal, config: jaeger, settings: queue},
		},
		nil, func(*config.Config, []string, []string) error { return nil }, nil, &gatewayOptions)
	require.NoError(t, err)

	assert.ErrorContains(t, statuses.Destination["p1"], "does not support exporterSettings.queue")
	for name := range cfg.Service.Pipelines {
		assert.NotContains(t, name, "p1")
	}
	require.NoError(t, statuses.Destination["j1"])
	assert.Equal(t, int64(64)<<20, cfg.Exporters["otlp_grpc/jaeger-j1"].(config.GenericMap)["sending_queue"].(config.GenericMap)["queue_size"])
}

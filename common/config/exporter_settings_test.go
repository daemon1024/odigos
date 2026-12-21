package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
)

type settingsDest struct {
	t        common.DestinationType
	config   map[string]string
	settings *ExporterSettings
	signals  []common.ObservabilitySignal // traces when empty
}

// byItems and byMiB build a sizer; 0 leaves a size unset.
func byItems(queue, batchMin, batchMax int) *Sizer {
	return &Sizer{ByItems: &SizerItems{QueueSizeItems: queue, BatchSizeMinItems: batchMin, BatchSizeMaxItems: batchMax}}
}

func byMiB(queue, batchMin, batchMax int) *Sizer {
	return &Sizer{ByMiB: &SizerMiB{QueueSizeMiB: queue, BatchSizeMinMiB: batchMin, BatchSizeMaxMiB: batchMax}}
}

func (d settingsDest) GetID() string                          { return "d1" }
func (d settingsDest) GetType() common.DestinationType        { return d.t }
func (d settingsDest) GetConfig() map[string]string           { return d.config }
func (d settingsDest) GetExporterSettings() *ExporterSettings { return d.settings }
func (d settingsDest) GetSignals() []common.ObservabilitySignal {
	if len(d.signals) > 0 {
		return d.signals
	}
	return []common.ObservabilitySignal{common.TracesObservabilitySignal}
}

var otlpHTTPConfig = map[string]string{"OTLP_HTTP_ENDPOINT": "http://telescope:4318"}

func renderWithSettings(t *testing.T, configer Configer, destType common.DestinationType, config map[string]string, settings *ExporterSettings) (*Config, error) {
	t.Helper()
	cfg := emptyCollectorConfig()
	if err := ValidateExporterSettingsValues(settings); err != nil {
		return cfg, err
	}
	pipelines, err := configer.ModifyConfig(settingsDest{t: destType, config: config, settings: settings}, cfg)
	ApplyExporterSettings(cfg, pipelines, settings)
	return cfg, err
}

// renderOTLPHTTP renders an OTLP HTTP destination with the settings and returns its exporter.
func renderOTLPHTTP(t *testing.T, settings *ExporterSettings) GenericMap {
	t.Helper()
	cfg, err := renderWithSettings(t, &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig, settings)
	require.NoError(t, err)
	return cfg.Exporters["otlp_http/generic-d1"].(GenericMap)
}

// Settings that change nothing (none, empty, a unit with no size, retries left on) render
// exactly what the configer alone does.
func TestExporterSettingsUnsetChangeNothing(t *testing.T) {
	want := emptyCollectorConfig()
	_, err := (&OTLPHttp{}).ModifyConfig(settingsDest{t: common.OtlpHttpDestinationType, config: otlpHTTPConfig}, want)
	require.NoError(t, err)
	on := true
	for _, settings := range []*ExporterSettings{
		nil,
		{},
		{Sizer: &Sizer{ByMiB: &SizerMiB{}}},
		{Retry: &common.RetryOnFailure{Enabled: &on}},
	} {
		got, err := renderWithSettings(t, &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig, settings)
		require.NoError(t, err)
		assert.Equal(t, want, got, "settings %+v", settings)
	}
}

// Every setting lands on the exporter, on OTLP HTTP and OTLP gRPC alike. Retries left on write
// nothing for enabled: retries are on by default.
func TestExporterSettingsApply(t *testing.T) {
	on := true
	settings := &ExporterSettings{
		ExportTimeout:      "10s",
		Sizer:              byMiB(256, 4, 8),
		NumParallelExports: 20,
		FlushTimeout:       "1s",
		Retry:              &common.RetryOnFailure{Enabled: &on, InitialInterval: "1s", MaxInterval: "10s", MaxElapsedTime: "60s", Multiplier: 2},
	}
	for _, tc := range []struct {
		name     string
		configer Configer
		destType common.DestinationType
		config   map[string]string
		exporter string
	}{
		{"http", &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig, "otlp_http/generic-d1"},
		{"grpc", &GenericOTLP{}, common.GenericOTLPDestinationType, map[string]string{genericOtlpUrlKey: "telescope:4317"}, "otlp_grpc/generic-d1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := renderWithSettings(t, tc.configer, tc.destType, tc.config, settings)
			require.NoError(t, err)
			exp := cfg.Exporters[tc.exporter].(GenericMap)
			assert.Equal(t, "10s", exp["timeout"])
			assert.Equal(t, GenericMap{
				"sizer": "bytes", "queue_size": int64(256) << 20, "num_consumers": 20,
				"batch": GenericMap{"sizer": "bytes", "flush_timeout": "1s", "min_size": int64(4) << 20, "max_size": int64(8) << 20},
			}, exp["sending_queue"])
			assert.Equal(t, GenericMap{"initial_interval": "1s", "max_interval": "10s", "max_elapsed_time": "60s", "multiplier": 2.0}, exp["retry_on_failure"])
		})
	}
}

// The queue size is counted in the unit: items (the default) as is, MiB as bytes.
func TestExporterSettingsQueueSizer(t *testing.T) {
	queue := func(sizer *Sizer) any {
		return renderOTLPHTTP(t, &ExporterSettings{Sizer: sizer})["sending_queue"]
	}
	assert.Equal(t, GenericMap{"sizer": "items", "queue_size": int64(50000)}, queue(byItems(50000, 0, 0)))
	assert.Equal(t, GenericMap{"sizer": "bytes", "queue_size": int64(32) << 20}, queue(byMiB(32, 0, 0)))
	assert.Equal(t, GenericMap{"num_consumers": 4},
		renderOTLPHTTP(t, &ExporterSettings{Sizer: byMiB(0, 0, 0), NumParallelExports: 4})["sending_queue"],
		"without a queue size the queue keeps its default size and unit")
}

func TestExporterSettingsRetryOff(t *testing.T) {
	off := false
	exp := renderOTLPHTTP(t, &ExporterSettings{Retry: &common.RetryOnFailure{Enabled: &off}})
	assert.Equal(t, GenericMap{"enabled": false}, exp["retry_on_failure"])
}

// LaunchDarkly sets its own batching inside sending_queue; the queue size is merged into it.
func TestExporterSettingsMergeIntoTheDestinationsQueue(t *testing.T) {
	cfg, err := renderWithSettings(t, &LaunchDarkly{}, common.LaunchDarklyDestinationType, map[string]string{},
		&ExporterSettings{Sizer: byMiB(64, 0, 0)})
	require.NoError(t, err)
	var queue GenericMap
	for name, e := range cfg.Exporters {
		if name == "otlphttp/launchdarkly-d1" {
			queue = e.(GenericMap)["sending_queue"].(GenericMap)
		}
	}
	require.NotNil(t, queue, "exporters: %v", cfg.Exporters)
	assert.Equal(t, "bytes", queue["sizer"])
	assert.Equal(t, int64(64)<<20, queue["queue_size"])
	assert.Equal(t, GenericMap{"sizer": "items", "min_size": 512, "max_size": 512}, queue["batch"])
}

func TestExporterSettingsInvalid(t *testing.T) {
	for name, settings := range map[string]*ExporterSettings{
		"exporterSettings.exportTimeout":                                    {ExportTimeout: "10"},
		"exporterSettings.sizer.byItems.queueSizeItems":                     {Sizer: byItems(-1, 0, 0)},
		"exporterSettings.numParallelExports":                               {NumParallelExports: -2},
		"exporterSettings.sizer must set one of byMiB or byItems, not both": {Sizer: &Sizer{ByMiB: &SizerMiB{}, ByItems: &SizerItems{}}},
		"exporterSettings.retry.maxElapsedTime":                             {Retry: &common.RetryOnFailure{MaxElapsedTime: "forever"}},
	} {
		_, err := renderWithSettings(t, &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig, settings)
		assert.ErrorContains(t, err, name)
	}
	// 0 means "retry forever" for the give-up time, and is allowed.
	_, err := renderWithSettings(t, &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig,
		&ExporterSettings{Retry: &common.RetryOnFailure{MaxElapsedTime: "0s"}})
	require.NoError(t, err)
}

func TestExporterSettingsLimits(t *testing.T) {
	queue := func(sizer *Sizer) *ExporterSettings {
		return &ExporterSettings{Sizer: sizer}
	}
	retry := func(initial, maxInterval, maxElapsed string) *ExporterSettings {
		return &ExporterSettings{Retry: &common.RetryOnFailure{InitialInterval: initial, MaxInterval: maxInterval, MaxElapsedTime: maxElapsed}}
	}
	multiplier := func(m float64) *ExporterSettings {
		return &ExporterSettings{Retry: &common.RetryOnFailure{Multiplier: m}}
	}
	for _, tc := range []struct {
		name     string
		settings *ExporterSettings
		err      string // empty: within the limits
	}{
		{"timeout at the bounds", &ExporterSettings{ExportTimeout: "1s"}, ""},
		{"timeout at the top", &ExporterSettings{ExportTimeout: "5m"}, ""},
		{"timeout too short", &ExporterSettings{ExportTimeout: "500ms"}, "exporterSettings.exportTimeout must be between 1s and 5m0s"},
		{"timeout too long", &ExporterSettings{ExportTimeout: "6m"}, "exporterSettings.exportTimeout must be between"},
		{"timeout zero", &ExporterSettings{ExportTimeout: "0s"}, "exporterSettings.exportTimeout must be between"},
		{"items at the top", queue(byItems(10_000_000, 0, 0)), ""},
		{"items over", queue(byItems(10_000_001, 0, 0)), "exporterSettings.sizer.byItems.queueSizeItems must be between 1 and 10000000"},
		{"MiB at the top", queue(byMiB(2048, 0, 0)), ""},
		{"MiB over", queue(byMiB(2049, 0, 0)), "exporterSettings.sizer.byMiB.queueSizeMiB must be between 1 and 2048"},
		{"parallel over", &ExporterSettings{NumParallelExports: 101}, "numParallelExports must be between 1 and 100"},
		{"retry in range", retry("100ms", "10m", "24h"), ""},
		{"first retry too soon", retry("50ms", "", ""), "initialInterval must be between"},
		{"max interval below first retry", retry("30s", "10s", ""), "maxInterval (10s) must be at least initialInterval (30s)"},
		{"give up before max interval", retry("", "1m", "30s"), "maxElapsedTime (30s) must be at least maxInterval (1m)"},
		{"give up too long", retry("", "", "25h"), "maxElapsedTime must be between 10s and 24h0m0s, or 0s"},
		{"never give up", retry("", "1m", "0s"), ""},
		// An unset setting is still compared, as the collector's default for it.
		{"give up before the default max interval", retry("", "", "15s"), "maxElapsedTime (15s) must be at least the collector's default max_interval (30s)"},
		{"give up one second under the default max interval", retry("", "", "29s"), "the collector's default max_interval (30s)"},
		{"give up exactly at the default max interval", retry("", "", "30s"), ""},
		{"max interval over the default give-up time", retry("", "10m", ""), "the collector's default max_elapsed_time (5m0s) must be at least maxInterval (10m)"},
		{"max interval at the default give-up time", retry("", "5m", ""), ""},
		{"give up before the first retry", retry("5m", "", "1m"), "maxElapsedTime (1m) must be at least initialInterval (5m)"},
		{"never give up with a long max interval", retry("", "10m", "0s"), ""},
		{"multiplier at the bounds", multiplier(1), ""},
		{"multiplier at the top", multiplier(10), ""},
		{"multiplier shrinks the wait", multiplier(0.5), "retry.multiplier must be between 1 and 10, got 0.5"},
		{"multiplier over", multiplier(10.5), "retry.multiplier must be between 1 and 10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderWithSettings(t, &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig, tc.settings)
			if tc.err == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.err)
			}
		})
	}
}

// The setters are shared with the node collector and the profiling exporter: only set fields are
// written, into the map the exporter already has.
func TestSetters(t *testing.T) {
	exp := GenericMap{"retry_on_failure": GenericMap{"enabled": false, "max_interval": "30s"}}
	SetTimeout(exp, "10s")
	SetRetry(exp, &common.RetryOnFailure{InitialInterval: "1s", Multiplier: 3})
	assert.Equal(t, GenericMap{"timeout": "10s", "retry_on_failure": GenericMap{"enabled": false, "max_interval": "30s", "initial_interval": "1s", "multiplier": 3.0}}, exp)

	exp = GenericMap{}
	SetTimeout(exp, "")
	SetRetry(exp, &common.RetryOnFailure{})
	SetRetry(exp, nil)
	SetSendingQueue(exp, SizerUnitMiB, 0, 0)
	SetBatch(exp, SizerUnitMiB, "", 0, 0)
	assert.Equal(t, GenericMap{}, exp, "nothing set, nothing written")
}

// Any batch field turns batching on. The batch always names the unit: without a queue size the
// queue counts requests, which batching rejects.
func TestExporterSettingsBatch(t *testing.T) {
	queue := renderOTLPHTTP(t, &ExporterSettings{FlushTimeout: "1s"})["sending_queue"]
	assert.Equal(t, GenericMap{"batch": GenericMap{"sizer": "items", "flush_timeout": "1s"}}, queue)

	queue = renderOTLPHTTP(t, &ExporterSettings{Sizer: byMiB(0, 4, 0)})["sending_queue"]
	assert.Equal(t, GenericMap{"batch": GenericMap{"sizer": "bytes", "min_size": int64(4) << 20}}, queue,
		"the unit applies to the batch even without a queue size")

	// Merged into a batch the destination already sets (LaunchDarkly: 512 items).
	cfg, err := renderWithSettings(t, &LaunchDarkly{}, common.LaunchDarklyDestinationType, map[string]string{}, &ExporterSettings{FlushTimeout: "1s"})
	require.NoError(t, err)
	q := cfg.Exporters["otlphttp/launchdarkly-d1"].(GenericMap)["sending_queue"].(GenericMap)
	assert.Equal(t, GenericMap{"sizer": "items", "min_size": 512, "max_size": 512, "flush_timeout": "1s"}, q["batch"])

	// The batch and the queue count the same unit, so a batch must fit in the queue.
	for _, tc := range []struct {
		name     string
		settings ExporterSettings
		err      string
	}{
		{"default min over an items queue", ExporterSettings{Sizer: byItems(1000, 0, 0), FlushTimeout: "1s"}, "the default batch min size (8192 items) must be at most exporterSettings.sizer.byItems.queueSizeItems (1000)"},
		{"min within an items queue", ExporterSettings{Sizer: byItems(10000, 5000, 0)}, ""},
		{"min over an items queue", ExporterSettings{Sizer: byItems(1000, 5000, 0)}, "byItems.batchSizeMinItems (5000) must be at most exporterSettings.sizer.byItems.queueSizeItems (1000)"},
		{"MiB batch in a MiB queue", ExporterSettings{Sizer: byMiB(64, 4, 0)}, ""},
		{"min over a MiB queue", ExporterSettings{Sizer: byMiB(2, 4, 0)}, "byMiB.batchSizeMinMiB (4) must be at most exporterSettings.sizer.byMiB.queueSizeMiB (2)"},
		{"MiB max below min", ExporterSettings{Sizer: byMiB(0, 8, 4)}, "byMiB.batchSizeMaxMiB (4) must be at least exporterSettings.sizer.byMiB.batchSizeMinMiB (8)"},
		{"default min in a MiB queue", ExporterSettings{Sizer: byMiB(1, 0, 0), FlushTimeout: "1s"}, ""},
		{"flush too short", ExporterSettings{FlushTimeout: "5ms"}, "flushTimeout must be between 10ms and 1m0s"},
		{"flush too long", ExporterSettings{FlushTimeout: "2m"}, "flushTimeout must be between"},
		{"items over", ExporterSettings{Sizer: byItems(0, 100_001, 0)}, "byItems.batchSizeMinItems must be between 1 and 100000"},
		{"MiB over", ExporterSettings{Sizer: byMiB(0, 0, 17)}, "byMiB.batchSizeMaxMiB must be between 1 and 16"},
		{"max below min", ExporterSettings{Sizer: byItems(0, 100, 10)}, "byItems.batchSizeMaxItems (10) must be at least exporterSettings.sizer.byItems.batchSizeMinItems (100)"},
		{"max below the default items min", ExporterSettings{Sizer: byItems(0, 0, 1000)}, "the default batch min size (8192 items) must be at most exporterSettings.sizer.byItems.batchSizeMaxItems (1000): set exporterSettings.sizer.byItems.batchSizeMinItems"},
		{"max at the default items min", ExporterSettings{Sizer: byItems(0, 0, 8192)}, ""},
		{"max below the default min, in MiB", ExporterSettings{Sizer: byMiB(0, 0, 1)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderWithSettings(t, &OTLPHttp{}, common.OtlpHttpDestinationType, otlpHTTPConfig, &tc.settings)
			if tc.err == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.err)
			}
		})
	}
}

package config

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/odigos-io/odigos/common"
)

// ExporterSetting is one part of a destination's spec.exporterSettings (ExporterSettings) that a
// destination type can offer. Each maps to one key of the exporter's config: timeout,
// sending_queue (and its batch) and retry_on_failure. The collector rejects a key an exporter
// doesn't declare, so a destination type lists the ones its exporters accept in its catalog entry
// (destinations spec.exporterSettings), and ValidateExporterSettings checks a destination against
// that list where one is saved: the API, the VM agent and test connection.
type ExporterSetting string

const (
	ExporterSettingTimeout ExporterSetting = "timeout"
	ExporterSettingQueue   ExporterSetting = "queue"
	ExporterSettingBatch   ExporterSetting = "batch"
	ExporterSettingRetry   ExporterSetting = "retry"
)

// ExporterSettingNames are all the exporter settings, in the order the catalog lists them.
var ExporterSettingNames = []ExporterSetting{ExporterSettingTimeout, ExporterSettingQueue, ExporterSettingBatch, ExporterSettingRetry}

// sizers maps a sizer unit to the collector's sizer, and the factor from the unit to the sizer's.
var sizers = map[SizerUnit]struct {
	sizer  string
	factor int64
}{
	SizerUnitItems: {"items", 1},
	SizerUnitMiB:   {"bytes", 1 << 20},
}

// sizerField is the path of one of the sizer's sizes, as the destination sets it, e.g.
// exporterSettings.sizer.byMiB.queueSizeMiB for ("queueSize", MiB).
func sizerField(size string, unit SizerUnit) string {
	if unit == SizerUnitMiB {
		return "exporterSettings.sizer.byMiB." + size + "MiB"
	}
	return "exporterSettings.sizer.byItems." + size + "Items"
}

// defaultBatchMinSizeItems is the collector's batch min_size when unset: 8192 in the batch's unit.
// Only items can exceed a small queue: in MiB the queue is at least 1 MiB, but 8192 bytes is a
// very small batch, so set batchSizeMinMiB when batching by MiB.
const defaultBatchMinSizeItems = 8192

// The collector's retry_on_failure durations when unset, from configretry.NewDefaultBackOffConfig.
// Odigos writes nothing for a setting the destination leaves unset, so the collector fills the key
// in with these and then compares them against the ones it was given.
const (
	defaultRetryInitialInterval = 5 * time.Second
	defaultRetryMaxInterval     = 30 * time.Second
	defaultRetryMaxElapsedTime  = 5 * time.Minute
)

// destinationRetry is the part of a destination's retry that changes something: retries are on
// by default, so enabled is kept only when false. It is nil when nothing changes.
func destinationRetry(r *common.RetryOnFailure) *common.RetryOnFailure {
	if r == nil {
		return nil
	}
	out := *r
	if out.Enabled != nil && *out.Enabled {
		out.Enabled = nil
	}
	if out == (common.RetryOnFailure{}) {
		return nil
	}
	return &out
}

// used are the settings that change something.
func (s *ExporterSettings) used() []ExporterSetting {
	if s == nil {
		return nil
	}
	_, queue, batchMin, batchMax := s.Sizer.Sizes()
	var out []ExporterSetting
	if s.ExportTimeout != "" {
		out = append(out, ExporterSettingTimeout)
	}
	if queue > 0 || s.NumParallelExports > 0 {
		out = append(out, ExporterSettingQueue)
	}
	if s.FlushTimeout != "" || batchMin > 0 || batchMax > 0 {
		out = append(out, ExporterSettingBatch)
	}
	if destinationRetry(s.Retry) != nil {
		out = append(out, ExporterSettingRetry)
	}
	return out
}

// ValidateExporterSettings checks a destination's settings: durations, sizes and the unit, and
// that each setting it changes is one the destination type offers.
func ValidateExporterSettings(in *ExporterSettings, offered []ExporterSetting) error {
	if err := ValidateExporterSettingsValues(in); err != nil {
		return err
	}
	for _, setting := range in.used() {
		if !slices.Contains(offered, setting) {
			return fmt.Errorf("this destination type does not support exporterSettings.%s", setting)
		}
	}
	return nil
}

// ExporterSettingsLimits are the bounds each exporter setting must be within. The UI's
// destination form (ui-kit cleanExporterSettings) uses the same ones.
var ExporterSettingsLimits = struct {
	Timeout, RetryInitialInterval, RetryMaxInterval, RetryMaxElapsedTime DurationRange
	RetryMultiplier                                                      struct{ Min, Max float64 }
	// QueueSize bounds the sizer's queue size, per unit. The queue lives in the collector's memory.
	QueueSize          map[SizerUnit]int
	NumParallelExports int
	BatchFlushTimeout  DurationRange
	// BatchSize bounds the sizer's batch sizes, per unit.
	BatchSize map[SizerUnit]int
}{
	Timeout:              DurationRange{time.Second, 5 * time.Minute},
	RetryInitialInterval: DurationRange{100 * time.Millisecond, 5 * time.Minute},
	RetryMaxInterval:     DurationRange{time.Second, 10 * time.Minute},
	// 0s is also allowed: retry until the data is sent or dropped from the queue.
	RetryMaxElapsedTime: DurationRange{10 * time.Second, 24 * time.Hour},
	// Below 1 the wait would shrink after each failure.
	RetryMultiplier: struct{ Min, Max float64 }{1, 10},
	QueueSize: map[SizerUnit]int{
		SizerUnitItems: 10_000_000,
		SizerUnitMiB:   2048,
	},
	NumParallelExports: 100,
	BatchFlushTimeout:  DurationRange{10 * time.Millisecond, time.Minute},
	BatchSize: map[SizerUnit]int{
		SizerUnitItems: 100_000,
		SizerUnitMiB:   16,
	},
}

// DurationRange is an inclusive range of durations.
type DurationRange struct{ Min, Max time.Duration }

// durationIn parses a duration setting and checks it is within r. zeroOK also allows 0.
func durationIn(name, value string, r DurationRange, zeroOK bool) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration such as 10s or 1m: %w", name, err)
	}
	if d == 0 && zeroOK {
		return 0, nil
	}
	if d < r.Min || d > r.Max {
		extra := ""
		if zeroOK {
			extra = ", or 0s"
		}
		return 0, fmt.Errorf("%s must be between %s and %s%s, got %q", name, r.Min, r.Max, extra, value)
	}
	return d, nil
}

// ValidateExporterSettingsValues checks a destination's settings: durations, sizes and the unit.
// Renderers run it before the destination's ModifyConfig, so a destination with an invalid value
// is left out of the config with that error.
func ValidateExporterSettingsValues(in *ExporterSettings) error {
	if in == nil {
		return nil
	}
	limits := ExporterSettingsLimits
	if in.ExportTimeout != "" {
		if _, err := durationIn("exporterSettings.exportTimeout", in.ExportTimeout, limits.Timeout, false); err != nil {
			return err
		}
	}
	if in.Sizer != nil && in.Sizer.ByMiB != nil && in.Sizer.ByItems != nil {
		return fmt.Errorf("exporterSettings.sizer must set one of byMiB or byItems, not both")
	}
	unit, queue, batchMin, batchMax := in.Sizer.Sizes()
	if queue < 0 || queue > limits.QueueSize[unit] {
		return fmt.Errorf("%s must be between 1 and %d, got %d", sizerField("queueSize", unit), limits.QueueSize[unit], queue)
	}
	if in.NumParallelExports < 0 || in.NumParallelExports > limits.NumParallelExports {
		return fmt.Errorf("exporterSettings.numParallelExports must be between 1 and %d, got %d", limits.NumParallelExports, in.NumParallelExports)
	}
	if err := validateBatch(in.FlushTimeout, unit, queue, batchMin, batchMax); err != nil {
		return err
	}
	return validateRetry(in.Retry)
}

// validateBatch checks the batch settings, counted in the sizer's unit. A batch must fit in the
// queue when the destination sizes it, since both count the same unit.
func validateBatch(flushTimeout string, unit SizerUnit, queue, batchMin, batchMax int) error {
	limits := ExporterSettingsLimits
	if flushTimeout != "" {
		if _, err := durationIn("exporterSettings.flushTimeout", flushTimeout, limits.BatchFlushTimeout, false); err != nil {
			return err
		}
	}
	sizeLimit := limits.BatchSize[unit]
	for _, f := range []struct {
		size  string
		value int
	}{{"batchSizeMin", batchMin}, {"batchSizeMax", batchMax}} {
		if f.value < 0 || f.value > sizeLimit {
			return fmt.Errorf("%s must be between 1 and %d, got %d", sizerField(f.size, unit), sizeLimit, f.value)
		}
	}
	if batchMax > 0 && batchMin > 0 && batchMax < batchMin {
		return fmt.Errorf("%s (%d) must be at least %s (%d)", sizerField("batchSizeMax", unit), batchMax, sizerField("batchSizeMin", unit), batchMin)
	}
	if unit == SizerUnitItems && batchMax > 0 && batchMin == 0 && batchMax < defaultBatchMinSizeItems {
		return fmt.Errorf("the default batch min size (%d items) must be at most %s (%d): set %s",
			defaultBatchMinSizeItems, sizerField("batchSizeMax", unit), batchMax, sizerField("batchSizeMin", unit))
	}
	if queue > 0 && batchMin > queue {
		return fmt.Errorf("%s (%d) must be at most %s (%d)", sizerField("batchSizeMin", unit), batchMin, sizerField("queueSize", unit), queue)
	}
	batching := flushTimeout != "" || batchMin > 0 || batchMax > 0
	if batching && unit == SizerUnitItems && queue > 0 && batchMin == 0 && queue < defaultBatchMinSizeItems {
		return fmt.Errorf("the default batch min size (%d items) must be at most %s (%d): set %s",
			defaultBatchMinSizeItems, sizerField("queueSize", unit), queue, sizerField("batchSizeMin", unit))
	}
	return nil
}

// effectiveRetry is the value the collector resolves a retry duration to, and how to name it in an
// error: the destination's own value, or the collector's default when it set none. As in the
// checks above, name is the full path for the setting an error is about and the short name for the
// one it is compared against.
func effectiveRetry(name, collectorKey, value string, parsed, def time.Duration) (time.Duration, string) {
	if value == "" {
		return def, fmt.Sprintf("the collector's default %s (%s)", collectorKey, def)
	}
	return parsed, fmt.Sprintf("%s (%s)", name, value)
}

// validateRetry checks the retry durations, their order and the multiplier.
func validateRetry(r *common.RetryOnFailure) error {
	if r == nil {
		return nil
	}
	limits := ExporterSettingsLimits
	var initial, maxInterval, maxElapsed time.Duration
	for _, f := range []struct {
		name   string
		r      DurationRange
		zeroOK bool
		value  string
		parsed *time.Duration
	}{
		{"exporterSettings.retry.initialInterval", limits.RetryInitialInterval, false, r.InitialInterval, &initial},
		{"exporterSettings.retry.maxInterval", limits.RetryMaxInterval, false, r.MaxInterval, &maxInterval},
		{"exporterSettings.retry.maxElapsedTime", limits.RetryMaxElapsedTime, true, r.MaxElapsedTime, &maxElapsed},
	} {
		if f.value != "" {
			d, err := durationIn(f.name, f.value, f.r, f.zeroOK)
			if err != nil {
				return err
			}
			*f.parsed = d
		}
	}
	if initial > 0 && maxInterval > 0 && maxInterval < initial {
		return fmt.Errorf("exporterSettings.retry.maxInterval (%s) must be at least initialInterval (%s)", r.MaxInterval, r.InitialInterval)
	}
	// The collector rejects a max_elapsed_time below either initial_interval or max_interval, and
	// it compares the values it resolved, so a setting the destination left unset is compared as
	// the collector's default for it. Anything it rejects fails the whole shared collector config,
	// taking every other destination down with it.
	initialEff, initialName := effectiveRetry("initialInterval", "initial_interval", r.InitialInterval, initial, defaultRetryInitialInterval)
	maxIntervalEff, maxIntervalName := effectiveRetry("maxInterval", "max_interval", r.MaxInterval, maxInterval, defaultRetryMaxInterval)
	maxElapsedEff, maxElapsedName := effectiveRetry("exporterSettings.retry.maxElapsedTime", "max_elapsed_time", r.MaxElapsedTime, maxElapsed, defaultRetryMaxElapsedTime)
	// 0 is "retry until the data is sent or dropped from the queue", which the collector exempts.
	if maxElapsedEff > 0 {
		if maxElapsedEff < initialEff {
			return fmt.Errorf("%s must be at least %s", maxElapsedName, initialName)
		}
		if maxElapsedEff < maxIntervalEff {
			return fmt.Errorf("%s must be at least %s", maxElapsedName, maxIntervalName)
		}
	}
	if m := r.Multiplier; m != 0 && (m < limits.RetryMultiplier.Min || m > limits.RetryMultiplier.Max) {
		return fmt.Errorf("exporterSettings.retry.multiplier must be between %g and %g, got %g", limits.RetryMultiplier.Min, limits.RetryMultiplier.Max, m)
	}
	return nil
}

// ApplyExporterSettings sets a destination's exporter settings on the exporters of its pipelines
// (what its configer's ModifyConfig returned), one collector key at a time, merging into what each
// exporter already sets. Check the settings with ValidateExporterSettingsValues before rendering
// the destination: an invalid value is skipped here.
func ApplyExporterSettings(cfg *Config, pipelines []string, s *ExporterSettings) {
	if s == nil {
		return
	}
	unit, queue, batchMin, batchMax := s.Sizer.Sizes()
	for _, name := range destinationExporters(cfg, pipelines) {
		exporterConf, ok := cfg.Exporters[name].(GenericMap)
		if !ok {
			continue
		}
		SetTimeout(exporterConf, s.ExportTimeout)
		SetRetry(exporterConf, destinationRetry(s.Retry))
		SetSendingQueue(exporterConf, unit, queue, s.NumParallelExports)
		SetBatch(exporterConf, unit, s.FlushTimeout, batchMin, batchMax)
	}
}

// destinationExporters lists the exporters of a destination's pipelines, sorted. A pipeline's
// exporters can also name connectors (Bonree's servicegraph); those are not exporters.
func destinationExporters(cfg *Config, pipelines []string) []string {
	set := map[string]bool{}
	for _, p := range pipelines {
		for _, e := range cfg.Service.Pipelines[p].Exporters {
			if _, isExporter := cfg.Exporters[e]; isExporter {
				set[e] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// The setters below write Odigos settings into an exporter's config, one collector key each. The
// node collector, the gateway's profiling exporter and the destinations share them. Unset values
// write nothing, keeping the exporter's current value or the collector's default, and a map the
// exporter already has (retry_on_failure, sending_queue, its batch) is merged into, not replaced.

// SetTimeout sets the exporter's timeout.
func SetTimeout(exporterConf GenericMap, timeout string) {
	if timeout != "" {
		exporterConf["timeout"] = timeout
	}
}

// SetRetry sets the exporter's retry_on_failure.
func SetRetry(exporterConf GenericMap, retry *common.RetryOnFailure) {
	if retry == nil {
		return
	}
	set := GenericMap{}
	if retry.Enabled != nil {
		set["enabled"] = *retry.Enabled
	}
	for key, v := range map[string]string{
		"initial_interval": retry.InitialInterval,
		"max_interval":     retry.MaxInterval,
		"max_elapsed_time": retry.MaxElapsedTime,
	} {
		if v != "" {
			set[key] = v
		}
	}
	if retry.Multiplier != 0 {
		set["multiplier"] = retry.Multiplier
	}
	if len(set) > 0 {
		maps.Copy(subMap(exporterConf, "retry_on_failure"), set)
	}
}

// SetSendingQueue sets the exporter's sending_queue size, counted in unit, and how many exports it
// sends at once.
func SetSendingQueue(exporterConf GenericMap, unit SizerUnit, size, numParallelExports int) {
	if size == 0 && numParallelExports == 0 {
		return
	}
	queue := subMap(exporterConf, "sending_queue")
	if size > 0 {
		queue["sizer"] = sizers[unit].sizer
		queue["queue_size"] = int64(size) * sizers[unit].factor
	}
	if numParallelExports > 0 {
		queue["num_consumers"] = numParallelExports
	}
}

// SetBatch turns on the sending_queue's batching when any value is set, counted in unit. The
// batch always names its sizer: without a queue size the queue counts requests, which batching
// rejects.
func SetBatch(exporterConf GenericMap, unit SizerUnit, flushTimeout string, minSize, maxSize int) {
	if flushTimeout == "" && minSize == 0 && maxSize == 0 {
		return
	}
	batch := subMap(subMap(exporterConf, "sending_queue"), "batch")
	batch["sizer"] = sizers[unit].sizer
	if flushTimeout != "" {
		batch["flush_timeout"] = flushTimeout
	}
	if minSize > 0 {
		batch["min_size"] = int64(minSize) * sizers[unit].factor
	}
	if maxSize > 0 {
		batch["max_size"] = int64(maxSize) * sizers[unit].factor
	}
}

// subMap returns conf[key] as a map, adding an empty one when it has none.
func subMap(conf GenericMap, key string) GenericMap {
	m, _ := conf[key].(GenericMap)
	if m == nil {
		m = GenericMap{}
		conf[key] = m
	}
	return m
}

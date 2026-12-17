package services

import (
	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/config"
	"github.com/odigos-io/odigos/destinations"
	"github.com/odigos-io/odigos/frontend/graph/model"
)

// ExporterSettingsFromInput converts the GraphQL input to a destination's spec.exporterSettings
// and checks it against what the destination type offers. A nil input returns nil and false:
// the caller keeps the destination's current settings. Input that sets nothing returns nil and
// true: the settings are cleared.
func ExporterSettingsFromInput(in *model.ExporterSettingsInput, destType *destinations.Destination) (*config.ExporterSettings, bool, error) {
	if in == nil {
		return nil, false, nil
	}
	out := &config.ExporterSettings{
		ExportTimeout:      deref(in.ExportTimeout),
		Sizer:              sizerFromInput(in.Sizer),
		NumParallelExports: deref(in.NumParallelExports),
		FlushTimeout:       deref(in.FlushTimeout),
	}
	if r := in.Retry; r != nil && (r.Enabled != nil || r.InitialInterval != nil || r.MaxInterval != nil || r.MaxElapsedTime != nil || r.Multiplier != nil) {
		out.Retry = &common.RetryOnFailure{
			Enabled:         r.Enabled,
			InitialInterval: deref(r.InitialInterval),
			MaxInterval:     deref(r.MaxInterval),
			MaxElapsedTime:  deref(r.MaxElapsedTime),
			Multiplier:      deref(r.Multiplier),
		}
	}
	if *out == (config.ExporterSettings{}) {
		return nil, true, nil
	}
	if err := config.ValidateExporterSettings(out, destType.Spec.ExporterSettings); err != nil {
		return nil, true, err
	}
	return out, true, nil
}

// sizerFromInput keeps the blocks that set a size: a unit with no size sets nothing, so it isn't
// stored. Both blocks set is passed on for validation to reject.
func sizerFromInput(in *model.ExporterSizerInput) *config.Sizer {
	if in == nil {
		return nil
	}
	out := &config.Sizer{}
	if m := in.ByMiB; m != nil && (m.QueueSizeMiB != nil || m.BatchSizeMinMiB != nil || m.BatchSizeMaxMiB != nil) {
		out.ByMiB = &config.SizerMiB{QueueSizeMiB: deref(m.QueueSizeMiB), BatchSizeMinMiB: deref(m.BatchSizeMinMiB), BatchSizeMaxMiB: deref(m.BatchSizeMaxMiB)}
	}
	if i := in.ByItems; i != nil && (i.QueueSizeItems != nil || i.BatchSizeMinItems != nil || i.BatchSizeMaxItems != nil) {
		out.ByItems = &config.SizerItems{QueueSizeItems: deref(i.QueueSizeItems), BatchSizeMinItems: deref(i.BatchSizeMinItems), BatchSizeMaxItems: deref(i.BatchSizeMaxItems)}
	}
	if out.ByMiB == nil && out.ByItems == nil {
		return nil
	}
	return out
}

// ExporterSettingsToModel converts a destination's spec.exporterSettings for GraphQL.
func ExporterSettingsToModel(in *config.ExporterSettings) *model.ExporterSettings {
	if in == nil {
		return nil
	}
	out := &model.ExporterSettings{
		ExportTimeout:      ptrIfSet(in.ExportTimeout),
		NumParallelExports: ptrIfSet(in.NumParallelExports),
		FlushTimeout:       ptrIfSet(in.FlushTimeout),
	}
	if sz := in.Sizer; sz != nil {
		out.Sizer = &model.ExporterSizer{}
		if m := sz.ByMiB; m != nil {
			out.Sizer.ByMiB = &model.ExporterSizerMiB{QueueSizeMiB: ptrIfSet(m.QueueSizeMiB), BatchSizeMinMiB: ptrIfSet(m.BatchSizeMinMiB), BatchSizeMaxMiB: ptrIfSet(m.BatchSizeMaxMiB)}
		}
		if i := sz.ByItems; i != nil {
			out.Sizer.ByItems = &model.ExporterSizerItems{QueueSizeItems: ptrIfSet(i.QueueSizeItems), BatchSizeMinItems: ptrIfSet(i.BatchSizeMinItems), BatchSizeMaxItems: ptrIfSet(i.BatchSizeMaxItems)}
		}
	}
	if r := in.Retry; r != nil {
		out.Retry = &model.ExporterRetrySettings{
			Enabled:         r.Enabled,
			InitialInterval: ptrIfSet(r.InitialInterval),
			MaxInterval:     ptrIfSet(r.MaxInterval),
			MaxElapsedTime:  ptrIfSet(r.MaxElapsedTime),
			Multiplier:      ptrIfSet(r.Multiplier),
		}
	}
	return out
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ptrIfSet[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// exporterSettingNames lists a destination type's offered exporter settings for the API.
func exporterSettingNames(settings []config.ExporterSetting) []string {
	out := make([]string, 0, len(settings))
	for _, s := range settings {
		out = append(out, string(s))
	}
	return out
}

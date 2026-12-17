package services

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/config"
	"github.com/odigos-io/odigos/destinations"
	"github.com/odigos-io/odigos/frontend/graph/model"
)

func exporterSettingsDestType(offered ...config.ExporterSetting) *destinations.Destination {
	d := &destinations.Destination{}
	d.Spec.ExporterSettings = offered
	return d
}

func TestExporterSettingsFromInputKeepAndClear(t *testing.T) {
	all := exporterSettingsDestType("timeout", "queue", "batch", "retry")

	got, set, err := ExporterSettingsFromInput(nil, all)
	require.NoError(t, err)
	assert.False(t, set, "no input keeps the current settings")
	assert.Nil(t, got)

	got, set, err = ExporterSettingsFromInput(&model.ExporterSettingsInput{Retry: &model.ExporterRetrySettingsInput{}}, all)
	require.NoError(t, err)
	assert.True(t, set, "input that sets nothing clears the settings")
	assert.Nil(t, got)

	got, set, err = ExporterSettingsFromInput(&model.ExporterSettingsInput{Sizer: &model.ExporterSizerInput{ByMiB: &model.ExporterSizerMiBInput{}}}, all)
	require.NoError(t, err)
	assert.True(t, set, "a unit without a size sets nothing, so it clears the settings")
	assert.Nil(t, got)
}

func TestExporterSettingsFromInputRoundTrip(t *testing.T) {
	timeout, flush, initial := "10s", "1s", "1s"
	size, parallel, minSize, maxSize := 64, 4, 2, 8
	multiplier := 2.5
	off := false
	in := &model.ExporterSettingsInput{
		ExportTimeout: &timeout, NumParallelExports: &parallel, FlushTimeout: &flush,
		Sizer: &model.ExporterSizerInput{ByMiB: &model.ExporterSizerMiBInput{QueueSizeMiB: &size, BatchSizeMinMiB: &minSize, BatchSizeMaxMiB: &maxSize}},
		Retry: &model.ExporterRetrySettingsInput{Enabled: &off, InitialInterval: &initial, Multiplier: &multiplier},
	}
	got, set, err := ExporterSettingsFromInput(in, exporterSettingsDestType("timeout", "queue", "batch", "retry"))
	require.NoError(t, err)
	require.True(t, set)
	assert.Equal(t, &config.ExporterSettings{
		ExportTimeout: "10s", NumParallelExports: 4, FlushTimeout: "1s",
		Sizer: &config.Sizer{ByMiB: &config.SizerMiB{QueueSizeMiB: 64, BatchSizeMinMiB: 2, BatchSizeMaxMiB: 8}},
		Retry: &common.RetryOnFailure{Enabled: &off, InitialInterval: "1s", Multiplier: 2.5},
	}, got)

	assert.Equal(t, &model.ExporterSettings{
		ExportTimeout: &timeout, NumParallelExports: &parallel, FlushTimeout: &flush,
		Sizer: &model.ExporterSizer{ByMiB: &model.ExporterSizerMiB{QueueSizeMiB: &size, BatchSizeMinMiB: &minSize, BatchSizeMaxMiB: &maxSize}},
		Retry: &model.ExporterRetrySettings{Enabled: &off, InitialInterval: &initial, Multiplier: &multiplier},
	}, ExporterSettingsToModel(got))
	assert.Nil(t, ExporterSettingsToModel(nil))
}

func TestExporterSettingsFromInputRejects(t *testing.T) {
	size, flush, bad := 64, "1s", "10"
	_, _, err := ExporterSettingsFromInput(&model.ExporterSettingsInput{Sizer: &model.ExporterSizerInput{ByItems: &model.ExporterSizerItemsInput{QueueSizeItems: &size}}}, exporterSettingsDestType("timeout", "retry"))
	assert.ErrorContains(t, err, "does not support exporterSettings.queue")

	_, _, err = ExporterSettingsFromInput(&model.ExporterSettingsInput{FlushTimeout: &flush}, exporterSettingsDestType("queue"))
	assert.ErrorContains(t, err, "does not support exporterSettings.batch")

	both := &model.ExporterSizerInput{ByMiB: &model.ExporterSizerMiBInput{QueueSizeMiB: &size}, ByItems: &model.ExporterSizerItemsInput{QueueSizeItems: &size}}
	_, _, err = ExporterSettingsFromInput(&model.ExporterSettingsInput{Sizer: both}, exporterSettingsDestType("queue"))
	assert.ErrorContains(t, err, "not both")

	_, _, err = ExporterSettingsFromInput(&model.ExporterSettingsInput{ExportTimeout: &bad}, exporterSettingsDestType("timeout"))
	assert.ErrorContains(t, err, "exporterSettings.exportTimeout")
}

package config

import "github.com/odigos-io/odigos/common"

// ExporterSettings tune how a destination's exporters send: the export timeout, the sending
// queue and its batching, and retries. Every field is optional; unset keeps the collector's
// default. These are advanced settings: they change how much memory the collector uses and how
// fast it sends, and the defaults suit most destinations. A destination offers only the settings
// its exporters accept (spec.exporterSettings in its catalog entry).
// +kubebuilder:object:generate=true
type ExporterSettings struct {
	// ExportTimeout is how long to wait for the destination to accept one export, as a duration
	// such as 10s or 1m, from 1s to 5m.
	// +optional
	ExportTimeout string `json:"exportTimeout,omitempty" yaml:"exportTimeout,omitempty"`

	// Sizer sizes the sending queue and its batches, in one unit: set byItems or byMiB, not both.
	// Unset keeps the collector's default queue of 1000 requests.
	// +optional
	Sizer *Sizer `json:"sizer,omitempty" yaml:"sizer,omitempty"`

	// NumParallelExports is how many exports are sent to the destination at the same time.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	NumParallelExports int `json:"numParallelExports,omitempty" yaml:"numParallelExports,omitempty"`

	// FlushTimeout sends a batch after this long even if it hasn't reached its minimum size, as a
	// duration from 10ms to 1m. Defaults to 200ms. Setting it, or a batch size in Sizer, turns
	// batching on.
	// +optional
	FlushTimeout string `json:"flushTimeout,omitempty" yaml:"flushTimeout,omitempty"`

	// Retry sets how failed exports are retried. Retries are on unless enabled is false. Limits:
	// initialInterval 100ms-5m, maxInterval 1s-10m (at least initialInterval), maxElapsedTime
	// 10s-24h (at least maxInterval) or 0s to retry until the data is sent or dropped,
	// multiplier 1-10.
	// +optional
	Retry *common.RetryOnFailure `json:"retry,omitempty" yaml:"retry,omitempty"`
}

// Sizer sizes the sending queue and its batches in one unit: items or MiB. Exactly one is set.
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="has(self.byMiB) != has(self.byItems)",message="set exactly one of byMiB or byItems"
type Sizer struct {
	// ByMiB counts memory: the most direct bound on the collector's memory, but measuring it costs
	// the collector extra CPU on every export.
	// +optional
	ByMiB *SizerMiB `json:"byMiB,omitempty" yaml:"byMiB,omitempty"`

	// ByItems counts spans, data points or log records.
	// +optional
	ByItems *SizerItems `json:"byItems,omitempty" yaml:"byItems,omitempty"`
}

// SizerItems sizes the queue and its batches in items. The limits are also in
// ExporterSettingsLimits.
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="!has(self.batchSizeMinItems) || !has(self.batchSizeMaxItems) || self.batchSizeMaxItems >= self.batchSizeMinItems",message="batchSizeMaxItems must be at least batchSizeMinItems"
// +kubebuilder:validation:XValidation:rule="!has(self.batchSizeMinItems) || !has(self.queueSizeItems) || self.batchSizeMinItems <= self.queueSizeItems",message="batchSizeMinItems must be at most queueSizeItems"
type SizerItems struct {
	// QueueSizeItems is the most items the sending queue holds. When it is full, new data is
	// dropped.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000000
	// +optional
	QueueSizeItems int `json:"queueSizeItems,omitempty" yaml:"queueSizeItems,omitempty"`

	// BatchSizeMinItems is the size a batch is sent at, at most QueueSizeItems. Defaults to 8192.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100000
	// +optional
	BatchSizeMinItems int `json:"batchSizeMinItems,omitempty" yaml:"batchSizeMinItems,omitempty"`

	// BatchSizeMaxItems splits larger batches, at least BatchSizeMinItems. Unset sends batches
	// whole.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100000
	// +optional
	BatchSizeMaxItems int `json:"batchSizeMaxItems,omitempty" yaml:"batchSizeMaxItems,omitempty"`
}

// SizerMiB sizes the queue and its batches in MiB. The limits are also in
// ExporterSettingsLimits.
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="!has(self.batchSizeMinMiB) || !has(self.batchSizeMaxMiB) || self.batchSizeMaxMiB >= self.batchSizeMinMiB",message="batchSizeMaxMiB must be at least batchSizeMinMiB"
// +kubebuilder:validation:XValidation:rule="!has(self.batchSizeMinMiB) || !has(self.queueSizeMiB) || self.batchSizeMinMiB <= self.queueSizeMiB",message="batchSizeMinMiB must be at most queueSizeMiB"
type SizerMiB struct {
	// QueueSizeMiB is the most memory the sending queue holds. When it is full, new data is
	// dropped.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2048
	// +optional
	QueueSizeMiB int `json:"queueSizeMiB,omitempty" yaml:"queueSizeMiB,omitempty"`

	// BatchSizeMinMiB is the size a batch is sent at, at most QueueSizeMiB. Defaults to 8192
	// bytes.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	// +optional
	BatchSizeMinMiB int `json:"batchSizeMinMiB,omitempty" yaml:"batchSizeMinMiB,omitempty"`

	// BatchSizeMaxMiB splits larger batches, at least BatchSizeMinMiB. Unset sends batches whole.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	// +optional
	BatchSizeMaxMiB int `json:"batchSizeMaxMiB,omitempty" yaml:"batchSizeMaxMiB,omitempty"`
}

// SizerUnit is the unit a Sizer counts.
type SizerUnit string

const (
	SizerUnitItems SizerUnit = "items"
	SizerUnitMiB   SizerUnit = "MiB"
)

// Sizes returns the unit and the sizes the sizer sets, 0 for those it leaves unset. A nil
// sizer, or one with neither block, counts items. With both blocks set (which the CRD rejects),
// byMiB wins; ExporterSettings validation reports it.
func (s *Sizer) Sizes() (unit SizerUnit, queue, batchMin, batchMax int) {
	switch {
	case s == nil:
		return SizerUnitItems, 0, 0, 0
	case s.ByMiB != nil:
		return SizerUnitMiB, s.ByMiB.QueueSizeMiB, s.ByMiB.BatchSizeMinMiB, s.ByMiB.BatchSizeMaxMiB
	case s.ByItems != nil:
		return SizerUnitItems, s.ByItems.QueueSizeItems, s.ByItems.BatchSizeMinItems, s.ByItems.BatchSizeMaxItems
	}
	return SizerUnitItems, 0, 0, 0
}

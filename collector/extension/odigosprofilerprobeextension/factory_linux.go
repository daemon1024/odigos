//go:build linux && (amd64 || arm64)

package odigosprofilerprobeextension

import (
	"context"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"

	"github.com/odigos-io/odigos/collector/extension/odigosprofilerprobeextension/internal/metadata"
)

// NewFactory returns the factory of the Odigos profiler probe extension.
func NewFactory() extension.Factory {
	return extension.NewFactory(
		metadata.Type,
		createDefaultConfig,
		createExtension,
		metadata.ExtensionStability,
	)
}

func createExtension(_ context.Context, set extension.Settings, cfg component.Config) (extension.Extension, error) {
	c := cfg.(*Config)
	return &profilerProbeExtension{probe: probe{
		logger:                   set.Logger,
		maxStacksPerSecondPerPID: c.MaxStacksPerSecondPerPID,
	}}, nil
}

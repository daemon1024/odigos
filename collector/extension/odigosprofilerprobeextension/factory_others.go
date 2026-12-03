//go:build !(linux && (amd64 || arm64))

package odigosprofilerprobeextension

import (
	"context"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"

	"github.com/odigos-io/odigos/collector/extension/odigosprofilerprobeextension/internal/metadata"
)

// NewFactory returns the factory of the Odigos profiler probe extension. The probe only works on
// Linux amd64/arm64, where the profiler runs; elsewhere the extension does nothing.
func NewFactory() extension.Factory {
	return extension.NewFactory(
		metadata.Type,
		createDefaultConfig,
		func(context.Context, extension.Settings, component.Config) (extension.Extension, error) {
			return struct {
				component.StartFunc
				component.ShutdownFunc
			}{}, nil
		},
		metadata.ExtensionStability,
	)
}

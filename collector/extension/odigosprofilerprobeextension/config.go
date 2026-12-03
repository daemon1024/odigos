package odigosprofilerprobeextension

import (
	"errors"

	"go.opentelemetry.io/collector/component"
)

const defaultMaxStacksPerSecondPerPID = 10

// Config configures the Odigos profiler probe extension.
type Config struct {
	// MaxStacksPerSecondPerPID caps the stacks one process can trigger per second.
	MaxStacksPerSecondPerPID uint32 `mapstructure:"max_stacks_per_second_per_pid"`
}

func (c *Config) Validate() error {
	if c.MaxStacksPerSecondPerPID == 0 {
		return errors.New("max_stacks_per_second_per_pid must be positive")
	}
	return nil
}

func createDefaultConfig() component.Config {
	return &Config{MaxStacksPerSecondPerPID: defaultMaxStacksPerSecondPerPID}
}

var _ component.Config = (*Config)(nil)

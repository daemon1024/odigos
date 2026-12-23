//go:build !linux

package discovery

import (
	"context"
	"errors"
	"log/slog"
)

// DetectorSource needs Linux; elsewhere Run fails. See detector_linux.go.
type DetectorSource struct {
	ProcRoot string
	Logger   *slog.Logger
	Ready    func()
}

// Run fails: process events need Linux.
func (DetectorSource) Run(context.Context, chan<- Hint) error {
	return errors.New("process events need Linux")
}

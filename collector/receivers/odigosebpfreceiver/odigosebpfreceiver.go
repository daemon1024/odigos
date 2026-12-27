package odigosebpfreceiver

import (
	"context"
	"fmt"
	"sync"

	"github.com/cilium/ebpf"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"

	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"

	"github.com/odigos-io/odigos/collector/receivers/odigosebpfreceiver/internal/metadata"
	"github.com/odigos-io/odigos/common/ebpf/unixfd"
)

type ebpfReceiver struct {
	config       *Config
	cancel       context.CancelFunc
	logger       *zap.Logger
	receiverType ReceiverType

	// Pipeline consumers for forwarding telemetry data
	nextTraces consumer.Traces
	nextLogs   consumer.Logs

	// Telemetry
	telemetry *metadata.TelemetryBuilder
	settings  receiver.Settings

	wg sync.WaitGroup
}

func (r *ebpfReceiver) Start(ctx context.Context, host component.Host) error {
	// Initialize telemetry
	telemetryBuilder, err := metadata.NewTelemetryBuilder(r.settings.TelemetrySettings)
	if err != nil {
		return fmt.Errorf("failed to create telemetry builder: %w", err)
	}
	r.telemetry = telemetryBuilder

	ctx, cancel := context.WithCancel(ctx)
	r.cancel = cancel

	switch r.receiverType {
	case ReceiverTypeTraces:
		r.startTracesReceiver(ctx)
	case ReceiverTypeLogs:
		r.startLogsReceiver(ctx)
	}

	return nil
}

func (r *ebpfReceiver) startTracesReceiver(ctx context.Context) {
	reader := &mapReader{logger: r.logger, readLoop: r.tracesReadLoop}
	client := &unixfd.Client{
		SocketPath: unixfd.DefaultSocketPath,
		Logger:     r.logger,
		Request:    unixfd.ReqGetTracesFD,
		OnConnect: func(maps []*ebpf.Map) {
			reader.stop()
			reader.start(ctx, maps)
		},
	}
	r.wg.Go(func() {
		defer reader.stop()
		client.Run(ctx)
	})
}

func (r *ebpfReceiver) startLogsReceiver(ctx context.Context) {
	attrCache := &logsAttrCache{cache: make(map[uint32]string)}
	reader := &mapReader{logger: r.logger, readLoop: func(ctx context.Context, m *ebpf.Map) error {
		return r.logsReadLoop(ctx, m, attrCache)
	}}
	// Read only once the first attributes arrive, as logs that are already queued would miss them.
	var unreadMaps []*ebpf.Map
	client := &unixfd.Client{
		SocketPath: unixfd.DefaultSocketPath,
		Logger:     r.logger,
		Request:    unixfd.ReqGetLogsFD,
		OnConnect: func(maps []*ebpf.Map) {
			reader.stop()
			unreadMaps = maps
		},
		OnNewLine: func(update string) {
			r.handleLogsAttrEvent(update, attrCache)
			if unreadMaps != nil {
				reader.start(ctx, unreadMaps)
				unreadMaps = nil
			}
		},
		OnDisconnect: func() {
			for _, m := range unreadMaps {
				m.Close()
			}
			unreadMaps = nil
		},
	}
	r.wg.Go(func() {
		defer reader.stop()
		client.Run(ctx)
	})
}

// mapReader reads an eBPF map in the background. It keeps reading while the client is disconnected,
// as the map can still hold data.
type mapReader struct {
	logger *zap.Logger
	// readLoop returns once ctx is canceled.
	readLoop func(ctx context.Context, m *ebpf.Map) error

	cancel  context.CancelFunc
	running sync.WaitGroup
}

func (r *mapReader) start(ctx context.Context, maps []*ebpf.Map) {
	if len(maps) != 1 {
		r.logger.Error("expected one eBPF map", zap.Int("received", len(maps)))
		for _, m := range maps {
			m.Close()
		}
		return
	}
	m := maps[0]
	r.logger.Info("reading a new eBPF map", zap.Stringer("map", m))

	ctx, r.cancel = context.WithCancel(ctx)
	r.running.Go(func() {
		defer m.Close()
		if err := r.readLoop(ctx, m); err != nil {
			r.logger.Error("failed to read the eBPF map", zap.Error(err))
		}
	})
}

// stop waits until the map is closed. It does nothing if no map is being read.
func (r *mapReader) stop() {
	if r.cancel != nil {
		r.cancel()
	}
	r.running.Wait()
}

// handleLogsAttrEvent parses "R<pid>:<attrs>" or "U<pid>" and updates the cache.
func (r *ebpfReceiver) handleLogsAttrEvent(line string, cache *logsAttrCache) {
	ev, ok := unixfd.DecodeAttrEvent(line)
	if !ok {
		return
	}
	switch ev.Type {
	case unixfd.AttrEventRegister:
		cache.set(ev.PID, ev.Attrs)
	case unixfd.AttrEventUnregister:
		cache.delete(ev.PID)
	}
}

func (r *ebpfReceiver) Shutdown(ctx context.Context) error {
	if r.cancel != nil {
		r.cancel()
	}

	// Cleanup telemetry
	if r.telemetry != nil {
		r.telemetry.Shutdown()
	}

	done := make(chan struct{})

	// Wait for all goroutines to finish in a separate goroutine
	// so we can respect the shutdown context timeout
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-ctx.Done():
		r.logger.Warn("odigos-ebpf: receiver shutdown did not finish before context was canceled")
		return ctx.Err()
	case <-done:
		r.logger.Info("odigos-ebpf: receiver shutdown complete")
		return nil
	}
}

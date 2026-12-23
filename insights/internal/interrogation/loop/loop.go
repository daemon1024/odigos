// Package loop runs on the insights leader: it flushes interrogation call
// trees into Postgres, deletes the data of workloads that are no longer
// instrumented, and sweeps the rules of interrogations that ended without
// settling them. It is also the interrogations' access to the cluster: the
// workloads' instrumentation and the rules a run creates.
package loop

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
)

const tickInterval = time.Minute

// tickTimeout bounds one tick.
const tickTimeout = 10 * time.Minute

// CallTreeFlusher copies call trees buffered in Redis into the interrogation store.
type CallTreeFlusher interface {
	Flush(ctx context.Context)
}

// Manager runs on the insights leader. It keeps the call trees interrogations
// read up to date, and settles the rules of runs that ended without doing so.
type Manager struct {
	// Client reads through the manager's cache: InstrumentationConfigs and
	// the rules other than a run's own.
	Client client.Client
	// Direct reads and writes the API server: a run's own rules, which a
	// run's budget counts and its end settles right after it wrote them.
	Direct client.Client
	Store  *store.Client
	Log    *commonlogger.OdigosLogger
	// CallTreeFlusher, when set, runs at the start of each tick so call trees
	// buffered in Redis reach the store.
	CallTreeFlusher CallTreeFlusher
	// Runs reads the runs whose rules the sweep settles. Nil skips the sweep.
	Runs Runs
}

// Run blocks until ctx is cancelled. Every minute it flushes call trees,
// deletes the data of workloads that are no longer instrumented and sweeps
// the interrogations' rules.
func (m *Manager) Run(ctx context.Context) {
	m.logInfo("interrogation loop started", "interval", tickInterval.String())

	m.tick(ctx)

	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			m.logInfo("interrogation loop stopped")
			return
		case <-ticker.C:
			m.tick(ctx)
		}
	}
}

func (m *Manager) tick(ctx context.Context) {
	if m.Store == nil {
		m.logWarn("skipping tick: interrogation store is nil")
		return
	}

	tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
	defer cancel()

	if m.CallTreeFlusher != nil {
		m.CallTreeFlusher.Flush(tickCtx)
	}

	sources, err := m.Store.ListSourcesWithTransactions(tickCtx)
	if err != nil {
		m.logWarn("failed to list sources with transactions", "error", err)
	}
	for _, source := range sources {
		if !source.K8SComplete() {
			continue
		}
		if err := m.deleteSourceIfGone(tickCtx, source); err != nil {
			m.logWarn("failed to check source",
				"namespace", source.Namespace,
				"kind", source.WorkloadKind,
				"name", source.WorkloadName,
				"container", source.ContainerName,
				"error", err,
			)
		}
	}
	m.sweep(tickCtx)
}

// deleteSourceIfGone deletes the call trees of a workload that is no longer
// instrumented.
func (m *Manager) deleteSourceIfGone(ctx context.Context, source store.SourceKey) error {
	_, err := instrumentationConfigForSource(ctx, m.Client, source)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get instrumentation config: %w", err)
	}
	if err := m.Store.DeleteSource(ctx, source); err != nil {
		return fmt.Errorf("delete source data: %w", err)
	}
	m.logInfo("deleted source data; instrumentation config not found",
		"namespace", source.Namespace,
		"kind", source.WorkloadKind,
		"name", source.WorkloadName,
	)
	return nil
}

func (m *Manager) logInfo(msg string, keysAndValues ...any) {
	if m.Log != nil {
		m.Log.Info(msg, keysAndValues...)
	}
}

func (m *Manager) logWarn(msg string, keysAndValues ...any) {
	if m.Log != nil {
		m.Log.Warn(msg, keysAndValues...)
	}
}

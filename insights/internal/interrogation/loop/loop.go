// Package loop runs on the insights leader: it flushes interrogation call
// trees into Postgres, deletes the data of workloads that are no longer
// instrumented, and writes the InstrumentationRules for the probes
// interrogations request.
package loop

import (
	"context"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
)

const tickInterval = time.Minute

// tickTimeout bounds one tick.
const tickTimeout = 10 * time.Minute

// probePollInterval is how often the reconciler looks for requested probes
// whose rule membership is out of date. Requests, reverts and expiry come
// from other goroutines, other replicas and the clock, so nothing signals them.
const probePollInterval = 2 * time.Second

// CallTreeFlusher copies call trees buffered in Redis into the interrogation store.
type CallTreeFlusher interface {
	Flush(ctx context.Context)
}

// Manager runs on the insights leader. It keeps the call trees interrogations
// read up to date, and is the only writer of the InstrumentationRules that
// hold the probes interrogations request.
type Manager struct {
	Client client.Client
	Store  *store.Client
	Log    *commonlogger.OdigosLogger
	// MaxProbesPerWorkload caps how many distinct custom probes may apply to
	// one workload. Zero uses DefaultMaxProbesPerWorkload.
	MaxProbesPerWorkload int
	// CallTreeFlusher, when set, runs at the start of each tick so call trees
	// buffered in Redis reach the store.
	CallTreeFlusher CallTreeFlusher
	// RuleEvents, when set, signals that an InstrumentationRule changed. The
	// manager then reconciles rules without waiting for the next tick, so a
	// deleted interrogation rule is recreated promptly.
	RuleEvents <-chan struct{}

	// requested overrides the database as the requested-probe store in tests.
	requested requestedProbeStore
	// reconcileNow asks the reconcile goroutine for a full pass. Run creates it.
	reconcileNow chan struct{}
}

// Run blocks until ctx is cancelled. Every minute it flushes call trees and
// deletes the data of workloads that are no longer instrumented, then asks
// for a full rule reconcile.
func (m *Manager) Run(ctx context.Context) {
	m.logInfo("interrogation loop started",
		"interval", tickInterval.String(),
		"max_probes_per_workload", m.maxProbes(),
	)

	m.reconcileNow = make(chan struct{}, 1)
	var wg sync.WaitGroup
	wg.Go(func() { m.runReconciler(ctx) })
	defer wg.Wait()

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

// runReconciler is the only goroutine that writes InstrumentationRules: a
// full pass after each tick and on rule events, and in between a poll of the
// workloads whose requested probes are not yet in or out of their rule.
func (m *Manager) runReconciler(ctx context.Context) {
	poll := time.NewTicker(probePollInterval)
	defer poll.Stop()
	backoff := map[workloadKey]probeRetry{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.RuleEvents:
			m.reconcileRulesNow(ctx)
		case <-m.reconcileNow:
			m.reconcileRulesNow(ctx)
		case <-poll.C:
			m.reconcilePendingProbes(ctx, backoff, time.Now())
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
	// Rules are written by the reconcile goroutine. A pass already asked for
	// covers this tick too.
	select {
	case m.reconcileNow <- struct{}{}:
	default:
	}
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

// reconcileRulesNow runs a full rule reconcile. Only the reconcile goroutine
// calls it, so rule writes stay single-writer.
func (m *Manager) reconcileRulesNow(ctx context.Context) {
	if m.Store == nil {
		return
	}
	reconcileCtx, cancel := context.WithTimeout(ctx, tickInterval)
	defer cancel()
	m.reconcileRules(reconcileCtx)
}

func (m *Manager) maxProbes() int {
	if m.MaxProbesPerWorkload < 1 {
		return DefaultMaxProbesPerWorkload
	}
	return m.MaxProbesPerWorkload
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

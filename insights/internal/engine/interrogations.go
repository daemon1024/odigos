package engine

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/odigos-io/odigos/common/collector/sourceidentity"
	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// interrogationTrafficLogEvery is how often a transaction of an open
// interrogation is logged while its traffic goes on.
const interrogationTrafficLogEvery = 10 * time.Second

// interrogationSampleEvery is how often a trace of a transaction of an open
// interrogation is offered for keeping. It is short so a round can fill its
// share of repo.InterrogationSamplesPerRound while it lasts.
const interrogationSampleEvery = time.Second

// maxInterrogationTrafficEntries bounds the transactions whose last log and
// sample times are kept; past it they are all forgotten.
const maxInterrogationTrafficEntries = 1000

// activeInterrogations finds the open interrogation on a workload.
// *interrogation.ActiveInterrogations is the one main installs.
type activeInterrogations interface {
	Lookup(namespace, kind, name string) (interrogation.ActiveInterrogation, bool)
}

// SetActiveInterrogations installs the open interrogations the replica keeps
// in memory. Nil leaves the traffic check off.
func (e *Engine) SetActiveInterrogations(active activeInterrogations) {
	if e == nil {
		return
	}
	e.interrogations = active
}

type interrogationTrafficKey struct {
	interrogationID string
	transactionID   int64
}

type interrogationTrafficEntry struct {
	loggedAt, sampledAt time.Time
	// traces is how many traces carried the transaction since loggedAt.
	traces int
}

// interrogationTraffic rate-limits the log and the samples of transactions of
// open interrogations seen in the traffic.
type interrogationTraffic struct {
	mu      sync.Mutex
	entries map[interrogationTrafficKey]*interrogationTrafficEntry
}

// recordInterrogationTraffic handles a transaction of the trace that an open
// interrogation covers: it keeps t, the transaction's sub-trace, under
// repo.InterrogationSampleReason for the run's current round, and logs it.
// The caps count per transaction, so each transaction keeps its share of the
// round's repo.InterrogationSamplesPerRound. Which traces a round keeps is
// interrogationSampleEligible's.
func (e *Engine) recordInterrogationTraffic(ctx context.Context, t *Trace, tx repo.Transaction) {
	run, ok := e.interrogationOf(tx)
	if !ok {
		return
	}
	eligible := interrogationSampleEligible(t, run)
	seen := e.interrogationTraffic.note(interrogationTrafficKey{run.ID, tx.ID}, e.clock(), eligible)
	if seen.sample {
		e.keepSample(ctx, t, tx, repo.InterrogationSampleReason(run.ID, run.Round), interrogationSamplesPerTransaction(run), nil)
	}
	if !seen.log || e.logger == nil {
		return
	}
	namespace := tx.SourceIdentity[semconv.K8SNamespaceName]
	kind, name := sourceidentity.K8sWorkloadKindAndNameFromResourceAttributesMap(tx.SourceIdentity)
	e.logger.Info("transaction of an active interrogation in the traffic",
		"interrogation", run.ID,
		"round", run.Round,
		"transaction", tx.ID,
		"namespace", namespace,
		"kind", kind,
		"name", name,
		"traces", seen.traces,
	)
}

// interrogationOf returns the open interrogation that covers the transaction:
// the one on its workload, whose transactions include its id.
func (e *Engine) interrogationOf(tx repo.Transaction) (interrogation.ActiveInterrogation, bool) {
	if e.interrogations == nil {
		return interrogation.ActiveInterrogation{}, false
	}
	namespace := tx.SourceIdentity[semconv.K8SNamespaceName]
	kind, name := sourceidentity.K8sWorkloadKindAndNameFromResourceAttributesMap(tx.SourceIdentity)
	run, ok := e.interrogations.Lookup(namespace, kind, name)
	if !ok || !slices.Contains(run.TransactionIDs, tx.ID) {
		return interrogation.ActiveInterrogation{}, false
	}
	return run, true
}

// interrogationSampleEligible says whether a round keeps t, a trace of a
// transaction the run covers:
//   - round 0, while the run is queued: never.
//   - round 1: always, as the traffic before any probe of the run.
//   - later rounds: only when every span of the transaction's own service
//     invocation carries the run's id with this round as its highest round in
//     the interrogation attributes, so the trace ran with the changes this
//     round examines. Each of the run's rules labels the round after the one
//     that created it, so a span also lists the rounds of older rules.
func interrogationSampleEligible(t *Trace, run interrogation.ActiveInterrogation) bool {
	switch {
	case run.Round < 1:
		return false
	case run.Round == 1:
		return true
	}
	if len(t.ServiceInvocationSpans) == 0 {
		return false
	}
	for _, s := range t.ServiceInvocationSpans {
		if spanInterrogationRound(s, run.ID) != run.Round {
			return false
		}
	}
	return true
}

// spanInterrogationRound is the highest round the span's interrogation
// attributes give the run's id, matched by index in the two lists; 0 when
// they give it none.
func spanInterrogationRound(s *Span, id string) int {
	ids := strings.Split(s.Attr(semconv.InterrogationIDs), semconv.InterrogationListSeparator)
	rounds := strings.Split(s.Attr(semconv.InterrogationRounds), semconv.InterrogationListSeparator)
	highest := 0
	for i, v := range ids {
		if v != id || i >= len(rounds) {
			continue
		}
		if r, err := strconv.Atoi(rounds[i]); err == nil {
			highest = max(highest, r)
		}
	}
	return highest
}

// interrogationSamplesPerTransaction is each transaction's share of the
// traces a round keeps, rounded up so the round can reach the cap.
func interrogationSamplesPerTransaction(run interrogation.ActiveInterrogation) int {
	n := max(len(run.TransactionIDs), 1)
	return (repo.InterrogationSamplesPerRound + n - 1) / n
}

// trafficNote is what to do with one trace of a transaction.
type trafficNote struct {
	// log is whether to log it now, and traces the traces counted since the
	// last log, this one included.
	log    bool
	traces int
	// sample is whether to offer the trace for keeping.
	sample bool
}

// note counts a trace of key and reports whether to log it and whether to
// offer it as a sample. Only an eligible trace is offered; its offer advances
// the sample interval whether or not the trace is kept, so a transaction at
// its cap is not offered on every trace, and an ineligible one does not take
// the slot of an eligible one.
func (t *interrogationTraffic) note(key interrogationTrafficKey, now time.Time, eligible bool) trafficNote {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil || len(t.entries) >= maxInterrogationTrafficEntries {
		t.entries = map[interrogationTrafficKey]*interrogationTrafficEntry{}
	}
	entry := t.entries[key]
	if entry == nil {
		entry = &interrogationTrafficEntry{}
		t.entries[key] = entry
	}
	entry.traces++
	var n trafficNote
	if eligible && now.Sub(entry.sampledAt) >= interrogationSampleEvery {
		entry.sampledAt, n.sample = now, true
	}
	if now.Sub(entry.loggedAt) >= interrogationTrafficLogEvery {
		n.log, n.traces = true, entry.traces
		entry.loggedAt, entry.traces = now, 0
	}
	return n
}

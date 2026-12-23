package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// storedTraces is the part of the repo InterrogationSamples reads.
type storedTraces interface {
	ListObservationsByTransaction(ctx context.Context, transactionID int64, sampleReason string, limit int) ([]repo.Observation, error)
	GetObservationByReasonAndTrace(ctx context.Context, transactionID int64, sampleReason, traceID string) (repo.Observation, bool, error)
}

// maxDecodedRuns is how many runs' rounds InterrogationSamples keeps decoded.
// Past it the run read least recently is forgotten and decodes its round again
// on its next poll.
const maxDecodedRuns = 10

// InterrogationSamples reads the requests an interrogation's rounds sampled:
// the traces recordInterrogationTraffic stored for them.
//
// A stored trace has no size bound: a probe on a hot function adds thousands
// of spans to each request. So traces are fetched and decoded one at a time,
// and each only once: a run's round is polled while it fills, and what a
// trace decodes to is kept for the run's last round read.
type InterrogationSamples struct {
	repo storedTraces

	mu   sync.Mutex
	runs map[string]*decodedRound
	// reads counts RoundSamples calls, to forget the run read least recently.
	reads uint64
}

// decodedRound is what a run's round's stored traces decoded to, by
// transaction and trace id. A trace that measures nothing is held as nil.
type decodedRound struct {
	round    int
	lastRead uint64
	traces   map[int64]map[string]*interrogation.SampledRequest
}

var _ interrogation.Samples = (*InterrogationSamples)(nil)

func NewInterrogationSamples(r storedTraces) *InterrogationSamples {
	return &InterrogationSamples{repo: r, runs: map[string]*decodedRound{}}
}

// RoundSamples returns the requests stored for the run's round in each of
// transactionIDs, its scope. A transaction that cannot be read is left out,
// and the error is returned with the others.
func (is *InterrogationSamples) RoundSamples(ctx context.Context, runID string, round int, transactionIDs []int64) (interrogation.Sampled, error) {
	reason := repo.InterrogationSampleReason(runID, round)
	share := interrogationSamplesPerTransaction(interrogation.ActiveInterrogation{TransactionIDs: transactionIDs})
	out := interrogation.Sampled{Requests: map[int64][]interrogation.SampledRequest{}, Full: len(transactionIDs) > 0}
	var errs []error
	for _, id := range transactionIDs {
		reqs, stored, err := is.transactionSamples(ctx, runID, round, reason, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("traces %s of transaction %d: %w", reason, id, err))
			out.Full = false
			continue
		}
		out.Full = out.Full && stored >= share
		out.Requests[id] = reqs
	}
	return out, errors.Join(errs...)
}

// transactionSamples returns the requests stored for one transaction of the
// run's round, and how many traces are stored. It decodes only the traces it
// has not decoded before.
func (is *InterrogationSamples) transactionSamples(ctx context.Context, runID string, round int, reason string, id int64) ([]interrogation.SampledRequest, int, error) {
	// A round stores no more than this of all its transactions.
	rows, err := is.repo.ListObservationsByTransaction(ctx, id, reason, repo.InterrogationSamplesPerRound)
	if err != nil {
		return nil, 0, err
	}
	decoded := is.decoded(runID, round, id)
	reqs := make([]interrogation.SampledRequest, 0, len(rows))
	for _, o := range rows {
		r, seen := decoded[o.TraceID]
		if !seen {
			full, ok, err := is.repo.GetObservationByReasonAndTrace(ctx, id, reason, o.TraceID)
			if err != nil {
				return nil, 0, err
			}
			if !ok {
				// Deleted since it was listed: it is not stored.
				continue
			}
			if req, ok := decodeSampledRequest(full.TraceID, full.RawOTLP, runID); ok {
				r = &req
			}
			is.keep(runID, round, id, o.TraceID, r)
		}
		if r != nil {
			reqs = append(reqs, *r)
		}
	}
	return reqs, len(rows), nil
}

// decoded is a copy of the requests decoded so far from the transaction's
// traces in the run's round. Reading another round forgets the run's last.
func (is *InterrogationSamples) decoded(runID string, round int, id int64) map[string]*interrogation.SampledRequest {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.reads++
	d := is.runs[runID]
	if d == nil || d.round != round {
		if d == nil && len(is.runs) >= maxDecodedRuns {
			is.forgetLeastRecent()
		}
		d = &decodedRound{round: round, traces: map[int64]map[string]*interrogation.SampledRequest{}}
		is.runs[runID] = d
	}
	d.lastRead = is.reads
	return maps.Clone(d.traces[id])
}

// keep holds what a trace of the run's round decoded to, unless the run has
// moved to another round since.
func (is *InterrogationSamples) keep(runID string, round int, id int64, traceID string, r *interrogation.SampledRequest) {
	is.mu.Lock()
	defer is.mu.Unlock()
	d := is.runs[runID]
	if d == nil || d.round != round {
		return
	}
	if d.traces[id] == nil {
		d.traces[id] = map[string]*interrogation.SampledRequest{}
	}
	d.traces[id][traceID] = r
}

func (is *InterrogationSamples) forgetLeastRecent() {
	var oldest string
	for id, d := range is.runs {
		if oldest == "" || d.lastRead < is.runs[oldest].lastRead {
			oldest = id
		}
	}
	delete(is.runs, oldest)
}

// decodeSampledRequest measures a stored sub-trace: the probe spans of its
// entry's own service invocation and the entry, and renders it as the text
// the model reads. A trace that does not decode, or whose entry is not
// java-ebpf, measures nothing.
func decodeSampledRequest(traceID string, raw []byte, runID string) (interrogation.SampledRequest, bool) {
	var td tracepb.TracesData
	if err := proto.Unmarshal(raw, &td); err != nil {
		return interrogation.SampledRequest{}, false
	}
	traces := decodeTraceTrees(&td, nil)
	if len(traces) != 1 || !isJavaEbpfInstrumentation(traces[0].Root) {
		return interrogation.SampledRequest{}, false
	}
	t := traces[0]
	t.ServiceInvocationSpans = serviceEntrySpans(t)[0].ServiceInvocationSpans
	m := serviceInvocationMeasures(t)
	return interrogation.SampledRequest{
		TraceID: traceID,
		Entry:   m.entry,
		Sites:   interrogation.SumProbes(m.probes),
		Text:    invocationText(traceID, t),
		Probed:  slices.ContainsFunc(t.ServiceInvocationSpans, func(s *Span) bool { return carriesInterrogation(s, runID) }),
	}, true
}

// carriesInterrogation says whether the span ran with a probe of the run.
func carriesInterrogation(s *Span, id string) bool {
	return id != "" && slices.Contains(strings.Split(s.Attr(semconv.InterrogationIDs), semconv.InterrogationListSeparator), id)
}

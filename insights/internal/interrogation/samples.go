package interrogation

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/odigos-io/odigos/insights/internal/interrogation/measure"
)

// Samples is *engine.InterrogationSamples: the requests sampled in a run's
// round, from the traces ingest stored for it.
type Samples interface {
	RoundSamples(ctx context.Context, runID string, round int, transactionIDs []int64) (Sampled, error)
}

// Sampled is a round's stored traces, one request each, by transaction.
type Sampled struct {
	// Requests has every transaction that could be read, also one with no
	// trace stored.
	Requests map[int64][]SampledRequest
	// Full is whether every transaction holds its share of the round's
	// traces, so no more will be stored.
	Full bool
}

// SampledRequest is one stored trace: its entry span and the probe spans of
// its own service invocation. The entry's message is as the application wrote
// it.
type SampledRequest struct {
	TraceID string
	Entry   measure.Sample
	// Sites sums the probe spans by probed function, as SumProbes does. A
	// probe on a hot function can add thousands of spans to one request.
	Sites map[string]*measure.Measure
	// Text is the invocation as the model reads it, "" when it is the entry
	// alone.
	Text string
	// Probed is whether a span of the invocation ran with a probe of the run.
	Probed bool
}

// Why a request is picked to be shown whole.
const (
	pickSlowest = "slowest"
	pickMedian  = "median"
	pickError   = "error"
)

// summarize sums requests by transaction, leaving out the probed ones when
// skipProbed, and picks the requests of each to show whole. It sums in trace
// id order, so which error messages a measure keeps does not depend on the
// order a source returns the requests in.
func summarize(requests map[int64][]SampledRequest, skipProbed bool) measure.Timings {
	out := measure.Timings{}
	for txID, reqs := range requests {
		tx := &measure.Transaction{Sites: map[string]*measure.Measure{}}
		var counted []SampledRequest
		for _, r := range slices.SortedFunc(slices.Values(reqs), func(a, b SampledRequest) int { return strings.Compare(a.TraceID, b.TraceID) }) {
			if skipProbed && r.Probed {
				continue
			}
			counted = append(counted, r)
			tx.Entry.Add(cleaned(r.Entry))
			for site, s := range r.Sites {
				m := tx.Sites[site]
				if m == nil {
					m = &measure.Measure{}
					tx.Sites[site] = m
				}
				m.Merge(s)
			}
		}
		if tx.Entry.N == 0 {
			continue
		}
		tx.Entry.SortErrors()
		for _, m := range tx.Sites {
			m.SortErrors()
		}
		tx.Traces = pickTraces(counted)
		out[strconv.FormatInt(txID, 10)] = tx
	}
	return out
}

// SumProbes sums one request's probe spans by probed function, leaving out a
// span without one. Summed this way, a function's error messages past the
// first measure.MaxErrors in one request go uncounted, even ones another
// request had.
func SumProbes(probes []measure.Sample) map[string]*measure.Measure {
	out := map[string]*measure.Measure{}
	for _, p := range probes {
		if p.Site == "" {
			continue
		}
		m := out[p.Site]
		if m == nil {
			m = &measure.Measure{}
			out[p.Site] = m
		}
		m.Add(cleaned(p))
	}
	return out
}

// pickTraces picks the requests shown whole: the slowest, and one near the
// median, or a failed one when some failed. A request whose invocation is its
// entry alone shows nothing. Ties break by trace id.
func pickTraces(reqs []SampledRequest) []measure.Trace {
	var shown []SampledRequest
	for _, r := range reqs {
		if r.Text != "" {
			shown = append(shown, r)
		}
	}
	if len(shown) == 0 {
		return nil
	}
	slices.SortStableFunc(shown, func(a, b SampledRequest) int {
		return cmp.Or(cmp.Compare(a.Entry.DurUs, b.Entry.DurUs), strings.Compare(a.TraceID, b.TraceID))
	})
	slowest := shown[len(shown)-1]
	out := []measure.Trace{{TraceID: slowest.TraceID, Pick: pickSlowest, Text: slowest.Text}}
	rest, pick := shown, pickMedian
	if failed := slices.DeleteFunc(slices.Clone(shown[:len(shown)-1]), func(r SampledRequest) bool { return !r.Entry.Err }); len(failed) > 0 {
		rest, pick = failed, pickError
	}
	if r := rest[(len(rest)-1)/2]; r.TraceID != slowest.TraceID {
		out = append(out, measure.Trace{TraceID: r.TraceID, Pick: pick, Text: r.Text})
	}
	return out
}

// cleaned is s with its error message as the run may store and send it.
func cleaned(s measure.Sample) measure.Sample {
	s.Msg = measure.CleanMessage(s.Msg)
	return s
}

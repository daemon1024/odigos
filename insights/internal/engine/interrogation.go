package engine

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/odigos-io/odigos/common/collector/sourceidentity"
	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/measure"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

const javaEbpfDistroName = "java-ebpf-instrumentations"

// SetInterrogation installs the optional Redis call-tree correlator.
// Nil is a no-op (correlation stays off). Called from main after Open when
// INTERROGATION_ENABLED is set (insights.interrogation.enabled).
func (e *Engine) SetInterrogation(c *interrogation.Client) {
	if e == nil {
		return
	}
	e.interrogation = c
}

// recordInterrogation queues one trace's service invocations for Redis call-tree
// correlation, once per trace from Process. Each invocation is built from a
// sub-trace processOne resolved and admitted, so the call tree's transaction id
// is the inventory's (source_identity, written on the baseline flush) and a
// dropped identity never gets a call tree it could not be analyzed under. Off
// the scoring hot path: Record is non-blocking, and Redis runs on the batcher
// flush.
func (e *Engine) recordInterrogation(traceID string, invocations []interrogation.ServiceInvocation) {
	if e == nil || e.interrogation == nil || traceID == "" || len(invocations) == 0 {
		return
	}
	e.interrogation.Record(interrogation.TraceBatch{
		TraceID:            traceID,
		ServiceInvocations: invocations,
	})
}

// interrogationServiceInvocation builds the correlation entry for the sub-transaction
// sub. Only java-ebpf entries whose transaction has a complete k8s source
// identity qualify. Its spans are the entry's own invocation, so stacks of
// downstream services or of later calls back into the same service stay out.
func interrogationServiceInvocation(sub *Trace, tx repo.Transaction) (interrogation.ServiceInvocation, bool) {
	entry := sub.Root
	if !isJavaEbpfInstrumentation(entry) {
		return interrogation.ServiceInvocation{}, false
	}
	// Interrogation instruments k8s workload containers only.
	if _, err := sourceidentity.K8sSourceKeyFromResourceAttributesMap(tx.SourceIdentity); err != nil {
		return interrogation.ServiceInvocation{}, false
	}
	spanIDs := serviceInvocationSpanIDs(sub)
	if len(spanIDs) == 0 {
		return interrogation.ServiceInvocation{}, false
	}
	return interrogation.ServiceInvocation{
		SourceIdentity: tx.SourceIdentity,
		TransactionID:  strconv.FormatInt(tx.ID, 10),
		SpanIDs:        spanIDs,
	}, true
}

func isJavaEbpfInstrumentation(s *Span) bool {
	return s != nil && s.Attr(semconv.TelemetryDistroName) == javaEbpfDistroName
}

// serviceInvocationSpanIDs returns the hex span ids of sub's own service
// invocation, for Redis stack matching.
func serviceInvocationSpanIDs(sub *Trace) []string {
	out := make([]string, 0, len(sub.ServiceInvocationSpans))
	for _, s := range sub.ServiceInvocationSpans {
		if s.SpanID != "" {
			out = append(out, s.SpanID)
		}
	}
	return out
}

// sampledInvocation is a sub-trace's own service invocation as an interrogation
// reads it: the entry and its descendants down to the next service entry
// that start inside the entry. Work that starts before the entry or after it
// ended is another request's, so it is left out with its subtree.
type sampledInvocation struct {
	entry *Span
	in    map[*Span]bool
}

func newSampledInvocation(sub *Trace) sampledInvocation {
	in := make(map[*Span]bool, len(sub.ServiceInvocationSpans))
	for _, s := range sub.ServiceInvocationSpans {
		in[s] = true
	}
	return sampledInvocation{entry: sub.Root, in: in}
}

// children is the part of s's children in the invocation.
func (inv sampledInvocation) children(s *Span) []*Span {
	var out []*Span
	for _, c := range s.Children {
		if inv.in[c] && c.StartUnix >= inv.entry.StartUnix && c.StartUnix <= inv.entry.EndUnix {
			out = append(out, c)
		}
	}
	return out
}

// micros is the time from start to end, with end clipped to the entry's.
func (inv sampledInvocation) micros(start, end uint64) int64 {
	end = min(end, inv.entry.EndUnix)
	if end <= start {
		return 0
	}
	return int64((end - start) / uint64(time.Microsecond))
}

// invocationMeasures is what one request's invocation measured.
type invocationMeasures struct {
	entry  measure.Sample
	probes []measure.Sample
}

// serviceInvocationMeasures measures sub's own service invocation: its entry
// and each probe span.
func serviceInvocationMeasures(sub *Trace) invocationMeasures {
	w := measureWalk{sampledInvocation: newSampledInvocation(sub), spans: 1}
	w.out.entry, _ = w.hold(sub.Root, "")
	w.out.entry.Err = sub.Root.StatusCode == tracepb.Status_STATUS_CODE_ERROR || httpStatus(sub.Root) >= 500
	w.out.entry.Spans = w.spans
	return w.out
}

type measureWalk struct {
	sampledInvocation
	out invocationMeasures
	// spans is the spans walked, the entry's included.
	spans int64
}

// hold measures s, the entry or a probe span, and returns the start and end
// of s and of each probe span under it. Its self time is the time no probe
// under it covers, so time in a probe is not also counted in the entry or the
// probe above it.
func (w *measureWalk) hold(s *Span, site string) (measure.Sample, [][2]uint64) {
	var probes [][2]uint64
	w.below(s, &probes)
	start, end := s.StartUnix, min(s.EndUnix, w.entry.EndUnix)
	sm := measure.Sample{Site: site, DurUs: w.micros(start, end)}
	if end > start {
		sm.SelfUs = toMicros(end - start - covered(union(probes, start, end)))
	}
	if s.StatusCode == tracepb.Status_STATUS_CODE_ERROR {
		sm.Err, sm.Msg = true, s.StatusMessage
	}
	return sm, append(probes, [2]uint64{s.StartUnix, s.EndUnix})
}

// below walks the spans under s down to the next probes, adding the start and
// end of each probe span to probes.
func (w *measureWalk) below(s *Span, probes *[][2]uint64) {
	for _, c := range w.children(s) {
		w.spans++
		site := d4SiteOf(c)
		if site == "" {
			w.below(c, probes)
			continue
		}
		// The slot is taken before the walk below, so probes stay in
		// pre-order.
		i := len(w.out.probes)
		w.out.probes = append(w.out.probes, measure.Sample{})
		var under [][2]uint64
		w.out.probes[i], under = w.hold(c, site)
		*probes = append(*probes, under...)
	}
}

// union is the time the intervals cover between start and end, as sorted
// intervals that do not overlap.
func union(intervals [][2]uint64, start, end uint64) [][2]uint64 {
	slices.SortFunc(intervals, func(a, b [2]uint64) int { return cmp.Compare(a[0], b[0]) })
	var out [][2]uint64
	for _, iv := range intervals {
		from, to := max(iv[0], start), min(iv[1], end)
		if to <= from {
			continue
		}
		if n := len(out); n > 0 && from <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], to)
			continue
		}
		out = append(out, [2]uint64{from, to})
	}
	return out
}

// covered is the time a union covers.
func covered(u [][2]uint64) uint64 {
	var total uint64
	for _, iv := range u {
		total += iv[1] - iv[0]
	}
	return total
}

func toMicros(ns uint64) int64 {
	return int64(ns / uint64(time.Microsecond))
}

func spanMicros(s *Span) int64 {
	if s.EndUnix <= s.StartUnix {
		return 0
	}
	return int64((s.EndUnix - s.StartUnix) / uint64(time.Microsecond))
}

func httpStatus(s *Span) int {
	code, _ := strconv.Atoi(s.Attr(semconv.HTTPResponseStatusCode))
	return code
}

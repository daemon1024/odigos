package engine

import (
	"strconv"

	"github.com/odigos-io/odigos/common/collector/sourceidentity"
	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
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

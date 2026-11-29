package engine

import (
	"context"
	"slices"
	"testing"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

func quietTrace() *Trace {
	return mkTrace(withRoot("GET /health", "api", tracepb.Span_SPAN_KIND_SERVER, k8sResourceAttrs("prod")))
}

func firstCallTrace() *Trace {
	return mkTrace(
		withRoot("GET /health", "api", tracepb.Span_SPAN_KIND_SERVER, k8sResourceAttrs("prod")),
		withChild("root", "GET /admin/users", tracepb.Span_SPAN_KIND_CLIENT, map[string]string{"server.address": "admin.prod.svc.cluster.local"}, "rootlib"),
	)
}

// newFirstCallReplicas is two pods sharing one store, each holding the promoted
// baselines of a transaction that makes no calls.
func newFirstCallReplicas(t *testing.T) (a, b *Engine, r *fakeRepo) {
	t.Helper()
	r = newFakeRepo()
	policy := repo.Policy{ID: 1, Name: "fire-at-1", Enabled: true, FireAtScore: 1}
	r.policies = append(r.policies, policy)
	newReplica := func() *Engine { return New(r, nil, countOnlyConfig(DefaultMinObservations), alertConfigFrom(policy)) }
	ctx := context.Background()

	a = newReplica()
	for i := int64(0); i < DefaultMinObservations; i++ {
		a.Process(ctx, quietTrace())
	}
	if err := a.Flush(ctx); err != nil {
		t.Fatalf("flush a: %v", err)
	}
	if d1 := baselineOf(t, r, repo.D1CallEdges); !d1.Promoted || d1EdgeCount(t, d1.Data) != 0 {
		t.Fatalf("call edges = %+v, want promoted with no edges", d1)
	}
	b = newReplica()
	b.Process(ctx, quietTrace())
	if err := b.Flush(ctx); err != nil {
		t.Fatalf("flush b: %v", err)
	}
	return a, b, r
}

func firedClasses(r *fakeRepo) []repo.DeviationClass {
	var classes []repo.DeviationClass
	for _, a := range r.anomalies {
		classes = append(classes, a.TriggeredClasses...)
	}
	return classes
}

// The first call of a transaction learned to make none is a finding on
// whichever replica sees it.
func TestReplicas_FirstCallFiresOnTheReplicaThatSeesIt(t *testing.T) {
	_, b, r := newFirstCallReplicas(t)
	ctx := context.Background()
	b.Process(ctx, firstCallTrace())
	if err := b.Flush(ctx); err != nil {
		t.Fatalf("flush b: %v", err)
	}
	fired := firedClasses(r)
	if len(r.anomalies) != 1 || !slices.Contains(fired, repo.D1CallEdges) || !slices.Contains(fired, repo.D2Egress) {
		t.Fatalf("anomalies = %+v, want one with the new call edge and host", r.anomalies)
	}
}

// Another replica re-learns the transaction. This one has not reloaded and
// still holds the promoted, empty baselines: it must not report the call
// against a baseline that no longer exists.
func TestReplicas_FirstCallAfterAnotherReplicaResetIsNotReported(t *testing.T) {
	a, b, r := newFirstCallReplicas(t)
	ctx := context.Background()
	if err := a.ResetTransactionBaselines(ctx, r.transactions[0].ID); err != nil {
		t.Fatalf("reset on a: %v", err)
	}
	b.Process(ctx, firstCallTrace())
	if err := b.Flush(ctx); err != nil {
		t.Fatalf("flush b: %v", err)
	}
	if len(r.anomalies) != 0 {
		t.Fatalf("stale replica reported against a reset baseline: %+v", r.anomalies)
	}

	// Same when the other replica has already started learning again.
	a2, b2, r2 := newFirstCallReplicas(t)
	if err := a2.ResetTransactionBaselines(ctx, r2.transactions[0].ID); err != nil {
		t.Fatalf("reset on a: %v", err)
	}
	a2.Process(ctx, quietTrace())
	if err := a2.Flush(ctx); err != nil {
		t.Fatalf("flush a: %v", err)
	}
	b2.Process(ctx, firstCallTrace())
	if err := b2.Flush(ctx); err != nil {
		t.Fatalf("flush b: %v", err)
	}
	if len(r2.anomalies) != 0 {
		t.Fatalf("stale replica reported against a re-learning baseline: %+v", r2.anomalies)
	}
}

// One replica learned the call while the class was still learning; the other
// promoted on its own count without ever seeing it. The call is known in the
// store, so the replica that never saw it must not report it.
func TestReplicas_CallLearnedByAnotherReplicaIsNotReported(t *testing.T) {
	r := newFakeRepo()
	policy := repo.Policy{ID: 1, Name: "fire-at-1", Enabled: true, FireAtScore: 1}
	r.policies = append(r.policies, policy)
	newReplica := func() *Engine { return New(r, nil, countOnlyConfig(DefaultMinObservations), alertConfigFrom(policy)) }
	ctx := context.Background()

	b := newReplica()
	for i := int64(0); i < DefaultMinObservations; i++ {
		b.Process(ctx, quietTrace())
	}
	a := newReplica()
	a.Process(ctx, firstCallTrace())
	if err := a.Flush(ctx); err != nil {
		t.Fatalf("flush a: %v", err)
	}
	if n := d1EdgeCount(t, baselineOf(t, r, repo.D1CallEdges).Data); n != 1 {
		t.Fatalf("stored edges = %d, want the one replica a learned", n)
	}

	b.Process(ctx, firstCallTrace())
	if err := b.Flush(ctx); err != nil {
		t.Fatalf("flush b: %v", err)
	}
	if len(r.anomalies) != 0 {
		t.Fatalf("reported a call another replica had learned: %+v", r.anomalies)
	}
}

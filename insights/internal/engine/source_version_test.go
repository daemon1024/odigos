package engine

import (
	"context"
	"maps"
	"testing"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

func TestEngine_RecordsTheImageTagOfEachSource(t *testing.T) {
	r := newFakeRepo()
	eng := New(r, nil, countOnlyConfig(DefaultMinObservations), nil)
	attrs := k8sResourceAttrs("shop")
	tagged := maps.Clone(attrs)
	tagged[semconv.ContainerImageTag] = "2.4.1"

	for _, tr := range []*Trace{
		mkTrace(withRoot("GET /items", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil)),
		mkTrace(withRoot("POST /orders", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil)),
		mkTrace(withRoot("GET /items", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil)),
	} {
		tr.Root.ResourceAttrs, tr.Root.SourceIdentity = tagged, eng.sourceIdentity(tagged)
		eng.Process(context.Background(), tr)
	}
	untagged := mkTrace(withRoot("GET /items", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil))
	untagged.Root.ResourceAttrs, untagged.Root.SourceIdentity = attrs, eng.sourceIdentity(attrs)
	eng.Process(context.Background(), untagged)
	if err := eng.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Both transactions of the source ran 2.4.1: one version row.
	if len(r.versions) != 1 || r.versions[0].Tag != "2.4.1" || r.versions[0].SourceID != repo.HashSourceID(eng.sourceIdentity(attrs)) {
		t.Fatalf("recorded versions = %v, want one 2.4.1 for the checkout source", r.versions)
	}
	// The tag is not part of the transaction identity.
	if len(r.transactions) != 2 {
		t.Errorf("got %d transactions, want 2 (GET /items, POST /orders)", len(r.transactions))
	}
}

func TestEngine_TraceWithoutImageTagRecordsNoVersion(t *testing.T) {
	r := newFakeRepo()
	eng := New(r, nil, countOnlyConfig(DefaultMinObservations), nil)
	tr := mkTrace(withRoot("GET /items", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil))
	tr.Root.ResourceAttrs = k8sResourceAttrs("shop")
	tr.Root.SourceIdentity = eng.sourceIdentity(tr.Root.ResourceAttrs)
	eng.Process(context.Background(), tr)
	if err := eng.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if len(r.versions) != 0 {
		t.Fatalf("recorded versions = %v, want none", r.versions)
	}
}

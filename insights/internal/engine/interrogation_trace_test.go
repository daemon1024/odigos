package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// A client span of the invocation shows the server span of the service it
// called, as one line naming that service and without that service's own
// spans, so the model can compare the call's client time with its server
// time.
func TestInvocationText_ShowsCalledServer(t *testing.T) {
	at := func(ms int) uint64 { return uint64(time.Unix(1, 0).Add(time.Duration(ms) * time.Millisecond).UnixNano()) }
	entry := &Span{SpanID: "e", Name: "GET /new-connection/orders/{orderId}", Service: "checkout", Kind: tracepb.Span_SPAN_KIND_SERVER, StartUnix: at(0), EndUnix: at(107)}
	client := &Span{SpanID: "c", ParentSpanID: "e", Name: "GET /prices/sku-1001", Service: "checkout", Kind: tracepb.Span_SPAN_KIND_CLIENT, StartUnix: at(1), EndUnix: at(103)}
	connect := &Span{SpanID: "t", ParentSpanID: "c", Name: "tcp connect", Service: "checkout", Kind: tracepb.Span_SPAN_KIND_INTERNAL, StartUnix: at(1), EndUnix: at(2)}
	server := &Span{SpanID: "s", ParentSpanID: "c", Name: "GET /prices/{sku}", Service: "pricing", Kind: tracepb.Span_SPAN_KIND_SERVER, StartUnix: at(43), EndUnix: at(59)}
	db := &Span{SpanID: "d", ParentSpanID: "s", Name: "SELECT prices", Service: "pricing", Kind: tracepb.Span_SPAN_KIND_CLIENT, StartUnix: at(45), EndUnix: at(55)}
	entry.Children, client.Children, server.Children = []*Span{client}, []*Span{connect, server}, []*Span{db}
	sub := &Trace{Root: entry, Spans: []*Span{entry, client, connect, server, db}}
	sub.ServiceInvocationSpans = serviceEntrySpans(sub)[0].ServiceInvocationSpans

	text := invocationText("t1", sub)
	if !strings.Contains(text, `server "GET /prices/{sku}" 16.0ms @43.0 service=pricing`) {
		t.Fatalf("no line for pricing's server span under the client span:\n%s", text)
	}
	if strings.Contains(text, "SELECT prices") {
		t.Fatalf("pricing's own spans are shown:\n%s", text)
	}
	if !strings.Contains(text, "spans=3") {
		t.Fatalf("the header counts the called server span:\n%s", text)
	}
}

// A trace text leaves out Odigos's bookkeeping attributes but shows the ones
// that describe what the application did, such as connection reuse.
func TestTraceAttrKeys_ShowsConnectionReused(t *testing.T) {
	s := &Span{SpanAttrs: map[string]string{
		"http.request.method":           "GET",
		"odigos.http.connection.reused": "true",
		"odigos.interrogation.ids":      "run",
		"odigos.interrogation.rounds":   "2",
	}}
	want := []string{"http.request.method", "odigos.http.connection.reused"}
	if got := traceAttrKeys(s); !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
}

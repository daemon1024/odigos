package sdks

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/common/configprovider"
	"github.com/odigos-io/odigos/instrumentation"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/otel/attribute"

	javaebpf "github.com/odigos-io/experimental-instrumentations/java-ebpf"
)

// The SDK reads its initial config with the same context it uses to attach.
type javaLoadRecorder struct {
	*configprovider.ConfigProvider[javaebpf.Config]
	deadline time.Time
}

func (r *javaLoadRecorder) InitialConfig(ctx context.Context) javaebpf.Config {
	r.deadline, _ = ctx.Deadline()
	return javaebpf.Config{}
}

func TestJavaEbpfLoadDeadline(t *testing.T) {
	// The SDK checks the artifact paths at construction. An impossible PID
	// makes Load fail before it needs to read them or attach any probes.
	dir := t.TempDir()
	for _, name := range []string{"probe.bpf.o", "jit.bpf.o", "interpreter.so", "jit.so", "value_capture.so", "callbacks.so"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(ctx context.Context) time.Time {
		t.Helper()
		recorder := &javaLoadRecorder{ConfigProvider: configprovider.NewConfigProvider(javaebpf.Config{})}
		inst, err := javaebpf.NewInstrumentation(ctx, javaebpf.WithPID(math.MaxInt32),
			javaebpf.WithArtifactsDir(dir), javaebpf.WithTraceConsumer(consumertest.NewNop()),
			javaebpf.WithConfigProvider(recorder))
		if err != nil {
			t.Fatal(err)
		}
		w := javaEbpfInstrumentation{inst: inst}
		if _, err := w.Load(ctx); err == nil {
			t.Fatal("expected attach failure for nonexistent PID")
		}
		return recorder.deadline
	}

	start := time.Now()
	if got := load(t.Context()); got.Before(start.Add(2*time.Minute)) || got.After(time.Now().Add(2*time.Minute)) {
		t.Errorf("load deadline = %v, want two minutes from load", got)
	}
	earlier := time.Now().Add(time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), earlier)
	defer cancel()
	if got := load(ctx); !got.Equal(earlier) {
		t.Errorf("load deadline = %v, want earlier parent deadline %v", got, earlier)
	}
}

func TestJavaEbpfConfigMapping(t *testing.T) {
	maxLen, rule, drop := int64(2048), "checkout-slow", true
	got, err := javaEbpfConfig(&odigosv1.ContainerAgentConfig{
		Traces: &agentsignalconfig.AgentTracesConfig{
			TraceVerbosity: &instrumentationrules.TraceVerbosity{
				DisabledLibraries: []instrumentationrules.InstrumentationLibrary{{LibraryName: "jdbc"}},
			},
			CustomInstrumentations: &instrumentationrules.CustomInstrumentations{
				Java: []instrumentationrules.JavaCustomProbe{{ClassName: "com.example.Cart", MethodName: "checkout"}},
			},
			AdditionalSpanAttributes: []agentsignalconfig.SpanAttribute{{Key: "rule", StringValue: &rule}},
			HeadersCollection:        &instrumentationrules.HttpHeadersCollection{HeaderKeys: []string{"x-tenant"}},
			PayloadCollection: &instrumentationrules.PayloadCollection{
				DbQuery:      &instrumentationrules.DbQueryPayloadCollection{MaxPayloadLength: &maxLen},
				Messaging:    &instrumentationrules.MessagingPayloadCollection{DropPartialPayloads: &drop},
				HttpRequest:  &instrumentationrules.HttpPayloadCollection{MaxPayloadLength: &maxLen},
				HttpResponse: &instrumentationrules.HttpPayloadCollection{DropPartialPayloads: &drop},
			},
		},
		Metrics: &agentsignalconfig.AgentMetricsConfig{},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := javaebpf.Config{
		DisabledLibraries:        []string{"jdbc"},
		Probes:                   []javaebpf.Probe{{Class: "com.example.Cart", Method: "checkout"}},
		AdditionalSpanAttributes: []attribute.KeyValue{attribute.String("rule", "checkout-slow")},
		HTTPHeaders:              &javaebpf.HTTPHeaders{RequestKeys: []string{"x-tenant"}, ResponseKeys: []string{"x-tenant"}},
		DBQueryPayload:           &javaebpf.DBQueryPayload{MaxPayloadLength: 2048},
		MessagingPayload:         &javaebpf.MessagingPayload{DropPartialPayloads: true},
		HTTPRequestPayload:       &javaebpf.HTTPPayload{MaxPayloadLength: 2048},
		HTTPResponsePayload:      &javaebpf.HTTPPayload{DropPartialPayloads: true},
		RuntimeMetrics:           &javaebpf.RuntimeMetricsConfig{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("config =\n%#v\nwant\n%#v", got, want)
	}
}

// fakeProcess writes a process's environ and maps under a temporary /proc.
func fakeProcess(t *testing.T, environ, maps string) string {
	t.Helper()
	procDir := t.TempDir()
	dir := filepath.Join(procDir, "4242")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"environ": environ, "maps": maps} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return procDir
}

// recordingFactory records the pids it was asked to instrument.
type recordingFactory struct{ pids []int }

func (f *recordingFactory) CreateInstrumentation(_ context.Context, pid int, _ instrumentation.Settings) (instrumentation.Instrumentation, error) {
	f.pids = append(f.pids, pid)
	return nil, errors.New("recorded")
}

// A JVM that runs the v1 Java agent, stamped by the webhook or attached at runtime, stays with it;
// another agent is refused.
func TestJavaEbpfDefersToOtherAgents(t *testing.T) {
	v1 := &recordingFactory{}
	f := NewJavaEbpfInstrumentationFactory(0, nil, nil, v1).(*JavaEbpfInstrumentationFactory)
	for _, procDir := range []string{
		fakeProcess(t, "ODIGOS_DISTRO_NAME=java-ebpf-instrumentations\x00", ""),
		fakeProcess(t, "", "7f00-7f10 r-xp 00000000 08:01 12 /var/odigos/java-ebpf/tracing_probes.so\n"),
	} {
		f.procDir = procDir
		if _, err := f.CreateInstrumentation(context.Background(), 4242, instrumentation.Settings{}); err == nil || err.Error() != "recorded" {
			t.Errorf("want the v1 factory, got %v", err)
		}
	}
	f.procDir = fakeProcess(t, "ODIGOS_DISTRO_NAME=java-community\x00", "")
	if _, err := f.CreateInstrumentation(context.Background(), 4242, instrumentation.Settings{}); err == nil || err.Error() == "recorded" {
		t.Errorf("another Java agent must be refused, got %v", err)
	}
	if len(v1.pids) != 2 {
		t.Errorf("v1 factory got %v, want 2 calls", v1.pids)
	}
}

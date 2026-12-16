package sdks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/instrumentation"
	"go.opentelemetry.io/otel/attribute"

	javaebpf "github.com/odigos-io/experimental-instrumentations/java-ebpf"
)

func TestJavaEbpfConfigMapping(t *testing.T) {
	maxLen, rule := int64(2048), "checkout-slow"
	got, err := javaEbpfConfig(&odigosv1.ContainerAgentConfig{
		Traces: &agentsignalconfig.AgentTracesConfig{
			TraceVerbosity: &instrumentationrules.TraceVerbosity{
				DisabledLibraries: []instrumentationrules.InstrumentationLibrary{{LibraryName: "jdbc"}},
			},
			CustomInstrumentations: &instrumentationrules.CustomInstrumentations{
				Java: []instrumentationrules.JavaCustomProbe{{ClassName: "com.example.Cart", MethodName: "checkout"}},
			},
			AdditionalSpanAttributes: []agentsignalconfig.SpanAttribute{{Key: "rule", StringValue: &rule}},
			PayloadCollection:        &instrumentationrules.PayloadCollection{DbQuery: &instrumentationrules.DbQueryPayloadCollection{MaxPayloadLength: &maxLen}},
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
		DBQueryPayload:           &javaebpf.DBQueryPayload{MaxPayloadLength: 2048},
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
	f := NewJavaEbpfInstrumentationFactory(nil, nil, v1).(*JavaEbpfInstrumentationFactory)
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

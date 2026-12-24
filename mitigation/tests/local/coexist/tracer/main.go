// tracer is odiglet's Go instrumentation of one process, without odiglet: the
// library at the version odiglet's go.mod pins, created and closed as
// odiglet/pkg/ebpf/sdks/go.go does, with the WASP maps provider that
// odiglet/factories.go picks. It writes each span as a JSON line, and
// "tracing" to standard output once its probes are attached.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/odigos-io/ebpf-core/pkg/wasp"
	auto "github.com/odigos-io/enterprise-go-instrumentation"
	"github.com/odigos-io/enterprise-go-instrumentation/config"
	"github.com/odigos-io/odigos/common/configprovider"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
)

// span is a line of the spans file. The client has the same type.
type span struct {
	Trace, ID, Parent, Name, Kind string
	Start, End                    int64
}

type spanWriter struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (*spanWriter) Capabilities() consumer.Capabilities { return consumer.Capabilities{} }

func (w *spanWriter) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, rs := range td.ResourceSpans().All() {
		for _, ss := range rs.ScopeSpans().All() {
			for _, s := range ss.Spans().All() {
				if err := w.enc.Encode(span{
					Trace: s.TraceID().String(), ID: s.SpanID().String(), Parent: s.ParentSpanID().String(),
					Name: s.Name(), Kind: s.Kind().String(),
					Start: int64(s.StartTimestamp()), End: int64(s.EndTimestamp()),
				}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func main() {
	pid := flag.Int("pid", 0, "process to trace")
	out := flag.String("spans", "", "file the spans are written to")
	flag.Parse()
	if err := run(*pid, *out); err != nil {
		log.Fatal(err)
	}
}

func run(pid int, out string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()

	service := attribute.String("k8s.deployment.name", "coexist")
	cp := configprovider.NewConfigProvider(config.InstrumentationConfig{
		CustomInstrumentations: []config.CustomInstrumentation{{PackageName: "main", FunctionName: "lookup"}},
	})
	opts := []auto.InstrumentationOption{
		auto.WithEnv(),
		auto.WithPID(pid),
		auto.WithResourceAttributes(service),
		auto.WithServiceName("coexist"),
		auto.WithGlobal(),
		auto.WithConfigProvider(cp),
		auto.WithServiceIdentifyingAttrs(service),
	}
	var maps *wasp.Maps
	if wasp.IsRequired() {
		if maps, err = wasp.NewSimpleProvider("/proc").Get(pid); err != nil {
			return fmt.Errorf("WASP maps: %w", err)
		}
		opts = append(opts, auto.WithWASPHandshakeMaps(maps))
	}

	inst, err := auto.NewInstrumentation(ctx, &spanWriter{enc: json.NewEncoder(f)}, opts...)
	if err != nil {
		return err
	}
	probes, err := inst.Load(ctx)
	if err != nil {
		return err
	}
	for id, err := range probes {
		if err != nil {
			log.Printf("probe %s/%s: %v", id.InstrumentedPkg, id.SpanKind, err)
		}
	}
	fmt.Printf("tracing pid=%d wasp=%v\n", pid, maps != nil)

	done := make(chan error, 1)
	go func() { done <- inst.Run(context.WithoutCancel(ctx)) }()
	select {
	case err := <-done:
		return fmt.Errorf("stopped by itself: %w", err)
	case <-ctx.Done():
	}
	if maps != nil {
		if err := maps.Close(); err != nil {
			return err
		}
	}
	return inst.Close()
}

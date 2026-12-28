package sdks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/common/configprovider"
	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/instrumentation"
	"github.com/odigos-io/odigos/odiglet/pkg/ebpf"
	"github.com/odigos-io/odigos/procdiscovery/pkg/process"
	"go.opentelemetry.io/collector/consumer"

	javaebpf "github.com/odigos-io/experimental-instrumentations/java-ebpf"
)

const (
	JavaEbpfDistroName = "java-ebpf"
	javaV1DistroName   = "java-ebpf-instrumentations"
	// javaEbpfArtifactsDir holds java-ebpf's BPF objects and helper images, built into the odiglet image.
	javaEbpfArtifactsDir = "/root/java-ebpf"
	// Match javatrace's setup budget. Without a deadline the SDK gives bootstrap
	// 10s, which probe verification alone can exhaust on a CPU-limited odiglet.
	javaEbpfLoadTimeout = 2 * time.Minute
	// javaNotReadyRetryInterval is how often JVMs that java-ebpf refused while still starting are retried.
	javaNotReadyRetryInterval = 10 * time.Second
)

// javaNotReadyPending is set when java-ebpf refused a JVM that is still starting; WatchJavaNotReady
// then asks the manager to retry it.
var javaNotReadyPending atomic.Bool

type JavaEbpfInstrumentationFactory struct {
	tracesConsumer  consumer.Traces
	metricsConsumer consumer.Metrics
	logger          *slog.Logger
	procDir         string
	traceIDSuffix   uint8
	// v1 keeps tracing JVMs that already run the v1 Java agent, which cannot be unloaded.
	v1 instrumentation.Factory
}

func NewJavaEbpfInstrumentationFactory(traceIDSuffix uint8, tracesConsumer consumer.Traces, metricsConsumer consumer.Metrics, v1 instrumentation.Factory) instrumentation.Factory {
	return &JavaEbpfInstrumentationFactory{
		tracesConsumer:  tracesConsumer,
		metricsConsumer: metricsConsumer,
		logger:          slog.New(commonlogger.NewSlogHandler(JavaEbpfDistroName)),
		procDir:         process.HostProcDir(),
		traceIDSuffix:   traceIDSuffix,
		v1:              v1,
	}
}

func (f *JavaEbpfInstrumentationFactory) CreateInstrumentation(ctx context.Context, pid int, settings instrumentation.Settings) (instrumentation.Instrumentation, error) {
	d, ok := otherAgent(f.procDir, pid, JavaEbpfDistroName)
	// The v1 agent may also have been attached to a JVM that started before its workload was instrumented.
	if maps, err := os.ReadFile(filepath.Join(f.procDir, strconv.Itoa(pid), "maps")); err == nil && bytes.Contains(maps, []byte("/tracing_probes")) {
		d, ok = javaV1DistroName, true
	}
	if ok {
		if d == javaV1DistroName {
			return f.v1.CreateInstrumentation(ctx, pid, settings)
		}
		return nil, fmt.Errorf("pid %d runs the %s agent; java-ebpf takes over when the pod restarts", pid, d)
	}
	cfg, err := javaEbpfConfig(settings.InitialConfig)
	if err != nil {
		return nil, err
	}
	cp := configprovider.NewConfigProvider(cfg)
	inst, err := javaebpf.NewInstrumentation(ctx,
		javaebpf.WithPID(pid),
		javaebpf.WithArtifactsDir(javaEbpfArtifactsDir),
		javaebpf.WithResourceAttributes(settings.ResourceAttributes...),
		javaebpf.WithServiceName(settings.ServiceName),
		javaebpf.WithTraceConsumer(f.tracesConsumer),
		javaebpf.WithMetricsConsumer(f.metricsConsumer),
		javaebpf.WithLogger(f.logger.With("pid", pid)),
		javaebpf.WithConfigProvider(cp),
		javaebpf.WithTraceIDSuffix(f.traceIDSuffix),
	)
	if err != nil {
		return nil, err
	}
	return &javaEbpfInstrumentation{inst: inst, cp: cp}, nil
}

type javaEbpfInstrumentation struct {
	inst *javaebpf.Instrumentation
	cp   *configprovider.ConfigProvider[javaebpf.Config]
}

func (w *javaEbpfInstrumentation) Load(ctx context.Context) (instrumentation.Status, error) {
	loadCtx, cancel := context.WithTimeout(ctx, javaEbpfLoadTimeout)
	defer cancel()
	_, err := w.inst.Load(loadCtx)
	if err != nil {
		// The manager drops an instrumentation that failed to load without closing it.
		_ = w.inst.Close(context.WithoutCancel(ctx))
	}
	if errors.Is(err, javaebpf.ErrJVMNotReady) {
		javaNotReadyPending.Store(true)
	}
	components := map[string]error{}
	for name, lib := range w.inst.Libraries() {
		components[name] = lib.Err
	}
	for name, probeErr := range w.inst.Probes() {
		components[name] = probeErr
	}
	return instrumentation.Status{Components: components}, err
}

func (w *javaEbpfInstrumentation) Run(ctx context.Context) error   { return w.inst.Run(ctx) }
func (w *javaEbpfInstrumentation) Close(ctx context.Context) error { return w.inst.Close(ctx) }

func (w *javaEbpfInstrumentation) ApplyConfig(ctx context.Context, config instrumentation.Config) error {
	cfg, err := javaEbpfConfig(config)
	if err != nil {
		return err
	}
	return w.cp.SendConfig(ctx, cfg)
}

// WatchJavaNotReady retries the JVMs java-ebpf refused while they were still starting (it makes no
// change to such a JVM), until it attaches.
func WatchJavaNotReady(ctx context.Context, requests ebpf.K8sInstrumentationRequests) error {
	ticker := time.NewTicker(javaNotReadyRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if !javaNotReadyPending.Swap(false) {
				continue
			}
			select {
			case requests <- instrumentation.Request[ebpf.K8sProcessGroup, ebpf.K8sConfigGroup, *ebpf.K8sProcessDetails]{RetryDistros: []string{JavaEbpfDistroName}}:
			default:
				javaNotReadyPending.Store(true)
			}
		}
	}
}

// javaEbpfConfig maps the container's config: head sampling, trace verbosity, custom probes (class and
// method only), additional span attributes, the headers and payload collection rules, span metrics and,
// while the metrics signal is on, JVM runtime metrics.
func javaEbpfConfig(conf instrumentation.Config) (javaebpf.Config, error) {
	var cfg javaebpf.Config
	if conf == nil {
		return cfg, nil
	}
	containerConfig, ok := conf.(*odigosv1.ContainerAgentConfig)
	if !ok {
		return cfg, fmt.Errorf("invalid config type, expected *odigosv1.ContainerAgentConfig, got %T", conf)
	}
	if traces := containerConfig.Traces; traces != nil {
		cfg.HeadSampling = convertPythonEbpfHeadSampling(traces.HeadSampling)
		if tv := traces.TraceVerbosity; tv != nil {
			cfg.DisabledLibraries = libraryNames(tv.DisabledLibraries)
			cfg.EnabledLibraries = libraryNames(tv.EnabledLibraries)
		}
		if ci := traces.CustomInstrumentations; ci != nil {
			for _, p := range ci.Java {
				cfg.Probes = append(cfg.Probes, javaebpf.Probe{Class: p.ClassName, Method: p.MethodName})
			}
		}
		cfg.AdditionalSpanAttributes = ebpf.SpanAttributeKeyValues(traces.AdditionalSpanAttributes)
		if hc := traces.HeadersCollection; hc != nil && len(hc.HeaderKeys) > 0 {
			cfg.HTTPHeaders = &javaebpf.HTTPHeaders{RequestKeys: hc.HeaderKeys, ResponseKeys: hc.HeaderKeys}
		}
		if pc := traces.PayloadCollection; pc != nil {
			if p := pc.DbQuery; p != nil {
				cfg.DBQueryPayload = (*javaebpf.DBQueryPayload)(javaEbpfPayload(p.MaxPayloadLength, p.DropPartialPayloads))
			}
			if p := pc.Messaging; p != nil {
				cfg.MessagingPayload = (*javaebpf.MessagingPayload)(javaEbpfPayload(p.MaxPayloadLength, p.DropPartialPayloads))
			}
			if p := pc.HttpRequest; p != nil {
				cfg.HTTPRequestPayload = javaEbpfPayload(p.MaxPayloadLength, p.DropPartialPayloads)
			}
			if p := pc.HttpResponse; p != nil {
				cfg.HTTPResponsePayload = javaEbpfPayload(p.MaxPayloadLength, p.DropPartialPayloads)
			}
		}
	}
	if metrics := containerConfig.Metrics; metrics != nil {
		if sm := metrics.SpanMetrics; sm != nil {
			cfg.SpanMetrics = &javaebpf.SpanMetricsConfig{Dimensions: sm.Dimensions, IntervalMs: sm.IntervalMs, HistogramBucketsMs: sm.HistogramBucketsMs}
		}
		cfg.RuntimeMetrics = &javaebpf.RuntimeMetricsConfig{}
		if rm := metrics.RuntimeMetrics; rm != nil && rm.Java != nil {
			cfg.RuntimeMetrics.Disabled = rm.Java.Disabled
			for _, m := range rm.Java.Metrics {
				cfg.RuntimeMetrics.Metrics = append(cfg.RuntimeMetrics.Metrics, javaebpf.RuntimeMetricConfig{Name: m.Name, Disabled: m.Disabled})
			}
		}
	}
	return cfg, nil
}

func javaEbpfPayload(maxLength *int64, dropPartial *bool) *javaebpf.HTTPPayload {
	cfg := &javaebpf.HTTPPayload{DropPartialPayloads: booleanValueWithDefault(dropPartial)}
	if maxLength != nil {
		cfg.MaxPayloadLength = *maxLength
	}
	return cfg
}

func libraryNames(libs []instrumentationrules.InstrumentationLibrary) []string {
	var out []string
	for _, l := range libs {
		out = append(out, l.LibraryName)
	}
	return out
}

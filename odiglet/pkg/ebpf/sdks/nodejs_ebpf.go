package sdks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/configprovider"
	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/instrumentation"
	"github.com/odigos-io/odigos/odiglet/pkg/ebpf"
	"github.com/odigos-io/odigos/procdiscovery/pkg/process"
	"go.opentelemetry.io/collector/consumer"

	"github.com/odigos-io/ebpf-core/pkg/wasp"
	nodejsebpf "github.com/odigos-io/experimental-instrumentations/nodejs-ebpf"
)

const (
	NodejsEbpfDistroName = "nodejs-ebpf"
	// nodejsEbpfArtifactsDir holds nodejs-ebpf's BPF objects and V8 helper, built into the odiglet image.
	nodejsEbpfArtifactsDir = "/root/nodejs-ebpf"
)

var nodejsV1DistroNames = []string{"nodejs-enterprise", "nodejs-enterprise-14"}

type NodejsEbpfInstrumentationFactory struct {
	tracesConsumer  consumer.Traces
	metricsConsumer consumer.Metrics
	logger          *slog.Logger
	procDir         string
	waspDisabled    bool
	waspProvider    wasp.MapsProvider
	// v1 keeps tracing processes that already run the v1 Node.js agent, which cannot be unloaded.
	v1 instrumentation.Factory
}

func NewNodejsEbpfInstrumentationFactory(tracesConsumer consumer.Traces, metricsConsumer consumer.Metrics, waspDisabled bool, waspProvider wasp.MapsProvider, v1 instrumentation.Factory) instrumentation.Factory {
	return &NodejsEbpfInstrumentationFactory{
		tracesConsumer:  tracesConsumer,
		metricsConsumer: metricsConsumer,
		logger:          slog.New(commonlogger.NewSlogHandler(NodejsEbpfDistroName)),
		procDir:         process.HostProcDir(),
		waspDisabled:    waspDisabled,
		waspProvider:    waspProvider,
		v1:              v1,
	}
}

func (f *NodejsEbpfInstrumentationFactory) CreateInstrumentation(ctx context.Context, pid int, settings instrumentation.Settings) (instrumentation.Instrumentation, error) {
	if d, ok := otherAgent(f.procDir, pid, NodejsEbpfDistroName); ok {
		if slices.Contains(nodejsV1DistroNames, d) {
			return f.v1.CreateInstrumentation(ctx, pid, settings)
		}
		return nil, fmt.Errorf("pid %d runs the %s agent; nodejs-ebpf takes over when the pod restarts", pid, d)
	}
	cfg, err := nodejsEbpfConfig(settings.InitialConfig)
	if err != nil {
		return nil, err
	}
	cp := configprovider.NewConfigProvider(cfg)
	// No WithTraceIdSuffix: nodejs-ebpf stamps the suffix only on the root span's trace id, which
	// splits the trace.
	opts := []nodejsebpf.Option{
		nodejsebpf.WithPID(pid),
		nodejsebpf.WithProcDir(f.procDir),
		nodejsebpf.WithArtifactsDir(nodejsEbpfArtifactsDir),
		nodejsebpf.WithResourceAttributes(settings.ResourceAttributes...),
		nodejsebpf.WithServiceName(settings.ServiceName),
		nodejsebpf.WithTraceConsumer(f.tracesConsumer),
		nodejsebpf.WithMetricsConsumer(f.metricsConsumer),
		nodejsebpf.WithWaspDisabled(f.waspDisabled),
		nodejsebpf.WithLogger(f.logger.With("pid", pid)),
		nodejsebpf.WithConfigProvider(cp),
	}
	// On kernels that block bpf_probe_write_user, nodejs-ebpf writes context through the wasp maps,
	// which the caller owns.
	var waspMaps *wasp.Maps
	if !f.waspDisabled && f.waspProvider != nil {
		if waspMaps, err = f.waspProvider.Get(pid); err != nil {
			f.logger.Error("failed to get wasp maps", "pid", pid, "error", err)
		} else if waspMaps != nil {
			opts = append(opts, nodejsebpf.WithWaspMaps(waspMaps))
		}
	}
	inst, err := nodejsebpf.NewInstrumentation(ctx, opts...)
	if err != nil {
		if waspMaps != nil {
			err = errors.Join(err, waspMaps.Close())
		}
		return nil, err
	}
	return &nodejsEbpfInstrumentation{inst: inst, cp: cp, waspMaps: waspMaps}, nil
}

type nodejsEbpfInstrumentation struct {
	inst     *nodejsebpf.Instrumentation
	cp       *configprovider.ConfigProvider[nodejsebpf.Config]
	waspMaps *wasp.Maps
}

func (w *nodejsEbpfInstrumentation) Load(ctx context.Context) (instrumentation.Status, error) {
	err := w.inst.Load(ctx)
	status := nodejsEbpfStatus(w.inst.Libraries())
	if err != nil {
		// The manager drops an instrumentation that failed to load without closing it.
		_ = w.Close(context.WithoutCancel(ctx))
	}
	return status, err
}

func nodejsEbpfStatus(libraries map[string]error) instrumentation.Status {
	// Libraries returns a snapshot of the entire enabled catalog, including
	// libraries the application never loads or will load lazily.
	maps.DeleteFunc(libraries, func(_ string, err error) bool {
		return errors.Is(err, nodejsebpf.ErrNoFunctionsMatched)
	})
	return instrumentation.Status{Components: libraries}
}

func (w *nodejsEbpfInstrumentation) Run(ctx context.Context) error { return w.inst.Run(ctx) }

func (w *nodejsEbpfInstrumentation) Close(ctx context.Context) error {
	err := w.inst.Close(ctx)
	if w.waspMaps != nil {
		err = errors.Join(err, w.waspMaps.Close())
	}
	return err
}

func (w *nodejsEbpfInstrumentation) ApplyConfig(ctx context.Context, config instrumentation.Config) error {
	cfg, err := nodejsEbpfConfig(config)
	if err != nil {
		return err
	}
	return w.cp.SendConfig(ctx, cfg)
}

// nodejsEbpfConfig maps the container's config: head sampling, trace verbosity, additional span
// attributes, headers, payloads, code attributes, span metrics, runtime metrics while the metrics
// signal is on, and span correlation while kernel traces or eBPF log capture use it.
func nodejsEbpfConfig(conf instrumentation.Config) (nodejsebpf.Config, error) {
	var cfg nodejsebpf.Config
	if conf == nil {
		return cfg, nil
	}
	containerConfig, ok := conf.(*odigosv1.ContainerAgentConfig)
	if !ok {
		return cfg, fmt.Errorf("invalid config type, expected *odigosv1.ContainerAgentConfig, got %T", conf)
	}
	cfg.SpanCorrelation = (containerConfig.Traces != nil && containerConfig.Traces.KernelTraces != nil) ||
		(containerConfig.Logs != nil && containerConfig.Logs.EbpfLogCapture != nil && booleanValueWithDefault(containerConfig.Logs.EbpfLogCapture.Enabled))
	if traces := containerConfig.Traces; traces != nil {
		cfg.HeadSampling = convertPythonEbpfHeadSampling(traces.HeadSampling)
		cfg.AdditionalSpanAttributes = ebpf.SpanAttributeKeyValues(traces.AdditionalSpanAttributes)
		if tv := traces.TraceVerbosity; tv != nil {
			cfg.DisabledLibraries = libraryNames(tv.DisabledLibraries)
			cfg.EnabledLibraries = libraryNames(tv.EnabledLibraries)
		}
		if hc := traces.HeadersCollection; hc != nil && len(hc.HeaderKeys) > 0 {
			cfg.HTTPHeaders = &nodejsebpf.HTTPHeadersConfig{RequestKeys: hc.HeaderKeys, ResponseKeys: hc.HeaderKeys}
		}
		if pc := traces.PayloadCollection; pc != nil {
			if pc.DbQuery != nil {
				cfg.DBQueryPayload = nodejsEbpfPayload(pc.DbQuery.MaxPayloadLength, pc.DbQuery.DropPartialPayloads)
			}
			if pc.Messaging != nil {
				cfg.MessagingPayload = nodejsEbpfPayload(pc.Messaging.MaxPayloadLength, pc.Messaging.DropPartialPayloads)
			}
			// nodejs-ebpf has one rule for both HTTP bodies; the request rule wins when both are set.
			if h := pc.HttpRequest; h != nil {
				cfg.HTTPPayload = nodejsEbpfPayload(h.MaxPayloadLength, h.DropPartialPayloads)
			} else if h := pc.HttpResponse; h != nil {
				cfg.HTTPPayload = nodejsEbpfPayload(h.MaxPayloadLength, h.DropPartialPayloads)
			}
		}
		if ca := traces.CodeAttributes; ca != nil {
			cfg.CodeAttributes = &nodejsebpf.CodeAttributesConfig{
				Column:     booleanValueWithDefault(ca.Column),
				FilePath:   booleanValueWithDefault(ca.FilePath),
				Function:   booleanValueWithDefault(ca.Function),
				LineNumber: booleanValueWithDefault(ca.LineNumber),
			}
		}
	}
	if metrics := containerConfig.Metrics; metrics != nil {
		if sm := metrics.SpanMetrics; sm != nil {
			cfg.SpanMetrics = &nodejsebpf.SpanMetricsConfig{Dimensions: sm.Dimensions, IntervalMs: sm.IntervalMs, HistogramBucketsMs: sm.HistogramBucketsMs}
		}
		cfg.RuntimeMetrics = &nodejsebpf.RuntimeMetricsConfig{}
	}
	return cfg, nil
}

func nodejsEbpfPayload(maxLength *int64, dropPartial *bool) *nodejsebpf.PayloadConfig {
	cfg := &nodejsebpf.PayloadConfig{DropPartialPayloads: booleanValueWithDefault(dropPartial)}
	if maxLength != nil {
		cfg.MaxPayloadLength = *maxLength
	}
	return cfg
}

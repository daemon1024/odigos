//go:build linux && (amd64 || arm64)

package odigosprofilerprobeextension

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/cilium/ebpf"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/ebpf-profiler/collector"
	"go.opentelemetry.io/ebpf-profiler/reporter/samples"
	"go.opentelemetry.io/ebpf-profiler/tracer"
	"go.uber.org/zap"
)

//go:generate go run github.com/cilium/ebpf/cmd/bpf2go@v0.22.0 -tags linux -target amd64,arm64 -cflags $CFLAGS profilerProbe bpf/profiler_probe.ebpf.c

// Holds the stack_trigger program array defined in bpf/profiler_probe.ebpf.c, shared with the instrumentations.
const slotPinDir = "/sys/fs/bpf/odigos"

// Insights builds call trees from the stacks of this sample type.
var stackTypeMetadata = &samples.TypeMetadata{
	SampleTypes:  []samples.SampleType{{Type: "events", Unit: "count"}},
	AppendValues: samples.AppendFirstContextValue,
}

// The profiling receiver stops all profiling when a listed probe extension has the wrong type.
var _ collector.ProbeExtension = (*profilerProbeExtension)(nil)

type profilerProbeExtension struct {
	probe
}

func (e *profilerProbeExtension) Start(context.Context, component.Host) error {
	e.logger.Info("starting the Odigos profiler probe", zap.Uint32("max_stacks_per_second_per_pid", e.maxStacksPerSecondPerPID))
	return nil
}

// Shutdown is a no-op: the profiling receiver unloads the probe.
func (e *profilerProbeExtension) Shutdown(context.Context) error { return nil }

// Probe hands the probe to the profiling receiver, which calls Load and Unload on it.
func (e *profilerProbeExtension) Probe() tracer.Probe { return &e.probe }

type probe struct {
	logger                   *zap.Logger
	maxStacksPerSecondPerPID uint32

	ref  *tracer.CollectTrampolineRef
	objs profilerProbeObjects
}

// Load never returns an error: a probe error shuts down the whole profiler, CPU profiling included.
func (p *probe) Load(_ context.Context, _ tracer.ProbeRegistrar, probeCtx *tracer.ProbeContext) error {
	err := p.load(probeCtx)
	if err != nil {
		p.logger.Error("profiler probe disabled", zap.Error(err))
		_ = p.Unload()
	}
	return nil
}

func (p *probe) load(probeCtx *tracer.ProbeContext) error {
	// The trampoline is the profiler's entry into its unwinders. A tail call into it captures the
	// current thread's stack, and the profiler links it to the thread's span through traces_ctx_v1.
	ref, err := probeCtx.RegisterCollectTrampoline(stackTypeMetadata, tracer.ProbeKProbe)
	if err != nil {
		return fmt.Errorf("registering collect trampoline: %w", err)
	}
	p.ref = ref

	spec, err := loadProfilerProbe()
	if err != nil {
		return fmt.Errorf("loading profiler probe spec: %w", err)
	}
	// The per-process rate cap, enforced by the gate before any unwinding.
	minIntervalVar, ok := spec.Variables[profilerProbeVarMinIntervalPerPidNs]
	if !ok {
		return fmt.Errorf("variable %s not found", profilerProbeVarMinIntervalPerPidNs)
	}
	minIntervalPerPIDNs := uint64(time.Second.Nanoseconds()) / uint64(p.maxStacksPerSecondPerPID)
	err = minIntervalVar.Set(minIntervalPerPIDNs)
	if err != nil {
		return fmt.Errorf("setting %s: %w", profilerProbeVarMinIntervalPerPidNs, err)
	}

	err = os.MkdirAll(slotPinDir, 0o700)
	if err != nil {
		return fmt.Errorf("creating %s: %w", slotPinDir, err)
	}
	// Opens or creates the pinned stack_trigger array and puts the gate in it, so from here on the
	// instrumentations' tail calls reach the gate.
	err = spec.LoadAndAssign(&p.objs, &ebpf.CollectionOptions{
		Maps: ebpf.MapOptions{PinPath: slotPinDir},
	})
	if err != nil {
		return fmt.Errorf("loading gate: %w", err)
	}

	// Connects the extension to the profiler: until this, the extension's tail call finds an empty slot and
	// returns without a stack.
	err = ref.InsertInto(p.objs.Trampoline, 0)
	if err != nil {
		return fmt.Errorf("inserting collect trampoline: %w", err)
	}
	return nil
}

// Unload leaves the gate in the pinned slot. Closing the gate's trampoline array lets the kernel
// empty it, so the gate falls through until the next collector puts its own gate.
func (p *probe) Unload() error {
	objsErr := p.objs.Close()
	var refErr error
	if p.ref != nil {
		refErr = p.ref.Close()
	}
	return errors.Join(objsErr, refErr)
}

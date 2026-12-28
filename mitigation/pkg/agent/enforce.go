package agent

import (
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/odigos-io/ebpf-core/pkg/wasp"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/compiler"
	"github.com/odigos-io/lego-ebpf/pkg/engine"
	"github.com/odigos-io/lego-ebpf/pkg/goabi"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
	"github.com/odigos-io/lego-ebpf/pkg/rulelang"
	"github.com/odigos-io/odigos/mitigation/pkg/affects"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
	"github.com/odigos-io/odigos/mitigation/pkg/profile"
)

// enforcer loads and attaches a Mitigation's programs to the processes it
// matches, and detaches them when the process exits or the Mitigation goes
// (K5). The agent runs it when a lego library is configured; without one the
// agent only discovers and profiles, as before.
//
// A Mitigation carries its rules in the rule language. The enforcer compiles
// them against the process's binary build (L5), from the facts the profiler
// read out of its DWARF for them; links the steps; and attaches a uprobe to the
// process's executable at /proc/<pid>/exe. Audit by default, enforce when the
// Mitigation says so. A Mitigation that is not for the version the binary runs
// (affects.Check), or whose rules do not compile against the build, is refused
// for that process, with the reason in the log; so is every one for a binary
// without debug info. Where Go inlined a function a rule is on, the rule misses
// those calls and the log says the process is not fully protected.
//
// Each Mitigation of a process is loaded, retried and detached on its own, so
// one that fails leaves the others in force, and rule ids need to be unique
// only within a Mitigation.
type enforcer struct {
	lib      *engine.Library
	profiler *profile.Profiler
	procRoot string
	log      *slog.Logger
	// lacks is what the node lacks (Options.Lacks): passed to the compiler,
	// which refuses rules that need it and writes memory through WASP when
	// bpf_probe_write_user is listed. Registers are always written through
	// WASP.
	lacks []string
	// wasp supplies the WASP maps of each process a rule writes through
	// WASP; the engine uses it only for such rules. A process that was
	// handshaken before keeps its maps, so re-attaching skips the handshake.
	wasp wasp.MapsProvider

	mu sync.Mutex
	on map[attachKey]*attachment

	// waiting holds the attaches to be tried again. Only the agent's loop
	// touches it.
	waiting map[attachKey]*waiting
	// retryInterval is how long after a failed attach it is tried again.
	retryInterval time.Duration
	// Seams for tests.
	now      func() time.Time
	attachFn func(p discovery.Process, m v1alpha1.Mitigation) (*attachment, error)
	readyFn  func(pid int) (bool, error)
}

const (
	// readyPoll is how often a process that has not installed its SIGUSR1
	// handler yet is checked again.
	readyPoll = 50 * time.Millisecond
	// readyTimeout is how long such a process is waited for: a Go runtime
	// starved of CPU took 6 s to get there.
	readyTimeout = 60 * time.Second
	// maxAttempts bounds the attaches tried for a Mitigation that failed on a
	// process for any other reason, one every retryInterval.
	maxAttempts = 5
)

// attachKey is one Mitigation on one process.
type attachKey struct {
	pid        int
	mitigation string
}

// waiting is a Mitigation not attached to a process yet: the process's runtime
// was not ready for the WASP handshake, or the attach failed.
type waiting struct {
	p        discovery.Process
	m        v1alpha1.Mitigation
	sig      string
	notReady bool      // waits for engine.WaspReady, else for retryInterval
	since    time.Time // the first attempt
	due      time.Time // the next check
	attempts int       // failed attaches, not counting not-ready ones
}

type attachment struct {
	sig    string         // the Mitigation attached here, so a change re-attaches
	loaded *engine.Loaded // nil when the rules were refused for this binary
	stop   func()         // stops the event reader, before Close
}

func newEnforcer(lib *engine.Library, profiler *profile.Profiler, procRoot string, log *slog.Logger) *enforcer {
	e := &enforcer{lib: lib, profiler: profiler, procRoot: procRoot, log: log, on: map[attachKey]*attachment{},
		wasp: wasp.NewSimpleProvider(procRoot), waiting: map[attachKey]*waiting{},
		retryInterval: discovery.DefaultReconcileInterval, now: time.Now}
	e.attachFn = e.attach
	e.readyFn = func(pid int) (bool, error) { return engine.WaspReady(procRoot, pid) }
	return e
}

// ensure attaches each of owners to p, re-attaches those that changed, and
// detaches every other Mitigation from it.
func (e *enforcer) ensure(p discovery.Process, owners []v1alpha1.Mitigation) {
	for _, k := range e.keys(p.PID) {
		if !slices.ContainsFunc(owners, func(m v1alpha1.Mitigation) bool { return m.Name == k.mitigation }) {
			e.detach(k)
		}
	}
	for _, m := range owners {
		k, sig := attachKey{p.PID, m.Name}, signature(m)
		e.mu.Lock()
		cur := e.on[k]
		e.mu.Unlock()
		if cur != nil && cur.sig == sig {
			continue
		}
		if w := e.waiting[k]; w != nil && w.sig == sig {
			continue // retry takes care of it
		}
		e.detach(k)
		now := e.now()
		e.try(&waiting{p: p, m: m, sig: sig, since: now}, now)
	}
}

// keys are the Mitigations attached to pid or waiting to be.
func (e *enforcer) keys(pid int) []attachKey {
	var out []attachKey
	e.mu.Lock()
	for k := range e.on {
		if k.pid == pid {
			out = append(out, k)
		}
	}
	e.mu.Unlock()
	for k := range e.waiting {
		if k.pid == pid {
			out = append(out, k)
		}
	}
	return out
}

// try attaches w's Mitigation, and keeps w waiting when that is to be tried
// again: until its runtime is ready for the WASP handshake, or after a
// failure, a bounded number of times. It logs a failure once, and giving up.
func (e *enforcer) try(w *waiting, now time.Time) {
	pid := w.p.PID
	k := attachKey{pid, w.m.Name}
	a, err := e.attachFn(w.p, w.m)
	if err == nil {
		delete(e.waiting, k)
		a.sig = w.sig
		e.mu.Lock()
		e.on[k] = a
		e.mu.Unlock()
		return
	}
	switch {
	case errors.Is(err, engine.ErrTargetNotReady):
		if !w.notReady {
			e.log.Info("waiting for the process to install its SIGUSR1 handler before the WASP handshake", "mitigation", w.m.Name, "pid", pid, "exe", w.p.ExePath)
		}
		w.notReady, w.due = true, now.Add(readyPoll)
		e.waiting[k] = w
		return
	case e.gone(pid):
		delete(e.waiting, k) // its Gone event follows
		return
	}
	w.notReady = false
	w.attempts++
	if w.attempts == 1 {
		e.log.Error("cannot attach the mitigation", "mitigation", w.m.Name, "pid", pid, "exe", w.p.ExePath, "error", err)
	} else {
		e.log.Debug("cannot attach the mitigation, again", "mitigation", w.m.Name, "pid", pid, "exe", w.p.ExePath, "attempt", w.attempts, "error", err)
	}
	if w.attempts >= maxAttempts {
		e.log.Error("gave up attaching the mitigation", "mitigation", w.m.Name, "pid", pid, "exe", w.p.ExePath, "attempts", w.attempts, "error", err)
		delete(e.waiting, k)
		return
	}
	w.due = now.Add(e.retryInterval)
	e.waiting[k] = w
}

// retry tries again every waiting attach that is due at now.
func (e *enforcer) retry(now time.Time) {
	for k, w := range e.waiting {
		if now.Before(w.due) {
			continue
		}
		if w.notReady {
			ready, err := e.readyFn(k.pid)
			if err != nil && e.gone(k.pid) {
				delete(e.waiting, k)
				continue
			}
			if err != nil {
				// Not readable for another reason: try the attach, whose
				// failure is logged and retried a bounded number of times.
				ready = true
			}
			if !ready {
				if now.Sub(w.since) >= readyTimeout {
					e.log.Error("gave up attaching the mitigation", "mitigation", w.m.Name, "pid", k.pid, "exe", w.p.ExePath,
						"error", fmt.Sprintf("the process did not install a SIGUSR1 handler within %s, so the WASP handshake cannot run", readyTimeout))
					delete(e.waiting, k)
					continue
				}
				w.due = now.Add(readyPoll)
				continue
			}
		}
		e.try(w, now)
	}
}

// gone reports whether process pid no longer exists in the proc root.
func (e *enforcer) gone(pid int) bool {
	_, err := os.Stat(fmt.Sprintf("%s/%d", e.procRoot, pid))
	return errors.Is(err, os.ErrNotExist)
}

// nextRetry is when retry has something to do; false when nothing waits.
func (e *enforcer) nextRetry() (time.Time, bool) {
	var next time.Time
	for _, w := range e.waiting {
		if next.IsZero() || w.due.Before(next) {
			next = w.due
		}
	}
	return next, !next.IsZero()
}

// attach loads m's programs and attaches them to p. When m is not for the
// version p's binary runs, or its rules do not fit the binary, it logs why and
// returns an attachment with nothing loaded: trying again would not change that.
func (e *enforcer) attach(p discovery.Process, m v1alpha1.Mitigation) (*attachment, error) {
	target := fmt.Sprintf("%s/%d/exe", e.procRoot, p.PID)

	bin, err := e.profiler.Profile(p.Image)
	if err != nil {
		return nil, fmt.Errorf("profile the binary: %w", err)
	}
	if err := affects.Check(&m, bin.BuildInfo); err != nil {
		if errors.Is(err, affects.ErrNotAffected) {
			e.log.Info("refused: the binary does not run an affected version", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "reason", "NotAffected", "error", err)
		} else {
			e.log.Error("refused: cannot tell whether the binary runs an affected version", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "reason", "VersionUnknown", "error", err)
		}
		return &attachment{}, nil
	}
	// A rule that names only its function would compile, but which calls of it
	// Go inlined could not be told.
	if bin.DebugInfo == v1alpha1.DebugInfoNone {
		e.log.Error("refused: the binary has no debug info", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "reason", "NoDebugInfo",
			"error", "no debug info: the binary is stripped (built with -ldflags=-s or -w?), so its functions' arguments and inlined copies cannot be found")
		return &attachment{}, nil
	}
	facts, arch, err := e.facts(p, m)
	if err != nil {
		return nil, err
	}
	em, err := compile(e.lib, &m, facts, arch, e.lacks)
	if err != nil {
		// A function without code of its own is one Go inlined everywhere.
		if unseen, _ := e.profiler.Unseen(p.Image, m.Spec.Rules); len(unseen) > 0 {
			err = fmt.Errorf("%w\n%s", err, strings.Join(unseen, "\n"))
		}
		e.log.Error("refused: the rules do not compile against this binary", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "error", err)
		return &attachment{}, nil
	}
	ems, mode := []*engine.Mitigation{em}, modeOf(m)
	programs, err := e.lib.CompileAll(ems, mode)
	if err != nil {
		return nil, err
	}
	exe, err := elf.Open(target)
	if err != nil {
		return nil, err
	}
	defer exe.Close()
	if err := checkWaspEntries(exe, programs); err != nil {
		e.log.Error("refused: the rules cannot be applied to this binary", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "error", err)
		return &attachment{}, nil
	}

	// p.PID is the PID in procRoot's namespace: the host's, for an agent
	// with hostPID, which is where WASP's handshake must reach it.
	var attached []*engine.Program
	l, err := engine.Load(e.lib, ems, programs, engine.LoadOptions{
		Target:    target,
		TargetPID: p.PID,
		Wasp:      e.wasp,
		ProcRoot:  e.procRoot,
		OnLoaded:  func(_ *engine.Mitigation, pr *engine.Program, _ []uint64) { attached = append(attached, pr) },
	})
	if err != nil {
		return nil, err
	}
	if engine.UsesWasp(programs) {
		e.log.Info("WASP ready: rules write this process's registers and memory through WASP", "mitigation", m.Name, "pid", p.PID, "mode", mode)
	}
	stop, err := l.ReadEvents(func(ev engine.Event) { e.report(l, ev) })
	if err != nil {
		l.Close()
		return nil, err
	}
	e.reportAttached(p, m, attached)
	return &attachment{loaded: l, stop: stop}, nil
}

// reportAttached logs what was attached to p, and whether it covers every
// call of the functions the rules are on. It runs after the attach, because
// reading a large binary's inlined calls takes a while.
func (e *enforcer) reportAttached(p discovery.Process, m v1alpha1.Mitigation, attached []*engine.Program) {
	unseen, err := e.profiler.Unseen(p.Image, m.Spec.Rules)
	coverage := "full"
	if err != nil || len(unseen) > 0 {
		coverage = "partial"
	}
	for _, pr := range attached {
		e.log.Info("attached", "mitigation", m.Name, "rule", pr.Rule.Name, "pid", p.PID,
			"symbol", pr.Rule.Attach.Symbol, "mode", pr.Mode, "coverage", coverage)
	}
	switch {
	case err != nil:
		e.log.Warn("not fully protected: cannot tell which calls the rules miss", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "reason", "InliningUnknown", "error", err)
	case len(unseen) > 0:
		e.log.Warn("not fully protected: the rules miss calls that Go inlined", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "reason", "InlinedCalls", "inlined", unseen)
	}
}

// report logs one mitigation event, so it shows up in the agent's logs.
func (e *enforcer) report(l *engine.Loaded, ev engine.Event) {
	rule, action := l.RuleName(ev.RuleID), l.ActionName(ev.Action)
	switch ev.Outcome() {
	case engine.Would:
		e.log.Info("would act (audit)", "rule", rule, "pid", ev.Pid, "action", action, "before", int64(ev.Before), "after", int64(ev.After))
	case engine.Failed:
		e.log.Warn("action failed", "rule", rule, "pid", ev.Pid, "action", action, "status", ev.Status)
	default:
		e.log.Info("acted", "rule", rule, "pid", ev.Pid, "action", action, "before", int64(ev.Before), "after", int64(ev.After))
	}
}

// remove detaches everything attached to pid, and stops waiting for it.
func (e *enforcer) remove(pid int) {
	for _, k := range e.keys(pid) {
		e.detach(k)
	}
}

// detach detaches one Mitigation from one process, or stops waiting to attach
// it.
func (e *enforcer) detach(k attachKey) {
	delete(e.waiting, k)
	e.mu.Lock()
	a := e.on[k]
	delete(e.on, k)
	e.mu.Unlock()
	if a == nil || a.loaded == nil {
		return
	}
	a.loaded.ForgetProcess(uint32(k.pid))
	a.stop()
	a.loaded.Close()
	e.log.Info("detached", "mitigation", k.mitigation, "pid", k.pid)
}

// reconcile attaches to every matching process and detaches any process that
// no longer matches (its Mitigation was deleted, or its mode changed).
func (e *enforcer) reconcile(procs []discovery.Process, ownersOf func([]string) []v1alpha1.Mitigation) {
	want := map[int]bool{}
	for _, p := range procs {
		owners := ownersOf(p.Mitigations)
		if len(owners) > 0 {
			want[p.PID] = true
			e.ensure(p, owners)
		}
	}
	for _, pid := range e.pids() {
		if !want[pid] {
			e.remove(pid)
		}
	}
}

// pids are the processes with a Mitigation attached or waiting to be.
func (e *enforcer) pids() []int {
	var out []int
	e.mu.Lock()
	for k := range e.on {
		out = append(out, k.pid)
	}
	e.mu.Unlock()
	for k := range e.waiting {
		out = append(out, k.pid)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// closeAll detaches everything and stops waiting, for shutdown.
func (e *enforcer) closeAll() {
	for _, pid := range e.pids() {
		e.remove(pid)
	}
}

// modeOf is a Mitigation's engine mode. A Mitigation defaults to audit.
func modeOf(m v1alpha1.Mitigation) engine.Mode {
	if m.Spec.Mode == v1alpha1.ModeEnforce {
		return engine.ModeEnforce
	}
	return engine.ModeAudit
}

// signature identifies a Mitigation as attached, so a changed one (new rules,
// new mode) is attached again. It is what the Mitigation says, not its resource
// version: one read from a file has none, and in a cluster a status update
// changes it.
func signature(m v1alpha1.Mitigation) string {
	// Strings, numbers and JSON that was read from JSON: this cannot fail.
	raw, _ := json.Marshal([]any{m.Annotations, m.Spec})
	return string(raw)
}

// facts are what m's rules compile against: the facts of p's binary build
// about what they name (Request), read once per build and Mitigation. They are
// read for m alone: a profile holds a bounded number of types and constants, so
// in one shared by every Mitigation of p, some could crowd out what m needs.
func (e *enforcer) facts(p discovery.Process, m v1alpha1.Mitigation) (*gofacts.Facts, goabi.Arch, error) {
	spec, _, err := e.profiler.Describe(p.Image, Request([]v1alpha1.Mitigation{m}))
	if err != nil {
		return nil, goabi.Arch{}, fmt.Errorf("profile the binary: %w", err)
	}
	arch, err := goabi.ForArch(spec.Architecture)
	if err != nil {
		return nil, goabi.Arch{}, err
	}
	return gofacts.FromProfile(spec), arch, nil
}

// checkWaspEntries refuses a Mitigation with a rule WASP would lose
// (engine.CheckWaspEntry). engine.Load refuses it too, but only after the WASP
// handshake with the process.
func checkWaspEntries(exe *elf.File, programs [][]*engine.Program) error {
	for _, progs := range programs {
		for _, p := range progs {
			if err := engine.CheckWaspEntry(exe, p); err != nil {
				return fmt.Errorf("%s: %w", p.Rule.Name, err)
			}
		}
	}
	return nil
}

// compile lowers a Mitigation's rules to the engine's steps against one
// binary build's facts (L5), for a node that lacks what lacks names. Every
// problem is in the error, by rule and field.
func compile(lib *engine.Library, m *v1alpha1.Mitigation, facts *gofacts.Facts, arch goabi.Arch, lacks []string) (*engine.Mitigation, error) {
	rm, err := rulelang.FromObject(m, rulelang.DefaultLimits)
	if err != nil {
		return nil, err
	}
	// The node's own gaps (no ring buffer) count with what the operator listed.
	node := append(slices.Clone(lacks), engine.MissingFeatures()...)
	return compiler.Compile(rm, compiler.Options{Lib: lib, Facts: facts, Arch: arch, Lacks: node})
}

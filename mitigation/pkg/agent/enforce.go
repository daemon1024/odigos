package agent

import (
	"debug/elf"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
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
// read out of its DWARF, the same facts the agent publishes as the build's
// BinaryProfile; links the steps; and attaches a uprobe to the process's
// executable at /proc/<pid>/exe. Audit by default, enforce when the
// Mitigation says so. A Mitigation whose rules do not compile against the
// build is refused for that process, with the reason in the log; the others
// still attach.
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
	on map[int]*attachment // by PID

	// waiting holds the processes an attach is to be tried again for, by
	// PID. Only the agent's loop touches it.
	waiting map[int]*waiting
	// retryInterval is how long after a failed attach it is tried again.
	retryInterval time.Duration
	// Seams for tests.
	now      func() time.Time
	attachFn func(p discovery.Process, owners []v1alpha1.Mitigation) (*attachment, error)
	readyFn  func(pid int) (bool, error)
}

const (
	// readyPoll is how often a process that has not installed its SIGUSR1
	// handler yet is checked again.
	readyPoll = 50 * time.Millisecond
	// readyTimeout is how long such a process is waited for: a Go runtime
	// starved of CPU took 6 s to get there.
	readyTimeout = 60 * time.Second
	// maxAttempts bounds the attaches tried for a process that failed for
	// any other reason, one every retryInterval.
	maxAttempts = 5
)

// waiting is a process whose Mitigations are not attached yet: its runtime
// was not ready for the WASP handshake, or the attach failed.
type waiting struct {
	p        discovery.Process
	owners   []v1alpha1.Mitigation
	sig      string
	notReady bool      // waits for engine.WaspReady, else for retryInterval
	since    time.Time // the first attempt
	due      time.Time // the next check
	attempts int       // failed attaches, not counting not-ready ones
}

type attachment struct {
	sig    string           // the Mitigations attached here, so a change re-attaches
	loaded []*engine.Loaded // one per mode in use
	stops  []func()         // stop the event readers, before Close
}

func newEnforcer(lib *engine.Library, profiler *profile.Profiler, procRoot string, log *slog.Logger) *enforcer {
	e := &enforcer{lib: lib, profiler: profiler, procRoot: procRoot, log: log, on: map[int]*attachment{},
		wasp: wasp.NewSimpleProvider(procRoot), waiting: map[int]*waiting{},
		retryInterval: discovery.DefaultReconcileInterval, now: time.Now}
	e.attachFn = e.attach
	e.readyFn = func(pid int) (bool, error) { return engine.WaspReady(procRoot, pid) }
	return e
}

// ensure attaches owners to p, or re-attaches if they changed; with no owners
// it detaches.
func (e *enforcer) ensure(p discovery.Process, owners []v1alpha1.Mitigation) {
	if len(owners) == 0 {
		e.remove(p.PID)
		return
	}
	sig := signature(owners)
	e.mu.Lock()
	cur := e.on[p.PID]
	e.mu.Unlock()
	if cur != nil && cur.sig == sig {
		return
	}
	if w := e.waiting[p.PID]; w != nil && w.sig == sig {
		return // retry takes care of it
	}
	e.remove(p.PID)
	now := e.now()
	e.try(&waiting{p: p, owners: owners, sig: sig, since: now}, now)
}

// try attaches w's Mitigations, and keeps w waiting when that is to be tried
// again: until its runtime is ready for the WASP handshake, or after a
// failure, a bounded number of times. It logs a failure once, and giving up.
func (e *enforcer) try(w *waiting, now time.Time) {
	pid := w.p.PID
	a, err := e.attachFn(w.p, w.owners)
	if err == nil {
		delete(e.waiting, pid)
		a.sig = w.sig
		e.mu.Lock()
		e.on[pid] = a
		e.mu.Unlock()
		return
	}
	switch {
	case errors.Is(err, engine.ErrTargetNotReady):
		if !w.notReady {
			e.log.Info("waiting for the process to install its SIGUSR1 handler before the WASP handshake", "pid", pid, "exe", w.p.ExePath)
		}
		w.notReady, w.due = true, now.Add(readyPoll)
		e.waiting[pid] = w
		return
	case e.gone(pid):
		delete(e.waiting, pid) // its Gone event follows
		return
	}
	w.notReady = false
	w.attempts++
	if w.attempts == 1 {
		e.log.Error("cannot attach the mitigation", "pid", pid, "exe", w.p.ExePath, "error", err)
	} else {
		e.log.Debug("cannot attach the mitigation, again", "pid", pid, "exe", w.p.ExePath, "attempt", w.attempts, "error", err)
	}
	if w.attempts >= maxAttempts {
		e.log.Error("gave up attaching the mitigation", "pid", pid, "exe", w.p.ExePath, "attempts", w.attempts, "error", err)
		delete(e.waiting, pid)
		return
	}
	w.due = now.Add(e.retryInterval)
	e.waiting[pid] = w
}

// retry tries again every waiting process that is due at now.
func (e *enforcer) retry(now time.Time) {
	for pid, w := range e.waiting {
		if now.Before(w.due) {
			continue
		}
		if w.notReady {
			ready, err := e.readyFn(pid)
			if err != nil && e.gone(pid) {
				delete(e.waiting, pid)
				continue
			}
			if err != nil {
				// Not readable for another reason: try the attach, whose
				// failure is logged and retried a bounded number of times.
				ready = true
			}
			if !ready {
				if now.Sub(w.since) >= readyTimeout {
					e.log.Error("gave up attaching the mitigation", "pid", pid, "exe", w.p.ExePath,
						"error", fmt.Sprintf("the process did not install a SIGUSR1 handler within %s, so the WASP handshake cannot run", readyTimeout))
					delete(e.waiting, pid)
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

func (e *enforcer) attach(p discovery.Process, owners []v1alpha1.Mitigation) (*attachment, error) {
	target := fmt.Sprintf("%s/%d/exe", e.procRoot, p.PID)

	facts, arch, err := e.facts(p, owners)
	if err != nil {
		return nil, err
	}
	exe, err := elf.Open(target)
	if err != nil {
		return nil, err
	}
	defer exe.Close()
	byMode := map[engine.Mode][]*engine.Mitigation{}
	for _, m := range owners {
		em, err := compile(e.lib, &m, facts, arch, e.lacks)
		if err != nil {
			e.log.Error("refused: the rules do not compile against this binary", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "error", err)
			continue
		}
		if err := checkWaspEntries(e.lib, exe, em, modeOf(m)); err != nil {
			e.log.Error("refused: the rules cannot be applied to this binary", "mitigation", m.Name, "pid", p.PID, "exe", p.ExePath, "error", err)
			continue
		}
		byMode[modeOf(m)] = append(byMode[modeOf(m)], em)
	}

	a := &attachment{}
	ok := false
	defer func() {
		if !ok {
			a.close(e)
		}
	}()
	for md, ems := range byMode {
		programs, err := e.lib.CompileAll(ems, md)
		if err != nil {
			return nil, err
		}
		// p.PID is the PID in procRoot's namespace: the host's, for an agent
		// with hostPID, which is where WASP's handshake must reach it.
		l, err := engine.Load(e.lib, ems, programs, engine.LoadOptions{
			Target:    target,
			TargetPID: p.PID,
			Wasp:      e.wasp,
			ProcRoot:  e.procRoot,
			OnLoaded: func(m *engine.Mitigation, pr *engine.Program, at []uint64) {
				e.log.Info("attached", "mitigation", m.Name, "rule", pr.Rule.Name, "pid", p.PID,
					"symbol", pr.Rule.Attach.Symbol, "mode", pr.Mode)
			},
		})
		if err != nil {
			return nil, err
		}
		if engine.UsesWasp(programs) {
			e.log.Info("WASP ready: rules write this process's registers and memory through WASP", "pid", p.PID, "mode", md)
		}
		a.loaded = append(a.loaded, l)
		stop, err := l.ReadEvents(func(ev engine.Event) { e.report(l, ev) })
		if err != nil {
			return nil, err
		}
		a.stops = append(a.stops, stop)
	}
	ok = true
	return a, nil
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
	delete(e.waiting, pid)
	e.mu.Lock()
	a := e.on[pid]
	delete(e.on, pid)
	e.mu.Unlock()
	if a == nil {
		return
	}
	for _, l := range a.loaded {
		l.ForgetProcess(uint32(pid))
	}
	a.close(e)
	e.log.Info("detached", "pid", pid)
}

func (a *attachment) close(e *enforcer) {
	for _, stop := range a.stops {
		stop()
	}
	for _, l := range a.loaded {
		l.Close()
	}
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
	e.mu.Lock()
	var stale []int
	for pid := range e.on {
		if !want[pid] {
			stale = append(stale, pid)
		}
	}
	e.mu.Unlock()
	for pid := range e.waiting {
		if !want[pid] {
			stale = append(stale, pid)
		}
	}
	for _, pid := range stale {
		e.remove(pid)
	}
}

// closeAll detaches everything and stops waiting, for shutdown.
func (e *enforcer) closeAll() {
	clear(e.waiting)
	e.mu.Lock()
	pids := make([]int, 0, len(e.on))
	for pid := range e.on {
		pids = append(pids, pid)
	}
	e.mu.Unlock()
	for _, pid := range pids {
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

// signature identifies the set of Mitigations attached to a process, so a
// changed Mitigation (new rules, a flipped mode) re-attaches.
func signature(owners []v1alpha1.Mitigation) string {
	parts := make([]string, len(owners))
	for i, m := range owners {
		parts[i] = fmt.Sprintf("%s@%s/%s", m.Name, m.ResourceVersion, m.Spec.Mode)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// facts are what the rules of owners compile against: the facts of p's
// binary build about what the rules name (Request), read once per build and
// request (the profile the agent publishes holds the same).
func (e *enforcer) facts(p discovery.Process, owners []v1alpha1.Mitigation) (*gofacts.Facts, goabi.Arch, error) {
	spec, _, err := e.profiler.Describe(p.Image, Request(owners))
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
// (engine.CheckWaspEntry). engine.Load refuses it too, but with it every other
// Mitigation loaded into the process.
func checkWaspEntries(lib *engine.Library, exe *elf.File, m *engine.Mitigation, mode engine.Mode) error {
	for i := range m.Rules {
		p, err := lib.Compile(m, &m.Rules[i], mode)
		if err != nil {
			return err
		}
		if err := engine.CheckWaspEntry(exe, p); err != nil {
			return fmt.Errorf("%s: %w", m.Rules[i].Name, err)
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

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/engine"
	"github.com/odigos-io/odigos/mitigation/pkg/affects"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
	"github.com/odigos-io/odigos/mitigation/pkg/profile"
)

// An attach error that wraps os.ErrNotExist, for a process that still runs,
// is a failure like any other: logged and retried, not dropped.
func TestNotExistOfALiveProcessIsRetried(t *testing.T) {
	f := &fakeTarget{ready: true, fail: fmt.Errorf("WASP handshake with pid 7: %w", os.ErrNotExist)}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})
	if _, ok := e.nextRetry(); !ok || !strings.Contains(log.String(), "cannot attach the mitigation") {
		t.Fatalf("dropped without a log:\n%s", log.String())
	}
	advance(e, clock, e.retryInterval)
	if f.attaches != 2 {
		t.Errorf("%d attaches, want 2", f.attaches)
	}
}

// fakeTarget stands in for the engine: whether the process is ready for the
// WASP handshake, and what an attach returns.
type fakeTarget struct {
	ready    bool
	gone     bool
	fail     error  // returned by every attach that is not refused as not ready
	failOnly string // the one Mitigation fail is for; empty, every one
	attaches int
	last     v1alpha1.Mitigation // of the last attach
}

func (f *fakeTarget) attach(_ discovery.Process, m v1alpha1.Mitigation) (*attachment, error) {
	f.attaches++
	f.last = m
	switch {
	case f.gone:
		return nil, fmt.Errorf("profile: %w", os.ErrNotExist)
	case !f.ready:
		return nil, fmt.Errorf("WASP handshake with pid 7: %w", engine.ErrTargetNotReady)
	case f.fail != nil && (f.failOnly == "" || f.failOnly == m.Name):
		return nil, f.fail
	}
	return &attachment{}, nil
}

func (f *fakeTarget) isReady(int) (bool, error) {
	if f.gone {
		return false, fmt.Errorf("status: %w", os.ErrNotExist)
	}
	return f.ready, nil
}

// fakeEnforcer's proc root holds pid 7 to 9 until a test removes them.
func fakeEnforcer(t *testing.T, f *fakeTarget, log *bytes.Buffer) (*enforcer, *time.Time) {
	proc := t.TempDir()
	for _, pid := range []string{"7", "8", "9"} {
		if err := os.Mkdir(filepath.Join(proc, pid), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e := newEnforcer(nil, nil, proc, slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	clock := time.Unix(1000, 0)
	e.now = func() time.Time { return clock }
	e.attachFn = f.attach
	e.readyFn = f.isReady
	e.retryInterval = 5 * time.Second
	return e, &clock
}

func process(pid int) discovery.Process {
	return discovery.Process{Image: discovery.Image{PID: pid, ExePath: "/app"}, Mitigations: []string{"m"}}
}

// advance moves the clock by d in readyPoll steps, running what is due.
func advance(e *enforcer, clock *time.Time, d time.Duration) {
	for end := clock.Add(d); clock.Before(end); {
		*clock = clock.Add(readyPoll)
		if next, ok := e.nextRetry(); ok && !clock.Before(next) {
			e.retry(*clock)
		}
	}
}

func TestAttachWaitsForTheRuntime(t *testing.T) {
	f := &fakeTarget{}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})
	if _, ok := e.nextRetry(); !ok || f.attaches != 1 {
		t.Fatalf("not waiting after a not-ready attach (%d attaches)", f.attaches)
	}

	// While not ready, the process is checked, not attached again.
	advance(e, clock, time.Second)
	if f.attaches != 1 {
		t.Errorf("%d attaches while the process was not ready, want 1", f.attaches)
	}
	// The same Mitigations again (a reconcile) do not attach while waiting.
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})
	if f.attaches != 1 {
		t.Errorf("ensure attached again while waiting: %d attaches", f.attaches)
	}

	f.ready = true
	advance(e, clock, readyPoll)
	if f.attaches != 2 || e.on[attachKey{7, "m"}] == nil {
		t.Fatalf("%d attaches, attached=%v; want attached on the first check after ready", f.attaches, e.on[attachKey{7, "m"}] != nil)
	}
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting after the attach")
	}
	if n := strings.Count(log.String(), "waiting for the process to install its SIGUSR1 handler"); n != 1 {
		t.Errorf("logged waiting %d times, want once:\n%s", n, log.String())
	}
}

func TestAttachGivesUpOnARuntimeThatNeverGetsReady(t *testing.T) {
	f := &fakeTarget{}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})
	advance(e, clock, readyTimeout+time.Second)
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting after the timeout")
	}
	if n := strings.Count(log.String(), "gave up attaching the mitigation"); n != 1 || !strings.Contains(log.String(), "pid=7") || !strings.Contains(log.String(), "SIGUSR1") {
		t.Errorf("want one error naming the pid and the reason:\n%s", log.String())
	}
}

func TestWaitingProcessThatGoesIsDropped(t *testing.T) {
	f := &fakeTarget{}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})
	f.gone = true
	if err := os.Remove(filepath.Join(e.procRoot, "7")); err != nil {
		t.Fatal(err)
	}
	advance(e, clock, readyPoll)
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting for a process that is gone")
	}

	// And the Gone event drops it too.
	f.gone = false
	e.ensure(process(8), []v1alpha1.Mitigation{mitigation("m", "/app")})
	e.remove(8)
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting after remove")
	}
	if strings.Contains(log.String(), "level=ERROR") {
		t.Errorf("logged an error for a process that went:\n%s", log.String())
	}
}

func TestFailedAttachIsRetriedBounded(t *testing.T) {
	f := &fakeTarget{ready: true, fail: errors.New("open /proc/7/exe: permission denied")}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})

	// Retried once per retryInterval, not sooner.
	advance(e, clock, e.retryInterval-readyPoll)
	if f.attaches != 1 {
		t.Errorf("%d attaches before the retry interval, want 1", f.attaches)
	}
	advance(e, clock, readyPoll)
	if f.attaches != 2 {
		t.Errorf("%d attaches after the retry interval, want 2", f.attaches)
	}

	advance(e, clock, time.Duration(maxAttempts)*e.retryInterval)
	if f.attaches != maxAttempts {
		t.Errorf("%d attaches, want %d", f.attaches, maxAttempts)
	}
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting after the last attempt")
	}
	errs := strings.Count(log.String(), "level=ERROR")
	if errs != 2 || !strings.Contains(log.String(), "gave up attaching the mitigation") {
		t.Errorf("%d errors logged, want the first failure and giving up:\n%s", errs, log.String())
	}

	// A process whose attach works is attached at once.
	f.fail = nil
	f.attaches = 0
	e.ensure(process(9), []v1alpha1.Mitigation{mitigation("m", "/app")})
	if e.on[attachKey{9, "m"}] == nil {
		t.Error("not attached")
	}
}

// A Mitigation removed while its process waits for the runtime: the reconcile
// that follows stops the wait, and nothing attaches once the runtime is ready.
func TestRemovedMitigationStopsTheWait(t *testing.T) {
	f := &fakeTarget{}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})

	e.reconcile([]discovery.Process{process(7)}, func([]string) []v1alpha1.Mitigation { return nil })
	if _, ok := e.nextRetry(); ok {
		t.Fatal("still waiting after its Mitigation was removed")
	}
	f.ready = true
	e.retry(clock.Add(time.Second))
	if f.attaches != 1 || e.on[attachKey{7, "m"}] != nil {
		t.Errorf("%d attaches, attached=%v; want the first attempt only", f.attaches, e.on[attachKey{7, "m"}] != nil)
	}
}

// A Mitigation changed while its process waits: the wait carries the new
// Mitigation, which is attached once, when the runtime is ready.
func TestChangedMitigationReplacesTheWait(t *testing.T) {
	f := &fakeTarget{}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	old := mitigation("m", "/app")
	old.ResourceVersion = "1"
	e.ensure(process(7), []v1alpha1.Mitigation{old})

	changed := mitigation("m", "/app")
	changed.ResourceVersion = "2"
	changed.Spec.Mode = v1alpha1.ModeEnforce
	ownersOf := func([]string) []v1alpha1.Mitigation { return []v1alpha1.Mitigation{changed} }
	e.reconcile([]discovery.Process{process(7)}, ownersOf)
	w := e.waiting[attachKey{7, "m"}]
	if w == nil || w.sig != signature(changed) || w.m.ResourceVersion != "2" {
		t.Fatalf("waiting entry %+v, want the changed Mitigation", w)
	}

	f.ready = true
	attachesBefore := f.attaches
	advance(e, clock, time.Second)
	e.reconcile([]discovery.Process{process(7)}, ownersOf)
	if got := f.attaches - attachesBefore; got != 1 {
		t.Errorf("%d attaches once ready, want 1", got)
	}
	if e.on[attachKey{7, "m"}] == nil || e.on[attachKey{7, "m"}].sig != signature(changed) {
		t.Error("not attached with the changed Mitigation")
	}
	if f.last.ResourceVersion != "2" || f.last.Spec.Mode != v1alpha1.ModeEnforce {
		t.Errorf("attached %+v, want the changed Mitigation", f.last)
	}
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting after the attach")
	}
}

func TestCloseAllStopsWaiting(t *testing.T) {
	f := &fakeTarget{}
	var log bytes.Buffer
	e, _ := fakeEnforcer(t, f, &log)
	e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app")})
	e.closeAll()
	if _, ok := e.nextRetry(); ok {
		t.Error("still waiting after closeAll")
	}
}

// attached are the names of the Mitigations attached to pid, sorted.
func attached(e *enforcer, pid int) string {
	var names []string
	for k := range e.on {
		if k.pid == pid {
			names = append(names, k.mitigation)
		}
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

// A Mitigation read from a file has no resource version: what it says decides
// whether a process attached to it is attached again.
func TestEditedMitigationAttachesAgain(t *testing.T) {
	rule := func(m *v1alpha1.Mitigation) { m.Spec.Rules[0].When = "n > 3" }
	annotation := func(m *v1alpha1.Mitigation) { m.Annotations = map[string]string{"a": "b"} }
	status := func(m *v1alpha1.Mitigation) { m.ResourceVersion, m.Status.ObservedGeneration = "2", 1 }
	for _, c := range []struct {
		name     string
		edit     func(*v1alpha1.Mitigation)
		attaches int
	}{
		{"nothing", func(*v1alpha1.Mitigation) {}, 1},
		{"a rule", rule, 2},
		{"an annotation", annotation, 2},
		{"the status only", status, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeTarget{ready: true}
			e, _ := fakeEnforcer(t, f, &bytes.Buffer{})
			e.ensure(process(7), []v1alpha1.Mitigation{mitigation("m", "/app", "main.target")})
			edited := mitigation("m", "/app", "main.target")
			c.edit(&edited)
			e.ensure(process(7), []v1alpha1.Mitigation{edited})
			if f.attaches != c.attaches || attached(e, 7) != "m" {
				t.Errorf("%d attaches with %q attached, want %d with m", f.attaches, attached(e, 7), c.attaches)
			}
			if f.attaches == 2 && f.last.Spec.Rules[0].When != edited.Spec.Rules[0].When {
				t.Errorf("attached the rules from before the edit")
			}
		})
	}
}

// A Mitigation that fails is retried and given up on its own: the others of
// the process attach at once and are not attached again.
func TestFailingMitigationLeavesTheOthersAttached(t *testing.T) {
	f := &fakeTarget{ready: true, fail: errors.New("refused by the kernel verifier"), failOnly: "bad"}
	var log bytes.Buffer
	e, clock := fakeEnforcer(t, f, &log)
	owners := []v1alpha1.Mitigation{mitigation("a", "/app"), mitigation("bad", "/app"), mitigation("c", "/app")}
	e.ensure(process(7), owners)
	if got := attached(e, 7); got != "a,c" {
		t.Fatalf("attached %q, want a,c", got)
	}
	a, c := e.on[attachKey{7, "a"}], e.on[attachKey{7, "c"}]

	advance(e, clock, time.Duration(maxAttempts)*e.retryInterval)
	if want := 2 + maxAttempts; f.attaches != want {
		t.Errorf("%d attaches, want %d: one for each that works, %d for the one that fails", f.attaches, want, maxAttempts)
	}
	if e.on[attachKey{7, "a"}] != a || e.on[attachKey{7, "c"}] != c {
		t.Error("the retries attached the others again")
	}
	if !strings.Contains(log.String(), "gave up attaching the mitigation\" mitigation=bad pid=7") {
		t.Errorf("the log does not name the Mitigation given up:\n%s", log.String())
	}
}

// Adding, changing or removing one Mitigation of a process attaches or
// detaches that one only.
func TestChangingOneMitigationLeavesTheOthersAttached(t *testing.T) {
	f := &fakeTarget{ready: true}
	e, _ := fakeEnforcer(t, f, &bytes.Buffer{})
	a, b := mitigation("a", "/app"), mitigation("b", "/app")
	e.ensure(process(7), []v1alpha1.Mitigation{a})
	first := e.on[attachKey{7, "a"}]

	e.ensure(process(7), []v1alpha1.Mitigation{a, b})
	b.Spec.Mode = v1alpha1.ModeEnforce
	e.ensure(process(7), []v1alpha1.Mitigation{a, b})
	if f.attaches != 3 || attached(e, 7) != "a,b" {
		t.Errorf("%d attaches with %q attached, want 3 with a,b", f.attaches, attached(e, 7))
	}
	e.ensure(process(7), []v1alpha1.Mitigation{a})
	if f.attaches != 3 || attached(e, 7) != "a" || e.on[attachKey{7, "a"}] != first {
		t.Errorf("%d attaches with %q attached, want the first attach of a untouched", f.attaches, attached(e, 7))
	}
	e.ensure(process(7), nil)
	if got := attached(e, 7); got != "" {
		t.Errorf("%q still attached to a process no Mitigation matches", got)
	}
}

// A binary with a version the Mitigation is not for, or one that cannot be
// told, is refused for good, with the reason in the log.
func TestAttachRefusesOtherVersions(t *testing.T) {
	proc := t.TempDir()
	p := imageOf(t, proc, 42, fixture)
	var log bytes.Buffer
	e := newEnforcer(nil, profile.NewProfiler(proc), proc, slog.New(slog.NewTextHandler(&log, nil)))
	bin, err := e.profiler.Profile(p.Image)
	if err != nil {
		t.Fatal(err)
	}
	if bin.BuildInfo == nil {
		t.Fatal("the profile has no build information")
	}

	m := mitigation("m", fixture, "main.target")
	m.Annotations = map[string]string{affects.Annotation: `{"module":"example.com/m","versions":[{"fixed":"1.2.3"}]}`}
	for _, c := range []struct {
		deps []*debug.Module
		want []string
	}{
		{[]*debug.Module{{Path: "example.com/m", Version: "v1.2.3"}}, []string{"level=INFO", "reason=NotAffected", "v1.2.3"}},
		{nil, []string{"level=ERROR", "reason=VersionUnknown", "example.com/m"}},
	} {
		log.Reset()
		bin.BuildInfo = &debug.BuildInfo{Deps: c.deps}
		e.ensure(p, []v1alpha1.Mitigation{m})
		if a := e.on[attachKey{42, "m"}]; a == nil || a.loaded != nil {
			t.Errorf("attachment %+v, want one with nothing loaded", a)
		}
		if _, ok := e.nextRetry(); ok {
			t.Error("a refused Mitigation is tried again")
		}
		for _, w := range append(c.want, "refused", "mitigation=m", "pid=42") {
			if !strings.Contains(log.String(), w) {
				t.Errorf("the log lacks %q:\n%s", w, log.String())
			}
		}
		e.remove(42)
	}
}

func imageOf(t *testing.T, proc string, pid int, exe string) discovery.Process {
	t.Helper()
	runFake(t, proc, pid, exe)
	img, err := discovery.ReadImage(proc, pid)
	if err != nil {
		t.Fatal(err)
	}
	return discovery.Process{Image: img, Mitigations: []string{"m"}}
}

func TestAttachRefusesAStrippedBinary(t *testing.T) {
	stripped := filepath.Join(t.TempDir(), "stripped")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", stripped, "../profile/testdata/fixture")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	proc := t.TempDir()
	p := imageOf(t, proc, 43, stripped)
	var log bytes.Buffer
	e := newEnforcer(nil, profile.NewProfiler(proc), proc, slog.New(slog.NewTextHandler(&log, nil)))
	// The rule names nothing but its function, which the binary still has.
	e.ensure(p, []v1alpha1.Mitigation{mitigation("m", stripped, "main.target")})
	if a := e.on[attachKey{43, "m"}]; a == nil || a.loaded != nil {
		t.Errorf("attachment %+v, want one with nothing loaded", a)
	}
	for _, w := range []string{"refused", "no debug info", "reason=NoDebugInfo", "pid=43"} {
		if !strings.Contains(log.String(), w) {
			t.Errorf("the log lacks %q:\n%s", w, log.String())
		}
	}
}

// What the log says about a process whose binary has inlined copies of a
// rule's function is never that it is fully covered.
func TestReportAttachedCoverage(t *testing.T) {
	proc := t.TempDir()
	p := imageOf(t, proc, 44, fixture)
	for _, c := range []struct {
		name      string
		functions []string
		coverage  string
		want      []string
	}{
		{"not inlined", []string{"main.target"}, "full", nil},
		{"inlined", []string{"main.partly"}, "partial", []string{"not fully protected", "reason=InlinedCalls", "main.callsInlined"}},
		{"one of two rules", []string{"main.target", "main.partly"}, "partial", []string{"not fully protected"}},
	} {
		var log bytes.Buffer
		e := newEnforcer(nil, profile.NewProfiler(proc), proc, slog.New(slog.NewTextHandler(&log, nil)))
		var attached []*engine.Program
		for _, f := range c.functions {
			attached = append(attached, &engine.Program{Rule: &engine.Rule{Name: f, Attach: engine.Attach{Symbol: f}}})
		}
		e.reportAttached(p, mitigation("m", fixture, c.functions...), attached)
		if n := strings.Count(log.String(), "coverage="+c.coverage); n != len(c.functions) {
			t.Errorf("%s: %d lines with coverage=%s, want %d:\n%s", c.name, n, c.coverage, len(c.functions), log.String())
		}
		for _, w := range c.want {
			if !strings.Contains(log.String(), w) {
				t.Errorf("%s: the log lacks %q:\n%s", c.name, w, log.String())
			}
		}
		if len(c.want) == 0 && strings.Contains(log.String(), "not fully protected") {
			t.Errorf("%s: warned:\n%s", c.name, log.String())
		}
	}

	// A process that cannot be read any more is not reported as covered.
	var log bytes.Buffer
	e := newEnforcer(nil, profile.NewProfiler(proc), proc, slog.New(slog.NewTextHandler(&log, nil)))
	if err := os.RemoveAll(filepath.Join(proc, "44")); err != nil {
		t.Fatal(err)
	}
	e.reportAttached(p, mitigation("m", fixture, "main.target"), []*engine.Program{{Rule: &engine.Rule{Name: "r"}}})
	if !strings.Contains(log.String(), "coverage=partial") || !strings.Contains(log.String(), "reason=InliningUnknown") {
		t.Errorf("want partial coverage and why:\n%s", log.String())
	}
}

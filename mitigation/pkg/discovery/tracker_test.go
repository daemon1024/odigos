package discovery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// fakeProc is a proc filesystem in a temporary directory. Its processes run
// executables from a fake filesystem next to it, which is also each
// process's root: the exe links point into it, the way the kernel prints a
// chrooted process's executable, so the tracker sees paths such as
// /app/demoapp.
type fakeProc struct {
	t     *testing.T
	proc  string
	files string
}

func newFakeProc(t *testing.T) *fakeProc {
	t.Helper()
	d := t.TempDir()
	f := &fakeProc{t: t, proc: filepath.Join(d, "proc"), files: filepath.Join(d, "fs")}
	for _, dir := range []string{f.proc, f.files} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fakeProc) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeProc) dir(pid int) string { return filepath.Join(f.proc, strconv.Itoa(pid)) }

// binary creates an executable at path in the fake filesystem.
func (f *fakeProc) binary(path string) {
	f.must(os.MkdirAll(filepath.Dir(f.files+path), 0o755))
	f.must(os.WriteFile(f.files+path, []byte(path), 0o755))
}

func (f *fakeProc) link(name, target string) {
	_ = os.Remove(name)
	f.must(os.Symlink(target, name))
}

// stat writes /proc/<pid>/stat. The command name holds spaces and
// parentheses, as a real one may.
func (f *fakeProc) stat(pid int, state string, start uint64) {
	fields := []string{state}
	for range 18 { // fields 4 to 21
		fields = append(fields, "0")
	}
	fields = append(fields, strconv.FormatUint(start, 10), "0", "0")
	line := fmt.Sprintf("%d (odd) (name) %s\n", pid, strings.Join(fields, " "))
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "stat"), []byte(line), 0o644))
}

// run makes pid a process started at start, running the executable at path.
func (f *fakeProc) run(pid int, start uint64, path string) {
	f.must(os.MkdirAll(f.dir(pid), 0o755))
	f.stat(pid, "S", start)
	f.link(filepath.Join(f.dir(pid), "exe"), f.files+path)
	f.link(filepath.Join(f.dir(pid), "root"), f.files)
}

// exec makes pid run another executable, keeping its start time.
func (f *fakeProc) exec(pid int, path string) {
	f.link(filepath.Join(f.dir(pid), "exe"), f.files+path)
}

func (f *fakeProc) exit(pid int) { f.must(os.RemoveAll(f.dir(pid))) }

// zombie leaves pid exited but not reaped: state Z, no executable.
func (f *fakeProc) zombie(pid int, start uint64) {
	f.stat(pid, "Z", start)
	f.must(os.Remove(filepath.Join(f.dir(pid), "exe")))
}

// kernelThread is a process with no executable.
func (f *fakeProc) kernelThread(pid int) {
	f.must(os.MkdirAll(f.dir(pid), 0o755))
	f.stat(pid, "S", 1)
}

// recorder collects what a core emits.
type recorder struct{ events []string }

func (r *recorder) emit(e Event) { r.events = append(r.events, e.String()) }

func (r *recorder) take() []string {
	out := r.events
	r.events = nil
	return out
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newTestCore(f *fakeProc, c Classifiers) (*core, *recorder) {
	r := &recorder{}
	return newCore(procFS{root: f.proc}, c, r.emit, quiet), r
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("events:\n  got  %s\n  want %s", strings.Join(got, "\n       "), strings.Join(want, "\n       "))
	}
}

var demo = Classifiers{"demo": {{BinaryPath: "/app/demoapp"}}}

func TestScanFindsRunningProcesses(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.binary("/bin/other")
	f.kernelThread(2)
	f.run(10, 100, "/app/demoapp")
	f.run(11, 110, "/bin/other")
	f.run(12, 120, "/app/demoapp")
	f.zombie(12, 120)
	f.run(13, 130, "/app/demoapp")

	c, r := newTestCore(f, demo)
	c.scan(ReasonScan)
	expect(t, r.take(),
		"matched pid=10 start=100 exe=/app/demoapp mitigations=demo reason=scan",
		"matched pid=13 start=130 exe=/app/demoapp mitigations=demo reason=scan",
	)
	c.scan(ReasonReconcile)
	expect(t, r.take()) // nothing changed
}

func TestExecIntoAndOutOfAMatch(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.binary("/app/v2")
	f.binary("/bin/other")
	c, r := newTestCore(f, Classifiers{"demo": {{BinaryPath: "/app/demoapp"}}, "v2": {{BinaryPath: "/app/v2"}}})

	f.run(20, 200, "/bin/other")
	c.evaluate(20, ReasonExec)
	expect(t, r.take())

	f.exec(20, "/app/demoapp")
	c.evaluate(20, ReasonExec)
	c.evaluate(20, ReasonExec) // a duplicate event changes nothing
	expect(t, r.take(), "matched pid=20 start=200 exe=/app/demoapp mitigations=demo reason=exec")

	f.exec(20, "/app/v2")
	c.evaluate(20, ReasonExec)
	expect(t, r.take(),
		"gone pid=20 start=200 exe=/app/demoapp mitigations=demo reason=exec",
		"matched pid=20 start=200 exe=/app/v2 mitigations=v2 reason=exec",
	)

	f.exec(20, "/bin/other")
	c.evaluate(20, ReasonExec)
	expect(t, r.take(), "gone pid=20 start=200 exe=/app/v2 mitigations=v2 reason=exec")
}

func TestExitAndZombie(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.run(30, 300, "/app/demoapp")
	f.run(31, 310, "/app/demoapp")
	c, r := newTestCore(f, demo)
	c.scan(ReasonScan)
	r.take()

	f.zombie(30, 300) // the exit event comes before the parent reaps it
	c.evaluate(30, ReasonExec)
	f.exit(31)
	c.evaluate(31, ReasonExec)
	expect(t, r.take(),
		"gone pid=30 start=300 exe=/app/demoapp mitigations=demo reason=exited",
		"gone pid=31 start=310 exe=/app/demoapp mitigations=demo reason=exited",
	)
	f.exit(30)
	c.evaluate(30, ReasonExec)
	expect(t, r.take())
}

func TestPIDReuse(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.run(40, 400, "/app/demoapp")
	c, r := newTestCore(f, demo)
	c.scan(ReasonScan)
	r.take()

	// The process exits and a new one gets its PID, both before the tracker
	// looks: same PID, same executable, another start time.
	f.exit(40)
	f.run(40, 450, "/app/demoapp")
	c.evaluate(40, ReasonExec)
	expect(t, r.take(),
		"gone pid=40 start=400 exe=/app/demoapp mitigations=demo reason=pid-reused",
		"matched pid=40 start=450 exe=/app/demoapp mitigations=demo reason=exec",
	)
}

func TestReconcileCatchesMissedEvents(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.binary("/bin/other")
	f.run(50, 500, "/app/demoapp")
	f.run(51, 510, "/app/demoapp")
	f.run(52, 520, "/bin/other")
	c, r := newTestCore(f, demo)
	c.scan(ReasonScan)
	r.take()

	// No events for any of these.
	f.exit(50)
	f.exec(51, "/bin/other")
	f.exec(52, "/app/demoapp")
	f.run(53, 530, "/app/demoapp")
	c.scan(ReasonReconcile)
	expect(t, r.take(),
		"gone pid=51 start=510 exe=/app/demoapp mitigations=demo reason=exec",
		"matched pid=52 start=520 exe=/app/demoapp mitigations=demo reason=reconcile",
		"matched pid=53 start=530 exe=/app/demoapp mitigations=demo reason=reconcile",
		"gone pid=50 start=500 exe=/app/demoapp mitigations=demo reason=exited",
	)
}

func TestClassifierChanges(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.binary("/bin/other")
	f.run(60, 600, "/app/demoapp")
	f.run(61, 610, "/bin/other")
	c, r := newTestCore(f, demo)
	c.scan(ReasonScan)
	r.take()

	c.setClassifiers(Classifiers{"demo": {{BinaryPath: "/app/demoapp"}}, "extra": {{BinaryPath: "/app/demoapp"}}})
	expect(t, r.take(), "updated pid=60 start=600 exe=/app/demoapp mitigations=demo,extra reason=classifiers")

	c.setClassifiers(Classifiers{"extra": {{BinaryPath: "/app/demoapp"}}, "other": {{BinaryPath: "/bin/other"}}})
	expect(t, r.take(),
		"updated pid=60 start=600 exe=/app/demoapp mitigations=extra reason=classifiers",
		"matched pid=61 start=610 exe=/bin/other mitigations=other reason=classifiers",
	)

	c.setClassifiers(Classifiers{})
	expect(t, r.take(),
		"gone pid=60 start=600 exe=/app/demoapp mitigations=extra reason=unmatched",
		"gone pid=61 start=610 exe=/bin/other mitigations=other reason=unmatched",
	)
}

func TestReplacedExecutable(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.run(70, 700, "/app/demoapp")
	c, r := newTestCore(f, demo)
	c.scan(ReasonScan)
	r.take()

	// The binary is replaced on disk. The running process keeps the old
	// file, which the kernel now prints with " (deleted)".
	f.must(os.Rename(f.files+"/app/demoapp", f.files+"/app/demoapp (deleted)"))
	f.exec(70, "/app/demoapp (deleted)")
	f.binary("/app/demoapp")
	f.run(71, 710, "/app/demoapp (deleted)")
	c.scan(ReasonReconcile)
	expect(t, r.take(), "matched pid=71 start=710 exe=/app/demoapp deleted mitigations=demo reason=reconcile")

	// When 70 runs the new file, that is a new image.
	f.exec(70, "/app/demoapp")
	c.evaluate(70, ReasonExec)
	expect(t, r.take(),
		"gone pid=70 start=700 exe=/app/demoapp mitigations=demo reason=exec",
		"matched pid=70 start=700 exe=/app/demoapp mitigations=demo reason=exec",
	)
}

func TestExecutableOutsideTheProcessRoot(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	full := f.files + "/app/demoapp"
	f.run(80, 800, "/app/demoapp")
	f.link(filepath.Join(f.dir(80), "root"), "/") // no chroot: the path stays whole
	f.run(81, 810, "/app/demoapp")
	f.link(filepath.Join(f.dir(81), "root"), f.files+"/jail") // exe is not under its root
	c, r := newTestCore(f, Classifiers{"full": {{BinaryPath: full}}})
	c.scan(ReasonScan)
	expect(t, r.take(),
		fmt.Sprintf("matched pid=80 start=800 exe=%s mitigations=full reason=scan", full),
		fmt.Sprintf("matched pid=81 start=810 exe=%s mitigations=full reason=scan", full),
	)
}

func TestParseStat(t *testing.T) {
	ok := "7 (a) b) (c) S 1 7 7 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 12345 0 0"
	if got, err := parseStat([]byte(ok)); err != nil || got != 12345 {
		t.Errorf("parseStat = %d, %v; want 12345", got, err)
	}
	zombie := strings.Replace(ok, ") S ", ") Z ", 1)
	if _, err := parseStat([]byte(zombie)); !errors.Is(err, ErrGone) {
		t.Errorf("zombie: err = %v, want ErrGone", err)
	}
	for _, bad := range []string{"", "7 no paren", "7 (x) S 1 2 3"} {
		if _, err := parseStat([]byte(bad)); err == nil || errors.Is(err, ErrGone) {
			t.Errorf("parseStat(%q): err = %v, want a malformed-stat error", bad, err)
		}
	}
}

func TestFromMitigations(t *testing.T) {
	ms := []v1alpha1.Mitigation{
		{Spec: v1alpha1.MitigationSpec{Match: []v1alpha1.Classifier{{BinaryPath: "/app/demoapp"}, {BinaryPath: "/app/demoapp"}}}},
		{Spec: v1alpha1.MitigationSpec{Match: []v1alpha1.Classifier{{BinaryPath: "/app/demoapp"}, {BinaryPath: "/bin/other"}}}},
	}
	ms[0].Name, ms[1].Name = "zeta", "alpha"
	m := newMatcher(FromMitigations(ms...))
	if got := m.match(Image{ExePath: "/app/demoapp"}); !slices.Equal(got, []string{"alpha", "zeta"}) {
		t.Errorf("/app/demoapp matches %v, want [alpha zeta]", got)
	}
	if got := m.match(Image{ExePath: "/bin/other"}); !slices.Equal(got, []string{"alpha"}) {
		t.Errorf("/bin/other matches %v, want [alpha]", got)
	}
	if got := m.match(Image{ExePath: "/bin/none"}); got != nil {
		t.Errorf("/bin/none matches %v, want nothing", got)
	}
}

// chanSource sends the hints it is given; it fails with err, if set.
type chanSource struct {
	hints chan Hint
	err   error
}

func (s chanSource) Run(ctx context.Context, out chan<- Hint) error {
	if s.err != nil {
		return s.err
	}
	for {
		select {
		case h := <-s.hints:
			out <- h
		case <-ctx.Done():
			return nil
		}
	}
}

func next(t *testing.T, events <-chan Event) string {
	t.Helper()
	select {
	case e, ok := <-events:
		if !ok {
			t.Fatal("events closed")
		}
		return e.String()
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return ""
}

func TestTrackerRun(t *testing.T) {
	f := newFakeProc(t)
	f.binary("/app/demoapp")
	f.run(90, 900, "/app/demoapp")
	src := chanSource{hints: make(chan Hint)}
	tr := NewTracker(Options{ProcRoot: f.proc, ReconcileInterval: time.Hour, Source: src, Logger: quiet}, demo)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tr.Run(ctx) }()

	expect(t, []string{next(t, tr.Events())}, "matched pid=90 start=900 exe=/app/demoapp mitigations=demo reason=scan")

	f.run(91, 910, "/app/demoapp")
	src.hints <- Hint{PID: 91, Kind: HintFork}
	expect(t, []string{next(t, tr.Events())}, "matched pid=91 start=910 exe=/app/demoapp mitigations=demo reason=fork")
	if got := tr.Processes(); len(got) != 2 || got[0].PID != 90 || got[1].PID != 91 {
		t.Errorf("Processes() = %+v, want 90 and 91", got)
	}

	tr.SetClassifiers(Classifiers{})
	expect(t, []string{next(t, tr.Events()), next(t, tr.Events())},
		"gone pid=90 start=900 exe=/app/demoapp mitigations=demo reason=unmatched",
		"gone pid=91 start=910 exe=/app/demoapp mitigations=demo reason=unmatched",
	)

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v after cancel", err)
	}
	if _, ok := <-tr.Events(); ok {
		t.Error("events still open after Run returned")
	}
}

func TestTrackerStopsWhenItsSourceFails(t *testing.T) {
	f := newFakeProc(t)
	tr := NewTracker(Options{ProcRoot: f.proc, Source: chanSource{err: errors.New("no BPF")}, Logger: quiet}, demo)
	err := tr.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "process events: no BPF") {
		t.Errorf("Run = %v, want the source's error", err)
	}
}

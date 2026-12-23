package discovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Process is a matched image and the Mitigations that match it.
type Process struct {
	Image
	// Mitigations are the names of the matching Mitigations, sorted.
	Mitigations []string
}

func (p Process) clone() Process {
	p.Mitigations = slices.Clone(p.Mitigations)
	return p
}

// EventType says what happened to a matched process.
type EventType int

const (
	// Matched: a process image started matching. Attach to it.
	Matched EventType = iota + 1
	// Updated: a matched image's set of Mitigations changed.
	Updated
	// Gone: an image stopped matching, or stopped existing. Detach from it.
	Gone
)

func (t EventType) String() string {
	switch t {
	case Matched:
		return "matched"
	case Updated:
		return "updated"
	case Gone:
		return "gone"
	}
	return "unknown"
}

// Reason says why an event happened. For Matched and Updated it is what made
// the tracker look; for Gone it is what happened to the image.
type Reason string

const (
	ReasonScan        Reason = "scan"        // the scan of /proc when the tracker starts
	ReasonExec        Reason = "exec"        // an exec event, or (for Gone) an exec into another executable
	ReasonFork        Reason = "fork"        // a fork event
	ReasonReconcile   Reason = "reconcile"   // a periodic scan of /proc found it
	ReasonClassifiers Reason = "classifiers" // the Mitigations' classifiers changed
	ReasonExited      Reason = "exited"      // the process exited
	ReasonPIDReused   Reason = "pid-reused"  // the PID now belongs to another process
	ReasonUnmatched   Reason = "unmatched"   // no classifier matches it any more
)

// Event is one change to the set of matched processes.
type Event struct {
	Type    EventType
	Process Process
	Reason  Reason
}

// String formats the event as one line: the agent prints it, and tests read it.
func (e Event) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s pid=%d start=%d exe=%s", e.Type, e.Process.PID, e.Process.StartTime, quoteIfNeeded(e.Process.ExePath))
	if e.Process.ExeDeleted {
		b.WriteString(" deleted")
	}
	fmt.Fprintf(&b, " mitigations=%s reason=%s", strings.Join(e.Process.Mitigations, ","), e.Reason)
	return b.String()
}

func quoteIfNeeded(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\n\"") {
		return strconv.Quote(s)
	}
	return s
}

// core is the tracker's state. Every input is a hint to read one PID, or all
// of them, from /proc again; it emits an event for every difference.
type core struct {
	proc  procFS
	match matcher
	procs map[int]*Process // matched images, by PID
	emit  func(Event)
	log   *slog.Logger
}

func newCore(proc procFS, c Classifiers, emit func(Event), log *slog.Logger) *core {
	return &core{proc: proc, match: newMatcher(c), procs: map[int]*Process{}, emit: emit, log: log}
}

// evaluate reads pid from /proc and reconciles it with what is tracked.
// trigger becomes the reason of a Matched event.
func (c *core) evaluate(pid int, trigger Reason) {
	cur, err := c.proc.image(pid)
	if err != nil && !errors.Is(err, ErrGone) {
		// Not readable right now, for a reason other than being gone: keep
		// what is known and look again on the next hint or scan.
		c.log.Debug("cannot read process", "pid", pid, "error", err)
		return
	}
	if old, ok := c.procs[pid]; ok {
		var cause Reason
		switch {
		case err != nil:
			cause = ReasonExited
		case cur.StartTime != old.StartTime:
			cause = ReasonPIDReused
		case cur.Exe != old.Exe:
			cause = ReasonExec
		default:
			return // the same image: nothing happened to it
		}
		delete(c.procs, pid)
		c.emit(Event{Type: Gone, Process: old.clone(), Reason: cause})
	}
	if err != nil {
		return
	}
	if ms := c.match.match(cur); len(ms) > 0 {
		p := &Process{Image: cur, Mitigations: ms}
		c.procs[pid] = p
		c.emit(Event{Type: Matched, Process: p.clone(), Reason: trigger})
	}
}

// scan evaluates every process in /proc, and every tracked one that is no
// longer there.
func (c *core) scan(trigger Reason) {
	pids, err := c.proc.pids()
	if err != nil {
		c.log.Warn("cannot list processes", "error", err)
		return
	}
	seen := make(map[int]bool, len(pids))
	for _, pid := range pids {
		seen[pid] = true
		c.evaluate(pid, trigger)
	}
	for _, pid := range c.tracked() {
		if !seen[pid] {
			c.evaluate(pid, trigger)
		}
	}
}

// setClassifiers matches every tracked image again, then scans for images
// that match now and did not before.
func (c *core) setClassifiers(cl Classifiers) {
	c.match = newMatcher(cl)
	for _, pid := range c.tracked() {
		p := c.procs[pid]
		ms := c.match.match(p.Image)
		switch {
		case len(ms) == 0:
			delete(c.procs, pid)
			c.emit(Event{Type: Gone, Process: p.clone(), Reason: ReasonUnmatched})
		case !slices.Equal(ms, p.Mitigations):
			p.Mitigations = ms
			c.emit(Event{Type: Updated, Process: p.clone(), Reason: ReasonClassifiers})
		}
	}
	c.scan(ReasonClassifiers)
}

func (c *core) tracked() []int {
	pids := make([]int, 0, len(c.procs))
	for pid := range c.procs {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	return pids
}

// HintKind is the kind of process event a Source saw.
type HintKind int

const (
	HintExec HintKind = iota + 1
	HintFork
	HintExit
)

// Hint says that something may have happened to a PID.
type Hint struct {
	PID  int
	Kind HintKind
}

// Source sends hints until its context is done. Run returns when it stops,
// with an error if it stopped for another reason.
type Source interface {
	Run(ctx context.Context, hints chan<- Hint) error
}

// DefaultReconcileInterval is how often a Tracker scans the whole of /proc
// unless told otherwise.
const DefaultReconcileInterval = 10 * time.Second

// Options configure a Tracker.
type Options struct {
	// ProcRoot is where the proc filesystem is mounted. Default /proc.
	ProcRoot string
	// ReconcileInterval is how often the whole of /proc is scanned for
	// what the events missed. Default DefaultReconcileInterval.
	ReconcileInterval time.Duration
	// Source of process events. Nil means scans only.
	Source Source
	// Logger. Default slog.Default().
	Logger *slog.Logger
	// EventBuffer is the capacity of the Events channel. Default 256.
	EventBuffer int
}

// Tracker tracks the processes that match a set of classifiers.
type Tracker struct {
	opts   Options
	events chan Event
	wake   chan struct{}
	// scanned is closed once the first scan of /proc is done.
	scanned chan struct{}

	mu          sync.Mutex
	core        *core
	pending     []Event
	next        Classifiers
	nextPending bool
}

// NewTracker returns a tracker for the given classifiers. Call Run to start it.
func NewTracker(opts Options, c Classifiers) *Tracker {
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.ReconcileInterval <= 0 {
		opts.ReconcileInterval = DefaultReconcileInterval
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.EventBuffer <= 0 {
		opts.EventBuffer = 256
	}
	t := &Tracker{
		opts:    opts,
		events:  make(chan Event, opts.EventBuffer),
		wake:    make(chan struct{}, 1),
		scanned: make(chan struct{}),
	}
	t.core = newCore(procFS{root: opts.ProcRoot}, c, func(e Event) { t.pending = append(t.pending, e) }, opts.Logger)
	return t
}

// Events delivers every change, in order. It is closed when Run returns.
// Read it promptly: while it is full the tracker waits, and process events
// back up until the next scan recovers what was dropped.
func (t *Tracker) Events() <-chan Event { return t.events }

// Scanned is closed once Run has done its first scan of /proc.
func (t *Tracker) Scanned() <-chan struct{} { return t.scanned }

// SetClassifiers replaces the classifiers. Safe to call from any goroutine;
// the tracker applies the latest set.
func (t *Tracker) SetClassifiers(c Classifiers) {
	t.mu.Lock()
	t.next, t.nextPending = c, true
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// Processes returns the matched processes, by PID.
func (t *Tracker) Processes() []Process {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Process, 0, len(t.core.procs))
	for _, pid := range t.core.tracked() {
		out = append(out, t.core.procs[pid].clone())
	}
	return out
}

// Run scans /proc, then follows the source's hints, scans again every
// ReconcileInterval, and applies classifier changes, until ctx is done or the
// source fails.
func (t *Tracker) Run(ctx context.Context) error {
	defer close(t.events)

	srcCtx, stopSource := context.WithCancel(ctx)
	defer stopSource()
	hints := make(chan Hint, 1024)
	var srcDone chan error
	if t.opts.Source != nil {
		srcDone = make(chan error, 1)
		go func() { srcDone <- t.opts.Source.Run(srcCtx, hints) }()
	}

	t.step(ctx, func() { t.core.scan(ReasonScan) })
	close(t.scanned)
	tick := time.NewTicker(t.opts.ReconcileInterval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			stopSource()
			if srcDone != nil {
				<-srcDone
			}
			return nil
		case h := <-hints:
			// An exit hint that finds a live, matching image is an exec too:
			// a new process that took the PID, or an exec from a thread other
			// than the main one, which ends the main thread first and so
			// looks like an exit to runtime-detector.
			trigger := ReasonExec
			if h.Kind == HintFork {
				trigger = ReasonFork
			}
			t.step(ctx, func() { t.core.evaluate(h.PID, trigger) })
		case <-t.wake:
			t.step(ctx, func() {
				if t.nextPending {
					t.core.setClassifiers(t.next)
					t.next, t.nextPending = nil, false
				}
			})
		case <-tick.C:
			t.step(ctx, func() { t.core.scan(ReasonReconcile) })
		case err := <-srcDone:
			if ctx.Err() != nil {
				return nil
			}
			if err == nil {
				err = errors.New("stopped")
			}
			return fmt.Errorf("process events: %w", err)
		}
	}
}

// step runs f on the state, then delivers what it emitted, outside the lock.
func (t *Tracker) step(ctx context.Context, f func()) {
	t.mu.Lock()
	f()
	out := t.pending
	t.pending = nil
	t.mu.Unlock()
	for _, e := range out {
		select {
		case t.events <- e:
		case <-ctx.Done():
			return
		}
	}
}

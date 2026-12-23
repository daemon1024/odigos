//go:build linux

package discovery

import (
	"context"
	"log/slog"
	"sync"

	detector "github.com/odigos-io/runtime-detector"
)

// DetectorSource sends hints from runtime-detector: kernel exec, fork and
// exit events, plus the detector's own scan of /proc when it starts. It
// needs CAP_BPF and CAP_PERFMON (or CAP_SYS_ADMIN) and tracefs.
//
// What runtime-detector v0.0.27 misses, and the tracker's periodic scan
// catches: execveat, which it does not hook; and, after an exec from a
// thread other than the main one, the process's real exit. Such an exec
// ends the main thread first, which runtime-detector reports as the process
// exiting; it then stops tracking the PID unless an execve event follows.
type DetectorSource struct {
	// ProcRoot is where the proc filesystem is mounted. Default /proc. The
	// detector reports PIDs in the PID namespace of this proc's PID 1.
	ProcRoot string
	// Logger for the detector's own messages.
	Logger *slog.Logger
	// Ready, if set, is called once the probes are attached and the
	// detector's scan of /proc is done.
	Ready func()
}

// Run starts the detector and forwards its events until ctx is done.
func (s DetectorSource) Run(ctx context.Context, hints chan<- Hint) error {
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}
	opts := []detector.DetectorOption{
		// The default of one second leaves each process unprotected for its
		// first second.
		detector.WithMinDuration(0),
		detector.WithLogger(slog.New(&detectorLog{h: logger.Handler(), ready: s.Ready, once: &sync.Once{}})),
	}
	if s.ProcRoot != "" && s.ProcRoot != "/proc" {
		opts = append(opts, detector.WithProcFSPath(s.ProcRoot))
	}
	out := make(chan detector.ProcessEvent, 1024)
	d, err := detector.NewDetector(out, opts...)
	if err != nil {
		return err
	}
	runErr := make(chan error, 1)
	go func() { runErr <- d.Run(ctx) }()

	// The detector closes out when it stops. Keep draining it after ctx is
	// done: a detector blocked on a full channel never finishes stopping.
	for e := range out {
		var kind HintKind
		switch e.EventType {
		case detector.ProcessExecEvent:
			kind = HintExec
		case detector.ProcessForkEvent:
			kind = HintFork
		case detector.ProcessExitEvent:
			kind = HintExit
		default:
			continue
		}
		select {
		case hints <- Hint{PID: e.PID, Kind: kind}:
		case <-ctx.Done():
		}
	}
	return <-runErr
}

// detectorLog passes the detector's log records on, with two changes. It
// lowers to debug the records that are routine when every process is
// tracked: a process that exits before its details are read, and /pause,
// which the detector skips by default. And it calls ready on the record
// that says the detector's first scan is done, since the detector has no
// other way to say so.
type detectorLog struct {
	h     slog.Handler
	ready func()
	once  *sync.Once
}

var routineDetectorMessages = map[string]bool{
	"failed to get process details":                true,
	"skipping process event due to details filter": true,
}

func (l *detectorLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *detectorLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "initial scan done" && l.ready != nil {
		l.once.Do(l.ready)
	}
	if routineDetectorMessages[r.Message] && r.Level > slog.LevelDebug {
		nr := slog.NewRecord(r.Time, slog.LevelDebug, r.Message, r.PC)
		r.Attrs(func(a slog.Attr) bool { nr.AddAttrs(a); return true })
		r = nr
	}
	if !l.h.Enabled(ctx, r.Level) {
		return nil
	}
	return l.h.Handle(ctx, r)
}

func (l *detectorLog) WithAttrs(as []slog.Attr) slog.Handler {
	return &detectorLog{h: l.h.WithAttrs(as), ready: l.ready, once: l.once}
}

func (l *detectorLog) WithGroup(name string) slog.Handler {
	return &detectorLog{h: l.h.WithGroup(name), ready: l.ready, once: l.once}
}

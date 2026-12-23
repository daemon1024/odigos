// Package agent is the node agent's main loop. It discovers the processes
// Mitigations target (discovery), reads each binary build once (profile),
// and publishes a BinaryProfile per build with facts about the functions
// the Mitigations' rules attach to, owned by those Mitigations (K3). When a
// lego library is configured (Options.Library), it also loads and attaches
// each matching Mitigation's programs to those processes (K5, enforce.go).
package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/compiler"
	"github.com/odigos-io/lego-ebpf/pkg/engine"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
	"github.com/odigos-io/lego-ebpf/pkg/rulelang"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
	"github.com/odigos-io/odigos/mitigation/pkg/kube"
	"github.com/odigos-io/odigos/mitigation/pkg/profile"
)

// Publisher puts a BinaryProfile where the controller will find it. owners
// are the Mitigations that matched the binary on this node.
type Publisher interface {
	Publish(ctx context.Context, p *v1alpha1.BinaryProfile, owners []v1alpha1.Mitigation) error
}

// Options configure an Agent.
type Options struct {
	// Discovery configures process discovery. Its ProcRoot is also where
	// executables are read from.
	Discovery discovery.Options
	// Publisher receives the profiles.
	Publisher Publisher
	// Out receives one line per discovery event; nil discards them.
	Out    io.Writer
	Logger *slog.Logger
	// Library, when set, turns on enforcement (K5): the agent loads each
	// matching Mitigation's programs and attaches them to the processes it
	// matches. Without it the agent only discovers and profiles.
	Library *engine.Library
	// Lacks names the kernel helpers and features (as the lego manifests
	// name them) this node lacks, or that the agent must not use. A rule
	// that needs one is refused for every process. Rules always replace
	// registers and skip functions through WASP; with bpf_probe_write_user
	// listed, they write user memory through WASP too. The agent runs WASP's
	// handshake with each process such a rule attaches to.
	Lacks []string
}

// Agent runs discovery and publishes profiles.
type Agent struct {
	opts     Options
	log      *slog.Logger
	tracker  *discovery.Tracker
	profiler *profile.Profiler
	refresh  chan struct{}

	enforcer *enforcer // nil unless Options.Library is set

	mu     sync.Mutex
	byName map[string]v1alpha1.Mitigation
}

// New returns an agent for the given Mitigations. Call Run to start it.
func New(opts Options, ms []v1alpha1.Mitigation) *Agent {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Discovery.Logger == nil {
		opts.Discovery.Logger = opts.Logger
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	a := &Agent{
		opts:     opts,
		log:      opts.Logger,
		tracker:  discovery.NewTracker(opts.Discovery, discovery.FromMitigations(ms...)),
		profiler: profile.NewProfiler(opts.Discovery.ProcRoot),
		refresh:  make(chan struct{}, 1),
		byName:   index(ms),
	}
	if opts.Library != nil {
		a.enforcer = newEnforcer(opts.Library, a.profiler, opts.Discovery.ProcRoot, a.log)
		a.enforcer.lacks = opts.Lacks
		if opts.Discovery.ReconcileInterval > 0 {
			a.enforcer.retryInterval = opts.Discovery.ReconcileInterval
		}
	}
	return a
}

func index(ms []v1alpha1.Mitigation) map[string]v1alpha1.Mitigation {
	m := make(map[string]v1alpha1.Mitigation, len(ms))
	for _, x := range ms {
		m[x.Name] = x
	}
	return m
}

// SetMitigations replaces the Mitigations. Safe from any goroutine.
func (a *Agent) SetMitigations(ms []v1alpha1.Mitigation) {
	a.mu.Lock()
	a.byName = index(ms)
	a.mu.Unlock()
	a.tracker.SetClassifiers(discovery.FromMitigations(ms...))
	// A rule may now attach to another function: publish every tracked
	// profile again. Unchanged ones cost nothing.
	select {
	case a.refresh <- struct{}{}:
	default:
	}
}

// Ready reports whether the agent has done its first scan of processes.
func (a *Agent) Ready() bool {
	select {
	case <-a.tracker.Scanned():
		return true
	default:
		return false
	}
}

// Profiler is the agent's profiler, which also checks a process just
// before a program is attached to it.
func (a *Agent) Profiler() *profile.Profiler { return a.profiler }

// Run runs until ctx is done or discovery fails.
func (a *Agent) Run(ctx context.Context) error {
	if a.enforcer != nil {
		defer a.enforcer.closeAll()
	}
	runErr := make(chan error, 1)
	go func() { runErr <- a.tracker.Run(ctx) }()
	// retry fires when the enforcer has an attach to try again; nil, it
	// never does.
	var timer *time.Timer
	var retry <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if a.enforcer != nil {
			if timer != nil {
				timer.Stop()
				timer, retry = nil, nil
			}
			if next, ok := a.enforcer.nextRetry(); ok {
				timer = time.NewTimer(time.Until(next))
				retry = timer.C
			}
		}
		select {
		case now := <-retry:
			timer, retry = nil, nil
			a.enforcer.retry(now)
		case e, ok := <-a.tracker.Events():
			if !ok {
				return <-runErr
			}
			fmt.Fprintln(a.opts.Out, e)
			if e.Type != discovery.Gone {
				a.publish(ctx, e.Process)
				if a.enforcer != nil {
					a.enforcer.ensure(e.Process, a.owners(e.Process.Mitigations))
				}
			} else if a.enforcer != nil {
				a.enforcer.remove(e.Process.PID)
			}
		case <-a.refresh:
			for _, p := range a.tracker.Processes() {
				a.publish(ctx, p)
			}
			if a.enforcer != nil {
				a.enforcer.reconcile(a.tracker.Processes(), a.owners)
			}
		}
	}
}

func (a *Agent) owners(names []string) []v1alpha1.Mitigation {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []v1alpha1.Mitigation
	for _, n := range names {
		if m, ok := a.byName[n]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (a *Agent) publish(ctx context.Context, p discovery.Process) {
	owners := a.owners(p.Mitigations)
	if len(owners) == 0 {
		return
	}
	reads := a.profiler.Reads()
	spec, b, err := a.profiler.Describe(p.Image, Request(owners))
	if err != nil {
		a.log.Warn("cannot profile the process", "pid", p.PID, "exe", p.ExePath, "error", err)
		return
	}
	if a.profiler.Reads() > reads {
		a.log.Info("binary read", "pid", p.PID, "exe", p.ExePath, "digest", b.Digest,
			"architecture", b.Architecture, "symbols", b.Symbols, "functions", b.Functions(), "debugInfo", b.DebugInfo)
	}
	bp, dropped := Desired(spec)
	if dropped > 0 {
		a.log.Warn("the rules name more functions than a profile holds", "profile", bp.Name, "limit", v1alpha1.MaxProfileFunctions, "dropped", dropped)
	}
	if err := a.opts.Publisher.Publish(ctx, bp, owners); err != nil {
		a.log.Error("cannot publish the profile", "profile", bp.Name, "pid", p.PID, "error", err)
	}
}

// Request is what the Mitigations' rules need a profile to say: the functions
// they attach to, the names they use and the variables their skips return. A
// Mitigation the rule language refuses asks for its functions only.
func Request(owners []v1alpha1.Mitigation) profile.Request {
	var req profile.Request
	for i := range owners {
		for _, r := range owners[i].Spec.Rules {
			req.Functions = append(req.Functions, gofacts.Want(r.Function, int(r.Closure)))
		}
		if rm, err := rulelang.FromObject(&owners[i], rulelang.DefaultLimits); err == nil {
			req.Paths = append(req.Paths, compiler.Paths(rm)...)
			req.Globals = append(req.Globals, rm.Globals()...)
		}
	}
	return req
}

// Desired is the BinaryProfile with the facts spec holds: about the
// functions the rules attach to, and nothing else from the binary. Past
// MaxProfileFunctions, functions are left out; it returns how many.
func Desired(spec *v1alpha1.BinaryProfileSpec) (*v1alpha1.BinaryProfile, int) {
	bp := &v1alpha1.BinaryProfile{Spec: *spec.DeepCopy()}
	dropped := 0
	if fns := bp.Spec.Functions; len(fns) > v1alpha1.MaxProfileFunctions {
		dropped = len(fns) - v1alpha1.MaxProfileFunctions
		bp.Spec.Functions = fns[:v1alpha1.MaxProfileFunctions]
	}
	bp.Name, _ = v1alpha1.BinaryProfileName(spec.Digest) // profile.Read always makes a valid digest
	return bp, dropped
}

// PrintPublisher stands in for the cluster when Mitigations come from
// files: it keeps each profile the way the API server would, merged across
// processes, and prints it whenever it changes.
type PrintPublisher struct {
	w io.Writer

	mu       sync.Mutex
	profiles map[string]*v1alpha1.BinaryProfile
	owners   map[string][]string
}

// NewPrintPublisher prints to w.
func NewPrintPublisher(w io.Writer) *PrintPublisher {
	return &PrintPublisher{w: w, profiles: map[string]*v1alpha1.BinaryProfile{}, owners: map[string][]string{}}
}

// Publish merges want into the profile of the same name and prints it if it
// changed.
func (p *PrintPublisher) Publish(_ context.Context, want *v1alpha1.BinaryProfile, owners []v1alpha1.Mitigation) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.profiles[want.Name]
	changed := !ok
	if ok {
		c, _, err := kube.Merge(cur, want)
		if err != nil {
			return err
		}
		changed = c
	} else {
		cur = want.DeepCopy()
		p.profiles[want.Name] = cur
	}
	for _, m := range owners {
		if !slices.Contains(p.owners[want.Name], m.Name) {
			p.owners[want.Name] = append(p.owners[want.Name], m.Name)
			changed = true
		}
	}
	if changed {
		fmt.Fprintln(p.w, FormatProfile(cur, p.owners[want.Name]))
	}
	return nil
}

// FormatProfile prints a profile on one line. A function the binary does
// not have is marked with a leading "!".
func FormatProfile(bp *v1alpha1.BinaryProfile, owners []string) string {
	var fns []string
	for _, f := range bp.Spec.Functions {
		if f.Present {
			fns = append(fns, fmt.Sprintf("%s@%#x", f.Name, f.Address))
		} else {
			fns = append(fns, "!"+f.Name)
		}
	}
	owners = slices.Clone(owners)
	sort.Strings(owners)
	return fmt.Sprintf("profile name=%s digest=%s arch=%s go=%s build-id=%s debug=%s functions=%s types=%d constants=%d owners=%s",
		bp.Name, bp.Spec.Digest, bp.Spec.Architecture, orDash(bp.Spec.GoVersion), orDash(bp.Spec.BuildID),
		orDash(string(bp.Spec.DebugInfo)), strings.Join(fns, ","), len(bp.Spec.Types), len(bp.Spec.Constants),
		strings.Join(owners, ","))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

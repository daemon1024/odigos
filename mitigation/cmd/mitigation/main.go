// mitigation is the node agent of the odigos-mitigation service. So
// finds the processes Mitigations target (K2) and publishes a BinaryProfile
// for each binary build they run (K3). With -legos it also loads and attaches
// each matching Mitigation's programs to those processes (K5).
//
//	mitigation [flags] -kubeconfig FILE         Mitigations from the cluster; profiles written to it
//	mitigation [flags] -in-cluster              the same, with the pod's service account
//	  add -legos DIR to either to also load and attach programs (K5)
//	mitigation [flags] FILE|DIR...              Mitigations from YAML files; profiles printed
//	mitigation profile [flags] PID              the profile of one process, and whether a build fits it
//	mitigation copy SRC DST                     copy a directory; how the catalog leaves its image
//	mitigation controller [flags]               odigos-mitigation-controller, one per cluster
//
// Every discovery event and, in file mode, every profile is printed on
// standard output, one line each. In file mode the files are read again when
// they change (-watch), and on SIGHUP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/engine"
	"github.com/odigos-io/lego-ebpf/pkg/goabi"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/mitigation/pkg/agent"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
	"github.com/odigos-io/odigos/mitigation/pkg/kube"
	"github.com/odigos-io/odigos/mitigation/pkg/profile"
	"github.com/odigos-io/odigos/procdiscovery/pkg/process"
)

const (
	// defaultWatchInterval is how often file mode checks its files for changes.
	defaultWatchInterval = 10 * time.Second
	// defaultHealthProbeBindPort is odiglet's default plus one, so both can run on one node's host network.
	defaultHealthProbeBindPort = 55684
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "profile" {
		os.Exit(runProfile(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "copy" {
		os.Exit(runCopy(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "controller" {
		os.Exit(runController(os.Args[2:]))
	}
	os.Exit(runAgent(os.Args[1:]))
}

// runCopy copies a directory. The catalog image holds files only, so a
// container made from it has nothing to copy them out with: an init container
// runs this binary, from a shared volume, with the catalog image as its root.
func runCopy(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: mitigation copy SRC DST")
		return 2
	}
	if err := os.CopyFS(args[1], os.DirFS(args[0])); err != nil {
		fmt.Fprintln(os.Stderr, "mitigation copy:", err)
		return 1
	}
	return 0
}

func runAgent(args []string) int {
	fs := flag.NewFlagSet("mitigation", flag.ExitOnError)
	procRoot := fs.String("proc", process.HostProcDir(), "where the proc filesystem is mounted; the host's, for an agent in a pod; ODIGOS_PROC_DIR sets the default")
	reconcile := fs.Duration("reconcile", discovery.DefaultReconcileInterval, "how often to scan /proc for missed events")
	useDetector := fs.Bool("detector", true, "follow kernel process events through runtime-detector; false scans only")
	kubeconfig := fs.String("kubeconfig", "", "read Mitigations from, and write BinaryProfiles to, the cluster in this kubeconfig")
	inCluster := fs.Bool("in-cluster", false, "the same, with the pod's service account")
	legos := fs.String("legos", "", "directory of lego objects and manifests; set it to load and attach programs to matching processes (K5)")
	lacks := fs.String("lacks", "", "comma-separated kernel helpers and features the node lacks, or the agent must not use; rules that need one are refused. bpf_probe_write_user: write user memory through WASP too (registers always are)")
	watch := fs.Duration("watch", defaultWatchInterval, "how often to check the Mitigation files for changes, and read them again when they changed; 0 reads them again on SIGHUP only")
	verbose := fs.Bool("v", false, "debug logging; the same as ODIGOS_LOG_LEVEL=debug")
	healthProbeBindPort := fs.Int("health-probe-bind-port", defaultHealthProbeBindPort, "The port the probe endpoint binds to; 0 serves no probes.")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: mitigation [flags] -kubeconfig FILE | -in-cluster | FILE|DIR...\n       mitigation profile [flags] PID\n       mitigation copy SRC DST\n       mitigation controller [flags]\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	cluster := *kubeconfig != "" || *inCluster
	if cluster == (fs.NArg() > 0) {
		fs.Usage()
		return 2
	}

	commonlogger.Init(os.Getenv("ODIGOS_LOG_LEVEL"), "mitigation")
	if *verbose {
		commonlogger.SetLevel(string(commonlogger.LevelDebug))
	}
	logger := slog.New(commonlogger.NewSlogHandler("agent"))
	ctx := signals.SetupSignalHandler()
	var running atomic.Pointer[agent.Agent]
	serveHealth(ctx, *healthProbeBindPort, func() bool {
		a := running.Load()
		return a != nil && a.Ready()
	}, logger)

	opts := agent.Options{
		Discovery: discovery.Options{ProcRoot: *procRoot, ReconcileInterval: *reconcile, Logger: logger},
		Out:       os.Stdout,
		Logger:    logger,
	}
	if *legos != "" {
		lib, err := engine.LoadLibrary(*legos)
		if err != nil {
			logger.Error("cannot load the lego library", "dir", *legos, "error", err)
			return 1
		}
		opts.Library = lib
		opts.Lacks = splitList(*lacks)
		logger.Info("enforcement on: programs will attach to matching processes", "legos", *legos, "functions", len(lib.Funcs), "lacks", opts.Lacks)
	}
	if *useDetector {
		opts.Discovery.Source = discovery.DetectorSource{
			ProcRoot: *procRoot,
			Logger:   logger,
			Ready:    func() { logger.Info("process events ready") },
		}
	}

	var a *agent.Agent
	if cluster {
		var err error
		if a, err = clusterAgent(ctx, opts, *kubeconfig, logger); err != nil {
			logger.Error("cannot start", "error", err)
			return 1
		}
		if a == nil {
			return 0 // stopped before the first list of Mitigations came in
		}
	} else {
		a = fileAgent(opts, fs.Args(), *watch, logger)
		if a == nil {
			return 1
		}
	}
	running.Store(a)
	if err := a.Run(ctx); err != nil {
		logger.Error("stopped", "error", err)
		return 1
	}
	return 0
}

// serveHealth serves /healthz, and /readyz once ready says the agent's first
// scan of processes is done, on port until ctx is done.
func serveHealth(ctx context.Context, port int, ready func() bool, logger *slog.Logger) {
	if port <= 0 {
		return
	}
	readyz := func(*http.Request) error {
		if !ready() {
			return errors.New("the first scan of processes is not done")
		}
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("/healthz", &healthz.Handler{Checks: map[string]healthz.Checker{"healthz": healthz.Ping}})
	mux.Handle("/readyz", &healthz.Handler{Checks: map[string]healthz.Checker{"readyz": readyz}})
	srv := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("cannot serve health probes", "port", port, "error", err)
		}
	}()
}

// fileAgent reads Mitigations from files, and prints profiles. It reads the
// files again on SIGHUP and, every watch interval, when their content changed.
func fileAgent(opts agent.Options, paths []string, watch time.Duration, logger *slog.Logger) *agent.Agent {
	ms, err := loadMitigations(paths)
	if err != nil {
		logger.Error("cannot read Mitigations", "error", err)
		return nil
	}
	logger.Info("Mitigations loaded", "count", len(ms))
	opts.Publisher = agent.NewPrintPublisher(os.Stdout)
	a := agent.New(opts, ms)

	reload := func() {
		ms, err := loadMitigations(paths)
		if err != nil {
			logger.Error("cannot read Mitigations again; keeping the old ones", "error", err)
			return
		}
		a.SetMitigations(ms)
		logger.Info("Mitigations reloaded", "count", len(ms))
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	var changed <-chan time.Time
	if watch > 0 {
		changed = time.NewTicker(watch).C
	}
	// An unreadable set of files at startup differs from any later one, so the
	// first readable set is loaded.
	last, _ := fingerprint(paths)
	go func() {
		for {
			select {
			case <-hup:
				reload()
			case <-changed:
				now, err := fingerprint(paths)
				if err != nil {
					logger.Error("cannot check the Mitigation files for changes", "error", err)
					continue
				}
				if now == last {
					continue
				}
				// Recorded before the reload, so a file that does not parse is
				// reported once and not at every check.
				last = now
				reload()
			}
		}
	}()
	return a
}

// clusterAgent watches Mitigations in the cluster and writes profiles to
// it. It returns once the first list is in, so the first scan of /proc
// already knows them; nil if ctx ended first.
func clusterAgent(ctx context.Context, opts agent.Options, kubeconfig string, logger *slog.Logger) (*agent.Agent, error) {
	cfg, err := kube.Config(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("cluster configuration: %w", err)
	}
	client, err := kube.NewClient(cfg, "odigos-mitigation-agent")
	if err != nil {
		return nil, err
	}
	opts.Publisher = kube.NewProfilePublisher(client, logger)

	var (
		mu     sync.Mutex
		latest []v1alpha1.Mitigation
		a      *agent.Agent
		once   sync.Once
	)
	synced := make(chan struct{})
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- client.WatchMitigations(ctx, func(ms []v1alpha1.Mitigation) {
			mu.Lock()
			latest = ms
			cur := a
			mu.Unlock()
			if cur != nil {
				cur.SetMitigations(ms)
				logger.Info("Mitigations changed", "count", len(ms))
				return
			}
			once.Do(func() { close(synced) })
		})
	}()
	select {
	case <-synced:
	case err := <-watchErr:
		if err == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("watch Mitigations: %w", err)
	case <-ctx.Done():
		return nil, nil
	}
	mu.Lock()
	defer mu.Unlock()
	a = agent.New(opts, latest)
	logger.Info("Mitigations loaded from the cluster", "count", len(latest))
	return a, nil
}

// runProfile prints the profile of one process, resolves names the way a
// rule would and, with -expect, checks that a build for that digest may
// attach to it. Exit status 3 means the build is stale for the process.
func runProfile(args []string) int {
	fs := flag.NewFlagSet("mitigation profile", flag.ExitOnError)
	procRoot := fs.String("proc", "/proc", "where the proc filesystem is mounted")
	functions := fs.String("functions", "", "comma-separated functions to describe, as rules name them; a closure as FUNCTION#LINE")
	resolve := fs.String("resolve", "", "comma-separated FUNCTION:NAME to resolve as a rule would, for example main.authorize:s.Role,main.authorize:RoleAdmin")
	expect := fs.String("expect", "", "the digest a build was made for: exit 3 unless the process runs that binary")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: mitigation profile [flags] PID\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	pid, err := strconv.Atoi(fs.Arg(0))
	if fs.NArg() != 1 || err != nil || pid <= 0 {
		fs.Usage()
		return 2
	}

	img, err := discovery.ReadImage(*procRoot, pid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pid %d: %v\n", pid, err)
		return 1
	}
	var req profile.Request
	if *functions != "" {
		req.Functions = strings.Split(*functions, ",")
	}
	var lookups [][2]string
	if *resolve != "" {
		for _, r := range strings.Split(*resolve, ",") {
			fn, name, ok := strings.Cut(r, ":")
			if !ok {
				fmt.Fprintf(os.Stderr, "-resolve %q: want FUNCTION:NAME\n", r)
				return 2
			}
			lookups = append(lookups, [2]string{fn, name})
			req.Functions = append(req.Functions, fn)
			req.Paths = append(req.Paths, gofacts.Path{Function: fn, Names: strings.Split(name, ".")})
		}
	}
	p := profile.NewProfiler(*procRoot)
	spec, b, err := p.Describe(img, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	deleted := ""
	if img.ExeDeleted {
		deleted = " (deleted on disk)"
	}
	name, _ := v1alpha1.BinaryProfileName(b.Digest)
	fmt.Printf("pid %d, started at %d, runs %s%s\n", img.PID, img.StartTime, img.ExePath, deleted)
	fmt.Printf("profile       %s\n", name)
	fmt.Printf("digest        %s\n", b.Digest)
	fmt.Printf("architecture  %s\n", b.Architecture)
	fmt.Printf("build ID      %s\n", b.BuildID())
	fmt.Printf("Go            %s\n", b.GoVersion)
	fmt.Printf("symbols       %s, %d functions\n", b.Symbols, b.Functions())
	if b.DebugInfo == v1alpha1.DebugInfoDWARF {
		fmt.Printf("debug info    DWARF\n")
	} else {
		fmt.Printf("debug info    none: %v\n", gofacts.ErrNoDebugInfo)
	}
	for _, f := range spec.Functions {
		switch {
		case !f.Present:
			fmt.Printf("function      %s: not in this binary\n", f.Name)
		case b.DebugInfo == v1alpha1.DebugInfoDWARF:
			fmt.Printf("function      %s%s, line %d, at %#x, %d bytes\n", f.Name, signature(f), f.Line, f.Address, f.Size)
		default:
			fmt.Printf("function      %s at %#x, %d bytes\n", f.Name, f.Address, f.Size)
		}
	}
	for _, t := range spec.Types {
		fmt.Printf("type          %s: %s, %d bytes%s\n", t.Name, t.Kind, t.Size, layout(t))
	}
	for _, c := range spec.Constants {
		fmt.Printf("constant      %s %s = %d\n", c.Name, c.Type, c.Value)
	}
	facts := gofacts.FromProfile(spec)
	for _, l := range lookups {
		fmt.Printf("resolve       %s in %s: %s\n", l[1], l[0], describeName(facts, spec.Architecture, l[0], l[1]))
	}

	if *expect == "" {
		return 0
	}
	err = p.Verify(img, v1alpha1.Digest(*expect))
	switch {
	case err == nil:
		fmt.Printf("build for %s: fits\n", *expect)
		return 0
	case errors.Is(err, profile.ErrBinaryChanged), errors.Is(err, profile.ErrProcessChanged):
		fmt.Printf("build for %s: stale, %v\n", *expect, err)
		return 3
	default:
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
}

// signature prints a function's parameters and results as Go writes them.
func signature(f v1alpha1.FunctionFacts) string {
	vars := func(vs []v1alpha1.VariableFacts) string {
		var out []string
		for _, v := range vs {
			out = append(out, strings.TrimSpace(v.Name+" "+v.Type))
		}
		return strings.Join(out, ", ")
	}
	sig := "(" + vars(f.Params) + ")"
	switch len(f.Results) {
	case 0:
	case 1:
		sig += " " + vars(f.Results)
	default:
		sig += " (" + vars(f.Results) + ")"
	}
	return sig
}

// layout prints a type's element and fields.
func layout(t v1alpha1.TypeFacts) string {
	var parts []string
	if t.Elem != "" {
		parts = append(parts, "of "+t.Elem)
	}
	for _, f := range t.Fields {
		parts = append(parts, fmt.Sprintf("%s %s at %d", f.Name, f.Type, f.Offset))
	}
	if len(parts) == 0 {
		return ""
	}
	return ": " + strings.Join(parts, ", ")
}

// describeName resolves a name the way a rule does: a parameter, a part of
// one (name.len) or a field reached from one (s.Role), in the registers Go's
// ABI puts them in (L3); else a constant of the function's package.
func describeName(facts *gofacts.Facts, arch v1alpha1.Architecture, function, name string) string {
	path := strings.Split(name, ".")
	var regs *goabi.Assignment
	if fn, err := facts.Function(function); err == nil {
		if abi, err := goabi.ForArch(arch); err == nil {
			regs, _ = goabi.Assign(abi, facts, fn)
		}
	}
	loc, err := facts.Resolve(function, path)
	if err == nil {
		what := fmt.Sprintf("%s (%s, %d bytes)", loc.Type, loc.Kind, loc.Size)
		if regs == nil {
			return fmt.Sprintf("parameter %d, registers unknown: %s", loc.Param, what)
		}
		v := regs.Params[loc.Param]
		if loc.Part != "" {
			v.Pieces = slices.DeleteFunc(slices.Clone(v.Pieces), func(p goabi.Piece) bool {
				return p.Path != loc.Part && !strings.HasPrefix(p.Path, loc.Part+".")
			})
		}
		switch {
		case v.OnStack:
			return fmt.Sprintf("parameter %d, passed on the stack, which rules cannot read: %s", loc.Param, what)
		case loc.IsField():
			where := fmt.Sprintf("parameter %d, %s", loc.Param, pieceList(v.Pieces))
			for _, off := range loc.Offsets {
				where += fmt.Sprintf(", then memory at +%d", off)
			}
			return where + ": " + what
		}
		return fmt.Sprintf("parameter %d, %s: %s", loc.Param, pieceList(v.Pieces), what)
	}
	if regs != nil {
		if p, perr := regs.Locate(name); perr == nil {
			return fmt.Sprintf("%s: %s, %d bytes", pieceList([]goabi.Piece{p}), p.Kind, p.Size)
		}
	}
	if len(path) == 1 || strings.Contains(name, "/") {
		if c, cerr := facts.Constant(function, name); cerr == nil {
			return fmt.Sprintf("constant %s %s = %d", c.Name, c.Type, c.Value)
		}
	}
	return "does not resolve: " + err.Error()
}

// pieceList names the registers pieces are in: "Go register 2 (R2)", or
// "ptr in Go register 1 (R1), len in Go register 2 (R2)".
func pieceList(ps []goabi.Piece) string {
	var out []string
	for _, p := range ps {
		reg := fmt.Sprintf("Go register %d (%s)", p.Index, p.Register)
		if p.Class == goabi.Float {
			reg = fmt.Sprintf("Go float register %d (%s)", p.Index, p.Register)
		}
		if len(ps) > 1 && p.Path != "" {
			reg = p.Path + " in " + reg
		}
		out = append(out, reg)
	}
	if len(out) == 0 {
		return "no register (zero-sized)"
	}
	return strings.Join(out, ", ")
}

// splitList splits a comma-separated flag value, dropping empty items.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

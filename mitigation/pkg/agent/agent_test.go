package agent

import (
	"bytes"
	"context"
	"debug/elf"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/engine"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
	"github.com/odigos-io/odigos/mitigation/pkg/profile"
)

// fixture is the profile package's test program, built for linux/arm64.
var fixture string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "agent-fixture")
	if err != nil {
		panic(err)
	}
	fixture = filepath.Join(dir, "app")
	cmd := exec.Command("go", "build", "-trimpath", "-o", fixture, "../profile/testdata/fixture")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build fixture: %v\n%s", err, out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func mitigation(name, path string, functions ...string) v1alpha1.Mitigation {
	m := v1alpha1.Mitigation{}
	m.Name, m.UID = name, types.UID("uid-"+name)
	m.Spec.Match = []v1alpha1.Classifier{{BinaryPath: path}}
	for i, f := range functions {
		m.Spec.Rules = append(m.Spec.Rules, v1alpha1.Rule{ID: int64(i + 1), Name: fmt.Sprintf("r%d", i), Function: f})
	}
	return m
}

// describe is the profile the agent publishes for owners when a process
// runs the fixture.
func describe(t *testing.T, owners ...v1alpha1.Mitigation) *v1alpha1.BinaryProfileSpec {
	t.Helper()
	proc := t.TempDir()
	runFake(t, proc, 40, fixture)
	img, err := discovery.ReadImage(proc, 40)
	if err != nil {
		t.Fatal(err)
	}
	spec, _, err := profile.NewProfiler(proc).Describe(img, Request(owners))
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestDesiredHoldsOnlyWhatTheRulesName(t *testing.T) {
	spec := describe(t,
		mitigation("a", "/app", "main.target", "main.notThere"),
		mitigation("b", "/app", "main.target", "main.main"),
	)
	bp, dropped := Desired(spec)
	var got []string
	for _, f := range bp.Spec.Functions {
		got = append(got, fmt.Sprintf("%s:%v%v", f.Name, f.Present, f.Params))
	}
	if want := []string{"main.main:true[]", "main.notThere:false[]", "main.target:true[{n int int}]"}; !slices.Equal(got, want) || dropped != 0 {
		t.Errorf("functions %v (dropped %d), want %v", got, dropped, want)
	}
	name, _ := v1alpha1.BinaryProfileName(spec.Digest)
	if bp.Name != name || bp.Spec.Architecture != v1alpha1.ArchARM64 || bp.Spec.BuildID == "" || bp.Spec.GoVersion == "" ||
		bp.Spec.DebugInfo != v1alpha1.DebugInfoDWARF || len(bp.Spec.Types) != 1 {
		t.Errorf("profile %s: %+v", bp.Name, bp.Spec)
	}
}

func TestDesiredStopsAtTheCap(t *testing.T) {
	var fns []string
	for i := range v1alpha1.MaxProfileFunctions + 44 {
		fns = append(fns, fmt.Sprintf("main.f%03d", i))
	}
	bp, dropped := Desired(describe(t, mitigation("a", "/app", fns...)))
	if len(bp.Spec.Functions) != v1alpha1.MaxProfileFunctions || dropped != 44 {
		t.Errorf("%d functions, %d dropped", len(bp.Spec.Functions), dropped)
	}
}

func TestPrintPublisherMergesLikeTheCluster(t *testing.T) {
	a := mitigation("a", "/app", "main.target")
	c := mitigation("c", "/app", "main.main")
	var out bytes.Buffer
	p := NewPrintPublisher(&out)
	ctx := context.Background()
	bpA, _ := Desired(describe(t, a))
	bpC, _ := Desired(describe(t, c))
	for _, step := range []struct {
		bp     *v1alpha1.BinaryProfile
		owners []v1alpha1.Mitigation
	}{{bpA, []v1alpha1.Mitigation{a}}, {bpA, []v1alpha1.Mitigation{a}}, {bpC, []v1alpha1.Mitigation{c}}} {
		if err := p.Publish(ctx, step.bp, step.owners); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("printed %d lines, want 2:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[1], "functions=main.main@0x") || !strings.Contains(lines[1], ",main.target@0x") || !strings.HasSuffix(lines[1], "owners=a,c") {
		t.Errorf("merged profile: %s", lines[1])
	}
}

// recorder is a Publisher that keeps what it is given.
type recorder struct {
	mu       sync.Mutex
	profiles map[string][]string // profile name -> owners per publish
}

func (r *recorder) Publish(_ context.Context, bp *v1alpha1.BinaryProfile, owners []v1alpha1.Mitigation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for _, o := range owners {
		names = append(names, o.Name)
	}
	r.profiles[bp.Name] = append(r.profiles[bp.Name], strings.Join(names, ","))
	return nil
}

func (r *recorder) snapshot() map[string][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string][]string{}
	for k, v := range r.profiles {
		out[k] = slices.Clone(v)
	}
	return out
}

// runFake makes a process in a fake proc filesystem that runs exe.
func runFake(t *testing.T, proc string, pid int, exe string) {
	t.Helper()
	dir := filepath.Join(proc, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := fmt.Sprintf("%d (app) S%s %d 0\n", pid, strings.Repeat(" 0", 18), 1000+pid)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"exe": exe, "root": "/"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTwoProcessesOfOneBinaryGiveOneProfile(t *testing.T) {
	proc := t.TempDir()
	runFake(t, proc, 10, fixture)
	runFake(t, proc, 11, fixture)
	rec := &recorder{profiles: map[string][]string{}}
	var out bytes.Buffer
	a := New(Options{
		Discovery: discovery.Options{ProcRoot: proc, ReconcileInterval: time.Hour, Logger: quiet},
		Publisher: rec,
		Out:       &out,
		Logger:    quiet,
	}, []v1alpha1.Mitigation{mitigation("demo", fixture, "main.target")})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, func() bool { return len(rec.snapshot()) == 1 && len(rec.snapshot()[firstKey(rec.snapshot())]) == 2 })
	if a.Profiler().Reads() != 1 {
		t.Errorf("read the binary %d times, want once", a.Profiler().Reads())
	}

	// A new Mitigation on the same binary: the profile gets it as an owner.
	a.SetMitigations([]v1alpha1.Mitigation{
		mitigation("demo", fixture, "main.target"),
		mitigation("extra", fixture, "main.main"),
	})
	waitFor(t, func() bool {
		for _, owners := range rec.snapshot() {
			return slices.Contains(owners, "demo,extra")
		}
		return false
	})
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
	if got := strings.Count(out.String(), "matched pid="); got != 2 {
		t.Errorf("printed %d matched events, want 2:\n%s", got, out.String())
	}
}

func firstKey(m map[string][]string) string {
	for k := range m {
		return k
	}
	return ""
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for range 500 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met within 5s")
}

// The enforcer compiles a Mitigation's rules against the facts the profiler
// read from the process's binary build.
func TestCompileAgainstTheProfile(t *testing.T) {
	dir := filepath.Join("..", "..", "build", "legos")
	if objs, _ := filepath.Glob(filepath.Join(dir, "*.o")); len(objs) == 0 {
		t.Skip("no lego objects in build/legos: run make legos (./dev.sh unit does)")
	}
	lib, err := engine.LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	proc := t.TempDir()
	runFake(t, proc, 40, fixture)
	img, err := discovery.ReadImage(proc, 40)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnforcer(lib, profile.NewProfiler(proc), proc, quiet)

	m := mitigation("clamp", "/app", "main.target")
	m.Spec.Rules[0].When = "n > 3"
	m.Spec.Rules[0].Then = v1alpha1.Action{Set: map[string]v1alpha1.SetValue{"n": {Raw: []byte("0")}}}
	facts, arch, err := e.facts(discovery.Process{Image: img}, m)
	if err != nil {
		t.Fatal(err)
	}
	em, err := compile(lib, &m, facts, arch, nil)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, s := range em.Rules[0].Steps {
		calls = append(calls, s.Call)
	}
	if em.Rules[0].Attach.Symbol != "main.target" || !slices.Contains(calls, "lego_arg_get_0") || !slices.Contains(calls, "lego_arg_set_wasp_0") {
		t.Errorf("rule on %s with calls %v, want n read from and written to register 0 of main.target", em.Rules[0].Attach.Symbol, calls)
	}

	// A name the function does not have refuses the Mitigation, saying where.
	m.Spec.Rules[0].When = "count > 3"
	if _, err := compile(lib, &m, facts, arch, nil); err == nil || !strings.Contains(err.Error(), "clamp/r0: when") || !strings.Contains(err.Error(), "count") {
		t.Errorf("got %v, want a problem in clamp/r0's when naming count", err)
	}
}

// With -lacks bpf_probe_write_user,ctx_write the agent writes user memory
// through WASP too: a field write compiles to the WASP lego. A register write
// goes through WASP with or without -lacks; ctx_write in it has no effect.
func TestCompileWaspOnly(t *testing.T) {
	dir := filepath.Join("..", "..", "build", "legos")
	if objs, _ := filepath.Glob(filepath.Join(dir, "*.o")); len(objs) == 0 {
		t.Skip("no lego objects in build/legos: run make legos (./dev.sh unit does)")
	}
	lib, err := engine.LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	proc := t.TempDir()
	runFake(t, proc, 41, fixture)
	img, err := discovery.ReadImage(proc, 41)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnforcer(lib, profile.NewProfiler(proc), proc, quiet)
	if e.wasp == nil {
		t.Fatal("the enforcer has no WASP maps provider")
	}
	lacks := []string{"bpf_probe_write_user", "ctx_write"}

	field := mitigation("field", "/app", "main.touch")
	field.Spec.Rules[0].When = "h.n > 3"
	field.Spec.Rules[0].Then = v1alpha1.Action{Set: map[string]v1alpha1.SetValue{"h.n": {Raw: []byte("0")}}}
	facts, arch, err := e.facts(discovery.Process{Image: img}, field)
	if err != nil {
		t.Fatal(err)
	}
	em, err := compile(lib, &field, facts, arch, lacks)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, s := range em.Rules[0].Steps {
		calls = append(calls, s.Call)
	}
	if !slices.Contains(calls, "lego_mem_write_wasp_u64") || slices.Contains(calls, "lego_mem_write_u64") {
		t.Errorf("calls %v, want the field written through WASP (lego_mem_write_wasp_u64) and never with bpf_probe_write_user", calls)
	}
	programs, err := lib.CompileAll([]*engine.Mitigation{em}, engine.ModeEnforce)
	if err != nil {
		t.Fatal(err)
	}
	if !engine.UsesWasp(programs) {
		t.Error("the enforce program does not use the WASP maps")
	}

	reg := mitigation("register", "/app", "main.target")
	reg.Spec.Rules[0].When = "n > 3"
	reg.Spec.Rules[0].Then = v1alpha1.Action{Set: map[string]v1alpha1.SetValue{"n": {Raw: []byte("0")}}}
	facts, arch, err = e.facts(discovery.Process{Image: img}, reg)
	if err != nil {
		t.Fatal(err)
	}
	em, err = compile(lib, &reg, facts, arch, lacks)
	if err != nil {
		t.Fatal(err)
	}
	calls = nil
	for _, s := range em.Rules[0].Steps {
		calls = append(calls, s.Call)
	}
	if !slices.Contains(calls, "lego_arg_set_wasp_0") {
		t.Errorf("calls %v, want the register written through WASP (lego_arg_set_wasp_0)", calls)
	}
}

// Rules that name a generic function, a closure, a field several pointers
// away and an error a skip returns compile against what Request asks for. A
// rule WASP would lose is refused on its own.
func TestCompileWhatRequestAsksFor(t *testing.T) {
	dir := filepath.Join("..", "..", "build", "legos")
	if objs, _ := filepath.Glob(filepath.Join(dir, "*.o")); len(objs) == 0 {
		t.Skip("no lego objects in build/legos: run make legos")
	}
	lib, err := engine.LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	proc := t.TempDir()
	runFake(t, proc, 42, fixture)
	img, err := discovery.ReadImage(proc, 42)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnforcer(lib, profile.NewProfiler(proc), proc, quiet)

	m := mitigation("copies", "/app", "main.limit[...]", "main.handler", "main.deep")
	zero := map[string]v1alpha1.SetValue{"n": {Raw: []byte("0")}}
	m.Spec.Rules[0].Then = v1alpha1.Action{Set: map[string]v1alpha1.SetValue{"max": {Raw: []byte("0")}}}
	m.Spec.Rules[1].Closure = 15
	m.Spec.Rules[1].Then = v1alpha1.Action{Set: zero}
	m.Spec.Rules[2].When = "o.a.b.c.v > 3"
	m.Spec.Rules[2].Then = v1alpha1.Action{Skip: &v1alpha1.SkipAction{Return: &v1alpha1.Value{Raw: []byte(`"main.errRefused"`)}}}
	leaf := mitigation("leaf", "/app", "main.smallFrame")
	leaf.Spec.Rules[0].Then = v1alpha1.Action{Set: zero}

	facts, arch, err := e.facts(discovery.Process{Image: img}, m)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := elf.Open(fixture)
	if err != nil {
		t.Fatal(err)
	}
	defer exe.Close()
	em, err := compile(lib, &m, facts, arch, nil)
	if err != nil {
		t.Fatal(err)
	}
	var symbols []string
	for _, r := range em.Rules {
		symbols = append(symbols, r.Attach.Symbol)
	}
	if want := []string{"main.limit[go.shape.int]", "main.limit[go.shape.string]", "main.handler.func1", "main.deep"}; !slices.Equal(symbols, want) {
		t.Errorf("rules on %v, want %v", symbols, want)
	}
	if err := checkWaspEntries(exe, compileAll(t, lib, em, engine.ModeEnforce)); err != nil {
		t.Errorf("refused: %v", err)
	}

	if facts, arch, err = e.facts(discovery.Process{Image: img}, leaf); err != nil {
		t.Fatal(err)
	}
	em, err = compile(lib, &leaf, facts, arch, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkWaspEntries(exe, compileAll(t, lib, em, engine.ModeEnforce)); err == nil || !strings.Contains(err.Error(), "no stack check") {
		t.Errorf("got %v, want main.smallFrame refused", err)
	}
	if err := checkWaspEntries(exe, compileAll(t, lib, em, engine.ModeAudit)); err != nil {
		t.Errorf("refused in audit mode, which writes nothing: %v", err)
	}
}

func compileAll(t *testing.T, lib *engine.Library, m *engine.Mitigation, mode engine.Mode) [][]*engine.Program {
	t.Helper()
	programs, err := lib.CompileAll([]*engine.Mitigation{m}, mode)
	if err != nil {
		t.Fatal(err)
	}
	return programs
}

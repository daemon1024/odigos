package profile

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
)

// fixtures are testdata/fixture built for Linux, once per test run.
var fixtures = map[string]string{}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "profile-fixtures")
	if err != nil {
		panic(err)
	}
	builds := []struct{ name, arch, ldflags string }{
		{"amd64", "amd64", ""},
		{"arm64", "arm64", ""},
		{"arm64-stripped", "arm64", "-s -w"},
	}
	for _, b := range builds {
		out := filepath.Join(dir, b.name)
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags="+b.ldflags, "-o", out, "./testdata/fixture")
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+b.arch, "CGO_ENABLED=0")
		if msg, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("build fixture %s: %v\n%s", b.name, err, msg))
		}
		fixtures[b.name] = out
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func readFile(t *testing.T, path string) *Binary {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := Read(f)
	if err != nil {
		t.Fatalf("Read(%s): %v", path, err)
	}
	return b
}

func goTool(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func fileDigest(t *testing.T, path string) v1alpha1.Digest {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return v1alpha1.Digest("sha256:" + hex.EncodeToString(sum[:]))
}

func TestReadGoBinaries(t *testing.T) {
	goVersion := goTool(t, "env", "GOVERSION")
	for _, arch := range []v1alpha1.Architecture{v1alpha1.ArchAMD64, v1alpha1.ArchARM64} {
		t.Run(string(arch), func(t *testing.T) {
			path := fixtures[string(arch)]
			b := readFile(t, path)
			if b.Architecture != arch {
				t.Errorf("architecture = %s", b.Architecture)
			}
			if want := fileDigest(t, path); b.Digest != want {
				t.Errorf("digest = %s, want %s", b.Digest, want)
			}
			if want := goTool(t, "tool", "buildid", path); b.GoBuildID != want || b.BuildID() != want {
				t.Errorf("build ID = %q, want %q (go tool buildid)", b.GoBuildID, want)
			}
			if b.GoVersion != goVersion {
				t.Errorf("Go version = %q, want %q", b.GoVersion, goVersion)
			}
			if b.Symbols != "symtab" || b.Functions() < 100 {
				t.Errorf("symbols from %s, %d functions", b.Symbols, b.Functions())
			}
			facts := b.Facts([]string{"main.target", "main.notThere", "main.target"})
			if len(facts) != 2 || facts[0].Name != "main.notThere" || facts[0].Present ||
				facts[1].Name != "main.target" || !facts[1].Present || facts[1].Address == 0 || facts[1].Size == 0 {
				t.Errorf("facts = %+v", facts)
			}
		})
	}
}

// A stripped Go binary has no symbol table, but the runtime's pclntab still
// names every function, at the same addresses.
func TestStrippedBinaryUsesPclntab(t *testing.T) {
	full := readFile(t, fixtures["arm64"]).Facts([]string{"main.target"})[0]
	b := readFile(t, fixtures["arm64-stripped"])
	if b.Symbols != "pclntab" {
		t.Fatalf("symbols from %s, want pclntab", b.Symbols)
	}
	got := b.Facts([]string{"main.target"})[0]
	if !got.Present || got.Address != full.Address || got.Size != full.Size {
		t.Errorf("stripped main.target = %+v, unstripped %+v", got, full)
	}
}

func TestUnsupportedExecutables(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "script")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fixtures["amd64"])
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint16(data[18:], 3) // e_machine = EM_386
	other := filepath.Join(dir, "i386")
	if err := os.WriteFile(other, data, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{script, other} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Read(f)
		f.Close()
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("Read(%s) = %v, want ErrUnsupported", filepath.Base(path), err)
		}
	}
}

func TestParseNotes(t *testing.T) {
	// One GNU build-ID note: name "GNU\0", type 3, four bytes of ID.
	data := []byte{4, 0, 0, 0, 4, 0, 0, 0, 3, 0, 0, 0, 'G', 'N', 'U', 0, 0xde, 0xad, 0xbe, 0xef}
	ns := parseNotes(data, binary.LittleEndian)
	if len(ns) != 1 || ns[0].name != "GNU" || ns[0].typ != 3 || hex.EncodeToString(ns[0].desc) != "deadbeef" {
		t.Errorf("notes = %+v", ns)
	}
	if ns := parseNotes(data[:15], binary.LittleEndian); len(ns) != 0 {
		t.Errorf("a truncated note decoded as %+v", ns)
	}
}

// fakeProc is a proc filesystem whose processes run real files.
type fakeProc struct {
	t    *testing.T
	root string
}

func newFakeProc(t *testing.T) *fakeProc {
	return &fakeProc{t: t, root: t.TempDir()}
}

func (f *fakeProc) run(pid int, start uint64, exe string) discovery.Image {
	f.t.Helper()
	dir := filepath.Join(f.root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	stat := fmt.Sprintf("%d (p) S%s %d 0 0\n", pid, strings.Repeat(" 0", 18), start)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		f.t.Fatal(err)
	}
	for name, target := range map[string]string{"exe": exe, "root": "/"} {
		_ = os.Remove(filepath.Join(dir, name))
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			f.t.Fatal(err)
		}
	}
	img, err := discovery.ReadImage(f.root, pid)
	if err != nil {
		f.t.Fatal(err)
	}
	return img
}

func copyFile(t *testing.T, from, to string, extra ...byte) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, append(data, extra...), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestOneReadPerBinary(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "app")
	copyFile(t, fixtures["arm64"], app)
	again := filepath.Join(dir, "app-copy") // the same contents, another file
	copyFile(t, fixtures["arm64"], again)

	proc := newFakeProc(t)
	p := NewProfiler(proc.root)
	b10, err := p.Profile(proc.run(10, 100, app))
	if err != nil {
		t.Fatal(err)
	}
	b11, err := p.Profile(proc.run(11, 110, app))
	if err != nil {
		t.Fatal(err)
	}
	if b10 != b11 || p.Reads() != 1 {
		t.Errorf("two processes of one file: %d reads, same result %v", p.Reads(), b10 == b11)
	}
	b12, err := p.Profile(proc.run(12, 120, again))
	if err != nil {
		t.Fatal(err)
	}
	n10, _ := v1alpha1.BinaryProfileName(b10.Digest)
	n12, _ := v1alpha1.BinaryProfileName(b12.Digest)
	if p.Reads() != 2 || n10 != n12 {
		t.Errorf("a copy of the binary: %d reads, profiles %s and %s; want 2 reads, one profile", p.Reads(), n10, n12)
	}
}

func TestReplacedBinaryBlocksTheStaleBuild(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "app")
	copyFile(t, fixtures["arm64"], app)
	proc := newFakeProc(t)
	p := NewProfiler(proc.root)

	oldImg := proc.run(20, 200, app)
	old, err := p.Profile(oldImg)
	if err != nil {
		t.Fatal(err)
	}

	// Replace the binary on disk the way a deploy does: a new file renamed
	// over the old path. The running process keeps the old file, which the
	// kernel now shows as deleted.
	if err := os.Rename(app, app+" (deleted)"); err != nil {
		t.Fatal(err)
	}
	oldImg = proc.run(20, 200, app+" (deleted)")
	copyFile(t, fixtures["arm64"], app+".new", '\n')
	if err := os.Rename(app+".new", app); err != nil {
		t.Fatal(err)
	}
	newImg := proc.run(21, 210, app)
	fresh, err := p.Profile(newImg)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Digest == old.Digest {
		t.Fatal("the replaced binary has the old digest")
	}

	if err := p.Verify(oldImg, old.Digest); err != nil {
		t.Errorf("the old process with the old build: %v", err)
	}
	if err := p.Verify(newImg, old.Digest); !errors.Is(err, ErrBinaryChanged) {
		t.Errorf("a new process with the old build: %v, want ErrBinaryChanged", err)
	}
	if err := p.Verify(newImg, fresh.Digest); err != nil {
		t.Errorf("a new process with a new build: %v", err)
	}

	// The process changes between matching and attaching.
	proc.run(21, 299, app) // PID reused
	if err := p.Verify(newImg, fresh.Digest); !errors.Is(err, ErrProcessChanged) {
		t.Errorf("a reused PID: %v, want ErrProcessChanged", err)
	}
	if err := os.RemoveAll(filepath.Join(proc.root, "20")); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(oldImg, old.Digest); !errors.Is(err, ErrProcessChanged) {
		t.Errorf("an exited process: %v, want ErrProcessChanged", err)
	}
}

func TestDescribeAddsDWARFFacts(t *testing.T) {
	proc := newFakeProc(t)
	p := NewProfiler(proc.root)
	spec, b, err := p.Describe(proc.run(30, 300, fixtures["arm64"]), Request{Functions: []string{"main.target", "main.notThere"}})
	if err != nil {
		t.Fatal(err)
	}
	if b.DebugInfo != v1alpha1.DebugInfoDWARF || spec.DebugInfo != v1alpha1.DebugInfoDWARF {
		t.Fatalf("debug info %s", spec.DebugInfo)
	}
	target := spec.Functions[1]
	if target.Name != "main.target" || fmt.Sprint(target.Params, target.Results) != "[{n int int}] [{ int int}]" || target.Line == 0 {
		t.Errorf("main.target: %+v", target)
	}
	if spec.Functions[0].Params != nil {
		t.Errorf("a missing function got a signature: %+v", spec.Functions[0])
	}
	if len(spec.Types) != 1 || spec.Types[0].Name != "int" || spec.Types[0].Size != 8 {
		t.Errorf("types: %+v", spec.Types)
	}

	// A stripped binary has its symbols from the pclntab, and no DWARF.
	spec, _, err = p.Describe(proc.run(31, 310, fixtures["arm64-stripped"]), Request{Functions: []string{"main.target"}})
	if err != nil {
		t.Fatal(err)
	}
	if spec.DebugInfo != v1alpha1.DebugInfoNone || !spec.Functions[0].Present || spec.Functions[0].Params != nil || spec.Types != nil {
		t.Errorf("stripped binary: %+v", spec)
	}
}

// A generic function is described as its instantiations, a closure by its
// line, and the types on a path and the variables a skip returns are there.
func TestDescribeRequest(t *testing.T) {
	proc := newFakeProc(t)
	p := NewProfiler(proc.root)
	img := proc.run(32, 320, fixtures["arm64"])
	functions := []string{"main.limit[...]", "main.handler#15", "main.deep"}
	plain, _, err := p.Describe(img, Request{Functions: functions})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range plain.Functions {
		if !f.Present || len(f.Params) == 0 {
			t.Errorf("%s: present %v, params %v", f.Name, f.Present, f.Params)
		}
		names = append(names, f.Name)
	}
	if want := []string{"main.deep", "main.handler.func1", "main.limit[go.shape.int]", "main.limit[go.shape.string]"}; !slices.Equal(names, want) {
		t.Errorf("functions %v, want %v", names, want)
	}
	if f := plain.Functions[1]; f.Enclosing != "main.handler" || f.Line != 15 {
		t.Errorf("the closure: %+v", f)
	}
	hasType := func(spec *v1alpha1.BinaryProfileSpec, name string) bool {
		return slices.ContainsFunc(spec.Types, func(t v1alpha1.TypeFacts) bool { return t.Name == name })
	}
	if hasType(plain, "main.last") || plain.Globals != nil {
		t.Errorf("without paths and globals: types %+v, globals %+v", plain.Types, plain.Globals)
	}

	entry := Request{Paths: []gofacts.Path{{Function: "main.deep", At: "entry", Names: []string{"o"}}}}
	atReturn := Request{Paths: []gofacts.Path{{Function: "main.deep", At: "return", Names: []string{"o"}}}}
	if entry.key() == atReturn.key() {
		t.Error("a name at entry and at return are the same request")
	}

	// The same functions with more asked about them is another request.
	full, _, err := p.Describe(img, Request{
		Functions: functions,
		Paths:     []gofacts.Path{{Function: "main.deep", Names: []string{"o", "a", "b", "c", "v"}}},
		Globals:   []string{"main.errRefused", "main.errMissing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !hasType(full, "main.last") {
		t.Errorf("no layout of main.last, at the end of the path: %+v", full.Types)
	}
	if g := full.Globals; len(g) != 2 || g[0].Present || !g[1].Present || g[1].Type != "error" || g[1].Address == 0 {
		t.Errorf("globals %+v", g)
	}

	// A binary without symbols and DWARF still answers for its plain functions.
	stripped, _, err := p.Describe(proc.run(33, 330, fixtures["arm64-stripped"]), Request{
		Functions: functions, Globals: []string{"main.errRefused"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if f := stripped.Functions[0]; f.Name != "main.deep" || !f.Present {
		t.Errorf("stripped: %+v", stripped.Functions)
	}
}

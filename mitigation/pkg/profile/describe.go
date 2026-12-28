package profile

import (
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
)

// maxDescribed bounds how many requests a binary keeps described: one per
// Mitigation that matches it, and the one for its published profile. They
// change only when Mitigations change.
const maxDescribed = 64

// Request is what rules need a profile to say about a binary.
type Request struct {
	// Functions are the functions rules attach to, as gofacts.Want names them:
	// a generic function (main.Max[...]) stands for its instantiations, and a
	// closure (main.handler#74) for its copies.
	Functions []string
	// Paths are the names rules read and write, from compiler.Paths: their
	// types are laid out however deep they are.
	Paths []gofacts.Path
	// Globals are the package-level variables skips return.
	Globals []string
}

// %#v, because a Path's String leaves out whether it is read at entry or return.
func (r Request) key() string { return fmt.Sprintf("%#v", r) }

// Describe returns what a BinaryProfile says about what req names in the
// binary img runs: the symbol facts, and from DWARF the functions' signatures,
// the layouts of the types they use and the constants of their packages. It
// reads the process's executable the first time a request is made, and keeps
// the result; a binary without DWARF gets the symbol facts and DebugInfo None.
func (p *Profiler) Describe(img discovery.Image, req Request) (*v1alpha1.BinaryProfileSpec, *Binary, error) {
	b, err := p.Profile(img)
	if err != nil {
		return nil, nil, err
	}
	key := req.key()
	b.mu.Lock()
	defer b.mu.Unlock()
	spec, ok := b.described[key]
	if !ok {
		if spec, err = p.describe(img, b, req); err != nil {
			return nil, nil, err
		}
		if b.described == nil || len(b.described) >= maxDescribed {
			b.described = map[string]*v1alpha1.BinaryProfileSpec{}
		}
		b.described[key] = spec
	}
	return spec.DeepCopy(), b, nil
}

func (p *Profiler) describe(img discovery.Image, b *Binary, req Request) (*v1alpha1.BinaryProfileSpec, error) {
	spec := &v1alpha1.BinaryProfileSpec{
		Digest:       b.Digest,
		Architecture: b.Architecture,
		BuildID:      b.BuildID(),
		GoVersion:    b.GoVersion,
		DebugInfo:    b.DebugInfo,
	}
	// gofacts reads .symtab only: a stripped binary's functions are the ones
	// b has from the pclntab, and nothing more is known about them.
	if b.Symbols != "symtab" {
		spec.Functions = b.Facts(req.Functions)
		if b.DebugInfo != v1alpha1.DebugInfoDWARF {
			return spec, nil
		}
	}

	f, ef, err := p.open(img, b)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if b.Symbols == "symtab" {
		if spec.Functions, err = gofacts.Functions(ef, slices.Compact(slices.Sorted(slices.Values(req.Functions)))); err != nil {
			return nil, fmt.Errorf("pid %d: %w", img.PID, err)
		}
	}
	var r *gofacts.Reader
	if b.DebugInfo == v1alpha1.DebugInfoDWARF {
		if r, err = gofacts.NewReader(ef); err != nil {
			return nil, fmt.Errorf("pid %d: %w", img.PID, err)
		}
		addrs := map[string]uint64{}
		for _, fn := range spec.Functions {
			if fn.Present {
				addrs[fn.Name] = uint64(fn.Address)
			}
		}
		d, err := r.Describe(addrs, req.Paths...)
		if err != nil {
			return nil, fmt.Errorf("pid %d: %w", img.PID, err)
		}
		d.Apply(spec)
	}
	if b.Symbols == "symtab" {
		if spec.Globals, err = gofacts.Globals(ef, r, req.Globals); err != nil {
			return nil, fmt.Errorf("pid %d: %w", img.PID, err)
		}
	}
	return spec, nil
}

// open opens the executable img runs, when it still is the one b was read
// from. The caller closes the file.
func (p *Profiler) open(img discovery.Image, b *Binary) (*os.File, *elf.File, error) {
	f, err := os.Open(filepath.Join(p.procRoot, strconv.Itoa(img.PID), "exe"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return nil, nil, fmt.Errorf("%w: pid %d exited", ErrProcessChanged, img.PID)
		}
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if keyOf(fi) != b.key {
		f.Close()
		return nil, nil, fmt.Errorf("%w: pid %d runs another executable now", ErrProcessChanged, img.PID)
	}
	ef, err := elf.NewFile(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, ef, nil
}

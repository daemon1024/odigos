// Package profile reads the facts about a binary build that the controller
// builds against (K3): its content digest, build ID, architecture, Go
// version and function symbols. It reads each executable once, through
// /proc/<pid>/exe, and checks again just before attaching that a process
// still runs the executable a build was made for.
package profile

import (
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"debug/gosym"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
)

// ErrUnsupported means the executable is not one a Mitigation can target:
// not ELF, or built for another architecture.
var ErrUnsupported = errors.New("unsupported executable")

// Binary is what one executable says about itself. Every process running
// the same file, or a copy of it, gets the same facts.
type Binary struct {
	Digest       v1alpha1.Digest
	Architecture v1alpha1.Architecture
	// GoBuildID is the build ID the Go linker writes; GNUBuildID the one a
	// C linker writes, in hex. Either may be empty.
	GoBuildID  string
	GNUBuildID string
	// GoVersion is the Go release that built it, empty for a binary that is
	// not Go.
	GoVersion string
	// BuildInfo is what the Go linker recorded about the build, the modules
	// in it among them; nil for a binary without it.
	BuildInfo *debug.BuildInfo
	// Symbols says where the function table came from: "symtab", "pclntab"
	// for a stripped Go binary, or "none".
	Symbols string
	// DebugInfo says whether the binary carries DWARF, which signatures,
	// layouts and constants come from (Profiler.Describe).
	DebugInfo v1alpha1.DebugInfo

	funcs map[string]function

	mu        sync.Mutex
	key       fileKey                                // the file it was read from
	described map[string]*v1alpha1.BinaryProfileSpec // by Request.key
	unseen    map[string][]string                    // Unseen's results
}

type function struct{ addr, size uint64 }

// BuildID is the Go build ID, or the GNU build ID when there is no Go one.
func (b *Binary) BuildID() string {
	if b.GoBuildID != "" {
		return b.GoBuildID
	}
	return b.GNUBuildID
}

// Functions is the number of functions the binary names.
func (b *Binary) Functions() int { return len(b.funcs) }

// Facts describes the named functions, sorted by name, each once. A name the
// binary does not have (inlined, stripped, or another version) is there with
// Present false.
func (b *Binary) Facts(names []string) []v1alpha1.FunctionFacts {
	names = slices.Clone(names)
	slices.Sort(names)
	names = slices.Compact(names)
	facts := make([]v1alpha1.FunctionFacts, 0, len(names))
	for _, n := range names {
		f, ok := b.funcs[n]
		ff := v1alpha1.FunctionFacts{Name: n, Present: ok}
		if ok {
			ff.Address, ff.Size = int64(f.addr), int64(f.size)
		}
		facts = append(facts, ff)
	}
	return facts
}

// Read reads the facts about the executable in r: all of it for the digest,
// its ELF headers for the rest.
func Read(r io.ReaderAt) (*Binary, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(r, 0, math.MaxInt64)); err != nil {
		return nil, fmt.Errorf("read executable: %w", err)
	}
	b := &Binary{Digest: v1alpha1.Digest("sha256:" + hex.EncodeToString(h.Sum(nil)))}

	f, err := elf.NewFile(r)
	if err != nil {
		return nil, fmt.Errorf("%w: not ELF: %v", ErrUnsupported, err)
	}
	defer f.Close()
	switch f.Machine {
	case elf.EM_X86_64:
		b.Architecture = v1alpha1.ArchAMD64
	case elf.EM_AARCH64:
		b.Architecture = v1alpha1.ArchARM64
	default:
		return nil, fmt.Errorf("%w: architecture %s", ErrUnsupported, f.Machine)
	}

	for _, n := range notes(f, ".note.go.buildid") {
		if n.name == "Go" && n.typ == 4 {
			b.GoBuildID = string(n.desc)
		}
	}
	for _, n := range notes(f, ".note.gnu.build-id") {
		if n.name == "GNU" && n.typ == 3 {
			b.GNUBuildID = hex.EncodeToString(n.desc)
		}
	}
	if bi, err := buildinfo.Read(r); err == nil {
		b.GoVersion, b.BuildInfo = bi.GoVersion, bi
	}
	b.DebugInfo = v1alpha1.DebugInfoNone
	if gofacts.HasDebugInfo(f) {
		b.DebugInfo = v1alpha1.DebugInfoDWARF
	}
	b.funcs, b.Symbols, err = functions(f)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// functions reads the function table from .symtab, or, in a stripped Go
// binary, from the pclntab the Go runtime keeps for stack traces.
func functions(f *elf.File) (map[string]function, string, error) {
	funcs := map[string]function{}
	if syms, err := f.Symbols(); err == nil {
		for _, s := range syms {
			if elf.ST_TYPE(s.Info) != elf.STT_FUNC || s.Value == 0 || s.Name == "" {
				continue
			}
			if _, dup := funcs[s.Name]; !dup {
				funcs[s.Name] = function{s.Value, s.Size}
			}
		}
		if len(funcs) > 0 {
			return funcs, "symtab", nil
		}
	}
	pcln := f.Section(".gopclntab")
	if pcln == nil {
		pcln = f.Section(".data.rel.ro.gopclntab") // a position-independent Go binary
	}
	text := f.Section(".text")
	if pcln == nil || text == nil {
		return funcs, "none", nil
	}
	data, err := pcln.Data()
	if err != nil {
		return nil, "", fmt.Errorf("read .gopclntab: %w", err)
	}
	tab, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		return nil, "", fmt.Errorf("decode .gopclntab: %w", err)
	}
	for _, fn := range tab.Funcs {
		if _, dup := funcs[fn.Name]; !dup {
			funcs[fn.Name] = function{fn.Entry, fn.End - fn.Entry}
		}
	}
	return funcs, "pclntab", nil
}

type note struct {
	name string
	typ  uint32
	desc []byte
}

// notes decodes the ELF notes in a section; a missing or malformed section
// gives none.
func notes(f *elf.File, section string) []note {
	s := f.Section(section)
	if s == nil {
		return nil
	}
	data, err := s.Data()
	if err != nil {
		return nil
	}
	return parseNotes(data, f.ByteOrder)
}

func parseNotes(data []byte, bo binary.ByteOrder) []note {
	align := func(n uint32) int { return int((n + 3) &^ 3) }
	var out []note
	for len(data) >= 12 {
		namesz, descsz, typ := bo.Uint32(data[0:]), bo.Uint32(data[4:]), bo.Uint32(data[8:])
		data = data[12:]
		if align(namesz)+align(descsz) > len(data) {
			break
		}
		name := strings.TrimRight(string(data[:namesz]), "\x00")
		desc := slices.Clone(data[align(namesz) : align(namesz)+int(descsz)])
		out = append(out, note{name, typ, desc})
		data = data[align(namesz)+align(descsz):]
	}
	return out
}

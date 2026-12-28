package profile

import (
	"debug/dwarf"
	"debug/elf"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/lego-ebpf/pkg/gofacts"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
)

// Unseen says which calls of the functions rules attach to run without
// firing a probe, in the binary img runs: Go copied the function's body into
// the caller (gofacts.InlinedCalls). It is empty when the rules see every
// call, and an error when that cannot be told. It reads the whole of the
// binary's DWARF the first time (0.6 s for a 72 MB binary), and keeps the
// result.
//
// Go leaves one case out of DWARF: a copy of which no instruction was left, or
// only ones shared with the caller's code. The function is still marked as
// inlined when the caller is in its own package, which counts as unseen here;
// from another package nothing tells.
func (p *Profiler) Unseen(img discovery.Image, rules []v1alpha1.Rule) ([]string, error) {
	b, err := p.Profile(img)
	if err != nil {
		return nil, err
	}
	if b.DebugInfo != v1alpha1.DebugInfoDWARF {
		return nil, errors.New("the binary has no debug info")
	}
	var wants []string
	for _, r := range rules {
		wants = append(wants, gofacts.Want(r.Function, int(r.Closure)))
	}
	key := fmt.Sprintf("%q", wants)
	b.mu.Lock()
	defer b.mu.Unlock()
	if out, ok := b.unseen[key]; ok {
		return out, nil
	}

	f, ef, err := p.open(img, b)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, inlined, err := copies(ef, rules)
	if err != nil {
		return nil, fmt.Errorf("pid %d: %w", img.PID, err)
	}
	in, err := gofacts.InlinedCalls(ef, names)
	if err != nil {
		return nil, fmt.Errorf("pid %d: %w", img.PID, err)
	}
	var out []string
	for _, n := range names {
		_, present := b.funcs[n]
		ws := in[n].Warnings(present)
		if len(ws) == 0 && inlined[n] {
			ws = []string{n + " is also inlined, the debug info does not say where: those calls do not fire its probe"}
		}
		out = append(out, ws...)
	}
	if b.unseen == nil || len(b.unseen) >= maxDescribed {
		b.unseen = map[string][]string{}
	}
	b.unseen[key] = out
	return out, nil
}

// copies names the functions whose inlined copies the rules miss: the
// function a rule names; every instantiation of a generic one, also those
// without code of their own, which no rule attaches to; and for a closure,
// itself and its enclosing function, whose inlined copies have a closure of
// their own under another name. inlined holds the functions DWARF marks as
// inlined anywhere.
func copies(exe *elf.File, rules []v1alpha1.Rule) (names []string, inlined map[string]bool, err error) {
	for _, r := range rules {
		if !gofacts.IsGeneric(r.Function) {
			names = append(names, r.Function)
		}
	}
	d, err := exe.DWARF()
	if err != nil {
		return nil, nil, fmt.Errorf("read DWARF: %w", err)
	}
	inlined = map[string]bool{}
	rd := d.Reader()
	for {
		e, err := rd.Next()
		if err != nil {
			return nil, nil, fmt.Errorf("read DWARF: %w", err)
		}
		if e == nil {
			break
		}
		if e.Tag == dwarf.TagCompileUnit {
			continue
		}
		if name, ok := e.Val(dwarf.AttrName).(string); ok && e.Tag == dwarf.TagSubprogram {
			if e.Val(dwarf.AttrInline) != nil {
				inlined[name] = true
			}
			line, _ := e.Val(dwarf.AttrDeclLine).(int64)
			if slices.ContainsFunc(rules, func(r v1alpha1.Rule) bool { return isCopy(r, name, line) }) {
				names = append(names, name)
			}
		}
		if e.Children {
			rd.SkipChildren()
		}
	}
	slices.Sort(names)
	return slices.Compact(names), inlined, nil
}

// isCopy reports whether the function name, declared on line, is an
// instantiation of the generic function r is on, or a copy of its closure.
func isCopy(r v1alpha1.Rule, name string, line int64) bool {
	generic := gofacts.IsGeneric(r.Function)
	if generic && gofacts.Instantiates(r.Function, name) {
		return true
	}
	literal := gofacts.ClosureLiteral(name)
	if r.Closure == 0 || literal == "" || line != int64(r.Closure) {
		return false
	}
	enclosing := strings.TrimSuffix(name, literal)
	return enclosing == r.Function || generic && gofacts.Instantiates(r.Function, enclosing)
}

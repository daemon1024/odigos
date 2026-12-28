package profile

import (
	"slices"
	"strings"
	"testing"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
)

func TestUnseen(t *testing.T) {
	proc := newFakeProc(t)
	images := map[string]discovery.Image{}
	for i, name := range []string{"amd64", "arm64", "arm64-stripped"} {
		images[name] = proc.run(60+i, 1, fixtures[name])
	}
	p := NewProfiler(proc.root)

	for _, c := range []struct {
		name string
		rule v1alpha1.Rule
		want []string // one part of each warning, none for full coverage
	}{
		{"not inlined", v1alpha1.Rule{Function: "main.target"}, nil},
		{"every instantiation has code", v1alpha1.Rule{Function: "main.limit[...]"}, nil},
		{"a closure with one copy", v1alpha1.Rule{Function: "main.handler", Closure: 15}, nil},
		{"also inlined", v1alpha1.Rule{Function: "main.partly"}, []string{"main.partly is also inlined at 1 call site(s), in main.callsInlined"}},
		{"inlined without a trace in the caller", v1alpha1.Rule{Function: "main.folded"}, []string{"main.folded is also inlined, the debug info does not say where"}},
		{"inlined everywhere", v1alpha1.Rule{Function: "main.everywhere"}, []string{"main.everywhere has no copy with code"}},
		{"instantiations inlined", v1alpha1.Rule{Function: "main.pick[...]"}, []string{"main.pick[go.shape.int] has no copy with code", "main.pick[go.shape.string] has no copy with code"}},
		{"a closure of an inlined function", v1alpha1.Rule{Function: "main.counter", Closure: 27}, []string{"main.counter is also inlined at 1 call site(s), in main.callsInlined"}},
		{"a value method", v1alpha1.Rule{Function: "main.value.get"}, []string{"main.value.get is copied into main.(*value).get"}},
	} {
		for _, arch := range []string{"amd64", "arm64"} {
			got, err := p.Unseen(images[arch], []v1alpha1.Rule{c.rule})
			if err != nil {
				t.Errorf("%s, %s: %v", c.name, arch, err)
				continue
			}
			if !slices.EqualFunc(got, c.want, strings.Contains) {
				t.Errorf("%s, %s: got %q, want %q", c.name, arch, got, c.want)
			}
		}
	}

	if _, err := p.Unseen(images["arm64-stripped"], []v1alpha1.Rule{{Function: "main.target"}}); err == nil {
		t.Error("a stripped binary: got no error")
	}
}

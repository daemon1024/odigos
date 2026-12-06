package traces

import (
	"maps"
	"slices"
	"strings"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/distros/distro"
)

func DistroSupportsCustomInstrumentations(d *distro.OtelDistro) bool {
	return d.Traces != nil && d.Traces.CustomInstrumentations != nil && d.Traces.CustomInstrumentations.Supported
}

// CalculateCustomInstrumentationsConfig collects the probes of the distro's
// language from all the rules. A probe that several rules name is listed once,
// and each list is sorted, so the config does not depend on the order the
// rules are listed in. It returns nil when no rule has custom instrumentations.
func CalculateCustomInstrumentationsConfig(d *distro.OtelDistro, irls *[]odigosv1.InstrumentationRule) *instrumentationrules.CustomInstrumentations {
	if !DistroSupportsCustomInstrumentations(d) {
		return nil
	}

	probes := newCustomProbeSets()
	found := false
	for _, irl := range *irls {
		incoming := irl.Spec.CustomInstrumentations.ToConfig()
		if incoming == nil {
			continue
		}
		found = true
		probes.add(incoming, d.Language)
	}
	if !found {
		return nil
	}
	return probes.config()
}

// customProbeSets holds each language's probes as a set.
type customProbeSets struct {
	golang map[instrumentationrules.GolangCustomProbe]struct{}
	java   map[instrumentationrules.JavaCustomProbe]struct{}
	cpp    map[instrumentationrules.CppCustomProbe]struct{}
	php    map[instrumentationrules.PhpCustomProbe]struct{}
	// A map key must be comparable, and PythonCustomProbe is not: its Captures
	// field is a slice. The other probe types have only string fields, so they
	// are their own keys. Python probes are keyed by pythonProbeKey, an all-string
	// copy of their identity, and the probe is kept as the value.
	python map[pythonProbeKey]instrumentationrules.PythonCustomProbe
}

func newCustomProbeSets() *customProbeSets {
	return &customProbeSets{
		golang: map[instrumentationrules.GolangCustomProbe]struct{}{},
		java:   map[instrumentationrules.JavaCustomProbe]struct{}{},
		cpp:    map[instrumentationrules.CppCustomProbe]struct{}{},
		php:    map[instrumentationrules.PhpCustomProbe]struct{}{},
		python: map[pythonProbeKey]instrumentationrules.PythonCustomProbe{},
	}
}

func (s *customProbeSets) add(incoming *instrumentationrules.CustomInstrumentations, lang common.ProgrammingLanguage) {
	switch lang {
	case common.GoProgrammingLanguage:
		addAll(s.golang, incoming.Golang)
	case common.JavaProgrammingLanguage:
		addAll(s.java, incoming.Java)
	case common.CPlusPlusProgrammingLanguage:
		addAll(s.cpp, incoming.Cpp)
	case common.PhpProgrammingLanguage:
		addAll(s.php, incoming.Php)
	case common.PythonProgrammingLanguage:
		for _, p := range incoming.Python {
			s.python[pythonKey(p)] = p
		}
	}
}

func (s *customProbeSets) config() *instrumentationrules.CustomInstrumentations {
	out := &instrumentationrules.CustomInstrumentations{
		Golang: sortedSet(s.golang, instrumentationrules.GolangCustomProbe.Compare),
		Java:   sortedSet(s.java, instrumentationrules.JavaCustomProbe.Compare),
		Cpp:    sortedSet(s.cpp, instrumentationrules.CppCustomProbe.Compare),
		Php:    sortedSet(s.php, instrumentationrules.PhpCustomProbe.Compare),
	}
	// Python's set keeps the probes as its values (see customProbeSets).
	if len(s.python) > 0 {
		out.Python = slices.SortedFunc(maps.Values(s.python), instrumentationrules.PythonCustomProbe.Compare)
	}
	return out
}

// pythonProbeKey identifies a Python probe with comparable fields, so it can be
// a map key where the probe cannot. The captures are encoded into one string:
// probes on the same function with different captures record different values,
// so they are different probes.
type pythonProbeKey struct {
	module, qualname, captures string
}

func pythonKey(p instrumentationrules.PythonCustomProbe) pythonProbeKey {
	captures := make([]string, 0, len(p.Captures))
	for _, c := range p.Captures {
		captures = append(captures, c.Path+"\x00"+string(c.Mode))
	}
	return pythonProbeKey{module: p.Module, qualname: p.Qualname, captures: strings.Join(captures, "\x01")}
}

func addAll[T comparable](set map[T]struct{}, probes []T) {
	for _, p := range probes {
		set[p] = struct{}{}
	}
}

// sortedSet returns the set's probes sorted by compare, or nil for none.
func sortedSet[T comparable](set map[T]struct{}, compare func(a, b T) int) []T {
	if len(set) == 0 {
		return nil
	}
	return slices.SortedFunc(maps.Keys(set), compare)
}

package rules

import (
	"slices"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
)

// InEffect reports whether the workload's agents run with r: a container's
// trace config, in the workload's InstrumentationConfig, carries r's run and
// round in its interrogation attributes and what r's kind adds. Each rule is
// checked on its own, so two rules of one round do not confirm each other.
func InEffect(ic *odigosv1.InstrumentationConfig, r *odigosv1.InstrumentationRule) bool {
	if ic == nil {
		return false
	}
	id, round := RunID(r), Round(r)
	for i := range ic.Spec.Containers {
		t := ic.Spec.Containers[i].Traces
		if t != nil && hasRound(t.AdditionalSpanAttributes, id, round) && kindInEffect(t, r) {
			return true
		}
	}
	return false
}

// hasRound reports whether the interrogation attributes list round for id,
// at the same index of the two lists.
func hasRound(attrs []agentsignalconfig.SpanAttribute, id string, round int) bool {
	var ids []string
	var rounds []int64
	for _, a := range attrs {
		switch a.Key {
		case semconv.InterrogationIDs:
			ids = a.StringArrayValue
		case semconv.InterrogationRounds:
			rounds = a.IntArrayValue
		}
	}
	for i, v := range ids {
		if v == id && i < len(rounds) && rounds[i] == int64(round) {
			return true
		}
	}
	return false
}

func kindInEffect(t *agentsignalconfig.AgentTracesConfig, r *odigosv1.InstrumentationRule) bool {
	s := r.Spec
	switch KindOf(r) {
	case KindCustomInstrumentation:
		if s.CustomInstrumentations == nil || t.CustomInstrumentations == nil {
			return false
		}
		for _, p := range s.CustomInstrumentations.Java {
			if !slices.Contains(t.CustomInstrumentations.Java, p.JavaCustomProbe) {
				return false
			}
		}
		return true
	case KindKernelSpans:
		want, have := s.KernelTraces, t.KernelTraces
		return want != nil && have != nil &&
			(want.CPUDelay == nil || have.CPUDelay != nil) &&
			(want.Filesystem == nil || have.Filesystem != nil) &&
			(want.Subprocesses == nil || have.Subprocesses != nil) &&
			(want.Network == nil || have.Network != nil)
	case KindPayloadCollection:
		want, have := s.PayloadCollection, t.PayloadCollection
		return want != nil && have != nil &&
			(want.HttpRequest == nil || have.HttpRequest != nil) &&
			(want.HttpResponse == nil || have.HttpResponse != nil) &&
			(want.DbQuery == nil || have.DbQuery != nil) &&
			(want.Messaging == nil || have.Messaging != nil)
	case KindHeadersCollection:
		want, have := s.HeadersCollection, t.HeadersCollection
		if want == nil || have == nil {
			return false
		}
		for _, k := range want.HeaderKeys {
			if !slices.Contains(have.HeaderKeys, k) {
				return false
			}
		}
		return true
	case KindCodeAttributes:
		want, have := s.CodeAttributes, t.CodeAttributes
		return want != nil && have != nil &&
			flagInEffect(want.Column, have.Column) &&
			flagInEffect(want.FilePath, have.FilePath) &&
			flagInEffect(want.Function, have.Function) &&
			flagInEffect(want.LineNumber, have.LineNumber) &&
			flagInEffect(want.Namespace, have.Namespace) &&
			flagInEffect(want.Stacktrace, have.Stacktrace)
	case KindTraceVerbosity:
		want, have := s.TraceVerbosity, t.TraceVerbosity
		if want == nil || have == nil {
			return false
		}
		for _, l := range want.EnabledLibraries {
			if !slices.Contains(have.EnabledLibraries, l) {
				return false
			}
		}
		if want.Dns != nil && (have.Dns == nil || !flagInEffect(want.Dns.Enabled, have.Dns.Enabled)) {
			return false
		}
		if want.Tls != nil && (have.Tls == nil || !flagInEffect(want.Tls.Enabled, have.Tls.Enabled)) {
			return false
		}
		return true
	}
	return false
}

// flagInEffect is whether a flag the rule turns on is on. A rule only turns
// flags on, so one it leaves unset or off says nothing.
func flagInEffect(want, have *bool) bool {
	return want == nil || !*want || have != nil && *have
}

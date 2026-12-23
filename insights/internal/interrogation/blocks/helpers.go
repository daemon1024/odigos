package blocks

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	commoninterrogation "github.com/odigos-io/odigos/common/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// holderKind is where a holder's time was measured.
type holderKind int

const (
	// outsideProbes is time no probed function covers.
	outsideProbes holderKind = iota
	// inProbedFunction is a probed function's time outside its probed callees.
	inProbedFunction
	// inOtherSpans is time in spans that are not function probes, such as
	// database or outbound calls.
	inOtherSpans
)

// holder is a share of a request's time that the timings attribute to one
// place.
type holder struct {
	kind holderKind
	// target is the probed function, for inProbedFunction.
	target string
	// ms is the time per request.
	ms    float64
	spans int64
}

// topTransaction is the transaction with the highest score among the ones
// the user selected, else among all.
func topTransaction(req interrogation.Request, score func(interrogation.RequestTransaction) float64) interrogation.RequestTransaction {
	txs := req.Transactions
	if focused := slices.DeleteFunc(slices.Clone(txs), func(t interrogation.RequestTransaction) bool {
		return !slices.Contains(req.Focus, t.Transaction.ID)
	}); len(focused) > 0 {
		txs = focused
	}
	// The first of equal ones, so the pick is the same every round.
	return slices.MaxFunc(txs, func(a, b interrogation.RequestTransaction) int { return cmp.Compare(score(a), score(b)) })
}

// where says in the summary's words where the holder's time is. narrowed is
// whether no probe is being added under it; unprobed, whether functions under
// it have none.
func (h holder) where(narrowed, unprobed bool) string {
	switch h.kind {
	case inProbedFunction:
		switch {
		case !narrowed:
			return "in " + h.target
		case unprobed:
			return "in " + h.target + " or functions it calls that have no probe"
		}
		return "in " + h.target + " itself"
	case inOtherSpans:
		return "in spans that are not function probes, such as database or outbound calls"
	}
	return "outside every probed function"
}

// probedTargets are the functions a probe covers or the run may not ask for
// again: probes of other rules, the run's own in any state, and every
// function the timings measured.
func probedTargets(req interrogation.Request, tm *interrogation.RequestTimings) map[string]bool {
	probed := map[string]bool{}
	for _, p := range req.ExistingProbes {
		probed[p.Target] = true
	}
	for _, p := range req.AddedProbes {
		probed[p.Target] = true
	}
	for _, p := range tm.Probes {
		probed[p.Target] = true
	}
	return probed
}

// callGraph is a transaction's call graph between probe targets. The graph's
// frames name a method with its return type and parameters; a probe target
// has neither, so overloads are one function here.
type callGraph struct {
	callees map[string][]string
	called  map[string]bool
	// frame is a frame name of each target, as the evidence spells it.
	frame map[string]string
}

func newCallGraph(edges []apschema.RequestCallEdge) callGraph {
	g := callGraph{callees: map[string][]string{}, called: map[string]bool{}, frame: map[string]string{}}
	for _, e := range edges {
		caller, callee := commoninterrogation.ClassFromFrameName(e.Caller), commoninterrogation.ClassFromFrameName(e.Callee)
		if caller == "" || callee == "" || caller == callee {
			continue
		}
		if !slices.Contains(g.callees[caller], callee) {
			g.callees[caller] = append(g.callees[caller], callee)
		}
		g.called[callee] = true
		for target, name := range map[string]string{caller: e.Caller, callee: e.Callee} {
			if _, ok := g.frame[target]; !ok {
				g.frame[target] = name
			}
		}
	}
	return g
}

// candidate is a function to probe and the function that calls it on the way
// from the holder, empty for one nothing in the graph calls.
type candidate struct {
	target string
	frame  string
	caller string
}

// frameworkPrefixes are the server frameworks and libraries a request passes
// through on its way to the workload's own code. Their frames are application
// frames to the call tree, but a probe on one says nothing about the workload.
var frameworkPrefixes = []string{
	"org.springframework.", "org.apache.", "org.eclipse.jetty.", "io.undertow.", "io.netty.", "reactor.",
	"org.jboss.", "org.glassfish.", "io.grpc.", "okhttp3.", "com.fasterxml.", "com.google.", "org.hibernate.",
	"com.zaxxer.", "org.slf4j.", "ch.qos.logback.", "io.micrometer.",
}

func isFramework(target string) bool {
	return slices.ContainsFunc(frameworkPrefixes, func(p string) bool { return strings.HasPrefix(target, p) })
}

// endReason is why a block that proposes no probe ends the run: empty, which
// is done, when nothing under the holder is left to probe, else the limit
// that made the round final.
func endReason(req interrogation.Request, under []candidate) interrogation.EndReason {
	if len(under) == 0 {
		return ""
	}
	return req.FinalReason
}

// unprobedUnder lists the nearest functions of the workload's own code under
// the holder that have no probe: below a probed function, or for the entry
// below the functions nothing in the graph calls. Framework functions on the
// way are passed through, and a probed function ends the path: its time is
// its own. A graph of framework functions only is walked as if it were the
// workload's. Time in spans that are not probes has no function under it. The
// stored call trees carry no sample counts, so the functions that reach the
// most come first.
func (g callGraph) unprobedUnder(h holder, probed map[string]bool) []candidate {
	own := func(target string) bool { return !isFramework(target) }
	if !slices.ContainsFunc(slices.Collect(maps.Keys(g.frame)), own) {
		own = func(string) bool { return true }
	}
	var out []candidate
	seen := map[string]bool{}
	var walk func(target, caller string)
	walk = func(target, caller string) {
		if seen[target] || probed[target] {
			return
		}
		seen[target] = true
		if own(target) {
			out = append(out, candidate{target: target, frame: g.frame[target], caller: g.frame[caller]})
			return
		}
		for _, callee := range g.callees[target] {
			walk(callee, target)
		}
	}
	switch h.kind {
	case inProbedFunction:
		for _, callee := range g.callees[h.target] {
			walk(callee, h.target)
		}
	case outsideProbes:
		for _, target := range slices.Sorted(maps.Keys(g.callees)) {
			if !g.called[target] {
				walk(target, "")
			}
		}
	}
	slices.SortFunc(out, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(g.reach(b.target), g.reach(a.target)), cmp.Compare(a.target, b.target))
	})
	return out
}

// reach counts the functions target calls, directly or not.
func (g callGraph) reach(target string) int {
	return len(g.reachable(target)) - 1
}

// reachable is target and the functions it calls, directly or not.
func (g callGraph) reachable(target string) map[string]bool {
	seen := map[string]bool{target: true}
	for stack := []string{target}; len(stack) > 0; {
		at := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, callee := range g.callees[at] {
			if !seen[callee] {
				seen[callee] = true
				stack = append(stack, callee)
			}
		}
	}
	return seen
}

// deepestFirst sorts probed functions that share a finding so that the
// deepest comes first: the one that calls the fewest of the others. Among
// equally deep ones the largest by size comes first.
func (g callGraph) deepestFirst(probes []interrogation.ProbeTiming, size func(interrogation.ProbeTiming) float64) {
	under := map[string]int{}
	for _, p := range probes {
		reachable := g.reachable(p.Target)
		for _, q := range probes {
			if q.Target != p.Target && reachable[q.Target] {
				under[p.Target]++
			}
		}
	}
	slices.SortStableFunc(probes, func(a, b interrogation.ProbeTiming) int {
		return cmp.Or(cmp.Compare(under[a.Target], under[b.Target]), cmp.Compare(size(b), size(a)), cmp.Compare(a.Target, b.Target))
	})
}

// probe asks for a probe on the candidate. Call trees are recorded for Java
// only, so the target is a class and a method.
func (c candidate) probe(category, reason string) apschema.Recommendation {
	i := strings.LastIndexByte(c.target, '.')
	return apschema.Recommendation{
		Category: category,
		Function: c.frame,
		Language: apschema.LangJava,
		Probe:    apschema.Probe{ClassName: c.target[:i], MethodName: c.target[i+1:]},
		Reason:   reason,
	}
}

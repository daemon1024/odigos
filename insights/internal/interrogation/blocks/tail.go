package blocks

import (
	"fmt"
	"math"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// CaseTailLatency asks why some requests of a transaction are much slower
// than the rest.
const CaseTailLatency = "tail_latency"

// tailRevision changes with what tailBlock concludes from a request.
const tailRevision = "block=tail/2"

// maxTailReasons is how many functions with a tail an answer lists.
const maxTailReasons = 3

// tailFactor is how many times its average a transaction's p95 must be for
// the transaction to have a tail. A p95 is an upper bound within a factor of
// 2, so the true one is then at least twice the average.
const tailFactor = 4

// tailShare is the part of the transaction's tail a function's own tail must
// reach to count, as a divisor: a quarter. A fast function whose p95 is
// several times its average adds nothing to a slow request.
const tailShare = 4

// tailCaveat is what a finished answer says about its own limit.
const tailCaveat = "Each function is measured on its own, so this is where the largest tail is; it does not show that the function's slow calls are in the slow requests."

// tailBlock says where the slow requests of a transaction lose their time. A
// tail is the gap between a p95 and an average. Each round it takes the
// deepest probed function with a tail of its own and probes the functions
// under it, until nothing under it is left to probe.
type tailBlock struct{}

func (tailBlock) Revision() string { return tailRevision }

func (tailBlock) Analyze(req interrogation.Request) (*interrogation.Reply, bool, error) {
	if len(req.Transactions) == 0 {
		return nil, false, fmt.Errorf("request has no transactions")
	}
	tx := widestTailTransaction(req)
	reply := &interrogation.Reply{
		AnalysisResponse: apschema.AnalysisResponse{
			SchemaVersion:   apschema.Version,
			TransactionID:   tx.Transaction.ID,
			Recommendations: []apschema.Recommendation{},
		},
		Reasons: []interrogation.ReplyReason{},
	}
	name := tx.Transaction.RootSpanName
	tm := tx.Timings
	// A p95 is reported only from enough requests to have one.
	if tm == nil || tm.P95Ms <= 0 || tm.AvgMs <= 0 {
		reply.Summary = name + " had too few requests in the window to measure its slow requests."
		reply.Done = true
		return reply, false, nil
	}
	spread := fmt.Sprintf("%s averages %s ms and its p95 is at most %s ms", name, ms(tm.AvgMs), ms(tm.P95Ms))
	if tm.P95Ms < tailFactor*tm.AvgMs {
		reply.Summary = spread + ": its slow requests are not far from the rest."
		reply.Done = true
		return reply, false, nil
	}

	entryTail := tm.P95Ms - tm.AvgMs
	graph := newCallGraph(tx.CallGraph)
	tailing := tailingProbes(tm, graph, entryTail)
	top := holder{kind: outsideProbes}
	reply.Certainty = 100
	if len(tailing) > 0 {
		top = holder{kind: inProbedFunction, target: tailing[0].Target, spans: tailing[0].Spans}
		reply.Certainty = min(int(math.Round(tail(tailing[0])/entryTail*100)), 100)
	}
	under := graph.unprobedUnder(top, probedTargets(req, tm))
	candidates := under[:min(len(under), req.ProbeBudget, apschema.MaxPerCategory)]
	if req.Final {
		candidates = nil
	}

	reply.Done = len(candidates) == 0
	if reply.Done {
		reply.EndReason = endReason(req, under)
	}
	where := top.where(reply.Done, len(under) > 0)
	if reply.Done {
		reply.Summary = fmt.Sprintf("%s; the largest tail is %s.", spread, where)
		reply.Answer = tailCaveat
	} else {
		reply.Summary = fmt.Sprintf("So far %s and the largest tail is %s; probing under it (%d).", spread, where, len(candidates))
	}
	for _, p := range tailing[:min(len(tailing), maxTailReasons)] {
		reply.Reasons = append(reply.Reasons, interrogation.ReplyReason{
			Text:           fmt.Sprintf("%s averages %s ms and its p95 is at most %s ms (%d spans)", p.Target, ms(p.AvgMs), ms(p.P95Ms), p.Spans),
			Basis:          "measured",
			Targets:        []string{p.Target},
			TransactionIDs: []string{tx.Transaction.ID},
		})
	}
	reply.Reasons = append(reply.Reasons, interrogation.ReplyReason{
		Text:           fmt.Sprintf("%s, and its slowest request took %s ms (%d requests)", spread, ms(tm.MaxMs), tm.Requests),
		Basis:          "measured",
		Targets:        []string{},
		TransactionIDs: []string{tx.Transaction.ID},
	})
	for _, c := range candidates {
		reply.Recommendations = append(reply.Recommendations, c.probe(apschema.CategoryPerformance, c.tailReason(top, tailing, entryTail)))
	}
	return reply, true, nil
}

// widestTailTransaction is the transaction the answer is about: the one with
// the widest tail of the ones the user selected, else of all.
func widestTailTransaction(req interrogation.Request) interrogation.RequestTransaction {
	return topTransaction(req, func(t interrogation.RequestTransaction) float64 {
		if t.Timings == nil || t.Timings.P95Ms <= 0 {
			return 0
		}
		return t.Timings.P95Ms - t.Timings.AvgMs
	})
}

// tail is the gap between a probed function's p95 and its average, zero when
// it has too few spans for a p95.
func tail(p interrogation.ProbeTiming) float64 {
	if p.P95Ms <= 0 {
		return 0
	}
	return p.P95Ms - p.AvgMs
}

// tailingProbes are the probed functions whose own tail is a share of the
// transaction's, the deepest first. Among equally deep ones the one with the
// widest tail comes first. A function's time includes its callees', so a tail
// passes up through its probed callers as an error does.
func tailingProbes(tm *interrogation.RequestTimings, graph callGraph, entryTail float64) []interrogation.ProbeTiming {
	var tailing []interrogation.ProbeTiming
	for _, p := range tm.Probes {
		if tail(p)*tailShare >= entryTail {
			tailing = append(tailing, p)
		}
	}
	graph.deepestFirst(tailing, tail)
	return tailing
}

// tailReason is why the candidate gets a probe.
func (c candidate) tailReason(top holder, tailing []interrogation.ProbeTiming, entryTail float64) string {
	switch {
	case top.kind == inProbedFunction:
		return fmt.Sprintf("%s → %s: %s averages %s ms with a p95 of at most %s ms and no function with a tail under it has a probe.",
			c.caller, c.frame, top.target, ms(tailing[0].AvgMs), ms(tailing[0].P95Ms))
	case c.caller != "":
		return fmt.Sprintf("%s → %s: the first function of the workload on this path, and no probed function has a tail near the request's %s ms.", c.caller, c.frame, ms(entryTail))
	}
	return fmt.Sprintf("Nothing in the call graph calls %s, and no probed function has a tail near the request's %s ms.", c.target, ms(entryTail))
}

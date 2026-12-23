package blocks

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// CaseLatencyBreakdown asks where the slowest transaction's time goes.
const CaseLatencyBreakdown = "latency_breakdown"

// latencyRevision changes with what latencyBlock concludes from a request.
const latencyRevision = "block=latency/2"

// maxLatencyReasons is how many holders of time an answer lists.
const maxLatencyReasons = 3

// latencyBlock says where a transaction's time goes. Each round it finds
// what holds the most time per request (the entry outside every probe, a
// probed function outside its probed callees, or spans that are not probes)
// and probes the functions under it, until the holder has nothing left to
// probe.
type latencyBlock struct{}

func (latencyBlock) Revision() string { return latencyRevision }

func (latencyBlock) Analyze(req interrogation.Request) (*interrogation.Reply, bool, error) {
	if len(req.Transactions) == 0 {
		return nil, false, fmt.Errorf("request has no transactions")
	}
	tx := slowestTransaction(req)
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
	if tm == nil || tm.Requests < interrogation.MinMeasuredSpans || tm.AvgMs <= 0 {
		reply.Summary = name + " had too few requests in the window to measure where its time goes."
		reply.Done = true
		return reply, false, nil
	}

	holders := timeHolders(tm)
	top := holders[0]
	graph := newCallGraph(tx.CallGraph)
	under := graph.unprobedUnder(top, probedTargets(req, tm))
	candidates := under[:min(len(under), req.ProbeBudget, apschema.MaxPerCategory)]
	if req.Final {
		candidates = nil
	}

	share := int(math.Round(top.ms / tm.AvgMs * 100))
	reply.Certainty = min(max(share, 0), 100)
	reply.Done = len(candidates) == 0
	if reply.Done {
		reply.EndReason = endReason(req, under)
	}
	where := top.where(reply.Done, len(under) > 0)
	if reply.Done {
		reply.Summary = fmt.Sprintf("%s averages %s ms per request; %d%% of it (%s ms) is %s.", name, ms(tm.AvgMs), share, ms(top.ms), where)
	} else {
		reply.Summary = fmt.Sprintf("So far %d%% of %s's %s ms per request (%s ms) is %s; probing under it (%d).",
			share, name, ms(tm.AvgMs), ms(top.ms), where, len(candidates))
	}
	for _, h := range holders[:min(len(holders), maxLatencyReasons)] {
		reply.Reasons = append(reply.Reasons, h.reason(tx.Transaction.ID, tm))
	}
	for _, c := range candidates {
		reply.Recommendations = append(reply.Recommendations, c.recommendation(top))
	}
	return reply, true, nil
}

// slowestTransaction is the transaction the answer is about: the slowest of
// the ones the question names or the user selected, else of all.
func slowestTransaction(req interrogation.Request) interrogation.RequestTransaction {
	return topTransaction(req, func(t interrogation.RequestTransaction) float64 {
		if t.Timings == nil {
			return 0
		}
		return t.Timings.AvgMs
	})
}

// timeHolders splits a request's average time among the entry, each probed
// function and the spans that are not probes, the largest share first. A
// span's self time is what its direct children do not cover, so the shares of
// every span add up to the request.
func timeHolders(tm *interrogation.RequestTimings) []holder {
	holders := []holder{{kind: outsideProbes, ms: tm.UncoveredAvgMs}}
	rest := tm.AvgMs - tm.UncoveredAvgMs
	for _, p := range tm.Probes {
		if p.Spans < interrogation.MinMeasuredSpans {
			continue
		}
		perRequest := p.SelfAvgMs * float64(p.Spans) / float64(tm.Requests)
		rest -= perRequest
		holders = append(holders, holder{kind: inProbedFunction, target: p.Target, ms: perRequest, spans: p.Spans})
	}
	if rest > 0 {
		holders = append(holders, holder{kind: inOtherSpans, ms: rest})
	}
	slices.SortStableFunc(holders, func(a, b holder) int {
		return cmp.Or(cmp.Compare(b.ms, a.ms), cmp.Compare(a.kind, b.kind), cmp.Compare(a.target, b.target))
	})
	return holders
}

// reason is the holder as a reason of the answer. A probed function is cited
// by its target; the other two rest on the transaction's entry timings.
func (h holder) reason(transactionID string, tm *interrogation.RequestTimings) interrogation.ReplyReason {
	r := interrogation.ReplyReason{Basis: "measured", Targets: []string{}, TransactionIDs: []string{transactionID}}
	switch h.kind {
	case inProbedFunction:
		r.Text = fmt.Sprintf("%s holds %s ms per request outside its probed callees (%d spans)", h.target, ms(h.ms), h.spans)
		r.Targets = []string{h.target}
	case inOtherSpans:
		r.Text = fmt.Sprintf("%s ms per request is in spans that are not function probes (%d requests)", ms(h.ms), tm.Requests)
	default:
		r.Text = fmt.Sprintf("%s ms per request is outside every probed function (%d requests)", ms(h.ms), tm.Requests)
	}
	return r
}

// recommendation asks for a probe on the candidate.
func (c candidate) recommendation(top holder) apschema.Recommendation {
	var reason string
	switch {
	case top.kind == inProbedFunction:
		reason = fmt.Sprintf("%s → %s: %s holds %s ms per request that no probe under it covers.", c.caller, c.frame, top.target, ms(top.ms))
	case c.caller != "":
		reason = fmt.Sprintf("%s → %s: the first function of the workload on this path, and %s ms per request is outside every probed function.", c.caller, c.frame, ms(top.ms))
	default:
		reason = fmt.Sprintf("Nothing in the call graph calls %s, and %s ms per request is outside every probed function.", c.target, ms(top.ms))
	}
	return c.probe(apschema.CategoryPerformance, reason)
}

func ms(v float64) string {
	return strconv.FormatFloat(interrogation.RoundMs(v), 'f', -1, 64)
}

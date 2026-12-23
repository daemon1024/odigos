package blocks

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// CaseErrorBreakdown asks where the failing requests of a transaction fail.
const CaseErrorBreakdown = "error_breakdown"

// errorRevision changes with what errorBlock concludes from a request.
const errorRevision = "block=errors/2"

// maxErrorReasons is how many failing functions an answer lists.
const maxErrorReasons = 3

// errorBlock says where a transaction's failing requests fail. A probe's
// span is an error when the function threw, and what it threw passes through
// its probed callers too, so each round it takes the deepest probed function
// that fails and probes the functions under it, until nothing under it is
// left to probe or nothing under it fails.
type errorBlock struct{}

func (errorBlock) Revision() string { return errorRevision }

func (errorBlock) Analyze(req interrogation.Request) (*interrogation.Reply, bool, error) {
	if len(req.Transactions) == 0 {
		return nil, false, fmt.Errorf("request has no transactions")
	}
	tx := mostFailingTransaction(req)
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
	if tm == nil || tm.Requests < interrogation.MinMeasuredSpans {
		reply.Summary = name + " had too few requests in the window to measure where they fail."
		reply.Done = true
		return reply, false, nil
	}
	if tm.Errors == 0 {
		reply.Summary = fmt.Sprintf("None of %s's %d requests in the window failed.", name, tm.Requests)
		reply.Done = true
		return reply, false, nil
	}

	graph := newCallGraph(tx.CallGraph)
	failing := failingProbes(tm, graph)
	top := holder{kind: outsideProbes}
	reply.Certainty = 100
	if len(failing) > 0 {
		top = holder{kind: inProbedFunction, target: failing[0].Target, spans: failing[0].Spans}
		reply.Certainty = min(percent(failing[0].Errors, tm.Errors), 100)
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
	rate := fmt.Sprintf("%d%% of %s's requests fail (%d of %d)", percent(tm.Errors, tm.Requests), name, tm.Errors, tm.Requests)
	where := top.where(reply.Done, len(under) > 0)
	if reply.Done {
		reply.Summary = fmt.Sprintf("%s; the errors are %s.", rate, where)
		reply.Answer = errorAnswer(top, req.AddedProbes)
	} else {
		reply.Summary = fmt.Sprintf("So far %s and the errors are %s; probing under it (%d).", rate, where, len(candidates))
	}
	for _, p := range failing[:min(len(failing), maxErrorReasons)] {
		reply.Reasons = append(reply.Reasons, interrogation.ReplyReason{
			Text:           fmt.Sprintf("%s failed in %d of its %d spans", p.Target, p.Errors, p.Spans),
			Basis:          "measured",
			Targets:        []string{p.Target},
			TransactionIDs: []string{tx.Transaction.ID},
		})
	}
	reply.Reasons = append(reply.Reasons, interrogation.ReplyReason{
		Text:           fmt.Sprintf("%d of %s's %d requests failed", tm.Errors, name, tm.Requests),
		Basis:          "measured",
		Targets:        []string{},
		TransactionIDs: []string{tx.Transaction.ID},
	})
	for _, c := range candidates {
		reply.Recommendations = append(reply.Recommendations, c.probe(apschema.CategoryObservability, c.errorReason(top, failing, tm)))
	}
	return reply, true, nil
}

// mostFailingTransaction is the transaction the answer is about: the one
// with the highest error rate of the ones the user selected, else of all.
// Too few requests give no rate, so one failure of two does not outrank a
// transaction with a measured rate.
func mostFailingTransaction(req interrogation.Request) interrogation.RequestTransaction {
	return topTransaction(req, func(t interrogation.RequestTransaction) float64 {
		if t.Timings == nil || t.Timings.Requests < interrogation.MinMeasuredSpans {
			return 0
		}
		return float64(t.Timings.Errors) / float64(t.Timings.Requests)
	})
}

// failingProbes are the probed functions with errors, the deepest first.
// Among equally deep ones the one with the most errors comes first.
func failingProbes(tm *interrogation.RequestTimings, graph callGraph) []interrogation.ProbeTiming {
	var failing []interrogation.ProbeTiming
	for _, p := range tm.Probes {
		if p.Errors > 0 {
			failing = append(failing, p)
		}
	}
	graph.deepestFirst(failing, func(p interrogation.ProbeTiming) float64 { return float64(p.Errors) })
	return failing
}

// errorAnswer is what the summary and reasons of a finished answer leave
// out: the messages of the function the errors come from, which a request
// carries for the run's own probes only, or why no function is named.
func errorAnswer(top holder, added []interrogation.AddedProbe) string {
	if top.kind != inProbedFunction {
		return "No probed function threw in the window. A request can also fail without one throwing, as when a handler returns a 5xx response."
	}
	i := slices.IndexFunc(added, func(p interrogation.AddedProbe) bool { return p.Target == top.target && p.Measured != nil })
	if i < 0 || len(added[i].Measured.TopErrors) == 0 {
		return ""
	}
	var messages []string
	for _, e := range added[i].Measured.TopErrors {
		messages = append(messages, fmt.Sprintf("%s (%d spans)", strconv.Quote(e.Message), e.Count))
	}
	return "Most frequent errors of " + top.target + ": " + strings.Join(messages, "; ") + "."
}

// errorReason is why the candidate gets a probe.
func (c candidate) errorReason(top holder, failing []interrogation.ProbeTiming, tm *interrogation.RequestTimings) string {
	switch {
	case top.kind == inProbedFunction:
		return fmt.Sprintf("%s → %s: %s failed in %d of its %d spans and no failing function under it has a probe.", c.caller, c.frame, top.target, failing[0].Errors, failing[0].Spans)
	case c.caller != "":
		return fmt.Sprintf("%s → %s: the first function of the workload on this path, and no probed function fails in the %d failing requests.", c.caller, c.frame, tm.Errors)
	}
	return fmt.Sprintf("Nothing in the call graph calls %s, and no probed function fails in the %d failing requests.", c.target, tm.Errors)
}

func percent(part, whole int64) int {
	return int(math.Round(float64(part) / float64(whole) * 100))
}

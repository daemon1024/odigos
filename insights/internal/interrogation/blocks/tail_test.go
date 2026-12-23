package blocks

import (
	"strings"
	"testing"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// tailRequest is a round's request for POST /claims, 100 requests averaging
// 100 ms with a p95 of 900 ms, and the given probe timings.
func tailRequest(probes ...interrogation.ProbeTiming) interrogation.Request {
	req := latencyRequest(100, probes...)
	req.Transactions[0].Timings.P95Ms, req.Transactions[0].Timings.MaxMs = 900, 1200
	return req
}

// spread is a probed function's timings with the given average and p95.
func spread(target string, avgMs, p95Ms float64) interrogation.ProbeTiming {
	return interrogation.ProbeTiming{Target: target, Spans: 100, AvgMs: avgMs, P95Ms: p95Ms, SelfAvgMs: avgMs}
}

func TestTailBlock(t *testing.T) {
	tests := []struct {
		name       string
		req        interrogation.Request
		edit       func(*interrogation.Request)
		unanswered bool
		probe      string
		done       bool
		endReason  interrogation.EndReason
		certainty  int
		summary    string
	}{
		{
			name:      "nothing probed asks for the function nothing calls",
			req:       tailRequest(),
			probe:     submitFn,
			certainty: 100,
			summary:   "outside every probed function",
		},
		{
			name:      "a probed function with a tail gets its callee probed",
			req:       tailRequest(spread(submitFn, 90, 850)),
			probe:     validateFn,
			certainty: 95,
			summary:   "in " + submitFn + ";",
		},
		{
			name:      "the deepest function with a tail is the answer",
			req:       tailRequest(spread(submitFn, 90, 850), spread(validateFn, 80, 800), spread(findFn, 60, 700)),
			done:      true,
			certainty: 80,
			summary:   "the largest tail is in " + findFn + " itself",
		},
		{
			name:      "callees without a tail leave it in their caller",
			req:       tailRequest(spread(submitFn, 90, 850), spread(validateFn, 20, 30), spread(findFn, 10, 15)),
			done:      true,
			certainty: 95,
			summary:   "in " + submitFn + " itself",
		},
		{
			name:      "a fast function with a wide p95 is no tail",
			req:       tailRequest(spread(submitFn, 90, 850), spread(validateFn, 1, 40)),
			probe:     findFn,
			certainty: 95,
			summary:   "in " + submitFn + ";",
			edit: func(r *interrogation.Request) {
				r.Transactions[0].CallGraph = append(r.Transactions[0].CallGraph, apschema.RequestCallEdge{Caller: submitFn, Callee: findFn})
			},
		},
		{
			name:      "the final round adds no probe and ends with the limit that made it final",
			req:       tailRequest(spread(submitFn, 90, 850)),
			edit:      func(r *interrogation.Request) { r.Final, r.FinalReason = true, interrogation.EndChangeBudget },
			done:      true,
			endReason: interrogation.EndChangeBudget,
			certainty: 95,
			summary:   "or functions it calls that have no probe",
		},
		{
			name:      "no probe budget adds no probe",
			req:       tailRequest(spread(submitFn, 90, 850)),
			edit:      func(r *interrogation.Request) { r.ProbeBudget = 0 },
			done:      true,
			certainty: 95,
			summary:   "or functions it calls that have no probe",
		},
		{
			name:       "a p95 near the average is no tail",
			req:        tailRequest(),
			edit:       func(r *interrogation.Request) { r.Transactions[0].Timings.P95Ms = 399 },
			unanswered: true,
			done:       true,
			summary:    "not far from the rest",
		},
		{
			name:       "too few requests have no p95",
			req:        tailRequest(),
			edit:       func(r *interrogation.Request) { r.Transactions[0].Timings.P95Ms = 0 },
			unanswered: true,
			done:       true,
			summary:    "too few requests",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.edit != nil {
				tt.edit(&tt.req)
			}
			reply, answered, err := tailBlock{}.Analyze(tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if answered == tt.unanswered {
				t.Errorf("answered %v, want %v", answered, !tt.unanswered)
			}
			if err := reply.Validate(); err != nil {
				t.Fatalf("reply %+v is not one record accepts: %v", reply, err)
			}
			var probes []string
			for _, rec := range reply.Recommendations {
				probes = append(probes, rec.Probe.ClassName+"."+rec.Probe.MethodName)
			}
			if got := strings.Join(probes, ","); got != tt.probe {
				t.Errorf("recommended %q, want %q", got, tt.probe)
			}
			if reply.Done != tt.done || reply.Certainty != tt.certainty || !strings.Contains(reply.Summary, tt.summary) {
				t.Errorf("done %v, certainty %d, summary %q; want %v, %d and a summary with %q",
					reply.Done, reply.Certainty, reply.Summary, tt.done, tt.certainty, tt.summary)
			}
			if reply.EndReason != tt.endReason {
				t.Errorf("end reason %q, want %q", reply.EndReason, tt.endReason)
			}
			if wantCaveat := tt.done && !tt.unanswered; (reply.Answer == tailCaveat) != wantCaveat {
				t.Errorf("answer %q, want the caveat only on a finished answer", reply.Answer)
			}
		})
	}
}

// The reasons cite each function with a tail and the transaction's own
// spread.
func TestTailBlock_Reasons(t *testing.T) {
	reply, _, err := tailBlock{}.Analyze(tailRequest(spread(submitFn, 90, 850), spread(validateFn, 80, 800), spread(findFn, 60, 700)))
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Reasons) != 4 {
		t.Fatalf("%d reasons, want the three functions and the transaction: %+v", len(reply.Reasons), reply.Reasons)
	}
	if got := reply.Reasons[0]; len(got.Targets) != 1 || got.Targets[0] != findFn || !strings.Contains(got.Text, "p95 is at most 700 ms") {
		t.Errorf("first reason %+v, want the deepest function with its p95", got)
	}
	if got := reply.Reasons[3]; len(got.Targets) != 0 || !strings.Contains(got.Text, "slowest request took 1200 ms") {
		t.Errorf("last reason %+v, want the transaction's spread", got)
	}
}

// The transaction with the widest tail of the ones the user selected is the
// one explained, not the slowest on average.
func TestTailBlock_Focus(t *testing.T) {
	req := tailRequest()
	steady := req.Transactions[0]
	steady.Transaction = apschema.RequestTxn{ID: "9000", RootSpanName: "GET /steady"}
	steady.Timings = entryTimings(2000, 2000, []interrogation.ProbeTiming{})
	steady.Timings.P95Ms = 2100
	req.Transactions = append(req.Transactions, steady)

	reply, _, err := tailBlock{}.Analyze(req)
	if err != nil || reply.TransactionID != "8841" {
		t.Fatalf("explained %q (%v), want the widest tail, 8841", reply.TransactionID, err)
	}
	req.Focus = []string{"9000"}
	reply, answered, err := tailBlock{}.Analyze(req)
	if err != nil || reply.TransactionID != "9000" || answered {
		t.Fatalf("explained %q, answered %v (%v), want the selected 9000 unanswered: it has no tail", reply.TransactionID, answered, err)
	}
}

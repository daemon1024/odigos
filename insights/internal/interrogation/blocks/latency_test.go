package blocks

import (
	"strings"
	"testing"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

const (
	submitFn   = "com.claims.ClaimController.submit"
	validateFn = "com.claims.IntakeService.validate"
	findFn     = "com.claims.PolicyRepository.find"
)

// latencyRequest is a round's request for POST /claims, 100 requests
// averaging 100 ms, with the given uncovered time and probe timings.
func latencyRequest(uncovered float64, probes ...interrogation.ProbeTiming) interrogation.Request {
	return interrogation.Request{
		ProbeBudget: 5,
		Transactions: []interrogation.RequestTransaction{{
			Transaction: apschema.RequestTxn{ID: "8841", RootSpanName: "POST /claims"},
			CallGraph: []apschema.RequestCallEdge{
				{Caller: "void " + submitFn + "(com.claims.Claim)", Callee: validateFn},
				{Caller: validateFn, Callee: findFn},
			},
			Timings: entryTimings(100, uncovered, probes),
		}},
	}
}

// entryTimings is the timings of 100 requests with the given average and
// uncovered time.
func entryTimings(avgMs, uncoveredMs float64, probes []interrogation.ProbeTiming) *interrogation.RequestTimings {
	tm := &interrogation.RequestTimings{Probes: probes}
	tm.WindowSeconds, tm.Requests, tm.AvgMs, tm.UncoveredAvgMs = 60, 100, avgMs, uncoveredMs
	return tm
}

func site(target string, selfMs float64) interrogation.ProbeTiming {
	return interrogation.ProbeTiming{Target: target, Spans: 100, AvgMs: selfMs, SelfAvgMs: selfMs}
}

func TestLatencyBlock(t *testing.T) {
	tests := []struct {
		name      string
		req       interrogation.Request
		edit      func(*interrogation.Request)
		probe     string
		done      bool
		endReason interrogation.EndReason
		certainty int
		summary   string
	}{
		{
			name:      "nothing probed asks for the function nothing calls",
			req:       latencyRequest(100),
			probe:     submitFn,
			certainty: 100,
			summary:   "outside every probed function",
		},
		{
			name:      "a probed function holding the time gets its callee probed",
			req:       latencyRequest(5, site(submitFn, 95)),
			probe:     validateFn,
			certainty: 95,
			summary:   "in " + submitFn + ";",
		},
		{
			name:      "a function with nothing left to probe is the answer",
			req:       latencyRequest(5, site(submitFn, 5), site(validateFn, 20), site(findFn, 70)),
			done:      true,
			certainty: 70,
			summary:   "70% of it (70 ms) is in " + findFn + " itself",
		},
		{
			name: "a final round with nothing left to probe is done, whatever made it final",
			req:  latencyRequest(5, site(submitFn, 5), site(validateFn, 20), site(findFn, 70)),
			edit: func(r *interrogation.Request) {
				r.Final, r.FinalReason = true, interrogation.EndProbeBudget
			},
			done:      true,
			certainty: 70,
			summary:   "70% of it (70 ms) is in " + findFn + " itself",
		},
		{
			name:      "time no probe span holds is in other spans",
			req:       latencyRequest(5, site(submitFn, 5), site(validateFn, 10), site(findFn, 20)),
			done:      true,
			certainty: 60,
			summary:   "in spans that are not function probes",
		},
		{
			name:      "the final round adds no probe and ends with the limit that made it final",
			req:       latencyRequest(5, site(submitFn, 95)),
			edit:      func(r *interrogation.Request) { r.Final, r.FinalReason = true, interrogation.EndProbeBudget },
			done:      true,
			endReason: interrogation.EndProbeBudget,
			certainty: 95,
			summary:   "or functions it calls that have no probe",
		},
		{
			name: "a denied probe is not asked for again",
			req:  latencyRequest(5, site(submitFn, 95)),
			edit: func(r *interrogation.Request) {
				r.AddedProbes = []interrogation.AddedProbe{{Language: apschema.LangJava, Target: validateFn, State: string(interrogation.ProbeDenied)}}
			},
			done:      true,
			certainty: 95,
			summary:   "in " + submitFn + " itself",
		},
		{
			name: "too few requests measure nothing",
			req:  latencyRequest(100),
			edit: func(r *interrogation.Request) {
				r.Transactions[0].Timings.Requests = interrogation.MinMeasuredSpans - 1
			},
			done:    true,
			summary: "too few requests",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.edit != nil {
				tt.edit(&tt.req)
			}
			reply, answered, err := latencyBlock{}.Analyze(tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if want := tt.summary != "too few requests"; answered != want {
				t.Errorf("answered %v, want %v", answered, want)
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
		})
	}
}

// Framework functions between the entry and the workload's own code are
// passed through, so the first probe lands on the workload's function.
func TestLatencyBlock_SkipsFramework(t *testing.T) {
	req := latencyRequest(100)
	req.Transactions[0].CallGraph = append([]apschema.RequestCallEdge{
		{Caller: "void org.apache.tomcat.util.threads.TaskThread$WrappingRunnable.run()", Callee: "void org.springframework.web.servlet.DispatcherServlet.doDispatch(jakarta.servlet.http.HttpServletRequest)"},
		{Caller: "void org.springframework.web.servlet.DispatcherServlet.doDispatch(jakarta.servlet.http.HttpServletRequest)", Callee: "void " + submitFn + "(com.claims.Claim)"},
	}, req.Transactions[0].CallGraph...)

	reply, _, err := latencyBlock{}.Analyze(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Recommendations) != 1 || reply.Recommendations[0].Probe.ClassName+"."+reply.Recommendations[0].Probe.MethodName != submitFn {
		t.Fatalf("recommended %+v, want %s", reply.Recommendations, submitFn)
	}
	if why := reply.Recommendations[0].Why; !strings.Contains(why, "DispatcherServlet.doDispatch") {
		t.Errorf("why %q, want the calling framework function named", why)
	}
}

// The slowest of the transactions the user selected is the one explained.
func TestLatencyBlock_Focus(t *testing.T) {
	req := latencyRequest(100)
	slow := req.Transactions[0]
	slow.Transaction = apschema.RequestTxn{ID: "9000", RootSpanName: "GET /slow"}
	slow.Timings = entryTimings(900, 900, []interrogation.ProbeTiming{})
	req.Transactions = append(req.Transactions, slow)

	reply, _, err := latencyBlock{}.Analyze(req)
	if err != nil || reply.TransactionID != "9000" {
		t.Fatalf("explained %q (%v), want the slowest, 9000", reply.TransactionID, err)
	}
	req.Focus = []string{"8841"}
	reply, _, err = latencyBlock{}.Analyze(req)
	if err != nil || reply.TransactionID != "8841" {
		t.Fatalf("explained %q (%v), want the selected 8841", reply.TransactionID, err)
	}
}

package blocks

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// errorRequest is a round's request for POST /claims, 100 requests of which
// the given number failed, with the given probe timings.
func errorRequest(errors int64, probes ...interrogation.ProbeTiming) interrogation.Request {
	req := latencyRequest(5, probes...)
	req.Transactions[0].Timings.Errors = errors
	return req
}

func failing(target string, errors int64) interrogation.ProbeTiming {
	return interrogation.ProbeTiming{Target: target, Spans: 100, Errors: errors}
}

func TestErrorBlock(t *testing.T) {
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
			name:       "no errors is not answered",
			req:        errorRequest(0, failing(submitFn, 0)),
			unanswered: true,
			done:       true,
			summary:    "None of POST /claims's 100 requests",
		},
		{
			name: "too few requests measure nothing",
			req:  errorRequest(3),
			edit: func(r *interrogation.Request) {
				r.Transactions[0].Timings.Requests = interrogation.MinMeasuredSpans - 1
			},
			unanswered: true,
			done:       true,
			summary:    "too few requests",
		},
		{
			name:      "errors at the entry only ask for the function nothing calls",
			req:       errorRequest(12),
			probe:     submitFn,
			certainty: 100,
			summary:   "12% of POST /claims's requests fail (12 of 100) and the errors are outside every probed function",
		},
		{
			name:      "errors at the entry only with nothing left to probe are the answer",
			req:       errorRequest(12, failing(submitFn, 0)),
			done:      true,
			certainty: 100,
			summary:   "the errors are outside every probed function.",
		},
		{
			name:      "a failing probed function gets its callee probed",
			req:       errorRequest(12, failing(submitFn, 12)),
			probe:     validateFn,
			certainty: 100,
			summary:   "in " + submitFn + "; probing under it (1)",
		},
		{
			name:      "the deepest failing function is the answer",
			req:       errorRequest(12, failing(submitFn, 12), failing(validateFn, 12), failing(findFn, 9)),
			done:      true,
			certainty: 75,
			summary:   "12% of POST /claims's requests fail (12 of 100); the errors are in " + findFn + " itself",
		},
		{
			name:      "a function whose callees do not fail is the answer",
			req:       errorRequest(12, failing(submitFn, 12), failing(validateFn, 0)),
			done:      true,
			certainty: 100,
			summary:   "in " + submitFn + " itself",
		},
		{
			name:      "the final round adds no probe and ends with the limit that made it final",
			req:       errorRequest(12, failing(submitFn, 12)),
			edit:      func(r *interrogation.Request) { r.Final, r.FinalReason = true, interrogation.EndChangeBudget },
			done:      true,
			endReason: interrogation.EndChangeBudget,
			certainty: 100,
			summary:   "or functions it calls that have no probe",
		},
		{
			name:      "a budget of zero adds no probe",
			req:       errorRequest(12, failing(submitFn, 12)),
			edit:      func(r *interrogation.Request) { r.ProbeBudget = 0 },
			done:      true,
			certainty: 100,
			summary:   "or functions it calls that have no probe",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.edit != nil {
				tt.edit(&tt.req)
			}
			reply, answered, err := errorBlock{}.Analyze(tt.req)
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
			for _, r := range reply.Reasons {
				if r.Basis != "measured" || len(r.TransactionIDs) != 1 || r.TransactionIDs[0] != "8841" {
					t.Errorf("reason %+v, want a measured one citing 8841", r)
				}
			}
		})
	}
}

// The failing functions are cited deepest first, and the messages of the one
// the errors come from are quoted when the run's own probe measured them.
func TestErrorBlock_ReasonsAndMessages(t *testing.T) {
	req := errorRequest(12, failing(submitFn, 12), failing(validateFn, 12), failing(findFn, 9))
	added := `[{"language":"java","target":"` + findFn + `","round":2,"state":"applied",
		"measured":{"spans":100,"errors":9,"topErrors":[{"message":"policy \"P-1\" not found","count":7},{"message":"timeout","count":2}]}}]`
	if err := json.Unmarshal([]byte(added), &req.AddedProbes); err != nil {
		t.Fatal(err)
	}

	reply, _, err := errorBlock{}.Analyze(req)
	if err != nil {
		t.Fatal(err)
	}
	var cited []string
	for _, r := range reply.Reasons {
		cited = append(cited, strings.Join(r.Targets, "+"))
	}
	if got, want := strings.Join(cited, ","), findFn+","+validateFn+","+submitFn+","; got != want {
		t.Errorf("reasons cite %q, want %q", got, want)
	}
	if want := `Most frequent errors of ` + findFn + `: "policy \"P-1\" not found" (7 spans); "timeout" (2 spans).`; reply.Answer != want {
		t.Errorf("answer %q, want %q", reply.Answer, want)
	}
}

// The transaction with the highest error rate of the ones the user selected
// is the one explained, and too few requests give no rate.
func TestErrorBlock_Focus(t *testing.T) {
	req := errorRequest(12)
	add := func(id string, requests, errors int64) {
		tx := req.Transactions[0]
		tx.Transaction = apschema.RequestTxn{ID: id, RootSpanName: "GET /" + id}
		tx.Timings = entryTimings(100, 5, []interrogation.ProbeTiming{})
		tx.Timings.Requests, tx.Timings.Errors = requests, errors
		req.Transactions = append(req.Transactions, tx)
	}
	add("9000", 200, 100)
	add("9001", 2, 2)
	add("9002", 200, 100)

	reply, _, err := errorBlock{}.Analyze(req)
	if err != nil || reply.TransactionID != "9000" {
		t.Fatalf("explained %q (%v), want the first of the most failing, 9000", reply.TransactionID, err)
	}
	req.Focus = []string{"8841"}
	reply, _, err = errorBlock{}.Analyze(req)
	if err != nil || reply.TransactionID != "8841" {
		t.Fatalf("explained %q (%v), want the selected 8841", reply.TransactionID, err)
	}
}

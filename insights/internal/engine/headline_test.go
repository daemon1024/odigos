package engine

import (
	"encoding/json"
	"testing"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

// rowanSettleEvidence is a real settle anomaly from the rowan demo whose
// baseline was almost empty, so all six classes fired at once.
const rowanSettleEvidence = `{
 "D1_call_edges":{"new_edges":[
  {"from":{"svc":"settlement-worker","op":"settle"},"to":{"svc":"settlement-worker","op":"GET /accounts/{id}"}},
  {"from":{"svc":"settlement-worker","op":"GET /accounts/{id}"},"to":{"svc":"account-service","op":"GET /accounts/{id}"}},
  {"from":{"svc":"account-service","op":"GET /accounts/{id}"},"to":{"svc":"account-service","op":"getAccount"}},
  {"from":{"svc":"settlement-worker","op":"POST /screen"},"to":{"svc":"sanctions-svc","op":"POST /screen"}}]},
 "D2_egress":{"new_peers":[
  {"host":"postgres.rowan.svc.cluster.local","port":5432,"owner":"account-service"},
  {"host":"account-service.rowan.svc.cluster.local","port":8080,"owner":"settlement-worker"},
  {"host":"sanctions-svc.rowan.svc.cluster.local","port":8080,"owner":"settlement-worker"},
  {"host":"kafka.rowan.svc.cluster.local","port":0,"owner":"settlement-worker"}]},
 "D4_args_returns":{"violations":[{"site":"com.rowan.account.web.AccountController.getAccount","spanId":"de8ca90280d82a4c","kind":"new_site"}]},
 "D5_libraries":{"new_libs":[
  {"ns":"github.com/odigos-io/ebpf-java-instrumentation/java/sql"},
  {"ns":"github.com/odigos-io/ebpf-java-instrumentation/org/hibernate"},
  {"ns":"go.opentelemetry.io/auto/net/http"}]},
 "D6_db_access":{"new_accesses":[
  {"system":"postgresql","ns":"rowan","table":"","op":""},
  {"system":"postgresql","ns":"rowan","table":"accounts","op":"SELECT"}]},
 "D7_payload_size":{"response_body_size":58,"response_p99":0}
}`

func TestAnomalyHeadline(t *testing.T) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rowanSettleEvidence), &all); err != nil {
		t.Fatal(err)
	}
	only := func(classes ...repo.DeviationClass) ([]repo.DeviationClass, map[string]json.RawMessage) {
		ev := map[string]json.RawMessage{}
		for _, c := range classes {
			ev[string(c)] = all[string(c)]
		}
		return classes, ev
	}

	tests := []struct {
		name     string
		classes  []repo.DeviationClass
		evidence map[string]json.RawMessage
		want     string
	}{
		{
			name: "riskiest classes first, the rest counted",
			classes: []repo.DeviationClass{
				repo.D1CallEdges, repo.D2Egress, repo.D4ArgsReturns, repo.D5Libraries, repo.D6DBAccess, repo.D7PayloadSize,
			},
			evidence: all,
			want:     "New method AccountController.getAccount · Egress to postgres, account-service +2 · +4 more",
		},
		{
			name: "call edges name the services newly called",
			want: "New calls to account-service, sanctions-svc",
		},
		{
			name: "database access skips the bare system",
			want: "DB access: SELECT on accounts",
		},
		{
			name: "libraries by their last segment",
			want: "New libraries sql, hibernate +1",
		},
		{
			name: "payload against its p99",
			want: "Response 58 B (p99 0 B)",
		},
		{
			name:     "class without evidence falls back to its label",
			classes:  []repo.DeviationClass{repo.D2Egress},
			evidence: map[string]json.RawMessage{},
			want:     "New egress destination",
		},
	}
	single := map[string]repo.DeviationClass{
		"call edges name the services newly called": repo.D1CallEdges,
		"database access skips the bare system":     repo.D6DBAccess,
		"libraries by their last segment":           repo.D5Libraries,
		"payload against its p99":                   repo.D7PayloadSize,
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			classes, evidence := tt.classes, tt.evidence
			if class, ok := single[tt.name]; ok {
				classes, evidence = only(class)
			}
			if got := AnomalyHeadline(classes, evidence); got != tt.want {
				t.Errorf("AnomalyHeadline() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestD1HeadlineInternalOnly(t *testing.T) {
	ev := json.RawMessage(`{"new_edges":[
		{"from":{"svc":"checkout","op":"POST /buy"},"to":{"svc":"checkout","op":"charge"}},
		{"from":{"svc":"checkout","op":"charge"},"to":{"svc":"checkout","op":"SELECT orders"}}]}`)
	if got, want := (d1CallEdges{}).Headline(ev), "2 new internal calls"; got != want {
		t.Errorf("Headline() = %q, want %q", got, want)
	}
}

func TestSummarizeD1(t *testing.T) {
	var ev struct {
		D1 struct {
			NewEdges []d1Edge `json:"new_edges"`
		} `json:"D1_call_edges"`
	}
	if err := json.Unmarshal([]byte(rowanSettleEvidence), &ev); err != nil {
		t.Fatal(err)
	}
	if got, want := summarizeD1(ev.D1.NewEdges), "4 new call edges, e.g. settlement-worker → account-service"; got != want {
		t.Errorf("summarizeD1() = %q, want %q", got, want)
	}
}

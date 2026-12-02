package apimap

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

const javaLib = "github.com/odigos-io/ebpf-java-instrumentation/"

func edge(fromSvc, fromOp, toSvc, toOp string) evidenceEdge {
	return evidenceEdge{From: evidenceSpan{Svc: fromSvc, Op: fromOp}, To: evidenceSpan{Svc: toSvc, Op: toOp}}
}

func releaseAnomaly(t *testing.T, occurrences int64, score int, learned bool, edges []evidenceEdge, peers []evidencePeer, libs []string) repo.AnomalyIssue {
	t.Helper()
	libraries := make([]evidenceLibrary, 0, len(libs))
	for _, l := range libs {
		libraries = append(libraries, evidenceLibrary{NS: l})
	}
	raw, err := json.Marshal(map[string]any{
		string(repo.D1CallEdges): map[string]any{"new_edges": edges},
		string(repo.D2Egress):    map[string]any{"new_peers": peers},
		string(repo.D5Libraries): map[string]any{"new_libs": libraries},
	})
	if err != nil {
		t.Fatal(err)
	}
	return repo.AnomalyIssue{
		Operation: "POST /wires [http.response.status_code=202]", Occurrences: occurrences, MaxScore: score, Learned: learned, Status: repo.AnomalyIssueOpen,
		TriggeredClasses: []repo.DeviationClass{repo.D1CallEdges, repo.D2Egress, repo.D5Libraries}, Evidence: raw,
	}
}

// payments-api 1.1.0 started checking the payee against account-service: every
// near-duplicate deviation of that one call is one change, and what
// account-service already did on its own is marked known.
func TestBuildReleaseChanges_GroupsANewCall(t *testing.T) {
	call := []evidenceEdge{
		edge("payments-api", "POST /wires", "payments-api", "GET /accounts/{id}"),
		edge("payments-api", "GET /accounts/{id}", "account-service", "GET /accounts/{id}"),
		edge("account-service", "GET /accounts/{id}", "account-service", "getAccount"),
		edge("account-service", "getAccount", "account-service", "postgresql"),
	}
	peers := []evidencePeer{
		{Host: "account-service.rowan.svc.cluster.local", Port: 8080, Owner: "payments-api"},
		{Host: "postgres.rowan.svc.cluster.local", Port: 5432, Owner: "account-service"},
	}
	libs := []string{javaLib + "org/springframework/web/client", javaLib + "org/hibernate"}
	withError := append(append([]evidenceEdge{}, call...), edge("payments-api", "GET /accounts/{id}", "account-service", "GET /error"))
	withSyscall := append(append([]evidenceEdge{}, call...), edge("payments-api", "GET /accounts/{id}", "payments-api", "syscall openat"))

	anomalies := []repo.AnomalyIssue{
		releaseAnomaly(t, 100, 100, true, call, peers, libs),
		releaseAnomaly(t, 10, 100, true, withError, peers, libs),
		releaseAnomaly(t, 5, 100, true, withSyscall, peers, append(libs, "github.com/odigos-io/ebpf-core/pkg/instrumentors/kernel")),
		// The trace was not linked to account-service, so only the egress shows.
		releaseAnomaly(t, 3, 100, true, call[:1], peers[:1], libs[:1]),
	}
	violations := []repo.GuardrailViolationGroup{
		{Service: "payments-api", RuleKey: risk.RuleAllowedCallees, Offending: "account-service", Occurrences: 140, MaxScore: 55, Learned: true, Status: repo.GuardrailViolationOpen},
		{Service: "account-service", RuleKey: risk.RuleAllowedCallers, Offending: "payments-api", Occurrences: 150, MaxScore: 60, Learned: true, Status: repo.GuardrailViolationOpen},
		{Service: "payments-api", RuleKey: risk.RuleAllowedTransactions, Offending: "HTTP\tGET /wires/limits [http.response.status_code=200]", Occurrences: 30, MaxScore: 40, Learned: true, Status: repo.GuardrailViolationOpen},
	}
	accountService := ServiceBehavior{
		Operations: map[string]bool{"GET /accounts/{id} [http.response.status_code=200]": true, "GET /error [http.response.status_code=404]": true},
		Responses:  map[string][]string{"GET /accounts/{id}": {"200"}, "GET /error": {"404"}},
		Edges: map[string]bool{
			EdgeKey("account-service", "GET /accounts/{id}", "account-service", "getAccount"): true,
			EdgeKey("account-service", "getAccount", "account-service", "postgresql"):         true,
		},
		Peers:     map[string]bool{PeerKey("postgres.rowan.svc.cluster.local", 5432): true},
		Libraries: map[string]bool{javaLib + "org/hibernate": true},
	}
	known := func(service string) ServiceBehavior {
		if service == "account-service" {
			return accountService
		}
		return ServiceBehavior{}
	}

	got := BuildReleaseChanges(repo.Upgrade{Service: "payments-api"}, anomalies, violations, known, nil)
	if len(got) != 3 {
		t.Fatalf("got %d changes, want a call, an endpoint and other: %+v", len(got), got)
	}

	c := got[0]
	if c.Kind != apitypes.Call || c.Title != "payments-api POST /wires → account-service GET /accounts/{id}" || c.Status != apitypes.ReleaseChangeStatusLearned {
		t.Errorf("call = %+v", c)
	}
	if c.Count != 118 || c.Score != 100 {
		t.Errorf("call count %d score %d, want 118 (the traces that made the call) and 100", c.Count, c.Score)
	}
	wantDownstream := map[string]bool{
		"GET /accounts/{id} → getAccount":              true,
		"getAccount → postgresql":                      true,
		"egress postgres.rowan.svc.cluster.local:5432": true,
		"library org/hibernate":                        true,
		"account-service GET /error":                   false,
	}
	if len(c.Downstream) != len(wantDownstream) {
		t.Errorf("downstream = %+v, want %v", c.Downstream, wantDownstream)
	}
	for _, d := range c.Downstream {
		if known, ok := wantDownstream[d.Item]; !ok || known != d.Known {
			t.Errorf("downstream %q known=%v, want listed=%v known=%v", d.Item, d.Known, ok, known)
		}
		if d.Item == "account-service GET /error" && d.Response != "404" {
			t.Errorf("GET /error response = %q, want 404", d.Response)
		}
	}
	if len(c.Libraries) != 1 || c.Libraries[0] != "org/springframework/web/client" {
		t.Errorf("call libraries = %v", c.Libraries)
	}
	if len(c.Guardrails) != 2 {
		t.Errorf("call guardrails = %+v, want callees on payments-api and callers on account-service", c.Guardrails)
	}

	other := got[1]
	if other.Kind != apitypes.FileAccess || other.Count != 5 || !slices.Equal(other.Details, []string{"GET /accounts/{id}"}) {
		t.Errorf("file access = %+v, want the operation opening files in 5 traces", other)
	}

	endpoint := got[2]
	if endpoint.Kind != apitypes.Endpoint || endpoint.Title != "New endpoint GET /wires/limits" || endpoint.Count != 30 ||
		len(endpoint.Guardrails) != 1 || endpoint.Guardrails[0].Item != "GET /wires/limits [http.response.status_code=200]" {
		t.Errorf("endpoint = %+v", endpoint)
	}
}

func TestBuildReleaseChanges_Status(t *testing.T) {
	newCallee := func(held, learned bool, status repo.GuardrailViolationStatus) repo.GuardrailViolationGroup {
		return repo.GuardrailViolationGroup{Service: "checkout", RuleKey: risk.RuleAllowedCallees, Offending: "fraud", Occurrences: 1, MaxScore: 50,
			HeldForReview: held, Learned: learned, Status: status}
	}
	for _, tc := range []struct {
		name     string
		decision repo.UpgradeReviewDecision
		finding  repo.GuardrailViolationGroup
		want     apitypes.ReleaseChangeStatus
	}{
		{name: "learned", finding: newCallee(false, true, repo.GuardrailViolationOpen), want: apitypes.ReleaseChangeStatusLearned},
		{name: "held for review", finding: newCallee(true, false, repo.GuardrailViolationOpen), want: apitypes.ReleaseChangeStatusHeld},
		{name: "rejected alerts", decision: repo.UpgradeRejected, finding: newCallee(true, false, repo.GuardrailViolationOpen), want: apitypes.ReleaseChangeStatusAlerted},
		{name: "attack alerts", finding: newCallee(false, false, repo.GuardrailViolationOpen), want: apitypes.ReleaseChangeStatusAlerted},
		{name: "accepted with the release", decision: repo.UpgradeAccepted, finding: newCallee(true, false, repo.GuardrailViolationAccepted), want: apitypes.ReleaseChangeStatusAccepted},
		{name: "accepted attack", decision: repo.UpgradeAccepted, finding: newCallee(false, false, repo.GuardrailViolationAccepted), want: apitypes.ReleaseChangeStatusAccepted},
		{name: "arrived after the release was accepted", decision: repo.UpgradeAccepted, finding: newCallee(true, false, repo.GuardrailViolationOpen), want: apitypes.ReleaseChangeStatusHeld},
	} {
		got := BuildReleaseChanges(repo.Upgrade{Service: "checkout", ReviewDecision: tc.decision}, nil, []repo.GuardrailViolationGroup{tc.finding},
			func(string) ServiceBehavior { return ServiceBehavior{} }, nil)
		if len(got) != 1 || got[0].Status != tc.want {
			t.Errorf("%s: changes = %+v, want status %s", tc.name, got, tc.want)
		}
	}
}

// A release's drawer shows its own changes, each naming the findings it was
// built from, and lists the possibly related later findings apart. A finding
// that only mentions the release is in neither.
func TestFromUpgradeDetail_SplitsLaterFindingsAndLinksEvidence(t *testing.T) {
	own := repo.AnomalyIssue{TransactionID: 7, Signature: "own", Operation: "POST /refunds", Occurrences: 3, MaxScore: 60, Status: repo.AnomalyIssueOpen, HeldForReview: true,
		TriggeredClasses: []repo.DeviationClass{repo.D7PayloadSize}}
	later := repo.AnomalyIssue{TransactionID: 7, Signature: "later", MaxScore: 90, Status: repo.AnomalyIssueOpen, CausedByTag: "2.4.1", Relation: repo.ReleasePossiblyRelated}
	context := repo.AnomalyIssue{TransactionID: 7, Signature: "context", MaxScore: 90, Status: repo.AnomalyIssueOpen, CausedByTag: "2.4.1", Relation: repo.ReleaseContext}
	callee := repo.GuardrailViolationGroup{Service: "checkout", ScopeKey: "shop/checkout", RuleKey: risk.RuleAllowedCallees, Offending: "fraud", Occurrences: 1, MaxScore: 50,
		HeldForReview: true, Status: repo.GuardrailViolationOpen}
	laterCallee := callee
	laterCallee.Offending, laterCallee.Relation = "ledger", repo.ReleasePossiblyRelated

	got := FromUpgradeDetail(repo.Upgrade{Service: "checkout"}, []repo.AnomalyIssue{own, later, context},
		[]repo.GuardrailViolationGroup{callee, laterCallee}, func(string) ServiceBehavior { return ServiceBehavior{} }, nil)

	keys := func(findings []apitypes.Finding) []string {
		out := make([]string, 0, len(findings))
		for _, f := range findings {
			out = append(out, f.FindingKey)
		}
		slices.Sort(out)
		return out
	}
	ownKey, calleeKey := repo.AnomalyFindingKey(7, "own"), repo.ViolationFindingKey("shop/checkout", risk.RuleAllowedCallees, "fraud")
	if want := []string{ownKey, calleeKey}; !slices.Equal(keys(got.Changes), want) {
		t.Errorf("changes = %v, want %v", keys(got.Changes), want)
	}
	if want := []string{repo.AnomalyFindingKey(7, "later"), repo.ViolationFindingKey("shop/checkout", risk.RuleAllowedCallees, "ledger")}; !slices.Equal(keys(got.Later), want) {
		t.Errorf("later = %v, want %v", keys(got.Later), want)
	}
	if got.Later[0].ReleaseRelation != apitypes.Possible {
		t.Errorf("later relation = %q, want possible", got.Later[0].ReleaseRelation)
	}
	for _, f := range got.Changes {
		if f.ReleaseStatus != apitypes.ReleaseChangeStatusHeld {
			t.Errorf("change %s release status = %q, want held", f.FindingKey, f.ReleaseStatus)
		}
	}
	var linked []string
	for _, c := range got.ReleaseChanges {
		if len(c.FindingKeys) != 1 {
			t.Errorf("change %q finding keys = %v, want one", c.Title, c.FindingKeys)
		}
		linked = append(linked, c.FindingKeys...)
	}
	slices.Sort(linked)
	if want := []string{ownKey, calleeKey}; !slices.Equal(linked, want) {
		t.Errorf("linked findings = %v, want %v", linked, want)
	}
}

func TestFromServiceGuardrail_LearnedFromOnlyForAllowedItems(t *testing.T) {
	got := FromServiceGuardrail(repo.ServiceGuardrail{
		ScopeKey:    "rowan/payments-api",
		RuleLists:   map[repo.RuleKey][]string{risk.RuleAllowedCallees: {"sanctions-svc", "account-service"}},
		RuleModes:   map[repo.RuleKey]repo.RuleMode{risk.RuleAllowedCallees: repo.RuleModeEnforce},
		RuleLearned: map[repo.RuleKey]map[string]string{risk.RuleAllowedCallees: {"account-service": "payments-api 1.1.0", "removed-svc": "payments-api 1.1.0"}},
	})
	if len(got.Rules) != 1 || len(got.Rules[0].LearnedFrom) != 1 || got.Rules[0].LearnedFrom["account-service"] != "payments-api 1.1.0" {
		t.Errorf("rules = %+v, want only account-service learned from payments-api 1.1.0", got.Rules)
	}
}

// sanctions-svc 1.1.0 started checking an external host for list updates: the
// host's plumbing, library and latency, and its guardrail item, are one change.
// New transactions are named by what serves them.
func TestBuildReleaseChanges_GroupsANewHost(t *testing.T) {
	anomaly := releaseAnomaly(t, 3, 100, true,
		[]evidenceEdge{edge("sanctions-svc", "payments.submitted receive", "sanctions-svc", "GET /robots.txt")},
		[]evidencePeer{{Host: "www.treasury.gov", Owner: "sanctions-svc"}},
		[]string{javaLib + "http"})
	anomaly.Operation = "payments.submitted receive"
	violations := []repo.GuardrailViolationGroup{
		{Service: "sanctions-svc", RuleKey: risk.RuleAllowedEgress, Offending: "www.treasury.gov", Occurrences: 15, MaxScore: 60, Learned: true, Status: repo.GuardrailViolationOpen},
		{Service: "sanctions-svc", RuleKey: risk.RuleAllowedTransactions, Offending: "INTERNAL\tsyscall openat", Occurrences: 4, MaxScore: 40, Learned: true, Status: repo.GuardrailViolationOpen},
		{Service: "sanctions-svc", RuleKey: risk.RuleAllowedTransactions, Offending: "HTTP\tGET /stats [http.response.status_code=200]", Occurrences: 4, MaxScore: 40, Learned: true, Status: repo.GuardrailViolationOpen},
	}
	got := BuildReleaseChanges(repo.Upgrade{Service: "sanctions-svc"}, []repo.AnomalyIssue{anomaly}, violations, func(string) ServiceBehavior { return ServiceBehavior{} }, nil)
	titles := make([]string, 0, len(got))
	for _, c := range got {
		titles = append(titles, c.Title)
	}
	want := []string{"sanctions-svc → www.treasury.gov", "New endpoint GET /stats", "New operation syscall openat"}
	if !slices.Equal(titles, want) {
		t.Fatalf("changes = %v, want %v", titles, want)
	}
	if host := got[0]; len(host.Guardrails) != 1 || len(host.Libraries) != 1 || len(host.Details) != 0 {
		t.Errorf("host change = %+v, want its guardrail and library on it, nothing left over", host)
	}
}

// settlement-worker 1.1.0's calls were not linked to the called services, so
// they show only as egress to in-cluster names: each is still a new call, with
// the called service's own behaviour inside it.
func TestBuildReleaseChanges_UnlinkedCallsAreCalls(t *testing.T) {
	anomaly := releaseAnomaly(t, 5, 100, true, nil,
		[]evidencePeer{
			{Host: "account-service.rowan.svc.cluster.local", Port: 8080, Owner: "settlement-worker"},
			{Host: "postgres.rowan.svc.cluster.local", Port: 5432, Owner: "account-service"},
		},
		[]string{javaLib + "org/springframework/web/client", javaLib + "org/hibernate"})
	anomaly.Operation = "settle"
	violations := []repo.GuardrailViolationGroup{
		{Service: "settlement-worker", RuleKey: risk.RuleAllowedCallees, Offending: "account-service", Occurrences: 150, MaxScore: 55, Learned: true, Status: repo.GuardrailViolationOpen},
		{Service: "account-service", RuleKey: risk.RuleAllowedCallers, Offending: "settlement-worker", Occurrences: 150, MaxScore: 60, Learned: true, Status: repo.GuardrailViolationOpen,
			Operation: "GET /accounts/{id} [http.response.status_code=200]"},
	}
	known := func(service string) ServiceBehavior {
		if service == "account-service" {
			return ServiceBehavior{
				Operations: map[string]bool{"GET /accounts/{id} [http.response.status_code=200]": true},
				Peers:      map[string]bool{PeerKey("postgres.rowan.svc.cluster.local", 5432): true},
				Libraries:  map[string]bool{javaLib + "org/hibernate": true},
			}
		}
		return ServiceBehavior{}
	}
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{anomaly}, violations, known, nil)
	if len(got) != 1 {
		t.Fatalf("changes = %+v, want one call", got)
	}
	c := got[0]
	if c.Kind != apitypes.Call || c.Title != "settlement-worker settle → account-service GET /accounts/{id}" || len(c.Guardrails) != 2 ||
		!slices.Equal(c.Libraries, []string{"org/springframework/web/client"}) || len(c.Downstream) != 2 {
		t.Errorf("call = %+v", c)
	}
}

// A function the called service already runs shows up in the caller's trace only
// because of the call, so it is the call's usual handling, not a change in how
// the caller's own transaction behaves. A function no called service knows is.
func TestBuildReleaseChanges_CalleeFunctionsBelongToTheCall(t *testing.T) {
	const getAccount = "com.rowan.account.web.AccountController.getAccount"
	build := func(sites ...evidenceSite) []apitypes.ReleaseChange {
		t.Helper()
		anomaly := releaseAnomaly(t, 7, 100, true, nil,
			[]evidencePeer{{Host: "account-service.rowan.svc.cluster.local", Port: 8080, Owner: "settlement-worker"}}, nil)
		anomaly.Operation = "settle"
		anomaly.TriggeredClasses = []repo.DeviationClass{repo.D2Egress, repo.D4ArgsReturns}
		raw, err := json.Marshal(map[string]any{
			string(repo.D2Egress):      map[string]any{"new_peers": []evidencePeer{{Host: "account-service.rowan.svc.cluster.local", Port: 8080, Owner: "settlement-worker"}}},
			string(repo.D4ArgsReturns): map[string]any{"new_deviations": sites},
		})
		if err != nil {
			t.Fatal(err)
		}
		anomaly.Evidence = raw
		// The caller violation is counted on account-service, twice per trace.
		violations := []repo.GuardrailViolationGroup{{Service: "account-service", RuleKey: risk.RuleAllowedCallers, Offending: "settlement-worker",
			Occurrences: 14, MaxScore: 60, HeldForReview: true, Status: repo.GuardrailViolationOpen}}
		return BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{anomaly}, violations, func(service string) ServiceBehavior {
			if service == "account-service" {
				return ServiceBehavior{Operations: map[string]bool{"GET /accounts/{id}": true}, Sites: map[string]bool{getAccount: true}}
			}
			return ServiceBehavior{}
		}, nil)
	}

	got := build(evidenceSite{Site: getAccount, Kind: evidenceNewSite})
	if len(got) != 1 || got[0].Kind != apitypes.Call {
		t.Fatalf("changes = %+v, want only the call", got)
	}
	want := []apitypes.ReleaseDownstreamItem{{Item: "function AccountController.getAccount", Known: true}}
	if !slices.Equal(got[0].Downstream, want) {
		t.Errorf("downstream = %+v, want %+v", got[0].Downstream, want)
	}
	if got[0].Count != 7 {
		t.Errorf("count = %d, want the release's 7 traces, not account-service's 14 spans", got[0].Count)
	}

	got = build(evidenceSite{Site: getAccount, Kind: evidenceNewSite}, evidenceSite{Site: "com.rowan.settle.SettlementConsumer.settle", Kind: "arg"})
	if !slices.ContainsFunc(got, func(c apitypes.ReleaseChange) bool { return c.Kind == apitypes.ChangedBehavior }) {
		t.Errorf("changes = %+v, want settle's own argument change kept as changed behavior", got)
	}
}

// settle now calls account-service and sanctions-svc in one trace: a library no
// called service is known for could be either's or settle's own, so it stays
// with the release instead of landing on one of the calls.
func TestBuildReleaseChanges_LibraryOfSeveralCallsStaysWithTheRelease(t *testing.T) {
	anomaly := releaseAnomaly(t, 5, 100, true, []evidenceEdge{
		edge("settlement-worker", "settle", "account-service", "GET /accounts/{id}"),
		edge("settlement-worker", "settle", "sanctions-svc", "POST /screen"),
	}, nil, []string{"main.(Screener).Screen"})
	anomaly.Operation = "settle"
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{anomaly}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, nil)
	for _, c := range got {
		if c.Kind == apitypes.Call && len(c.Libraries) != 0 {
			t.Errorf("call %q libraries = %v, want none", c.Title, c.Libraries)
		}
		if c.Kind == apitypes.Other && !slices.Equal(c.Details, []string{"library main.(Screener).Screen"}) {
			t.Errorf("other details = %v", c.Details)
		}
	}
	if len(got) != 3 {
		t.Errorf("changes = %+v, want the two calls and the library", got)
	}
}

// With the sample trace at hand, each client library of settle joins the calls
// its spans make; one no span ties to a call still stays with the release.
func TestBuildReleaseChanges_LibraryJoinsTheCallsItsSpansMake(t *testing.T) {
	anomaly := releaseAnomaly(t, 5, 100, true, []evidenceEdge{
		edge("settlement-worker", "settle", "account-service", "GET /accounts/{id}"),
		edge("settlement-worker", "settle", "sanctions-svc", "POST /screen"),
	}, []evidencePeer{{Host: "kafka.rowan.svc.cluster.local", Owner: "settlement-worker"}},
		[]string{javaLib + "sun/net/www/protocol/http", javaLib + "org/apache/kafka/clients/producer", javaLib + "org/slf4j"})
	anomaly.Operation = "settle"
	libraryCalls := func(repo.AnomalyIssue) map[string][]string {
		return map[string][]string{
			javaLib + "sun/net/www/protocol/http":         {"account-service", "sanctions-svc"},
			javaLib + "org/apache/kafka/clients/producer": {"kafka"},
		}
	}
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{anomaly}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, libraryCalls)
	libraries := map[string][]string{}
	for _, c := range got {
		libraries[c.Title] = append(c.Libraries, c.Details...)
	}
	want := map[string][]string{
		"settlement-worker settle → account-service GET /accounts/{id}": {"sun/net/www/protocol/http"},
		"settlement-worker settle → sanctions-svc POST /screen":         {"sun/net/www/protocol/http"},
		"settlement-worker settle → kafka":                              {"org/apache/kafka/clients/producer"},
		"Other changes":                                                 {"library org/slf4j"},
	}
	if len(libraries) != len(want) {
		t.Fatalf("changes = %v, want %v", libraries, want)
	}
	for title, libs := range want {
		if !slices.Equal(libraries[title], libs) {
			t.Errorf("%s libraries = %v, want %v", title, libraries[title], libs)
		}
	}
}

// On EKS settle's calls to account-service and Kafka were not linked to the
// called services, so both show only as egress. The published topic names
// neither, and a library joins the call its spans make even in a trace where
// that call is not new.
func TestBuildReleaseChanges_UnlinkedCallsKeepTheirOwnTopicAndLibraries(t *testing.T) {
	peers := []evidencePeer{
		{Host: "account-service.rowan.svc.cluster.local", Port: 8080, Owner: "settlement-worker"},
		{Host: "kafka.rowan.svc.cluster.local", Owner: "settlement-worker"},
	}
	both := releaseAnomaly(t, 5, 100, true, []evidenceEdge{edge("settlement-worker", "settle", "settlement-worker", "settlements.completed publish")},
		peers, []string{javaLib + "sun/net/www/protocol/http"})
	both.Operation = "settle"
	screen := releaseAnomaly(t, 3, 100, true, []evidenceEdge{edge("settlement-worker", "settle", "sanctions-svc", "POST /screen")},
		nil, []string{javaLib + "org/apache/kafka/clients/producer"})
	screen.Operation = "settle"
	libraryCalls := func(repo.AnomalyIssue) map[string][]string {
		return map[string][]string{
			javaLib + "sun/net/www/protocol/http":         {"account-service", "sanctions-svc"},
			javaLib + "org/apache/kafka/clients/producer": {"kafka"},
		}
	}
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{screen, both}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, libraryCalls)
	libraries := map[string][]string{}
	for _, c := range got {
		libraries[c.Title] = append(c.Libraries, c.Details...)
	}
	want := map[string][]string{
		"settlement-worker settle → account-service":            {"sun/net/www/protocol/http"},
		"settlement-worker settle → kafka":                      {"org/apache/kafka/clients/producer"},
		"settlement-worker settle → sanctions-svc POST /screen": {"sun/net/www/protocol/http"},
	}
	if len(libraries) != len(want) {
		t.Fatalf("changes = %v, want %v", libraries, want)
	}
	for title, libs := range want {
		if !slices.Equal(libraries[title], libs) {
			t.Errorf("%s libraries = %v, want %v", title, libraries[title], libs)
		}
	}
}

// A library whose spans lead to no call of the release, like an HTTP client
// reaching an external host, stays with the finding's only new call.
func TestBuildReleaseChanges_LibraryOfTheOnlyCallWhenItsSpansNameNone(t *testing.T) {
	stripe := releaseAnomaly(t, 3, 100, true, nil,
		[]evidencePeer{{Host: "api.stripe.com", Port: 443, Owner: "settlement-worker"}}, []string{javaLib + "java/net/http"})
	stripe.Operation = "settle"
	libraryCalls := func(repo.AnomalyIssue) map[string][]string {
		return map[string][]string{javaLib + "java/net/http": {"api"}}
	}
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{stripe}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, libraryCalls)
	if len(got) != 1 || got[0].Title != "settlement-worker → api.stripe.com:443" || !slices.Equal(got[0].Libraries, []string{"java/net/http"}) {
		t.Fatalf("changes = %+v, want the Stripe call with java/net/http", got)
	}
}

func TestLibraryCalls(t *testing.T) {
	spans := []engine.SpanView{
		{SpanID: "root", Service: "settlement-worker", Kind: "CONSUMER", Scope: "kafka/consumer@v0.1.0"},
		{SpanID: "rest", ParentSpanID: "root", Service: "settlement-worker", Kind: "INTERNAL", Scope: "spring/web/client@v0.1.0"},
		{SpanID: "http", ParentSpanID: "rest", Service: "settlement-worker", Kind: "CLIENT", Scope: "sun/net/http@v0.1.0",
			Attrs: []engine.KV{{Key: "server.address", Value: "account-service.rowan.svc.cluster.local"}}},
		{SpanID: "server", ParentSpanID: "http", Service: "account-service", Kind: "SERVER", Scope: "spring/web/servlet@v0.1.0"},
		{SpanID: "db", ParentSpanID: "server", Service: "account-service", Kind: "CLIENT", Scope: "java/sql@v0.1.0",
			Attrs: []engine.KV{{Key: "server.address", Value: "postgres.rowan.svc.cluster.local"}}},
		{SpanID: "screen", ParentSpanID: "root", Service: "settlement-worker", Kind: "CLIENT", Scope: "sun/net/http@v0.1.0",
			Attrs: []engine.KV{{Key: "server.address", Value: "sanctions-svc.rowan.svc.cluster.local"}}},
		{SpanID: "publish", ParentSpanID: "root", Service: "settlement-worker", Kind: "PRODUCER", Scope: "kafka/producer@v0.1.0",
			Attrs: []engine.KV{{Key: "server.address", Value: "kafka.rowan.svc.cluster.local"}}},
	}
	got := LibraryCalls(spans, "settlement-worker")
	want := map[string][]string{"spring/web/client": {"account-service"}, "sun/net/http": {"account-service", "sanctions-svc"}, "kafka/producer": {"kafka"}}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("library calls = %v, want %v (the consumer span reaches both, so says nothing)", got, want)
	}
}

// settle's new database access names the table. When the newly called service
// already runs it, it is that service's usual handling of the call instead.
func TestBuildReleaseChanges_DatabaseQueries(t *testing.T) {
	build := func(known ServiceBehavior) []apitypes.ReleaseChange {
		t.Helper()
		anomaly := releaseAnomaly(t, 4, 90, false, []evidenceEdge{edge("settlement-worker", "settle", "account-service", "GET /accounts/{id}")}, nil, nil)
		anomaly.Operation = "settle"
		anomaly.TriggeredClasses = []repo.DeviationClass{repo.D1CallEdges, repo.D6DBAccess}
		anomaly.Evidence = json.RawMessage(`{"D1_call_edges":{"new_edges":[{"from":{"svc":"settlement-worker","op":"settle"},"to":{"svc":"account-service","op":"GET /accounts/{id}"}}]},
			"D6_db_access":{"new_accesses":[{"system":"postgresql","table":"accounts","op":"SELECT"},{"system":"postgresql"}]}}`)
		return BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{anomaly}, nil, func(service string) ServiceBehavior {
			if service == "account-service" {
				return known
			}
			return ServiceBehavior{}
		}, nil)
	}

	got := build(ServiceBehavior{})
	i := slices.IndexFunc(got, func(c apitypes.ReleaseChange) bool { return c.Kind == apitypes.ChangedBehavior })
	if i < 0 || !slices.Equal(got[i].Details, []string{"New database query SELECT accounts"}) {
		t.Errorf("changes = %+v, want settle's new query naming its table", got)
	}

	got = build(ServiceBehavior{Queries: map[string]bool{"SELECT accounts": true}})
	if len(got) != 1 || got[0].Kind != apitypes.Call || !slices.Equal(got[0].Downstream, []apitypes.ReleaseDownstreamItem{{Item: "query SELECT accounts", Known: true}}) {
		t.Errorf("changes = %+v, want only the call, with account-service's query as its usual handling", got)
	}
}

// After payments-api's new call is learned, a later trace deviates only on what
// the call brought along - account-service's plumbing, a library, latency - and
// that stays with the call.
func TestBuildReleaseChanges_LaterTracesJoinTheLearnedCall(t *testing.T) {
	first := releaseAnomaly(t, 30, 100, true, []evidenceEdge{
		edge("payments-api", "POST /wires", "account-service", "GET /accounts/{id}"),
	}, nil, nil)
	later := releaseAnomaly(t, 4, 80, true, []evidenceEdge{
		edge("payments-api", "POST /wires", "payments-api", "GET /accounts/{id}"),
		edge("account-service", "getAccount", "account-service", "postgresql"),
	}, nil, []string{javaLib + "org/springframework/web/client"})
	later.TriggeredClasses = append(later.TriggeredClasses, repo.D3Latency)
	var ev map[string]any
	if err := json.Unmarshal(later.Evidence, &ev); err != nil {
		t.Fatal(err)
	}
	ev[string(repo.D3Latency)] = map[string]any{"latency_p99": 16383, "latency_us": 682232}
	later.Evidence, _ = json.Marshal(ev)
	plumbing := releaseAnomaly(t, 2, 60, true, []evidenceEdge{
		edge("payments-api", "GET /accounts/{id}", "payments-api", "GET /accounts/{id}"),
	}, nil, []string{javaLib + "org/springframework/web/client"})

	// Latency alone does not say which call caused it.
	slow := releaseAnomaly(t, 20, 70, true, nil, nil, nil)
	slow.TriggeredClasses = []repo.DeviationClass{repo.D3Latency}
	slow.Evidence = json.RawMessage(`{"D3_latency":{"latency_p99":16383,"latency_us":356676}}`)

	got := BuildReleaseChanges(repo.Upgrade{Service: "payments-api"}, []repo.AnomalyIssue{later, plumbing, slow, first}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, nil)
	if len(got) != 2 || got[1].Kind != apitypes.ChangedBehavior || got[1].Count != 20 {
		t.Fatalf("changes = %+v, want the call and the slower POST /wires", got)
	}
	c := got[0]
	if c.Kind != apitypes.Call || c.Count != 36 || c.Latency == nil || c.Latency.ObservedUs != 682232 ||
		!slices.Equal(c.Libraries, []string{"org/springframework/web/client"}) ||
		len(c.Downstream) != 1 || c.Downstream[0].Item != "getAccount → postgresql" {
		t.Errorf("call = %+v", c)
	}
}

// What an existing transaction does differently - latency with no new call to
// explain it, payload, arguments - is one row for that transaction.
func TestBuildReleaseChanges_ChangedBehavior(t *testing.T) {
	latency := releaseAnomaly(t, 20, 70, true, nil, nil, nil)
	latency.Operation = "settle"
	latency.TriggeredClasses = []repo.DeviationClass{repo.D3Latency, repo.D7PayloadSize}
	latency.Evidence = json.RawMessage(`{"D3_latency":{"latency_p99":2047,"latency_us":177447},"D7_payload_size":{"response_body_size":4200,"response_p99":1800}}`)
	args := releaseAnomaly(t, 3, 50, true, nil, nil, nil)
	args.Operation = "settle"
	args.TriggeredClasses = []repo.DeviationClass{repo.D4ArgsReturns, repo.D7PayloadSize}
	args.Evidence = json.RawMessage(`{}`)
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{latency, args}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, nil)
	if len(got) != 1 {
		t.Fatalf("changes = %+v, want one row for settle", got)
	}
	b := got[0]
	if b.Kind != apitypes.ChangedBehavior || b.Title != "settle" || b.Count != 23 || b.Latency == nil || b.Latency.ObservedUs != 177447 {
		t.Errorf("behavior = %+v", b)
	}
	if b.Payload == nil || b.Payload.Direction != apitypes.Response || b.Payload.ObservedBytes != 4200 || b.Payload.BaselineBytes != 1800 {
		t.Errorf("payload = %+v, want the response that grew", b.Payload)
	}
	// The args finding carried no sizes, so its payload change stays a line.
	if !slices.Equal(b.Details, []string{"Arguments or return values changed shape", "Payload size above baseline"}) {
		t.Errorf("details = %v", b.Details)
	}
}

// The kernel library alone only says a syscall span was recorded somewhere, as
// in a JVM's warm-up: without a "→ syscall openat" edge naming the operation,
// it is no file access.
func TestBuildReleaseChanges_KernelLibraryAloneIsNoFileAccess(t *testing.T) {
	anomaly := releaseAnomaly(t, 1, 40, true, nil, nil, []string{"github.com/odigos-io/ebpf-core/pkg/instrumentors/kernel"})
	anomaly.Operation = "settle"
	got := BuildReleaseChanges(repo.Upgrade{Service: "settlement-worker"}, []repo.AnomalyIssue{anomaly}, nil, func(string) ServiceBehavior { return ServiceBehavior{} }, nil)
	for _, c := range got {
		if c.Kind == apitypes.FileAccess {
			t.Errorf("changes = %+v, want no file access from the kernel library alone", got)
		}
	}
}

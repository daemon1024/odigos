package apimap

import (
	"errors"
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

func sampleRecommendation() repo.Recommendation {
	return repo.Recommendation{
		ID:            "rec-1",
		Kind:          repo.RecommendationKindAttributeCorrelation,
		Scope:         repo.ScopeTransaction,
		ScopeKey:      "42",
		TransactionID: 42,
		State:         repo.RecommendationOpen,
		Rank:          0,
		Service:       "edge-gateway",
		Namespace:     "bank",
		Operation:     "POST /accounts",
		TxKind:        repo.KindHTTP,
		Spec: repo.CorrelationSpec{
			Name:     "principal-matches-account",
			Left:     repo.CorrelationSelector{Service: "edge-gateway", Span: "resolvePrincipal", Attr: "return.value", Extract: `^client-(\d+)$`},
			Right:    repo.CorrelationSelector{Service: "account-service", Span: "getAccount", Attr: "arg.0"},
			Relation: repo.CorrelationEquals,
			Severity: "critical",
		},
		Transform:   "core",
		Observed:    40,
		Held:        40,
		Distinct:    31,
		SampleCount: 50,
		Examples:    []repo.RecommendationExample{{TraceID: "t1", LeftValue: "1001", RightValue: "1001", ObservedAt: time.Unix(1_700_000_000, 0)}},
		MinedAt:     time.Unix(1_700_000_100, 0),
	}
}

func TestFromRecommendation_WireShape(t *testing.T) {
	rec := sampleRecommendation()
	out := FromRecommendation(engine.RecommendationView{Recommendation: rec, AlreadyCovered: true})

	assertKeys(t, jsonKeys(t, out), "id", "kind", "state", "stale", "holds", "rank", "scope", "scope_key", "transaction_id", "transaction_kind",
		"service", "namespace", "operation", "title", "summary", "why_it_matters", "spec", "transform", "confidence", "examples",
		"already_covered", "mined_at", "created_at", "updated_at")
	if out.Id != "rec-1" || out.Kind != apitypes.RecommendationKindAttributeCorrelation || out.State != apitypes.RecommendationStateOpen || !out.AlreadyCovered {
		t.Fatalf("identity fields = %+v", out)
	}
	if out.Scope != apitypes.PolicyScopeTransaction || out.ScopeKey != "42" || out.TransactionId != 42 {
		t.Fatalf("scope fields = %s/%s/%d", out.Scope, out.ScopeKey, out.TransactionId)
	}
	if out.Title != "edge-gateway/resolvePrincipal return.value matches account-service/getAccount arg.0" {
		t.Fatalf("title = %q", out.Title)
	}
	if out.Summary != "return.value on resolvePrincipal (edge-gateway) matches arg.0 on getAccount (account-service)." {
		t.Fatalf("summary = %q", out.Summary)
	}
	recContains := rec
	recContains.Transform = "contains"
	if got := FromRecommendation(engine.RecommendationView{Recommendation: recContains}).Summary; got != "return.value on resolvePrincipal (edge-gateway) is included in arg.0 on getAccount (account-service)." {
		t.Fatalf("contains summary = %q", got)
	}
	if out.Spec.Left.Extract != `^client-(\d+)$` || out.Spec.Right.Attr != "arg.0" || out.Spec.Relation != apitypes.Equals {
		t.Fatalf("spec = %+v", out.Spec)
	}
	if len(out.Examples) != 1 || out.Examples[0].TraceId != "t1" || out.Examples[0].LeftValue != "1001" {
		t.Fatalf("examples = %+v", out.Examples)
	}
	// Same-service relations drop the service from the title.
	rec.Spec.Right.Service = "edge-gateway"
	if got := FromRecommendation(engine.RecommendationView{Recommendation: rec}).Title; got != "resolvePrincipal return.value matches getAccount arg.0" {
		t.Fatalf("same-service title = %q", got)
	}
}

// A service_guardrail recommendation shares the envelope and omits the
// correlation-only fields; its confidence sums the rules' live counters.
func TestFromRecommendation_ServiceGuardrailWireShape(t *testing.T) {
	since := time.Unix(1_700_000_000, 0)
	rec := repo.Recommendation{
		ID: "sg-1", Kind: repo.RecommendationKindServiceGuardrail, Scope: repo.ScopeService, ScopeKey: "bank/edge-gateway",
		State: repo.RecommendationOpen, Service: "edge-gateway", Namespace: "bank", SampleCount: 3,
		Rules: []repo.RecommendationRule{
			{Rule: risk.RuleAllowedCallees, Items: []string{"account-service"}, LiveChecked: 60, LiveSince: since, LiveLast: since.Add(time.Hour)},
			{Rule: risk.RuleAllowedEgress, LiveChecked: 10, LiveViolated: 1, LiveSince: since.Add(time.Minute), LiveLast: since.Add(2 * time.Hour)},
		},
	}
	out := FromRecommendation(engine.RecommendationView{Recommendation: rec})

	assertKeys(t, jsonKeys(t, out), "id", "kind", "state", "stale", "holds", "rank", "scope", "scope_key", "service", "namespace",
		"title", "summary", "why_it_matters", "confidence", "rules", "mined_at", "created_at", "updated_at")
	if out.Kind != apitypes.RecommendationKindServiceGuardrail || out.Scope != apitypes.PolicyScopeService || out.Spec != nil || out.TransactionId != 0 {
		t.Fatalf("envelope = %+v", out)
	}
	if out.Title != "Lock down edge-gateway" || len(out.Rules) != 2 || out.Rules[0].Label != "Allowed callees" {
		t.Fatalf("title/rules = %q %+v", out.Title, out.Rules)
	}
	if out.Summary != "Apply to raise a finding for any callee outside the 1 observed or any external host." {
		t.Fatalf("summary = %q", out.Summary)
	}
	rec.State, rec.AppliedRules = repo.RecommendationApplied, []repo.RuleKey{risk.RuleAllowedEgress}
	applied := FromRecommendation(engine.RecommendationView{Recommendation: rec})
	if applied.Title != "edge-gateway locked down" || applied.Summary != "Raises a finding for any external host." {
		t.Fatalf("applied title/summary = %q %q", applied.Title, applied.Summary)
	}
	c := out.Confidence
	if c.SampleCount != 3 || c.LiveHeld != 69 || c.LiveBroken != 1 || !c.LiveSince.Equal(since) || !c.LiveLast.Equal(since.Add(2*time.Hour)) {
		t.Fatalf("confidence = %+v", c)
	}
}

func TestServiceGuardrailSummary_EmptyListsStillFire(t *testing.T) {
	rec := repo.Recommendation{
		Kind: repo.RecommendationKindServiceGuardrail, State: repo.RecommendationOpen, Service: "edge-gateway",
		Rules: []repo.RecommendationRule{
			{Rule: risk.RuleAllowedCallers},
			{Rule: risk.RuleAllowedCallees, Items: []string{"account-service", "pricing"}},
			{Rule: risk.RuleAllowedEgress},
		},
	}
	got := FromRecommendation(engine.RecommendationView{Recommendation: rec}).Summary
	want := "Apply to raise a finding for any caller, any callee outside the 2 observed, or any external host."
	if got != want {
		t.Fatalf("summary = %q", got)
	}
}

func TestServiceGuardrailSummary_AppliedWithNoRules(t *testing.T) {
	rec := repo.Recommendation{Kind: repo.RecommendationKindServiceGuardrail, Service: "shop", State: repo.RecommendationApplied}
	if got := FromRecommendation(engine.RecommendationView{Recommendation: rec}).Summary; got != "Guardrail is on." {
		t.Fatalf("applied coverage with no rules = %q", got)
	}
}

func TestFromRecommendation_StaleAndHolds(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name        string
		mutate      func(*repo.Recommendation)
		stale, hold bool
	}{
		{"recommended a day ago, no live trace yet", func(r *repo.Recommendation) { r.CreatedAt = now.Add(-24 * time.Hour) }, false, true},
		{"recommended 8 days ago, no live trace", func(r *repo.Recommendation) { r.CreatedAt = now.Add(-8 * 24 * time.Hour) }, true, true},
		{"live trace a day ago", func(r *repo.Recommendation) {
			r.CreatedAt, r.LiveHeld, r.LiveLast = now.Add(-30*24*time.Hour), 10, now.Add(-24*time.Hour)
		}, false, true},
		{"last live trace 8 days ago", func(r *repo.Recommendation) {
			r.CreatedAt, r.LiveHeld, r.LiveLast = now.Add(-30*24*time.Hour), 10, now.Add(-8*24*time.Hour)
		}, true, true},
		{"mined out", func(r *repo.Recommendation) { r.CreatedAt, r.Stale = now, true }, true, true},
		{"held on 99 of 100", func(r *repo.Recommendation) { r.CreatedAt, r.LiveHeld, r.LiveBroken, r.LiveLast = now, 99, 1, now }, false, true},
		{"held on 98 of 100", func(r *repo.Recommendation) { r.CreatedAt, r.LiveHeld, r.LiveBroken, r.LiveLast = now, 98, 2, now }, false, false},
		{"applied long ago, half broke", func(r *repo.Recommendation) {
			r.State, r.CreatedAt, r.LiveHeld, r.LiveBroken, r.LiveLast = repo.RecommendationApplied, now.Add(-30*24*time.Hour), 5, 5, now.Add(-30*24*time.Hour)
		}, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := sampleRecommendation()
			c.mutate(&rec)
			out := FromRecommendation(engine.RecommendationView{Recommendation: rec})
			if out.Stale != c.stale || out.Holds != c.hold {
				t.Fatalf("stale, holds = %v, %v; want %v, %v", out.Stale, out.Holds, c.stale, c.hold)
			}
			if out.Confidence.HoldRatio != float64(rec.Held)/float64(rec.Observed) {
				t.Fatalf("hold ratio = %v", out.Confidence.HoldRatio)
			}
		})
	}
}

func TestRecommendationBulkAndApplyMapping(t *testing.T) {
	res := FromRecommendationBulkResult(engine.RecommendationBulkResult{
		Done:   2,
		Errors: []engine.RecommendationItemError{{ID: "x", Err: errors.New("boom")}},
	})
	if res.Done != 2 || res.Failed != 1 || res.Errors[0].Id != "x" || res.Errors[0].Error != "boom" {
		t.Fatalf("bulk result = %+v", res)
	}

	items := ToRecommendationApplyItems(apitypes.RecommendationApplyRequest{Items: []apitypes.RecommendationApplyItem{
		{Id: " a "},
		{Id: "b", Spec: &apitypes.CorrelationSpec{
			Name:     "edited",
			Left:     apitypes.CorrelationSelector{Service: "s", Span: "p", Attr: "x", Extract: `(\d+)`},
			Right:    apitypes.CorrelationSelector{Service: "s", Span: "q", Attr: "y"},
			Relation: apitypes.NotEquals,
			Severity: apitypes.SeverityHigh,
		}},
		{Id: "sg-1", Rules: []string{" allowed_callees ", "", "allowed_egress"}},
	}})
	if len(items) != 3 || items[0].ID != "a" || items[0].Spec != nil || len(items[0].Rules) != 0 {
		t.Fatalf("items = %+v", items)
	}
	if items[1].Spec == nil || items[1].Spec.Name != "edited" || items[1].Spec.Relation != repo.CorrelationNotEquals || items[1].Spec.Left.Extract != `(\d+)` || items[1].Spec.Severity != "high" {
		t.Fatalf("edited spec = %+v", items[1].Spec)
	}
	if len(items[2].Rules) != 2 || items[2].Rules[0] != risk.RuleAllowedCallees || items[2].Rules[1] != risk.RuleAllowedEgress {
		t.Fatalf("service apply subset = %v", items[2].Rules)
	}

	preview := FromRecommendationPreview(engine.RecommendationPreview{SampleCount: 10, Observed: 8, Held: 6, Distinct: 5,
		CounterExamples: []repo.RecommendationExample{{TraceID: "bad", LeftValue: "1", RightValue: "2"}}})
	if preview.HoldRatio != 0.75 || len(preview.CounterExamples) != 1 || preview.CounterExamples[0].TraceId != "bad" {
		t.Fatalf("preview = %+v", preview)
	}
}

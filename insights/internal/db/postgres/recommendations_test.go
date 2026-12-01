package postgres_test

import (
	"context"
	"math/rand"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

// The list hides open recommendations no live trace reached in a week, and those
// that held on less than 99% of their live traces, only when asked; applied
// ones always stay.
func TestListRecommendations_HidesInactiveAndNotHolding(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	now := time.Now()
	txID := rand.Int63()
	rec := func(id string, state repo.RecommendationState, created time.Time) repo.Recommendation {
		return repo.Recommendation{
			ID: id, Kind: repo.RecommendationKindAttributeCorrelation, TransactionID: txID, State: state, CreatedAt: created,
			Spec: repo.CorrelationSpec{Left: repo.CorrelationSelector{Service: "a", Span: id, Attr: "x"}, Right: repo.CorrelationSelector{Service: "b", Span: id, Attr: "y"}},
		}
	}
	recs := []repo.Recommendation{
		rec("fresh", repo.RecommendationOpen, now),
		rec("never-seen", repo.RecommendationOpen, now.Add(-8*24*time.Hour)),
		rec("seen-today", repo.RecommendationOpen, now.Add(-30*24*time.Hour)),
		rec("seen-long-ago", repo.RecommendationOpen, now.Add(-30*24*time.Hour)),
		rec("broke", repo.RecommendationOpen, now),
		rec("applied", repo.RecommendationApplied, now.Add(-30*24*time.Hour)),
	}
	if err := r.UpsertRecommendations(ctx, recs); err != nil {
		t.Fatal(err)
	}
	live := func(id string, held, broken int64, last time.Time) repo.RecommendationLiveDelta {
		return repo.RecommendationLiveDelta{ID: id, TransactionID: txID, Held: held, Broken: broken, FirstAt: last, LastAt: last}
	}
	if err := r.AddRecommendationLiveCounts(ctx, []repo.RecommendationLiveDelta{
		live("seen-today", 100, 0, now),
		live("seen-long-ago", 100, 0, now.Add(-8*24*time.Hour)),
		live("broke", 98, 2, now),
	}); err != nil {
		t.Fatal(err)
	}

	ids := func(filter repo.RecommendationFilter) []string {
		t.Helper()
		filter.TransactionID = txID
		got, err := r.ListRecommendations(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(got))
		for _, g := range got {
			out = append(out, g.ID)
		}
		slices.Sort(out)
		return out
	}
	cases := []struct {
		name   string
		filter repo.RecommendationFilter
		want   []string
	}{
		{"everything", repo.RecommendationFilter{}, []string{"applied", "broke", "fresh", "never-seen", "seen-long-ago", "seen-today"}},
		{"what is offered", repo.RecommendationFilter{HideInactive: true, HideNotHolding: true}, []string{"applied", "fresh", "seen-today"}},
		{"with inactive", repo.RecommendationFilter{HideNotHolding: true}, []string{"applied", "fresh", "never-seen", "seen-long-ago", "seen-today"}},
		{"with not holding", repo.RecommendationFilter{HideInactive: true}, []string{"applied", "broke", "fresh", "seen-today"}},
	}
	for _, c := range cases {
		if got := ids(c.filter); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A card's rule shows only the live counts checked against its current list,
// even when a replica still holding the old list keeps counting.
func TestGetRecommendation_CountsOnlyTheCurrentList(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	now := time.Now()
	id := "card-" + strconv.FormatInt(rand.Int63(), 36)
	card := func(callers ...string) repo.Recommendation {
		return repo.Recommendation{
			ID: id, Kind: repo.RecommendationKindServiceGuardrail, Scope: repo.ScopeService, ScopeKey: "ns/svc",
			Namespace: "ns", Service: "svc", State: repo.RecommendationOpen,
			Rules: []repo.RecommendationRule{{Rule: risk.RuleAllowedCallers, Items: callers, ListHash: repo.RuleListHash(callers)}},
		}
	}
	live := func(listHash string, held, broken int64) repo.RecommendationLiveDelta {
		return repo.RecommendationLiveDelta{
			ID: id, Scope: repo.ScopeService, ScopeKey: "ns/svc", Rule: risk.RuleAllowedCallers, ListHash: listHash,
			Held: held, Broken: broken, FirstAt: now, LastAt: now,
		}
	}
	callers := func() repo.RecommendationRule {
		t.Helper()
		got, ok, err := r.GetRecommendation(ctx, id)
		if err != nil || !ok {
			t.Fatalf("get: ok=%v err=%v", ok, err)
		}
		return got.Rules[0]
	}

	before := card("payments-api")
	if err := r.UpsertRecommendations(ctx, []repo.Recommendation{before}); err != nil {
		t.Fatal(err)
	}
	if err := r.AddRecommendationLiveCounts(ctx, []repo.RecommendationLiveDelta{live(before.Rules[0].ListHash, 10, 5)}); err != nil {
		t.Fatal(err)
	}
	if got := callers(); got.LiveChecked != 15 || got.LiveViolated != 5 {
		t.Fatalf("before: checked=%d violated=%d, want 15/5", got.LiveChecked, got.LiveViolated)
	}

	after := card("alloy", "payments-api")
	if err := r.UpsertRecommendations(ctx, []repo.Recommendation{after}); err != nil {
		t.Fatal(err)
	}
	if err := r.AddRecommendationLiveCounts(ctx, []repo.RecommendationLiveDelta{
		live(before.Rules[0].ListHash, 0, 3),
		live(after.Rules[0].ListHash, 7, 0),
	}); err != nil {
		t.Fatal(err)
	}
	if got := callers(); got.LiveChecked != 7 || got.LiveViolated != 0 {
		t.Fatalf("after: checked=%d violated=%d, want 7/0", got.LiveChecked, got.LiveViolated)
	}
}

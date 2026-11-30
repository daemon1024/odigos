package postgres_test

import (
	"context"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/repo"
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

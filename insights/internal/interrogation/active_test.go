package interrogation

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

func TestActiveInterrogations(t *testing.T) {
	db := newTestDB(t)
	starter, other := db.replica(t), db.replica(t)
	ctx := context.Background()

	var active ActiveInterrogations
	if _, ok := active.Lookup("ns", "Deployment", "queued"); ok || active.IDs() != nil {
		t.Fatal("the zero value has runs")
	}

	// One replica starts the runs; another replica's snapshot sees them.
	// The queued run's request names its transactions; the running run chose
	// its scope.
	req := testRequest("queued", 3600)
	req.TransactionIDs = repo.TransactionIDs{8841, 17}
	if err := starter.Start(ctx, "queued", req); err != nil {
		t.Fatal(err)
	}
	mustStart(t, ctx, starter, "running", 3600)
	deadline := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := runnerAppend(ctx, starter.Service(), "running", map[string]any{
		"run": map[string]any{"round": 2, "deadline_at": deadline, "scope": []ScopeTransaction{
			{TransactionID: 42, Operation: "GET /checkout", Kind: "server"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := active.Reload(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got := active.IDs(); !slices.Equal(got, []string{"queued", "running"}) {
		t.Fatalf("IDs = %v", got)
	}
	queued, ok := active.Lookup("ns", "Deployment", "queued")
	if !ok || queued.ID != "queued" || queued.Round != 0 || !queued.DeadlineAt.IsZero() || !slices.Equal(queued.TransactionIDs, []int64{8841, 17}) {
		t.Fatalf("queued run = %+v, %v", queued, ok)
	}
	running, ok := active.Lookup("ns", "Deployment", "running")
	if !ok || running.ID != "running" || running.Round != 2 || !running.DeadlineAt.Equal(deadline) || !slices.Equal(running.TransactionIDs, []int64{42}) {
		t.Fatalf("running run = %+v, %v", running, ok)
	}
	if _, ok := active.Lookup("other-ns", "Deployment", "running"); ok {
		t.Fatal("found a run on another workload")
	}

	// A closed run leaves the snapshot on the next reload.
	if closed, err := starter.CloseQueued(ctx, "queued", Closed{Reason: "stopped_by_user", Changes: ChangesKeep, At: deadline}); err != nil || !closed {
		t.Fatalf("CloseQueued = %v, %v", closed, err)
	}
	if err := active.Reload(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got := active.IDs(); !slices.Equal(got, []string{"running"}) {
		t.Fatalf("IDs after the close = %v", got)
	}
	if _, ok := active.Lookup("ns", "Deployment", "queued"); ok {
		t.Fatal("closed run still found")
	}
}

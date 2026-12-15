package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

// seedRun writes a run's two ADK sessions as the start handler and the
// workflow do: open, started at startedAt with a time limit of limit.
func (c *Client) seedRun(t *testing.T, id string, open bool, startedAt time.Time, limit time.Duration) {
	t.Helper()
	ctx := context.Background()
	state := fmt.Sprintf(`{"open": %t, "run": {"started_at": %q}, "request": {"budget": {"time_limit_seconds": %d}}}`,
		open, startedAt.Format(time.RFC3339Nano), int(limit.Seconds()))
	for app, st := range map[string]string{"interrogation": state, "interrogation.ctl": `{}`} {
		if _, err := c.pool.Exec(ctx,
			`INSERT INTO adk.sessions (app_name, user_id, id, state, create_time, update_time) VALUES ($1, $2, $2, $3, now(), now())`,
			app, id, st); err != nil {
			t.Fatalf("insert session: %v", err)
		}
	}
}

func testRequestedProbe(run string, w SourceKey, target string) RequestedProbe {
	return RequestedProbe{
		Probe: Probe{
			FirstSeen:     time.Unix(1700000000, 0).UTC(),
			Namespace:     w.Namespace,
			WorkloadKind:  w.WorkloadKind,
			WorkloadName:  w.WorkloadName,
			ContainerName: w.ContainerName,
			TransactionID: "42",
			Target:        target,
			Recommendation: schema.Recommendation{
				Language: schema.LangJava,
				Category: schema.CategoryObservability,
				Function: target,
				Why:      "slow",
				Probe: schema.Probe{
					ClassName: "com.acme.Auth", MethodName: "check", PackageName: "pkg", FunctionName: "fn",
					ReceiverName: "recv", ReceiverMethodName: "rm", Signature: "(I)V",
				},
			},
		},
		ChangeID:        run + "/" + target,
		InterrogationID: run,
		Round:           2,
	}
}

func TestRequestedProbes(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	w := testSource("requested")
	run := w.WorkloadName
	c.seedRun(t, run, true, now, time.Hour)

	want := testRequestedProbe(run, w, "com.acme.Auth.check")
	got, err := c.InsertRequestedProbe(ctx, want, 2, now)
	if err != nil {
		t.Fatal(err)
	}
	want.State, want.ExpiresAt, want.UpdatedAt = ProbeApproved, now.Add(time.Hour), now
	want.KeptAt, want.AppliedAt, want.RemovedAt = time.Unix(0, 0).UTC(), time.Unix(0, 0).UTC(), time.Unix(0, 0).UTC()
	got.FirstSeen, got.ExpiresAt, got.UpdatedAt = got.FirstSeen.UTC(), got.ExpiresAt.UTC(), got.UpdatedAt.UTC()
	got.KeptAt, got.AppliedAt, got.RemovedAt = got.KeptAt.UTC(), got.AppliedAt.UTC(), got.RemovedAt.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inserted row:\n got %+v\nwant %+v", got, want)
	}

	// Inserting it again returns the stored row; the budget then stops a third.
	if again, err := c.InsertRequestedProbe(ctx, want, 1, now); err != nil || again.ChangeID != want.ChangeID {
		t.Fatalf("insert again: %+v, %v", again, err)
	}
	second := testRequestedProbe(run, w, "com.acme.Price.total")
	if _, err := c.InsertRequestedProbe(ctx, second, 2, now); err != nil {
		t.Fatal(err)
	}
	if _, err := c.InsertRequestedProbe(ctx, testRequestedProbe(run, w, "com.acme.Cart.add"), 2, now); !errors.Is(err, ErrRunBudgetUsed) {
		t.Fatalf("over budget: %v", err)
	}
	closed := testSource("requested-closed").WorkloadName
	c.seedRun(t, closed, false, now, time.Hour)
	if _, err := c.InsertRequestedProbe(ctx, testRequestedProbe(closed, w, "com.acme.Auth.check"), 2, now); !errors.Is(err, ErrRunNotOpen) {
		t.Fatalf("closed run: %v", err)
	}

	list := func(at time.Time) []RequestedProbe {
		t.Helper()
		rows, err := c.ListRequestedProbes(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(rows, func(p RequestedProbe) bool { return p.InterrogationID != run })
	}
	rows := list(now)
	if len(rows) != 2 {
		t.Fatalf("listed %d rows, want 2", len(rows))
	}

	// Flag both, then settle only the first as placed.
	if ok, err := c.MarkRequestedProbesBeingPlaced(ctx, rows); err != nil || !ok {
		t.Fatalf("mark: %v, %v", ok, err)
	}
	if ok, err := c.MarkRequestedProbesBeingPlaced(ctx, rows); err != nil || ok {
		t.Fatalf("mark with a stale place_gen: %v, %v", ok, err)
	}
	rows = list(now)
	if err := c.BlockRequestedProbes(ctx, []string{rows[0].ChangeID, rows[1].ChangeID}, "rule_disabled"); err != nil {
		t.Fatal(err)
	}
	if err := c.SettleRequestedProbes(ctx, rows, []string{want.ChangeID}, now); err != nil {
		t.Fatal(err)
	}
	placed, _, _ := c.GetRequestedProbe(ctx, want.ChangeID)
	if !placed.InRule || placed.BeingPlaced || !placed.AppliedAt.Equal(now) || placed.BlockReason != "" || placed.PlaceGen != 1 {
		t.Fatalf("placed row = %+v", placed)
	}
	// A recent flag on a row the write did not place stays.
	notPlaced, _, _ := c.GetRequestedProbe(ctx, second.ChangeID)
	if notPlaced.InRule || !notPlaced.BeingPlaced || notPlaced.BlockReason != "" {
		t.Fatalf("unplaced row = %+v", notPlaced)
	}

	// A settle read before a newer mark is ignored.
	if err := c.SettleRequestedProbes(ctx, []RequestedProbe{{ChangeID: want.ChangeID, PlaceGen: 0}}, nil, now); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := c.GetRequestedProbe(ctx, want.ChangeID); !p.InRule {
		t.Fatal("stale settle took the probe out")
	}

	if err := c.EndWorkloadProbes(ctx, w, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ended, _, _ := c.GetRequestedProbe(ctx, want.ChangeID)
	if ended.State != ProbeReverted || ended.EndReason != "source_gone" || ended.Live(now) {
		t.Fatalf("ended row = %+v", ended)
	}
	// Ended rows stay listed while in a rule or being placed, so they get taken out.
	if got := list(now); len(got) != 2 {
		t.Fatalf("listed %d ended rows, want 2", len(got))
	}
	if err := c.SettleRequestedProbes(ctx, list(now), nil, now); err != nil {
		t.Fatal(err)
	}
	removed, _, _ := c.GetRequestedProbe(ctx, want.ChangeID)
	if removed.InRule || !removed.RemovedAt.Equal(now) {
		t.Fatalf("removed row = %+v", removed)
	}
	if got := list(now); len(got) != 1 || got[0].ChangeID != second.ChangeID {
		t.Fatalf("after removal listed %v, want only the row still being placed", got)
	}
}

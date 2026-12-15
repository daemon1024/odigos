package postgres_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/adk/v2/session"

	"github.com/odigos-io/odigos/insights/internal/db/postgres"
	"github.com/odigos-io/odigos/insights/internal/db/postgres/pgtest"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	apstore "github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// interrogationDB is a migrated database of the test's own: retention counts
// every row, so it cannot share one with other tests.
type interrogationDB struct {
	repo     *postgres.Repo
	sessions *interrogation.Sessions
	probes   *apstore.Client
	sql      *pgxpool.Pool
}

func newInterrogationDB(t *testing.T) interrogationDB {
	t.Helper()
	dsn := pgtest.NewDatabase(t)
	r, err := postgres.Open(dsn, engine.NewBaselineCodec())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	s, err := interrogation.OpenSessions(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	probes, err := apstore.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = probes.Close() })
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return interrogationDB{repo: r, sessions: s, probes: probes, sql: pool}
}

func (d interrogationDB) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := d.sql.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func interrogationRequest(name string) repo.InterrogationRequest {
	return repo.InterrogationRequest{
		Source:   deployment(name),
		Question: "why is " + name + " slow?",
		Changes:  repo.InterrogationChanges{CustomInstrumentation: &repo.InterrogationProbeChanges{MaxProbes: 20}},
		Budget:   repo.InterrogationBudget{TimeLimitSeconds: 3600, MaxRounds: 5},
		Trigger:  repo.InterrogationTrigger{Kind: repo.InterrogationTriggerManual, Actor: "alice"},
	}
}

// start stores a queued run of workload ns/Deployment/<workload>.
func (d interrogationDB) start(t *testing.T, ctx context.Context, id, workload string) {
	t.Helper()
	if err := d.sessions.Start(ctx, id, interrogationRequest(workload)); err != nil {
		t.Fatalf("start %s: %v", id, err)
	}
}

// appendRun appends an event to the run's session as the workflow's runner
// does, with items as its API events.
func (d interrogationDB) appendRun(t *testing.T, id string, delta map[string]any, items ...map[string]any) {
	t.Helper()
	d.appendRunAt(t, id, time.Now(), delta, items...)
}

// appendRunAt is appendRun with the event stamped at; ADK sets the session's
// update_time to the stamp of its last event.
func (d interrogationDB) appendRunAt(t *testing.T, id string, at time.Time, delta map[string]any, items ...map[string]any) {
	t.Helper()
	ctx := context.Background()
	svc := d.sessions.Service()
	got, err := svc.Get(ctx, &session.GetRequest{AppName: interrogation.AppName, UserID: id, SessionID: id})
	if err != nil {
		t.Fatal(err)
	}
	ev := session.NewEvent(ctx, "runner")
	ev.Author = "interrogation"
	ev.Timestamp = at
	ev.Actions.StateDelta = delta
	if len(items) > 0 {
		ev.CustomMetadata = map[string]any{"interrogation": items, "interrogation_seq": items[len(items)-1]["seq"]}
	}
	if err := svc.AppendEvent(ctx, got.Session, ev); err != nil {
		t.Fatalf("append to %s: %v", id, err)
	}
}

func (d interrogationDB) markStarted(t *testing.T, id string, at time.Time) {
	t.Helper()
	d.appendRun(t, id, map[string]any{"run": map[string]any{"status": "running", "started_at": at}})
}

// end appends the workflow's last event: its terminal state and open false.
func (d interrogationDB) end(t *testing.T, id string, run map[string]any) {
	t.Helper()
	d.appendRun(t, id, map[string]any{"run": run, "open": false})
}

// request stores a probe of the run's workload as RequestProbe does and
// returns its change id.
func (d interrogationDB) request(t *testing.T, id, workload, target string, now time.Time) string {
	t.Helper()
	p := apstore.RequestedProbe{
		Probe: apstore.Probe{
			Namespace: "ns", WorkloadKind: "Deployment", WorkloadName: workload, ContainerName: "app", TransactionID: "42", Target: target,
			Recommendation: schema.Recommendation{Language: "java", Function: target},
		},
		ChangeID:        "chg_" + id + "_" + target,
		InterrogationID: id,
		Round:           1,
	}
	got, err := d.probes.InsertRequestedProbe(context.Background(), p, 20, now)
	if err != nil {
		t.Fatalf("request %s on %s: %v", target, id, err)
	}
	return got.ChangeID
}

// planUses reports whether the plan of query, with sequential scans off,
// reads index.
func (d interrogationDB) planUses(t *testing.T, index, query string, args ...any) bool {
	t.Helper()
	var plan []string
	err := pgx.BeginFunc(context.Background(), d.sql, func(tx pgx.Tx) error {
		ctx := context.Background()
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN `+query, args...)
		if err != nil {
			return err
		}
		plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), index) {
		t.Logf("plan:\n%s", strings.Join(plan, "\n"))
		return false
	}
	return true
}

func mustGet(t *testing.T, r *postgres.Repo, id string, now time.Time) repo.Interrogation {
	t.Helper()
	in, ok, err := r.GetInterrogation(context.Background(), id, now)
	if err != nil || !ok {
		t.Fatalf("get %s: ok=%v err=%v", id, ok, err)
	}
	return in
}

// Run session states as the workflow and the session store leave them.
var (
	queuedRun  = map[string]any{"open": true}
	runningRun = map[string]any{"open": true, "run": map[string]any{"status": "running"}}
	endedRun   = map[string]any{"open": false, "run": map[string]any{"status": "completed", "end_reason": "done"}}
	// A run stopped before a leader picked it up has no workflow state.
	closedQueuedRun = map[string]any{"open": false, "closed": map[string]any{"reason": "stopped_by_user"}}
)

// runState is the state of a run's session of workload ns/Deployment/<workload>:
// the request the session store writes, plus state.
func runState(t *testing.T, workload string, state map[string]any) string {
	t.Helper()
	st := map[string]any{
		"workload": "ns/Deployment/" + workload,
		"request": map[string]any{"source": map[string]any{
			"platform": "k8s", "k8s": map[string]any{"namespace": "ns", "kind": "Deployment", "name": workload}}},
	}
	for k, v := range state {
		st[k] = v
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// deployment is the source of workload ns/Deployment/<name>.
func deployment(name string) repo.InterrogationSource {
	return repo.InterrogationSource{Platform: repo.SourcePlatformK8s, K8s: &repo.InterrogationK8sSource{Namespace: "ns", Kind: "Deployment", Name: name}}
}

// seedRun stores a run's session and its control session, created and last
// updated at, the way ADK's session service writes them.
func (d interrogationDB) seedRun(t *testing.T, id, workload string, state map[string]any, at time.Time) {
	t.Helper()
	d.exec(t, `INSERT INTO adk.sessions (app_name, user_id, id, state, create_time, update_time)
		VALUES ('interrogation', $1, $1, $2::jsonb, $3, $3), ('interrogation.ctl', $1, $1, '{}', $3, $3)`,
		id, runState(t, workload, state), at)
}

// setRun replaces the state of a run's session, as the workflow's events do.
func (d interrogationDB) setRun(t *testing.T, id, workload string, state map[string]any) {
	t.Helper()
	d.exec(t, `UPDATE adk.sessions SET state = $2::jsonb WHERE app_name = 'interrogation' AND user_id = $1 AND id = $1`,
		id, runState(t, workload, state))
}

// setControl replaces the state of a run's control session.
func (d interrogationDB) setControl(t *testing.T, id string, state map[string]any) {
	t.Helper()
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	d.exec(t, `UPDATE adk.sessions SET state = $2::jsonb WHERE app_name = 'interrogation.ctl' AND user_id = $1 AND id = $1`, id, string(b))
}

// seedEvent appends an event to a session at at; ADK sets the session's
// update_time to the stamp of its last event.
func (d interrogationDB) seedEvent(t *testing.T, app, id string, at time.Time) {
	t.Helper()
	d.exec(t, `INSERT INTO adk.events (id, app_name, user_id, session_id, author, "timestamp")
		VALUES ($1, $2, $3, $3, 'insights', $4)`, rand.Text(), app, id, at)
	d.exec(t, `UPDATE adk.sessions SET update_time = $3 WHERE app_name = $1 AND user_id = $2 AND id = $2`, app, id, at)
}

// seedChange stores an approved probe of the run on workload
// ns/Deployment/<workload>, first seen at now, that expires at expires.
func (d interrogationDB) seedChange(t *testing.T, id, workload, target string, now, expires time.Time) string {
	t.Helper()
	changeID := "chg_" + id + "_" + target
	d.exec(t, `INSERT INTO interrogation_requested_probes (change_id, interrogation_id, round, first_seen, namespace, workload_kind,
		workload_name, container_name, transaction_id, language, target, function, expires_at, updated_at)
		VALUES ($1, $2, 1, $5, 'ns', 'Deployment', $6, 'app', 42, 'java', $3, $3, $4, $5)`, changeID, id, target, expires, now, workload)
	return changeID
}

// setChange sets columns of one change row; the reconciler and the workflow
// write these.
func (d interrogationDB) setChange(t *testing.T, changeID, set string, args ...any) {
	t.Helper()
	d.exec(t, `UPDATE interrogation_requested_probes SET `+set+` WHERE change_id = $1`, append([]any{changeID}, args...)...)
}

// retentionLater is a retention pass that sees runs and changes of now as
// older than 30 days.
func retentionLater(now time.Time) time.Time {
	return now.AddDate(0, 0, 31)
}

// prune runs retention at now and returns the counts it recorded.
func (d interrogationDB) prune(t *testing.T, now time.Time) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	if err := d.repo.PruneExpired(ctx, now); err != nil {
		t.Fatalf("prune: %v", err)
	}
	var deleted map[string]int64
	if err := d.sql.QueryRow(ctx, `SELECT deleted_rows FROM maintenance_runs WHERE job = 'retention'`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	return deleted
}

// stored counts the run's session, its control session and their events.
type stored struct{ run, ctl, events int }

func (d interrogationDB) stored(t *testing.T, id string) stored {
	t.Helper()
	var s stored
	err := d.sql.QueryRow(context.Background(), `
SELECT count(*) FILTER (WHERE app_name = 'interrogation'), count(*) FILTER (WHERE app_name = 'interrogation.ctl'),
	(SELECT count(*) FROM adk.events WHERE user_id = $1 AND session_id = $1)
FROM adk.sessions WHERE user_id = $1 AND id = $1`, id).Scan(&s.run, &s.ctl, &s.events)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRetention_KeepsOpenRuns(t *testing.T) {
	d := newInterrogationDB(t)
	now := time.Now().UTC()
	d.seedRun(t, "queued", "a", queuedRun, now)
	d.seedRun(t, "started", "b", runningRun, now)
	d.seedEvent(t, "interrogation", "started", now)
	d.seedEvent(t, "interrogation.ctl", "started", now)
	before := map[string]stored{"queued": d.stored(t, "queued"), "started": d.stored(t, "started")}

	deleted := d.prune(t, retentionLater(now))
	for id, want := range before {
		if got := d.stored(t, id); got != want {
			t.Errorf("%s after retention: %+v, want %+v", id, got, want)
		}
	}
	if deleted["interrogation_sessions"] != 0 || deleted["interrogation_control_sessions"] != 0 {
		t.Errorf("deleted: %v", deleted)
	}
}

func TestRetention_DeletesEndedRuns(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	d.seedRun(t, "old", "a", endedRun, now)
	d.seedEvent(t, "interrogation", "old", now)
	d.seedEvent(t, "interrogation", "old", now)
	d.seedEvent(t, "interrogation.ctl", "old", now)
	d.seedRun(t, "stopped", "b", closedQueuedRun, now)
	// Ended a day after the cutoff of the pass below.
	d.seedRun(t, "young", "c", endedRun, now)
	d.seedEvent(t, "interrogation", "young", now.AddDate(0, 0, 2))
	young := d.stored(t, "young")

	deleted := d.prune(t, retentionLater(now))
	for _, id := range []string{"old", "stopped"} {
		if got := d.stored(t, id); got != (stored{}) {
			t.Errorf("%s after retention: %+v, want nothing", id, got)
		}
		if _, ok, err := d.repo.GetInterrogation(ctx, id, now); ok || err != nil {
			t.Errorf("get %s after retention: ok=%v err=%v", id, ok, err)
		}
	}
	if got := d.stored(t, "young"); got != young {
		t.Errorf("young after retention: %+v, want %+v", got, young)
	}
	for key, want := range map[string]int64{
		"interrogation_events": 2, "interrogation_sessions": 2,
		"interrogation_control_events": 1, "interrogation_control_sessions": 2,
		"interrogation_changes": 0, "trace_observations": 0, "notification_attempts": 0,
	} {
		if got, ok := deleted[key]; !ok || got != want {
			t.Errorf("deleted[%s] = %d (recorded %v), want %d", key, got, ok, want)
		}
	}
}

// A run closed before a leader picked it up has no result and is deleted
// after an hour; one that ran is kept for the full retention.
func TestRetention_DeletesRunsClosedBeforePickup(t *testing.T) {
	d := newInterrogationDB(t)
	now := time.Now().UTC()
	d.seedRun(t, "stopped", "a", closedQueuedRun, now)
	d.seedRun(t, "ran", "b", endedRun, now)
	d.seedEvent(t, "interrogation", "ran", now)
	stopped, ran := d.stored(t, "stopped"), d.stored(t, "ran")

	d.prune(t, now.Add(30*time.Minute))
	if got := d.stored(t, "stopped"); got != stopped {
		t.Errorf("stopped after 30 minutes: %+v, want %+v", got, stopped)
	}
	deleted := d.prune(t, now.Add(2*time.Hour))
	if got := d.stored(t, "stopped"); got != (stored{}) {
		t.Errorf("stopped after 2 hours: %+v, want nothing", got)
	}
	if got := d.stored(t, "ran"); got != ran {
		t.Errorf("ran after 2 hours: %+v, want %+v", got, ran)
	}
	if deleted["interrogation_sessions"] != 1 || deleted["interrogation_control_sessions"] != 1 {
		t.Errorf("deleted: %v", deleted)
	}
}

func TestRetention_Changes(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	d.seedRun(t, "run", "w", runningRun, now)
	ttl := now.Add(20 * time.Minute)
	reverted := d.seedChange(t, "run", "w", "p.Q.reverted", now, ttl)
	d.setChange(t, reverted, `state = 'reverted', end_reason = 'stop'`)
	expired := d.seedChange(t, "run", "w", "p.Q.expired", now, now.Add(-time.Minute))
	inRule := d.seedChange(t, "run", "w", "p.Q.inRule", now, ttl)
	d.setChange(t, inRule, `state = 'reverted', in_rule = true`)
	// Younger than the cutoff of the pass below, by their last change and by
	// their expiry.
	updated := d.seedChange(t, "run", "w", "p.Q.updated", now, ttl)
	d.setChange(t, updated, `state = 'reverted', updated_at = $2`, now.AddDate(0, 0, 2))
	expiresLater := d.seedChange(t, "run", "w", "p.Q.expiresLater", now, now.AddDate(0, 0, 2))
	kept := d.seedChange(t, "run", "w", "p.Q.kept", now, ttl)
	d.setChange(t, kept, `state = 'kept', expires_at = 'epoch'`)
	// Ended, but a rule write that adds it may still land.
	placing := d.seedChange(t, "run", "w", "p.Q.placing", now, ttl)
	d.setChange(t, placing, `state = 'reverted', being_placed = true, being_placed_at = $2`, now)

	run, ok, err := d.repo.GetInterrogation(ctx, "run", now)
	if err != nil || !ok {
		t.Fatalf("get run: ok=%v err=%v", ok, err)
	}
	want := repo.InterrogationChangeCounts{Stored: 7, Live: 2, Reverting: 1, Reverted: 3, Expired: 1, NextExpiryAt: now.AddDate(0, 0, 2)}
	if got := run.Changes; got.Stored != want.Stored || got.Live != want.Live || got.Reverting != want.Reverting ||
		got.Reverted != want.Reverted || got.Expired != want.Expired || got.Failed != want.Failed || !got.NextExpiryAt.Equal(want.NextExpiryAt) {
		t.Errorf("change counts before retention: %+v, want %+v", got, want)
	}

	deleted := d.prune(t, retentionLater(now))
	for id, want := range map[string]bool{reverted: false, expired: false, inRule: true, updated: true, expiresLater: true, kept: true, placing: true} {
		if _, ok, err := d.repo.GetInterrogationChange(ctx, id); ok != want || err != nil {
			t.Errorf("%s after retention: stored=%v err=%v, want %v", id, ok, err, want)
		}
	}
	if deleted["interrogation_changes"] != 2 {
		t.Errorf("deleted: %v", deleted)
	}
}

func TestGetInterrogation(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	if _, ok, err := d.repo.GetInterrogation(ctx, "unknown", now); ok || err != nil {
		t.Fatalf("unknown run: ok=%v err=%v", ok, err)
	}

	d.start(t, ctx, "run", "app")
	in := mustGet(t, d.repo, "run", now)
	if status, _, _ := in.Status(); status != "queued" || !in.Open || in.Started || in.Run != nil {
		t.Errorf("queued run: status %q, open %v, started %v, run %s", status, in.Open, in.Started, in.Run)
	}
	if want := interrogationRequest("app"); !reflect.DeepEqual(in.Request, want) {
		t.Errorf("request = %+v, want %+v", in.Request, want)
	}
	if in.CreatedAt.IsZero() || in.Closed != nil || in.Control.Stop != nil {
		t.Errorf("queued run = %+v", in)
	}

	d.markStarted(t, "run", now)
	d.appendRun(t, "run", map[string]any{"run": map[string]any{"status": "running", "started_at": now, "seq": 7}})
	if err := d.sessions.Extend(ctx, "run", 600, 28800, now); err != nil {
		t.Fatal(err)
	}
	in = mustGet(t, d.repo, "run", now)
	if status, _, _ := in.Status(); status != "running" || !in.Started || in.Seq != 7 || in.Control.ExtendSeconds != 600 {
		t.Errorf("running run: status %q, started %v, seq %d, control %+v", status, in.Started, in.Seq, in.Control)
	}
	if !strings.Contains(string(in.Run), `"seq": 7`) && !strings.Contains(string(in.Run), `"seq":7`) {
		t.Errorf("run = %s, want the workflow's state", in.Run)
	}

	if err := d.sessions.Stop(ctx, "run", interrogation.Stop{Changes: interrogation.ChangesRevert, Actor: "bob", At: now}); err != nil {
		t.Fatal(err)
	}
	in = mustGet(t, d.repo, "run", now)
	if status, _, _ := in.Status(); status != "stopping" || in.Control.Stop == nil || in.Control.Stop.Actor != "bob" {
		t.Errorf("stopped run: status %q, control %+v", status, in.Control)
	}

	d.end(t, "run", map[string]any{"status": "stopped", "end_reason": "stopped_by_user", "started_at": now, "seq": 9})
	in = mustGet(t, d.repo, "run", now)
	if status, reason, _ := in.Status(); status != "stopped" || reason != "stopped_by_user" || in.Open || in.Seq != 9 {
		t.Errorf("ended run: status %q, reason %q, open %v, seq %d", status, reason, in.Open, in.Seq)
	}

	d.start(t, ctx, "overdue", "other")
	d.markStarted(t, "overdue", now)
	if err := d.sessions.CloseOverdue(ctx, "overdue", interrogation.Closed{Reason: "interrupted", Error: "late", At: now}); err != nil {
		t.Fatal(err)
	}
	in = mustGet(t, d.repo, "overdue", now)
	if status, reason, errText := in.Status(); status != "failed" || reason != "interrupted" || errText != "late" || in.Closed == nil || !in.Closed.At.Equal(now) {
		t.Errorf("overdue run: %q %q %q, closed %+v", status, reason, errText, in.Closed)
	}
}

// One case per counter: each stored change is in exactly one wire state, and
// the counts agree with State(now) of the rows.
func TestGetInterrogation_ChangeCounts(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	d.start(t, ctx, "run", "app")
	d.markStarted(t, "run", now)

	ids := map[string]string{}
	for _, name := range []string{"requested", "blocked", "active", "kept", "reverting", "failed", "reverted", "expired"} {
		ids[name] = d.request(t, "run", "app", "a.B."+name, now)
	}
	d.setChange(t, ids["blocked"], `block_reason = 'rule_disabled'`)
	d.setChange(t, ids["active"], `in_rule = true`)
	d.setChange(t, ids["kept"], `state = 'kept', expires_at = 'epoch', in_rule = true`)
	d.setChange(t, ids["reverting"], `state = 'reverted', end_reason = 'stop', in_rule = true`)
	d.setChange(t, ids["failed"], `state = 'reverted', end_reason = 'not_applied_in_time'`)
	d.setChange(t, ids["reverted"], `state = 'reverted', end_reason = 'stop'`)
	d.setChange(t, ids["expired"], `expires_at = $2`, now.Add(-time.Minute))

	got := mustGet(t, d.repo, "run", now).Changes
	for _, tc := range []struct {
		counter   string
		got, want int
	}{
		{"stored", got.Stored, 8},
		{"live", got.Live, 4},
		{"reverting", got.Reverting, 1},
		{"reverted", got.Reverted, 1},
		{"expired", got.Expired, 1},
		{"failed", got.Failed, 1},
	} {
		t.Run(tc.counter, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s = %d, want %d", tc.counter, tc.got, tc.want)
			}
		})
	}
	if want := now.Add(time.Hour); !got.NextExpiryAt.Equal(want) {
		t.Errorf("next expiry %v, want %v", got.NextExpiryAt, want)
	}

	changes, err := d.repo.ListInterrogationChanges(ctx, "run")
	if err != nil {
		t.Fatal(err)
	}
	tally := map[repo.ChangeState]int{}
	for _, c := range changes {
		tally[c.State(now)]++
	}
	derived := repo.InterrogationChangeCounts{
		Stored:    len(changes),
		Live:      tally["requested"] + tally["blocked"] + tally["active"],
		Reverting: tally["reverting"], Reverted: tally["reverted"], Expired: tally["expired"], Failed: tally["failed"],
	}
	got.NextExpiryAt = time.Time{}
	if got != derived {
		t.Errorf("counts %+v, from State(now) %+v", got, derived)
	}

	d.start(t, ctx, "none", "empty")
	if c := mustGet(t, d.repo, "none", now).Changes; c != (repo.InterrogationChangeCounts{}) {
		t.Errorf("a run with no change counts %+v", c)
	}
}

func TestListInterrogations(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	t1 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	// Runs that share a create_time are ordered by id.
	for i, id := range []string{"b", "a", "e", "c", "d"} {
		at := t1
		if i >= 2 {
			at = t1.Add(time.Minute)
		}
		d.seedRun(t, id, "w"+id, queuedRun, at)
	}
	want := []string{"e", "d", "c", "b", "a"}
	now := time.Now()

	for _, size := range []int{1, 2, 3, 50} {
		var paged []string
		before := ""
		for range 10 {
			page, err := d.repo.ListInterrogations(ctx, before, size, now)
			if err != nil {
				t.Fatal(err)
			}
			for _, in := range page {
				paged = append(paged, in.ID)
			}
			if len(page) < size {
				break
			}
			before = page[len(page)-1].ID
		}
		if !slices.Equal(paged, want) {
			t.Errorf("pages of %d = %v, want %v", size, paged, want)
		}
	}

	if page, err := d.repo.ListInterrogations(ctx, "gone", 50, now); err != nil || len(page) != 0 {
		t.Errorf("before an unknown id: %d runs, err %v", len(page), err)
	}

	q, a := postgres.ListInterrogationsQuery("c", 2, now)
	if !d.planUses(t, "interrogation_created_idx", q, a...) {
		t.Error("the list does not read interrogation_created_idx")
	}
}

func TestOpenInterrogations(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	// Created against id order: the list is oldest first, not by id.
	d.seedRun(t, "running", "r", runningRun, now)
	d.setControl(t, "running", map[string]any{"stop": map[string]any{"changes": "keep", "actor": "bob"}})
	d.seedRun(t, "queued", "q", queuedRun, now.Add(time.Second))
	d.seedRun(t, "ended", "e", endedRun, now)

	open, err := d.repo.ListOpenInterrogations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 || open[0].ID != "running" || open[1].ID != "queued" {
		t.Fatalf("open runs = %+v", open)
	}
	if !strings.Contains(string(open[0].Control), `"bob"`) || !strings.Contains(string(open[0].State), `"running"`) || !open[0].UpdateTime.Equal(now) {
		t.Errorf("open run %+v", open[0])
	}
	if !d.planUses(t, "interrogation_open_workload_idx", postgres.OpenInterrogationsQuery) {
		t.Error("the open runs do not come from interrogation_open_workload_idx")
	}

	h, ok, err := d.repo.InterrogationWorkloadHolder(ctx, "ns/Deployment/q")
	if err != nil || !ok || h.ID != "queued" || h.Started || !h.CreatedAt.Equal(now.Add(time.Second)) {
		t.Errorf("holder of a queued run: %+v ok=%v err=%v", h, ok, err)
	}
	if h, ok, _ := d.repo.InterrogationWorkloadHolder(ctx, "ns/Deployment/r"); !ok || h.ID != "running" || !h.Started {
		t.Errorf("holder of a started run: %+v ok=%v", h, ok)
	}
	if _, ok, err := d.repo.InterrogationWorkloadHolder(ctx, "ns/Deployment/e"); ok || err != nil {
		t.Errorf("an ended run holds its workload: ok=%v err=%v", ok, err)
	}
}

// The same runs, seeded as stored and written through the session store: one
// queued, one running, one completed, one closed by the leader while the
// workflow ran, and one stopped before a leader picked it up.
func TestInterrogationSummary(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name string
		runs func(t *testing.T, d interrogationDB)
	}{
		{"seeded", func(t *testing.T, d interrogationDB) {
			d.seedRun(t, "queued", "q", queuedRun, now)
			d.seedRun(t, "running", "r", map[string]any{"open": true, "run": map[string]any{"status": "running", "started_at": now}}, now)
			d.seedRun(t, "done", "d", map[string]any{"open": false, "run": map[string]any{"status": "completed", "end_reason": "done", "round": 2,
				"started_at": now.Add(-10 * time.Minute), "ended_at": now, "model_calls": 3, "input_tokens": 100, "output_tokens": 10, "model": "m1"}}, now)
			// Closed by the leader while the workflow ran: its ending is under closed.
			d.seedRun(t, "overdue", "o", map[string]any{"open": false, "closed": map[string]any{"reason": "interrupted", "at": now},
				"run": map[string]any{"status": "running", "round": 4, "started_at": now.Add(-30 * time.Minute),
					"model_calls": 1, "input_tokens": 50, "output_tokens": 5, "model": "m2"}}, now.Add(time.Second))
			d.seedRun(t, "stopped", "s", closedQueuedRun, now)
		}},
		{"sessions", func(t *testing.T, d interrogationDB) {
			ctx := context.Background()
			d.start(t, ctx, "queued", "q")
			d.start(t, ctx, "running", "r")
			d.markStarted(t, "running", now)
			d.start(t, ctx, "done", "d")
			d.end(t, "done", map[string]any{"status": "completed", "end_reason": "done", "round": 2,
				"started_at": now.Add(-10 * time.Minute), "ended_at": now, "model_calls": 3, "input_tokens": 100, "output_tokens": 10, "model": "m1"})
			d.start(t, ctx, "overdue", "o")
			d.appendRun(t, "overdue", map[string]any{"run": map[string]any{"status": "running", "round": 4,
				"started_at": now.Add(-30 * time.Minute), "model_calls": 1, "input_tokens": 50, "output_tokens": 5, "model": "m2"}})
			if err := d.sessions.CloseOverdue(ctx, "overdue", interrogation.Closed{Reason: "interrupted", At: now}); err != nil {
				t.Fatal(err)
			}
			d.start(t, ctx, "stopped", "s")
			if ok, err := d.sessions.CloseQueued(ctx, "stopped", interrogation.Closed{Reason: "stopped_by_user", At: now}); !ok || err != nil {
				t.Fatalf("close queued: %v %v", ok, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newInterrogationDB(t)
			ctx := context.Background()
			empty, err := d.repo.InterrogationSummary(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if empty.Total != 0 || empty.Averaged != 0 || empty.RunningSources == nil || empty.Model != "" {
				t.Errorf("empty summary %+v", empty)
			}

			tc.runs(t, d)
			s, err := d.repo.InterrogationSummary(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if s.Queued != 1 || s.Running != 1 || s.Total != 5 || s.Ended != 3 || s.Averaged != 2 {
				t.Errorf("summary counts %+v", s)
			}
			if len(s.RunningSources) != 1 || !reflect.DeepEqual(s.RunningSources[0], deployment("r")) {
				t.Errorf("running sources %+v", s.RunningSources)
			}
			if s.AvgRounds != 3 || s.AvgDurationSeconds != 20*60 {
				t.Errorf("averages: rounds %v, duration %v; want 3 and 1200", s.AvgRounds, s.AvgDurationSeconds)
			}
			// The model is that of the run updated last.
			if s.ModelCalls != 4 || s.InputTokens != 150 || s.OutputTokens != 15 || s.Model != "m2" {
				t.Errorf("model usage %+v", s)
			}
		})
	}
}

// seedItems appends an event that carries the API events seqs, as the
// workflow writes them: the list and the last sequence in custom_metadata.
func (d interrogationDB) seedItems(t *testing.T, id string, seqs ...int64) {
	t.Helper()
	items := make([]map[string]any, len(seqs))
	for i, seq := range seqs {
		items[i] = map[string]any{"seq": seq, "message": fmt.Sprint("event ", seq)}
	}
	b, err := json.Marshal(map[string]any{"interrogation": items, "interrogation_seq": seqs[len(seqs)-1]})
	if err != nil {
		t.Fatal(err)
	}
	d.exec(t, `INSERT INTO adk.events (id, app_name, user_id, session_id, author, "timestamp", custom_metadata)
		VALUES ($1, 'interrogation', $2, $2, 'interrogation', now(), $3::jsonb)`, rand.Text(), id, string(b))
}

// item is one API event as the workflow stores it.
func item(seq int64) map[string]any {
	return map[string]any{"seq": seq, "type": "node.finished", "time": time.Now().UTC(), "round": 1, "message": fmt.Sprint("event ", seq), "payload": map[string]any{}}
}

func eventSeqs(page repo.InterrogationEvents) []int64 {
	seqs := []int64{}
	for _, e := range page.Items {
		seqs = append(seqs, e.Seq)
	}
	return seqs
}

func TestListInterrogationEvents(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	running := func(seq int64) map[string]any {
		return map[string]any{"open": true, "run": map[string]any{"status": "running", "seq": seq}}
	}

	d.seedRun(t, "run", "app", queuedRun, now)
	queued, ok, err := d.repo.ListInterrogationEvents(ctx, "run", 0, 10)
	if err != nil || !ok || len(queued.Items) != 0 || queued.Complete {
		t.Fatalf("queued run: %+v ok=%v err=%v; want an empty page that is not complete", queued, ok, err)
	}

	d.seedItems(t, "run", 1, 2, 3)
	// An ADK event that carries no API event.
	d.seedEvent(t, "interrogation", "run", now)
	d.seedItems(t, "run", 4)
	d.seedItems(t, "run", 5, 6)
	d.setRun(t, "run", "app", running(6))

	for _, tc := range []struct {
		name  string
		after int64
		limit int
		want  []int64
		last  int64
	}{
		{"flattened", 0, 10, []int64{1, 2, 3, 4, 5, 6}, 6},
		{"after in the middle of an ADK event", 2, 10, []int64{3, 4, 5, 6}, 6},
		{"cut at the limit", 0, 2, []int64{1, 2}, 2},
		{"cut inside an ADK event", 1, 3, []int64{2, 3, 4}, 4},
		{"after the last", 6, 10, []int64{}, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, _, err := d.repo.ListInterrogationEvents(ctx, "run", tc.after, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if got := eventSeqs(page); !slices.Equal(got, tc.want) || page.LastSequence != tc.last || page.Complete {
				t.Errorf("events %v, last %d, complete %v; want %v, %d, false", got, page.LastSequence, page.Complete, tc.want, tc.last)
			}
		})
	}
	page, _, _ := d.repo.ListInterrogationEvents(ctx, "run", 4, 10)
	var first struct {
		Seq     int64  `json:"seq"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(page.Items[0].JSON, &first); err != nil || first.Seq != 5 || first.Message != "event 5" {
		t.Errorf("item %s, want it as stored", page.Items[0].JSON)
	}

	d.setRun(t, "run", "app", map[string]any{"open": false, "run": map[string]any{"status": "completed", "seq": 7}})
	// The closing event without its API event: a reader that has not seen
	// sequence 7 is not complete.
	if page, _, _ := d.repo.ListInterrogationEvents(ctx, "run", 0, 10); page.Complete {
		t.Errorf("complete before the last sequence was read: %+v", eventSeqs(page))
	}
	d.seedItems(t, "run", 7)
	for _, tc := range []struct {
		name         string
		after        int64
		limit        int
		wantComplete bool
	}{
		{"whole log", 0, 10, true},
		{"page full", 0, 7, false},
		{"after the last", 7, 10, true},
	} {
		t.Run("ended/"+tc.name, func(t *testing.T) {
			page, _, err := d.repo.ListInterrogationEvents(ctx, "run", tc.after, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if page.Complete != tc.wantComplete {
				t.Errorf("complete = %v, want %v (events %v)", page.Complete, tc.wantComplete, eventSeqs(page))
			}
		})
	}

	d.seedRun(t, "stopped", "s", closedQueuedRun, now)
	if page, _, _ := d.repo.ListInterrogationEvents(ctx, "stopped", 0, 10); len(page.Items) != 0 || !page.Complete {
		t.Errorf("run closed while queued: %+v, want an empty page that is complete", page)
	}

	d.start(t, ctx, "closed", "c")
	if ok, err := d.sessions.CloseQueued(ctx, "closed", interrogation.Closed{Reason: "stopped_by_user", At: now}); !ok || err != nil {
		t.Fatalf("close queued: %v %v", ok, err)
	}
	if page, _, _ := d.repo.ListInterrogationEvents(ctx, "closed", 0, 10); len(page.Items) != 0 || !page.Complete {
		t.Errorf("run closed while queued by the session store: %+v, want an empty page that is complete", page)
	}

	d.start(t, ctx, "overdue", "o")
	d.appendRun(t, "overdue", map[string]any{"run": map[string]any{"started_at": now, "seq": 2}}, item(1), item(2))
	if err := d.sessions.CloseOverdue(ctx, "overdue", interrogation.Closed{Reason: "interrupted", At: now}); err != nil {
		t.Fatal(err)
	}
	if page, _, _ := d.repo.ListInterrogationEvents(ctx, "overdue", 0, 10); !slices.Equal(eventSeqs(page), []int64{1, 2}) || !page.Complete {
		t.Errorf("run closed without the workflow: %v complete %v", eventSeqs(page), page.Complete)
	}

	if _, ok, err := d.repo.ListInterrogationEvents(ctx, "unknown", 0, 10); ok || err != nil {
		t.Errorf("unknown run: ok=%v err=%v", ok, err)
	}
}

func TestInterrogationSources(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	seen := now.Add(-time.Minute)

	// One source per workload; its id is what the call tree syncer keys nodes by.
	for i, workload := range []string{"app", "other"} {
		id := int64(i + 1)
		d.exec(t, `INSERT INTO sources (source_id, platform) VALUES ($1, 'k8s')`, id)
		d.exec(t, `INSERT INTO k8s_source_identity (source_id, namespace, workload_kind, workload_name, container_name)
			VALUES ($1, 'ns', 'Deployment', $2, 'app')`, id, workload)
	}
	for _, n := range []struct {
		source   int64
		tx       int64
		function string
	}{
		{1, 1, "a.B.c"}, {1, 1, "a.B.d"}, {1, 2, "a.B.c"},
		{2, math.MaxInt64, "x.Y.z"},
	} {
		d.exec(t, `INSERT INTO interrogation_call_tree_nodes (source_id, transaction_id, sample_type, node_id, parent, function_name, frame_type)
			VALUES ($1, $2, 'samples', $3, 'root', $3, 'jvm')`, n.source, n.tx, n.function)
	}
	for _, tx := range []struct {
		id        int64
		source    int64
		operation string
		volume    int64
	}{{1, 1, "GET /a", 10}, {2, 1, "POST /b", 50}, {math.MaxInt64, 2, "GET /z", 5}} {
		d.exec(t, `INSERT INTO transactions (transaction_id, source_id, service, operation, operation_name, entry_kind)
			VALUES ($1, $2, 'svc', $3, $3, 'HTTP')`, tx.id, tx.source, tx.operation)
		d.exec(t, `INSERT INTO transaction_activity (transaction_id, volume, last_seen) VALUES ($1, $2, $3)`, tx.id, tx.volume, seen)
	}
	d.seedRun(t, "run", "app", runningRun, now)
	d.seedChange(t, "run", "app", "a.B.c", now, now.Add(time.Hour))
	ended := d.seedChange(t, "run", "app", "a.B.d", now, now.Add(time.Hour))
	d.setChange(t, ended, `state = 'reverted', end_reason = 'stop'`)
	d.seedChange(t, "run", "app", "a.B.expired", now, now.Add(-time.Minute))

	sources, err := d.repo.ListInterrogationSources(ctx, 100, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 {
		t.Fatalf("sources %+v", sources)
	}
	app, other := sources[0], sources[1]
	if !reflect.DeepEqual(app.Source, deployment("app")) || app.Transactions != 2 || !app.LastSeen.Equal(seen) || app.OpenID != "run" || app.LiveChanges != 1 {
		t.Errorf("app = %+v", app)
	}
	if other.Source.Workload() != "ns/Deployment/other" || other.Transactions != 1 || other.OpenID != "" || other.LiveChanges != 0 {
		t.Errorf("other = %+v", other)
	}

	txs, err := d.repo.ListInterrogationSourceTransactions(ctx, deployment("app"), 100)
	if err != nil {
		t.Fatal(err)
	}
	// Busiest first.
	if len(txs) != 2 || txs[0].TransactionID != 2 || txs[0].Volume != 50 || txs[0].Functions != 1 ||
		txs[1].TransactionID != 1 || txs[1].Operation != "GET /a" || txs[1].Functions != 2 || !txs[1].LastSeen.Equal(seen) {
		t.Errorf("transactions %+v", txs)
	}
	if txs, err := d.repo.ListInterrogationSourceTransactions(ctx, deployment("none"), 100); err != nil || len(txs) != 0 {
		t.Errorf("unknown source: %+v %v", txs, err)
	}
}

// The changes of a run as the workflow and the run view read them, and the
// writes outside the reconciler that end changes: giving up on a change, a
// stop with revert, and the leader's revert of closed runs.
func TestInterrogationChanges(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	ttl := now.Add(time.Hour)
	d.seedRun(t, "run", "app", runningRun, now)
	first := d.seedChange(t, "run", "app", "a.B.first", now, ttl)
	failed := d.seedChange(t, "run", "app", "a.B.failed", now.Add(time.Second), ttl)
	expired := d.seedChange(t, "run", "app", "a.B.expired", now.Add(2*time.Second), now.Add(-time.Minute))
	// Seen before first, with an id after it: the list is by first_seen.
	early := d.seedChange(t, "run", "app", "z.Early", now.Add(-time.Second), ttl)
	d.setChange(t, early, `state = 'kept', expires_at = 'epoch'`)

	got, ok, err := d.repo.GetInterrogationChange(ctx, first)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.ChangeID != first || got.Round != 1 || got.Language != "java" || got.Desired != repo.ChangeApproved ||
		!got.ExpiresAt.Equal(ttl) || !got.AppliedAt.IsZero() || got.Interrogation == nil || got.Interrogation.ID != "run" {
		t.Errorf("change = %+v", got)
	}
	if _, ok, err := d.repo.GetInterrogationChange(ctx, "chg_unknown"); ok || err != nil {
		t.Errorf("unknown change: ok=%v err=%v", ok, err)
	}

	if err := d.repo.EndInterrogationChange(ctx, failed, repo.ChangeNotAppliedInTime, now); err != nil {
		t.Fatal(err)
	}
	if err := d.repo.EndInterrogationChange(ctx, failed, "rule_disabled", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := d.repo.GetInterrogationChange(ctx, failed); c.State(now) != repo.ChangeFailed || c.EndReason != repo.ChangeNotAppliedInTime || !c.UpdatedAt.Equal(now) {
		t.Errorf("given up change, ended twice: %+v", c)
	}

	if err := d.repo.RevertInterrogationProbes(ctx, "run", now); err != nil {
		t.Fatal(err)
	}
	if err := d.repo.RevertInterrogationProbes(ctx, "run", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	run, err := d.repo.ListInterrogationChanges(ctx, "run")
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	for _, c := range run {
		states = append(states, c.ChangeID+"/"+string(c.State(now))+"/"+c.EndReason)
	}
	want := []string{early + "/requested/", first + "/reverted/stop", failed + "/failed/not_applied_in_time", expired + "/expired/"}
	if !slices.Equal(states, want) {
		t.Errorf("run's changes after a stop with revert, oldest first: %v, want %v", states, want)
	}

	// The leader reverts the live changes of closed runs whose stop asked for
	// it, and only those.
	for _, id := range []string{"revert", "keep", "open"} {
		state := map[string]any{"open": false, "run": map[string]any{"status": "stopped"}}
		if id == "open" {
			state = runningRun
		}
		d.seedRun(t, id, id, state, now)
		changes := "revert"
		if id == "keep" {
			changes = "keep"
		}
		d.setControl(t, id, map[string]any{"stop": map[string]any{"changes": changes}})
		d.seedChange(t, id, id, "a.B.c", now, ttl)
	}
	n, err := d.repo.RevertStoppedInterrogationProbes(ctx, now)
	if err != nil || n != 1 {
		t.Errorf("revert stopped: %d %v, want 1", n, err)
	}
	if c, _, _ := d.repo.GetInterrogationChange(ctx, "chg_revert_a.B.c"); c.Desired != repo.ChangeReverted || c.EndReason != "stop" {
		t.Errorf("change of a run stopped with revert: %+v", c)
	}
	if n, err := d.repo.RevertStoppedInterrogationProbes(ctx, now); err != nil || n != 0 {
		t.Errorf("revert stopped again: %d %v, want 0", n, err)
	}
}

func TestInterrogationChangeActions(t *testing.T) {
	d := newInterrogationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	ttl := now.Add(time.Hour)
	d.seedRun(t, "run", "app", runningRun, now)
	d.seedRun(t, "other", "web", runningRun, now)
	keep := d.seedChange(t, "run", "app", "a.B.keep", now, ttl)
	revert := d.seedChange(t, "run", "app", "a.B.revert", now.Add(time.Second), ttl)
	expired := d.seedChange(t, "run", "app", "a.B.expired", now.Add(2*time.Second), now.Add(-time.Minute))
	web := d.seedChange(t, "other", "web", "a.W.web", now, ttl)
	webLater := d.seedChange(t, "other", "web", "a.W.later", now, now.Add(2*time.Hour))

	c, ok, err := d.repo.KeepInterrogationChange(ctx, keep, "jane.doe", now)
	if err != nil || !ok {
		t.Fatalf("keep: ok=%v err=%v", ok, err)
	}
	if c.Desired != repo.ChangeKept || c.KeptBy != "jane.doe" || !c.KeptAt.Equal(now) || !c.ExpiresAt.IsZero() ||
		c.Lifetime() != repo.ChangePermanent || c.Interrogation == nil || c.Interrogation.ID != "run" {
		t.Errorf("kept change = %+v", c)
	}
	if _, ok, err := d.repo.KeepInterrogationChange(ctx, keep, "jane.doe", now); ok || err != nil {
		t.Errorf("keeping a kept change: ok=%v err=%v", ok, err)
	}
	if _, ok, err := d.repo.KeepInterrogationChange(ctx, expired, "jane.doe", now); ok || err != nil {
		t.Errorf("keeping an expired change: ok=%v err=%v", ok, err)
	}
	if _, ok, err := d.repo.RevertInterrogationChange(ctx, keep, repo.ChangeApproved, repo.ChangeRevert, now); ok || err != nil {
		t.Errorf("reverting a kept change: ok=%v err=%v", ok, err)
	}
	if _, ok, err := d.repo.RevertInterrogationChange(ctx, expired, repo.ChangeApproved, repo.ChangeRevert, now); ok || err != nil {
		t.Errorf("reverting an expired change: ok=%v err=%v", ok, err)
	}

	sum, err := d.repo.InterrogationChangesSummary(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	wantBySource := []repo.InterrogationSourceChanges{
		{Source: deployment("app"), Language: "java", Live: 2},
		{Source: deployment("web"), Language: "java", Live: 2},
	}
	if sum.Live != 4 || sum.Temporary != 3 || sum.Permanent != 1 || !sum.NextExpiryAt.Equal(ttl) ||
		sum.NextExpiryChangeID != web || !reflect.DeepEqual(sum.BySource, wantBySource) {
		t.Errorf("summary = %+v", sum)
	}

	listed, err := d.repo.ListClusterInterrogationChanges(ctx, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range listed {
		order = append(order, c.ChangeID)
	}
	// web and revert expire together, and the id breaks the tie.
	if want := []string{web, revert, webLater, keep}; !slices.Equal(order, want) {
		t.Errorf("cluster changes %v, want %v: soonest expiry first, kept last", order, want)
	}

	c, ok, err = d.repo.RevertInterrogationChange(ctx, revert, repo.ChangeApproved, repo.ChangeRevert, now)
	if err != nil || !ok || c.State(now) != repo.ChangeStateReverted || c.EndReason != string(repo.ChangeRevert) {
		t.Errorf("revert: %+v ok=%v err=%v", c, ok, err)
	}
	if _, ok, err := d.repo.RevertInterrogationChange(ctx, revert, repo.ChangeApproved, repo.ChangeRevert, now); ok || err != nil {
		t.Errorf("reverting twice: ok=%v err=%v", ok, err)
	}
	// A reverted change is not live, whatever state it is asked to end from.
	if _, ok, err := d.repo.RevertInterrogationChange(ctx, revert, repo.ChangeReverted, repo.ChangeRemove, now.Add(time.Minute)); ok || err != nil {
		t.Errorf("ending a reverted change: ok=%v err=%v", ok, err)
	}
	if c, _, _ := d.repo.GetInterrogationChange(ctx, revert); c.EndReason != string(repo.ChangeRevert) || !c.UpdatedAt.Equal(now) {
		t.Errorf("reverted change after ending it again: %+v", c)
	}
	c, ok, err = d.repo.RevertInterrogationChange(ctx, keep, repo.ChangeKept, repo.ChangeRemove, now)
	if err != nil || !ok || c.State(now) != repo.ChangeStateReverted || c.Lifetime() != repo.ChangePermanent {
		t.Errorf("remove: %+v ok=%v err=%v", c, ok, err)
	}

	n, err := d.repo.RevertAllInterrogationChanges(ctx, deployment("app"), now)
	if err != nil || n != 0 {
		t.Errorf("revert all on app, which has nothing live: %d, %v", n, err)
	}
	// A partial or empty k8s source is refused, never taken for the whole cluster.
	for _, w := range []*repo.InterrogationK8sSource{{Kind: "Deployment", Name: "web"}, {}} {
		if n, err = d.repo.RevertAllInterrogationChanges(ctx, repo.InterrogationSource{Platform: repo.SourcePlatformK8s, K8s: w}, now); err == nil || n != 0 {
			t.Errorf("revert all with source %+v: %d, %v", *w, n, err)
		}
	}
	d.setChange(t, keep, `state = 'kept'`)
	if n, err = d.repo.RevertAllInterrogationChanges(ctx, repo.InterrogationSource{}, now); err != nil || n != 2 {
		t.Errorf("revert all: %d, %v", n, err)
	}
	if c, _, _ := d.repo.GetInterrogationChange(ctx, keep); c.Desired != repo.ChangeKept {
		t.Errorf("revert all reverted a kept change: %+v", c)
	}

	d.exec(t, `DELETE FROM adk.sessions WHERE user_id = 'other'`)
	if c, ok, err := d.repo.GetInterrogationChange(ctx, web); err != nil || !ok || c.Interrogation != nil || c.Source.Workload() != "ns/Deployment/web" {
		t.Errorf("a change whose run is gone: %+v ok=%v err=%v", c, ok, err)
	}
}

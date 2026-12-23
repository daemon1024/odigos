package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/adk/v2/session"
	"sigs.k8s.io/controller-runtime/pkg/client"

	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/insights/internal/api/http/apimap"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/db/postgres"
	"github.com/odigos-io/odigos/insights/internal/db/postgres/pgtest"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// interrogationServer is the API on a migrated database of the test's own,
// with no leader: nothing picks a run up unless the test does.
type interrogationServer struct {
	h        http.Handler
	api      *API
	repo     *postgres.Repo
	sessions *interrogation.Sessions
	// rules stands in for the cluster's InstrumentationRules.
	rules client.Client
	sql   *pgxpool.Pool
	// offset moves the handlers' clock.
	offset atomic.Int64
}

func newInterrogationServer(t *testing.T) *interrogationServer {
	t.Helper()
	dsn := pgtest.NewDatabase(t)
	ctx := context.Background()
	r, err := postgres.Open(dsn, engine.NewBaselineCodec())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	sessions, err := interrogation.OpenSessions(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessions.Close)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	commonlogger.Init("error", "insights-test")
	h, api := NewRouter(r, commonlogger.LoggerCompat())
	s := &interrogationServer{h: h, api: api, repo: r, sessions: sessions, rules: newRuleClient(t), sql: pool}
	s.serve(sessions)
	return s
}

func (s *interrogationServer) serve(sessions InterrogationSessions) {
	s.api.SetInterrogations(InterrogationsConfig{
		Enabled:         true,
		ModelConfigured: true,
		Sessions:        sessions,
		Rules:           s.rules,
		RuleWriter:      s.rules,
		now:             func() time.Time { return time.Now().Add(time.Duration(s.offset.Load())) },
	})
}

// refusingSessions refuses one kind of write as a write that lost to another
// writer on every retry; before runs first, as that other writer.
type refusingSessions struct {
	*interrogation.Sessions
	refuse string
	before func(id string)
}

func (r refusingSessions) refused(write, id string) error {
	if write != r.refuse {
		return nil
	}
	if r.before != nil {
		r.before(id)
	}
	return fmt.Errorf("%s interrogation %s: %w", write, id, &pgconn.PgError{Code: "40001"})
}

func (r refusingSessions) Start(ctx context.Context, id string, req repo.InterrogationRequest) error {
	if err := r.refused("start", id); err != nil {
		return err
	}
	return r.Sessions.Start(ctx, id, req)
}

func (r refusingSessions) CloseQueued(ctx context.Context, id string, c interrogation.Closed) (bool, error) {
	if err := r.refused("close", id); err != nil {
		return false, err
	}
	return r.Sessions.CloseQueued(ctx, id, c)
}

func (r refusingSessions) Stop(ctx context.Context, id string, stop interrogation.Stop) error {
	if err := r.refused("stop", id); err != nil {
		return err
	}
	return r.Sessions.Stop(ctx, id, stop)
}

func (r refusingSessions) Extend(ctx context.Context, id string, seconds, maxTotal int, now time.Time) error {
	if err := r.refused("extend", id); err != nil {
		return err
	}
	return r.Sessions.Extend(ctx, id, seconds, maxTotal, now)
}

func (s *interrogationServer) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, s.h, method, path, body)
}

func (s *interrogationServer) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := s.sql.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// evidence gives workload ns/Deployment/<name> a call graph for each
// transaction, keyed by a source id derived from the name.
func (s *interrogationServer) evidence(t *testing.T, name string, txs ...int64) {
	t.Helper()
	s.exec(t, `INSERT INTO sources (source_id, platform) VALUES (hashtextextended($1, 0), 'k8s') ON CONFLICT DO NOTHING`, name)
	s.exec(t, `INSERT INTO k8s_source_identity (source_id, namespace, workload_kind, workload_name, container_name)
		VALUES (hashtextextended($1, 0), 'ns', 'Deployment', $1, 'app') ON CONFLICT DO NOTHING`, name)
	for _, tx := range txs {
		s.exec(t, `INSERT INTO interrogation_call_tree_nodes (source_id, transaction_id, sample_type, node_id, parent, function_name, frame_type)
			VALUES (hashtextextended($1, 0), $2, 'samples', 'n1', 'root', 'a.B.c', 'jvm')`, name, tx)
		s.exec(t, `INSERT INTO transactions (transaction_id, source_id, service, operation, operation_name, entry_kind)
			VALUES ($1, hashtextextended($2, 0), $2, 'GET /x', 'GET /x', 'HTTP') ON CONFLICT DO NOTHING`, tx, name)
	}
}

func startBody(name string, extra string) string {
	return `{"source":{"platform":"k8s","k8s":{"namespace":"ns","kind":"Deployment","name":"` + name + `"}}` + extra + `}`
}

func decodeBody[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return v
}

// start starts a run on workload name and returns it.
func (s *interrogationServer) start(t *testing.T, name, extra string) apitypes.Interrogation {
	t.Helper()
	w := s.do(t, http.MethodPost, "/api/v1/interrogations", startBody(name, extra))
	if w.Code != http.StatusCreated {
		t.Fatalf("start %s: %d %s", name, w.Code, w.Body.String())
	}
	return decodeBody[apitypes.Interrogation](t, w)
}

func (s *interrogationServer) get(t *testing.T, id string) apitypes.Interrogation {
	t.Helper()
	w := s.do(t, http.MethodGet, "/api/v1/interrogations/"+id, "")
	if w.Code != http.StatusOK {
		t.Fatalf("get %s: %d %s", id, w.Code, w.Body.String())
	}
	return decodeBody[apitypes.Interrogation](t, w)
}

// appendRun appends delta to the run's session as the workflow's runner does:
// on a copy it read before, with ADK's own check against a newer write.
func (s *interrogationServer) appendRun(ctx context.Context, id string, delta map[string]any) error {
	svc := s.sessions.Service()
	got, err := svc.Get(ctx, &session.GetRequest{AppName: interrogation.AppName, UserID: id, SessionID: id})
	if err != nil {
		return err
	}
	ev := session.NewEvent(ctx, "runner")
	ev.Author = "interrogation"
	ev.Actions.StateDelta = delta
	return svc.AppendEvent(ctx, got.Session, ev)
}

func runState(status string, startedAt time.Time) map[string]any {
	return map[string]any{
		"v": interrogation.StateVersion, "status": status, "node": "gate", "round": 1, "started_at": startedAt,
	}
}

// tryPickUp is what the leader does with a queued run, as far as the API can
// tell: its runner reads the session and, when the run is still queued, the
// first node writes the workflow's state. ADK refuses that write when the
// session changed since the read. The supervisor is built elsewhere; the
// races here need no more of it.
func (s *interrogationServer) tryPickUp(ctx context.Context, id string) (bool, error) {
	svc := s.sessions.Service()
	got, err := svc.Get(ctx, &session.GetRequest{AppName: interrogation.AppName, UserID: id, SessionID: id})
	if err != nil {
		return false, err
	}
	open, _ := got.Session.State().Get("open")
	if _, err := got.Session.State().Get("run"); open != true || err == nil {
		return false, nil
	}
	ev := session.NewEvent(ctx, "runner")
	ev.Author = "interrogation"
	ev.Actions.StateDelta = map[string]any{"run": runState("running", time.Now())}
	if err := svc.AppendEvent(ctx, got.Session, ev); err != nil {
		return false, err
	}
	return true, nil
}

func (s *interrogationServer) pickUp(t *testing.T, id string) {
	t.Helper()
	if ran, err := s.tryPickUp(context.Background(), id); !ran || err != nil {
		t.Fatalf("pick up %s: %v %v", id, ran, err)
	}
}

// end appends the workflow's last event.
func (s *interrogationServer) end(t *testing.T, id string, startedAt time.Time) {
	t.Helper()
	run := runState("completed", startedAt)
	run["end_reason"], run["ended_at"], run["node"] = "done", time.Now(), ""
	if err := s.appendRun(context.Background(), id, map[string]any{"run": run, "open": false}); err != nil {
		t.Fatal(err)
	}
}

// probe creates a rule of the run that probes target on workload name, as
// the run's tool does.
func (s *interrogationServer) probe(t *testing.T, id, name, target string) string {
	t.Helper()
	r := probeRule(id, name, target)
	if err := s.rules.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return r.Name
}

type errorBody struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

// engineStartingPhrases are what the frontend reads in a 503 message as the
// engine starting (frontend/services/insights/errors.go).
var engineStartingPhrases = []string{"not ready", "is starting", "engine starting"}

// wantError checks the status and details.reason of an error response; its
// message may read as the engine starting only for not_ready.
func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, reason string) errorBody {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
	}
	body := decodeBody[errorBody](t, w)
	if got, _ := body.Error.Details["reason"].(string); got != reason {
		t.Fatalf("reason %q, want %q: %s", got, reason, w.Body.String())
	}
	if reason != reasonNotReady {
		for _, p := range engineStartingPhrases {
			if strings.Contains(strings.ToLower(body.Error.Message), p) {
				t.Errorf("message %q contains %q", body.Error.Message, p)
			}
		}
	}
	return body
}

// Before the migration created ADK's schema, the endpoints say to retry.
func TestInterrogations_SchemaMissing(t *testing.T) {
	s := newInterrogationServer(t)
	s.exec(t, `DROP SCHEMA adk CASCADE`)
	wantError(t, s.do(t, http.MethodGet, "/api/v1/interrogations", ""), http.StatusServiceUnavailable, reasonNotReady)
	wantError(t, s.do(t, http.MethodGet, "/api/v1/interrogations/"+uuid.NewString(), ""), http.StatusServiceUnavailable, reasonNotReady)
}

func TestInterrogationOptions(t *testing.T) {
	s := newInterrogationServer(t)
	w := s.do(t, http.MethodGet, "/api/v1/interrogations/options", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var got, want any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	// The example of the contract.
	if err := json.Unmarshal([]byte(`{
  "enabled": true,
  "model_configured": true,
  "cases": [
    {"id": "latency_breakdown", "question": "Where does the slowest transaction spend its time?"},
    {"id": "error_breakdown", "question": "Where do the failing requests fail?"},
    {"id": "tail_latency", "question": "Why are some requests much slower than the rest?"}],
  "scope_by": [
    {"value": "slowest", "default_with_case": true, "default_with_question": false},
    {"value": "call_graph", "default_with_case": false, "default_with_question": true}],
  "changes": {
    "kinds": ["custom_instrumentation", "kernel_spans", "payload_collection", "headers_collection", "code_attributes", "trace_verbosity"]},
  "budget": {
    "max_changes": {"supported": true, "default": 20, "min": 1, "max": 50, "choices": []},
    "time_limit_seconds": {"supported": true, "default": 3600, "min": 300, "max": 14400, "choices": [900, 3600, 14400]}},
  "max_rounds": 5,
  "extend": {"default_seconds": 1800, "max_total_seconds": 28800},
  "max_transaction_ids": 20
}`), &want); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("options\n got %v\nwant %v", got, want)
	}
}

func (s *interrogationServer) openRuns(t *testing.T) int {
	t.Helper()
	var n int
	if err := s.sql.QueryRow(context.Background(),
		`SELECT count(*) FROM adk.sessions WHERE app_name = 'interrogation' AND state->>'open' = 'true'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// With no model configured the options say so, a run with no case is
// refused whether or not it asks a question, and a run with a case starts.
func TestStart_NoModel(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	s.api.SetInterrogations(InterrogationsConfig{Enabled: true, Sessions: s.sessions})

	var opts apitypes.InterrogationOptions
	w := s.do(t, http.MethodGet, "/api/v1/interrogations/options", "")
	if err := json.Unmarshal(w.Body.Bytes(), &opts); err != nil || opts.ModelConfigured || len(opts.Cases) == 0 {
		t.Fatalf("options %s (%v), want no model and the cases", w.Body.String(), err)
	}
	for _, extra := range []string{`,"question":"why is it slow?"`, ""} {
		w := s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", extra))
		if got := wantError(t, w, 422, reasonInvalidArgument).Error.Details["field"]; got != "case" {
			t.Errorf("field %v, want case", got)
		}
	}
	if n := s.openRuns(t); n != 0 {
		t.Fatalf("refused starts stored %d runs", n)
	}
	w = s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", `,"case":"`+opts.Cases[0].Id+`"`))
	var run apitypes.Interrogation
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || w.Code/100 != 2 {
		t.Fatalf("%d %s (%v)", w.Code, w.Body.String(), err)
	}
	if run.Case != opts.Cases[0].Id || run.Title != opts.Cases[0].Question {
		t.Errorf("case %q titled %q, want %q titled by its question", run.Case, run.Title, opts.Cases[0].Question)
	}
}

// Validation runs in the documented order: bounds, evidence, transaction ids,
// then the workload.
func TestStart_ValidationOrder(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	s.start(t, "app", "")
	steps := []struct {
		body   string
		status int
		reason string
	}{
		// A source on another platform and everything after it.
		{`{"source":{"platform":"vm"},"budget":{"max_changes":51}}`, 422, reasonInvalidArgument},
		// A case with a question and no evidence.
		{startBody("billing", `,"case":"latency_breakdown","question":"why?"`), 422, reasonInvalidArgument},
		// A bound and no evidence.
		{startBody("billing", `,"budget":{"max_changes":51}`), 422, reasonInvalidArgument},
		// No evidence.
		{startBody("billing", `,"transaction_ids":[9]`), 422, reasonNoEvidence},
		// A transaction without a call graph and a busy workload.
		{startBody("app", `,"transaction_ids":[9]`), 422, reasonInvalidArgument},
		// A busy workload.
		{startBody("app", ""), http.StatusConflict, reasonSourceBusy},
	}
	for _, st := range steps {
		wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations", st.body), st.status, st.reason)
	}
}

// With no leader a run stays queued; it holds its workload until a stop ends
// it, which needs no leader either.
func TestStart_QueuedLifecycle(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1, 2)
	run := s.start(t, "app", `,"question":"why?","transaction_ids":[2],"changes":{"custom_instrumentation":{}},"budget":{"max_changes":3},"actor":"jane.doe"`)
	if run.Status != string(repo.InterrogationQueued) || run.Title != "why?" || run.AllowedChanges.CustomInstrumentation == nil ||
		run.AllowedChanges.KernelSpans != nil || run.Usage.MaxChanges != 3 || run.Budget.MaxChanges != 3 || run.Budget.TimeLimitSeconds != 3600 ||
		run.Budget.MaxRounds != 5 || run.Trigger.Kind != "manual" || run.Trigger.Actor != "jane.doe" || run.StartedAt != nil ||
		run.DisplayId != apimap.DisplayID(run.Id) {
		t.Fatalf("started %+v", run)
	}
	if got := s.get(t, run.Id); got.Status != string(repo.InterrogationQueued) || got.Id != run.Id {
		t.Fatalf("get %+v", got)
	}
	w := s.do(t, http.MethodGet, "/api/v1/interrogations", "")
	if list := decodeBody[apitypes.InterrogationList](t, w); list.Count != 1 || list.Items[0].Id != run.Id {
		t.Fatalf("list %s", w.Body.String())
	}

	busy := wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", "")), http.StatusConflict, reasonSourceBusy)
	if busy.Error.Details["interrogation_id"] != run.Id || busy.Error.Details["display_id"] != run.DisplayId {
		t.Errorf("busy details %v", busy.Error.Details)
	}

	w = s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/stop", "")
	if w.Code != http.StatusOK {
		t.Fatalf("stop %d %s", w.Code, w.Body.String())
	}
	stopped := decodeBody[apitypes.Interrogation](t, w)
	if stopped.Status != string(repo.InterrogationStopped) || stopped.EndReason != string(repo.InterrogationStoppedByUser) ||
		stopped.Stop == nil || stopped.Stop.Changes != "disable" || stopped.EndedAt == nil {
		t.Fatalf("stopped %+v", stopped)
	}
	w = s.do(t, http.MethodGet, "/api/v1/interrogations/"+run.Id+"/events?after=0", "")
	events := decodeBody[apitypes.InterrogationEventList](t, w)
	if w.Code != http.StatusOK || events.Count != 0 || !events.Complete {
		t.Fatalf("events %d %s", w.Code, w.Body.String())
	}
	// The workload is free again.
	s.start(t, "app", "")
}

// A queued run that waited for a leader past the timeout loses its workload
// to the next start.
func TestStart_ReplacesStaleQueuedRun(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	old := s.start(t, "app", "")
	s.offset.Store(int64(interrogationQueueTimeout))
	next := s.start(t, "app", "")
	if next.Status != string(repo.InterrogationQueued) {
		t.Errorf("new run %s", next.Status)
	}
	got := s.get(t, old.Id)
	if got.Status != string(repo.InterrogationFailed) || got.EndReason != string(repo.InterrogationInterrupted) || got.Error != "was not started within 5m0s" {
		t.Errorf("old run %s %s %q", got.Status, got.EndReason, got.Error)
	}
}

func TestStart_QueuedRunWithinTimeoutIsBusy(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	old := s.start(t, "app", "")
	s.offset.Store(int64(interrogationQueueTimeout - 5*time.Second))
	wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", "")), http.StatusConflict, reasonSourceBusy)
	// A run the leader picked up is never taken, however old.
	s.pickUp(t, old.Id)
	s.offset.Store(int64(time.Hour))
	wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", "")), http.StatusConflict, reasonSourceBusy)
	if got := s.get(t, old.Id); got.Status != string(repo.InterrogationRunning) {
		t.Errorf("old run %s", got.Status)
	}
}

// A start that takes the workload of a stale queued run races the leader
// picking that run up. Either the old run is closed and never runs, and the
// start is accepted, or it runs and the start is refused; never both.
func TestStart_ReplacesStaleQueuedRun_RacesPickup(t *testing.T) {
	s := newInterrogationServer(t)
	ctx := context.Background()
	var replaced, ran int
	for i := range 200 {
		name := fmt.Sprintf("app-%d", i)
		s.evidence(t, name, 1)
		s.offset.Store(0)
		old := s.start(t, name, "")
		s.offset.Store(int64(interrogationQueueTimeout))

		var picked bool
		var w *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Go(func() {
			// The start reads three times before it closes the old run; the
			// delays spread the pickup over that window.
			time.Sleep(time.Duration(i%40) * 250 * time.Microsecond)
			// A refused write is a pickup that did not happen.
			picked, _ = s.tryPickUp(ctx, old.Id)
		})
		wg.Go(func() {
			w = do(t, s.h, http.MethodPost, "/api/v1/interrogations", startBody(name, ""))
		})
		wg.Wait()

		got, ok, err := s.repo.GetInterrogation(ctx, old.Id)
		if err != nil || !ok {
			t.Fatalf("race %d: %v %v", i, ok, err)
		}
		if got.Started != picked {
			t.Fatalf("race %d: run state %v, pickup %v", i, got.Started, picked)
		}
		switch {
		case got.Started && !got.Open:
			t.Fatalf("race %d: the old run was closed and also run", i)
		case got.Started:
			if w.Code != http.StatusConflict {
				t.Fatalf("race %d: the old run runs and the start answered %d %s", i, w.Code, w.Body.String())
			}
			ran++
		case !got.Open:
			if w.Code != http.StatusCreated {
				t.Fatalf("race %d: the old run was closed and the start answered %d %s", i, w.Code, w.Body.String())
			}
			replaced++
			s.stop(t, decodeBody[apitypes.Interrogation](t, w).Id, "")
		default:
			t.Fatalf("race %d: the old run is still queued; start %d %s", i, w.Code, w.Body.String())
		}
	}
	t.Logf("200 races: replaced %d, ran %d", replaced, ran)
}

func (s *interrogationServer) stop(t *testing.T, id, body string) (apitypes.Interrogation, int) {
	t.Helper()
	w := s.do(t, http.MethodPost, "/api/v1/interrogations/"+id+"/stop", body)
	if w.Code != http.StatusOK && w.Code != http.StatusAccepted {
		t.Fatalf("stop %s: %d %s", id, w.Code, w.Body.String())
	}
	return decodeBody[apitypes.Interrogation](t, w), w.Code
}

func TestStop(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)

	t.Run("a picked up run is stopping", func(t *testing.T) {
		run := s.start(t, "app", "")
		s.pickUp(t, run.Id)
		got, code := s.stop(t, run.Id, `{"changes":"keep","actor":"jane.doe"}`)
		if code != http.StatusAccepted || got.Status != string(repo.InterrogationStopping) || got.Stop == nil || got.Stop.Actor != "jane.doe" {
			t.Fatalf("%d %+v", code, got)
		}
		// A later disable overrides the keep and keeps the first stop's actor.
		got, code = s.stop(t, run.Id, `{"changes":"disable","actor":"dana"}`)
		if code != http.StatusAccepted || got.Stop.Changes != "disable" || got.Stop.Actor != "jane.doe" {
			t.Fatalf("%d %+v", code, got.Stop)
		}
		s.end(t, run.Id, time.Now())
	})

	t.Run("an ended run keeps how it ended", func(t *testing.T) {
		run := s.start(t, "app", "")
		s.pickUp(t, run.Id)
		s.end(t, run.Id, time.Now())
		got, code := s.stop(t, run.Id, "")
		if code != http.StatusOK || got.Status != "completed" || got.EndReason != "done" || got.Stop == nil {
			t.Fatalf("%d %+v", code, got)
		}
	})

	t.Run("a stop on an ended run leaves its rules to the person", func(t *testing.T) {
		run := s.start(t, "app", `,"changes":{"custom_instrumentation":{}}`)
		s.pickUp(t, run.Id)
		change := s.probe(t, run.Id, "app", "a.B.c")
		s.end(t, run.Id, time.Now())
		got, code := s.stop(t, run.Id, `{"changes":"disable","actor":"jane.doe"}`)
		if code != http.StatusOK || got.ChangeCounts.Active != 1 {
			t.Fatalf("%d %+v", code, got.ChangeCounts)
		}
		if c := s.change(t, run.Id, change); c.State != "active" {
			t.Errorf("change %s", c.State)
		}
	})

	t.Run("a run stopped while queued keeps its first stop", func(t *testing.T) {
		run := s.start(t, "app", "")
		first, _ := s.stop(t, run.Id, `{"changes":"keep","actor":"jane.doe"}`)
		got, code := s.stop(t, run.Id, `{"changes":"disable","actor":"dana"}`)
		if code != http.StatusOK || got.Status != string(repo.InterrogationStopped) || got.Stop == nil || *got.Stop != *first.Stop {
			t.Fatalf("%d %s %+v, first %+v", code, got.Status, got.Stop, first.Stop)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		if w := s.do(t, http.MethodPost, "/api/v1/interrogations/nope/stop", ""); w.Code != http.StatusNotFound {
			t.Errorf("%d %s", w.Code, w.Body.String())
		}
	})

	t.Run("bad changes", func(t *testing.T) {
		run := s.start(t, "app", "")
		wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/stop", `{"changes":"later"}`), 422, reasonInvalidArgument)
		s.stop(t, run.Id, "")
	})
}

// A write that kept losing to other writers is answered from the run as it
// is read afterwards.
func TestInterrogations_RefusedWrites(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	refuse := func(t *testing.T, write string, before func(id string)) {
		s.serve(refusingSessions{Sessions: s.sessions, refuse: write, before: before})
		t.Cleanup(func() { s.serve(s.sessions) })
	}
	stopPath := func(id string) string { return "/api/v1/interrogations/" + id + "/stop" }
	extendPath := func(id string) string { return "/api/v1/interrogations/" + id + "/extend" }

	t.Run("start", func(t *testing.T) {
		refuse(t, "start", nil)
		wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", "")), http.StatusServiceUnavailable, reasonNotReady)
		if n := s.openRuns(t); n != 0 {
			t.Errorf("%d runs stored", n)
		}
	})

	t.Run("stop on a running run", func(t *testing.T) {
		run := s.start(t, "app", "")
		s.pickUp(t, run.Id)
		refuse(t, "stop", nil)
		wantError(t, s.do(t, http.MethodPost, stopPath(run.Id), ""), http.StatusServiceUnavailable, reasonNotReady)
		if got := s.get(t, run.Id); got.Status != string(repo.InterrogationRunning) {
			t.Errorf("status %s", got.Status)
		}
		s.end(t, run.Id, time.Now())
	})

	t.Run("stop on an ended run", func(t *testing.T) {
		run := s.start(t, "app", "")
		s.pickUp(t, run.Id)
		s.end(t, run.Id, time.Now())
		refuse(t, "stop", nil)
		if got, code := s.stop(t, run.Id, ""); code != http.StatusOK || got.Status != "completed" {
			t.Errorf("%d %s", code, got.Status)
		}
	})

	t.Run("stop on a queued run nothing picks up", func(t *testing.T) {
		run := s.start(t, "app", "")
		refuse(t, "close", nil)
		wantError(t, s.do(t, http.MethodPost, stopPath(run.Id), `{"actor":"jane.doe"}`), http.StatusServiceUnavailable, reasonNotReady)
		if got := s.get(t, run.Id); got.Status != string(repo.InterrogationQueued) {
			t.Errorf("status %s", got.Status)
		}
		s.serve(s.sessions)
		// The retry closes it; the stop recorded by the refused one is the first.
		got, code := s.stop(t, run.Id, `{"actor":"dana"}`)
		if code != http.StatusOK || got.Status != string(repo.InterrogationStopped) || got.Stop == nil || got.Stop.Actor != "jane.doe" {
			t.Errorf("%d %s %+v", code, got.Status, got.Stop)
		}
	})

	t.Run("stop on a queued run the leader picks up meanwhile", func(t *testing.T) {
		run := s.start(t, "app", "")
		refuse(t, "close", func(id string) { s.pickUp(t, id) })
		if got, code := s.stop(t, run.Id, ""); code != http.StatusAccepted || got.Status != string(repo.InterrogationStopping) {
			t.Errorf("%d %s", code, got.Status)
		}
		s.end(t, run.Id, time.Now())
	})

	t.Run("extend", func(t *testing.T) {
		run := s.start(t, "app", "")
		s.pickUp(t, run.Id)
		refuse(t, "extend", nil)
		wantError(t, s.do(t, http.MethodPost, extendPath(run.Id), `{"seconds":600}`), http.StatusServiceUnavailable, reasonNotReady)
		if w := s.do(t, http.MethodPost, extendPath("nope"), `{"seconds":600}`); w.Code != http.StatusNotFound {
			t.Errorf("unknown: %d %s", w.Code, w.Body.String())
		}
		s.end(t, run.Id, time.Now())
		wantError(t, s.do(t, http.MethodPost, extendPath(run.Id), `{"seconds":600}`), http.StatusConflict, reasonNotRunning)
	})

	t.Run("extend on a stopping run", func(t *testing.T) {
		run := s.start(t, "app", "")
		s.pickUp(t, run.Id)
		s.stop(t, run.Id, "")
		refuse(t, "extend", nil)
		wantError(t, s.do(t, http.MethodPost, extendPath(run.Id), `{"seconds":600}`), http.StatusConflict, reasonNotRunning)
		s.end(t, run.Id, time.Now())
	})

	t.Run("start over a stale queued run", func(t *testing.T) {
		old := s.start(t, "app", "")
		t.Cleanup(func() { s.offset.Store(0) })
		s.offset.Store(int64(interrogationQueueTimeout))
		refuse(t, "close", nil)
		body := wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations", startBody("app", "")), http.StatusConflict, reasonSourceBusy)
		if body.Error.Details["interrogation_id"] != old.Id {
			t.Errorf("details %v", body.Error.Details)
		}
		if got := s.get(t, old.Id); got.Status != string(repo.InterrogationQueued) {
			t.Errorf("old run %s", got.Status)
		}
	})
}

func TestExtend(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	run := s.start(t, "app", "")
	s.pickUp(t, run.Id)
	before := s.get(t, run.Id)

	w := s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/extend", `{"seconds":1800,"actor":"jane.doe"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	got := decodeBody[apitypes.Interrogation](t, w)
	if got.ExtendedSeconds != 1800 || !got.DeadlineAt.Equal(before.DeadlineAt.Add(1800*time.Second)) || got.Budget.TimeLimitSeconds != 3600 {
		t.Errorf("extended %d deadline %v (was %v)", got.ExtendedSeconds, got.DeadlineAt, before.DeadlineAt)
	}

	for _, body := range []string{`{"seconds":59}`, `{"seconds":14401}`} {
		if got := wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/extend", body), 422, reasonInvalidArgument); got.Error.Details["field"] != "seconds" {
			t.Errorf("%s: %v", body, got.Error.Details)
		}
	}
	// 3600 + 1800 + 14400 + 14400 > 28800.
	if w := s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/extend", `{"seconds":14400}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/extend", `{"seconds":14400}`), 422, reasonInvalidArgument)
	if w := s.do(t, http.MethodPost, "/api/v1/interrogations/nope/extend", `{"seconds":600}`); w.Code != http.StatusNotFound {
		t.Errorf("unknown: %d", w.Code)
	}
	if w := s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/extend", `{`); w.Code != http.StatusBadRequest {
		t.Errorf("malformed: %d", w.Code)
	}

	// The run ended between the page's read and the extend.
	s.end(t, run.Id, time.Now())
	wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogations/"+run.Id+"/extend", `{"seconds":600}`), http.StatusConflict, reasonNotRunning)
}

// change is one change of a run, as the run's detail lists it.
func (s *interrogationServer) change(t *testing.T, runID, name string) apitypes.InterrogationChange {
	t.Helper()
	for _, c := range s.get(t, runID).Changes {
		if c.RuleName == name {
			return c
		}
	}
	t.Fatalf("run %s has no change %s", runID, name)
	return apitypes.InterrogationChange{}
}

// The detail lists a run's rules joined with what its state recorded, and
// the changes it refused, which exist only in its state, and counts them.
func TestInterrogationChanges(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1)
	run := s.start(t, "app", `,"changes":{"custom_instrumentation":{}}`)
	s.pickUp(t, run.Id)
	applied := s.probe(t, run.Id, "app", "a.B.applied")
	now := time.Now().UTC()
	st := runState("running", now)
	st["changes"] = []map[string]any{
		{"name": applied, "kind": "custom_instrumentation", "round": 1, "language": "java", "target": "a.B.applied",
			"reason": "called on every request", "created_at": now, "applied_at": now},
		{"name": "refused-1", "kind": "custom_instrumentation", "round": 1, "language": "java", "target": "a.B.refused",
			"reason": "a guess", "created_at": now.Add(time.Second), "refused": "not_application_code", "detail": "a JDK class"},
	}
	if err := s.appendRun(context.Background(), run.Id, map[string]any{"run": st}); err != nil {
		t.Fatal(err)
	}

	got := s.get(t, run.Id)
	if len(got.Changes) != 2 {
		t.Fatalf("changes %+v", got.Changes)
	}
	a, r := got.Changes[0], got.Changes[1]
	if a.RuleName != applied || a.State != "active" || !a.InEffect || a.Reason != "called on every request" ||
		a.Probe == nil || a.Probe.Target != "a.B.applied" || a.Source.K8s == nil || a.Source.K8s.Name != "app" {
		t.Errorf("applied %+v", a)
	}
	if r.RuleName != "refused-1" || r.State != "refused" || r.Refused != "not_application_code" || r.RefusedDetail != "a JDK class" {
		t.Errorf("refused %+v", r)
	}
	if got.ChangeCounts != (apitypes.InterrogationChangeCounts{Total: 2, Active: 1, Refused: 1}) || got.Usage.ChangesUsed != 1 {
		t.Errorf("counts %+v usage %+v", got.ChangeCounts, got.Usage)
	}
}

// The list ignores what it does not know and pages with before.
func TestListInterrogations(t *testing.T) {
	s := newInterrogationServer(t)
	var ids []string
	for i := range 5 {
		name := fmt.Sprintf("app-%d", i)
		s.evidence(t, name, 1)
		ids = append([]string{s.start(t, name, "").Id}, ids...)
	}
	var got []string
	before := ""
	for {
		w := s.do(t, http.MethodGet, "/api/v1/interrogations?limit=2&status=failed&before="+before, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		page := decodeBody[apitypes.InterrogationList](t, w)
		for _, it := range page.Items {
			got = append(got, it.Id)
		}
		if page.Count < 2 {
			break
		}
		before = page.Items[len(page.Items)-1].Id
	}
	if fmt.Sprint(got) != fmt.Sprint(ids) {
		t.Errorf("pages %v, want %v", got, ids)
	}
	if w := s.do(t, http.MethodGet, "/api/v1/interrogations?limit=abc", ""); w.Code != http.StatusBadRequest {
		t.Errorf("bad limit: %d", w.Code)
	}
}

func TestInterrogationReads(t *testing.T) {
	s := newInterrogationServer(t)
	s.evidence(t, "app", 1, 2)
	run := s.start(t, "app", "")
	s.pickUp(t, run.Id)

	w := s.do(t, http.MethodGet, "/api/v1/interrogations/summary", "")
	sum := decodeBody[apitypes.InterrogationSummary](t, w)
	if w.Code != http.StatusOK || sum.Running != 1 || sum.Total != 1 || len(sum.RunningSources) != 1 {
		t.Fatalf("summary %d %s", w.Code, w.Body.String())
	}
	w = s.do(t, http.MethodGet, "/api/v1/interrogations/sources", "")
	sources := decodeBody[apitypes.InterrogationSourceList](t, w)
	if w.Code != http.StatusOK || sources.Count != 1 || !sources.Items[0].Busy || sources.Items[0].ActiveInterrogationId != run.Id {
		t.Fatalf("sources %d %s", w.Code, w.Body.String())
	}
	w = s.do(t, http.MethodGet, "/api/v1/interrogations/sources/transactions?namespace=ns&kind=Deployment&name=app", "")
	if txs := decodeBody[apitypes.InterrogationSourceTransactionList](t, w); w.Code != http.StatusOK || txs.Count != 2 {
		t.Fatalf("transactions %d %s", w.Code, w.Body.String())
	}
	if w := s.do(t, http.MethodGet, "/api/v1/interrogations/sources/transactions?namespace=ns", ""); w.Code != http.StatusBadRequest {
		t.Errorf("transactions without a source: %d", w.Code)
	}
	if w := s.do(t, http.MethodGet, "/api/v1/interrogations/sources/transactions?namespace=n%00s&kind=Deployment&name=app", ""); w.Code != http.StatusBadRequest {
		t.Errorf("transactions with a NUL in the source: %d %s", w.Code, w.Body.String())
	}
	for _, q := range []string{"after=-1", "after=x", "limit=x"} {
		if w := s.do(t, http.MethodGet, "/api/v1/interrogations/"+run.Id+"/events?"+q, ""); w.Code != http.StatusBadRequest {
			t.Errorf("events?%s: %d", q, w.Code)
		}
	}
	for _, id := range []string{"nope", "%ff", "%00"} {
		for _, r := range []struct{ method, path, body string }{
			{http.MethodGet, "", ""},
			{http.MethodGet, "/events", ""},
			{http.MethodPost, "/stop", ""},
			{http.MethodPost, "/extend", `{"seconds":600}`},
		} {
			if w := s.do(t, r.method, "/api/v1/interrogations/"+id+r.path, r.body); w.Code != http.StatusNotFound {
				t.Errorf("%s run %s%s: %d %s", r.method, id, r.path, w.Code, w.Body.String())
			}
		}
	}
	if w := s.do(t, http.MethodGet, "/api/v1/interrogations?before=%ff", ""); w.Code != http.StatusBadRequest {
		t.Errorf("before=%%ff: %d %s", w.Code, w.Body.String())
	}
}

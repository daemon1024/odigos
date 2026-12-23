package interrogation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/platform"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/workflow"
	"google.golang.org/genai"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	commonlogger "github.com/odigos-io/odigos/common/logger"

	"github.com/odigos-io/odigos/insights/internal/db/postgres"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	apstore "github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

var _ Runs = (repo.Repository)(nil)

// pgLoop stands in for *loop.Manager beside a test database: the cluster's
// rules as fakeLoop keeps them, each in effect from the first read.
type pgLoop struct {
	*fakeLoop

	imu     sync.Mutex
	calls   map[string]int // Instrumented calls by workload name
	onInstr func(workload string, n int)
}

func (l *pgLoop) Instrumented(_ context.Context, source apstore.SourceKey) (bool, error) {
	l.imu.Lock()
	l.calls[source.WorkloadName]++
	n, hook := l.calls[source.WorkloadName], l.onInstr
	l.imu.Unlock()
	if hook != nil {
		hook(source.WorkloadName, n)
	}
	return true, nil
}

func (l *pgLoop) instrumented(workload string) int {
	l.imu.Lock()
	defer l.imu.Unlock()
	return l.calls[workload]
}

// roundModel answers by the round the request names, so a call lost to a
// killed leader does not shift the script: in round 1 a probe, then the
// reply once the tool answered; done after.
type roundModel struct {
	clock  *testClock
	t      *testing.T
	onCall func(ctx context.Context, n int) error

	mu    sync.Mutex
	calls int
}

func (m *roundModel) Name() string { return "round" }

func (m *roundModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.mu.Lock()
		n := m.calls
		m.calls++
		hook := m.onCall
		m.mu.Unlock()
		if hook != nil {
			if err := hook(ctx, n); err != nil {
				yield(nil, err)
				return
			}
		}
		if err := ctx.Err(); err != nil {
			yield(nil, err)
			return
		}
		var r Request
		_ = json.Unmarshal([]byte(req.Contents[0].Parts[0].Text), &r)
		edit := done(80)
		if r.Round == 1 {
			edit = nil
		}
		reply := replyJSON(m.t, edit)
		content := genai.NewContentFromText(reply.text, genai.RoleModel)
		last := req.Contents[len(req.Contents)-1]
		answered := slices.ContainsFunc(last.Parts, func(p *genai.Part) bool { return p.FunctionResponse != nil })
		if len(reply.calls) > 0 && !answered && slices.Contains(declaredTools(req), reply.calls[0].Name) {
			call := *reply.calls[0]
			call.ID = fmt.Sprintf("call-%d", n)
			content = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &call}}}
		}
		m.clock.Advance(20 * time.Second)
		yield(&model.LLMResponse{
			Content:      content,
			FinishReason: genai.FinishReasonStop,
			TurnComplete: true,
		}, nil)
	}
}

func (m *roundModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// hookedService is a leader's session service with hooks around appends:
// before can refuse an append, as a dead process or a lost database would.
type hookedService struct {
	session.Service
	before func(ctx context.Context, ev *session.Event) error
	after  func(ev *session.Event)
}

func (s hookedService) AppendEvent(ctx context.Context, sess session.Session, ev *session.Event) error {
	if s.before != nil {
		if err := s.before(ctx, ev); err != nil {
			return err
		}
	}
	err := s.Service.AppendEvent(ctx, sess, ev)
	if err == nil && s.after != nil {
		s.after(ev)
	}
	return err
}

// eventNode is the graph node that wrote ev, "" for a message.
func eventNode(ev *session.Event) string {
	if ev.NodeInfo == nil || ev.NodeInfo.Path == "" {
		return ""
	}
	return nodeOf(ev.NodeInfo.Path)
}

// pgHarness runs interrogations on a test database with the real session
// store and repo, the leader's supervisor, and fakes for the cluster, the
// evidence and the model.
type pgHarness struct {
	t     *testing.T
	db    testDB
	api   *Sessions
	repo  *postgres.Repo
	clock *testClock
	// ctx stamps ADK's events with the test clock.
	ctx   context.Context
	model model.LLM
	round *roundModel
	store *fakeStore
	loop  *pgLoop
	id    string
}

func newPGHarness(t *testing.T) *pgHarness {
	t.Helper()
	db := newTestDB(t)
	clock := &testClock{t: time.Now().UTC().Truncate(time.Microsecond)}
	h := &pgHarness{
		t: t, db: db, clock: clock, id: testRunID,
		api:   db.replica(t),
		repo:  openRepo(t, db.dsn),
		ctx:   platform.WithTimeProvider(context.Background(), clock.Now),
		store: newFakeStore(),
	}
	h.loop = &pgLoop{fakeLoop: &fakeLoop{clock: clock, reads: map[string]int{}, placeAfter: 1}, calls: map[string]int{}}
	h.round = &roundModel{clock: clock, t: t}
	h.model = h.round
	h.store.add(testNamespace, testKind, testWorkload, "app", apstore.Transaction{ID: "8841", RootSpanName: "POST /claims", RootSpanKind: "server"}, testEdges...)
	return h
}

func (h *pgHarness) start() {
	h.t.Helper()
	if err := h.api.Start(h.ctx, h.id, newScript().st.Request); err != nil {
		h.t.Fatal(err)
	}
}

func (h *pgHarness) deps() Deps {
	return Deps{Model: h.model, Loop: h.loop, Store: h.store, MaxModelCalls: maxModelCalls, Now: h.clock.Now}
}

// leader is a new leader on its own session store. wrap, when set, wraps the
// session service its runner writes through.
func (h *pgHarness) leader(wrap func(session.Service) session.Service) *Supervisor {
	h.t.Helper()
	sessions := h.db.replica(h.t)
	s, err := NewSupervisor(SupervisorConfig{Deps: h.deps(), Runs: h.repo, Sessions: sessions})
	if err != nil {
		h.t.Fatal(err)
	}
	if wrap != nil {
		dp := h.deps()
		dp.Control = sessions.Control
		wf, err := BuildWorkflow(dp)
		if err != nil {
			h.t.Fatal(err)
		}
		if s.runner, err = runner.New(runner.Config{AppName: AppName, Agent: wf, SessionService: wrap(sessions.Service())}); err != nil {
			h.t.Fatal(err)
		}
	}
	s.poll = 10 * time.Millisecond
	return s
}

// step is one poll of s and the end of every invocation it started.
func (h *pgHarness) step(ctx context.Context, s *Supervisor) {
	s.pollOnce(ctx)
	for len(s.running) > 0 {
		s.finished(<-s.results)
	}
}

// state is the run's stored workflow state, nil while queued, and whether
// the run is open.
func (h *pgHarness) state() (*State, bool) {
	h.t.Helper()
	raw := h.db.state(h.t, AppName, h.id)
	open := raw["open"] == true
	if raw["run"] == nil {
		return nil, open
	}
	b, _ := json.Marshal(raw["run"])
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		h.t.Fatal(err)
	}
	return &st, open
}

// drive steps s until stop holds, the run closes or ctx ends, moving the
// clock to the end of each wait and backoff as time would.
func (h *pgHarness) drive(ctx context.Context, s *Supervisor, stop func(*State) bool) *State {
	h.t.Helper()
	for range 100 {
		st, open := h.state()
		if !open || ctx.Err() != nil || st != nil && stop != nil && stop(st) {
			return st
		}
		if st != nil && st.Wait != nil {
			h.clock.Set(st.Wait.Until)
		}
		if rt := s.retries[h.id]; rt != nil {
			h.clock.Set(rt.at)
		}
		h.step(ctx, s)
	}
	st, _ := h.state()
	h.t.Fatalf("run did not end in 100 polls: state %+v, retry %+v", st, s.retries[h.id])
	return nil
}

// leaderLost moves the clock past the time a new leader waits before it
// resumes a run that is not parked.
func (h *pgHarness) leaderLost() { h.clock.Advance(resumeAfter + time.Second) }

func (h *pgHarness) killable() (context.Context, context.CancelFunc) {
	return context.WithCancel(h.ctx)
}

// runOutcome is what an interrupted run must end with to equal an
// uninterrupted one: how it ended, its rounds, its probes and their rules. A
// rule's name hashes the invocation that made it, so both go by target; a
// call a new leader repeated is refused, and not compared.
type runOutcome struct {
	Status    Status
	EndReason EndReason
	Rounds    int
	Probes    []string
	Rules     []string
	Answer    string
}

func (h *pgHarness) outcome(st *State) runOutcome {
	h.t.Helper()
	o := runOutcome{Status: st.Status, EndReason: st.EndReason, Rounds: len(st.Rounds)}
	for _, c := range st.Changes {
		if c.Refused == "" {
			o.Probes = append(o.Probes, fmt.Sprintf("%s:round %d:applied %v", c.Target, c.Round, !c.AppliedAt.IsZero()))
		}
	}
	if st.Answer != nil {
		o.Answer = fmt.Sprintf("%s %d final=%v", st.Answer.Text, st.Answer.Certainty, st.Answer.Final)
	}
	rs, _ := h.loop.RunRules(h.ctx, h.id)
	for i := range rs {
		o.Rules = append(o.Rules, fmt.Sprintf("%v:%s:disabled %v", rules.JavaTargets(&rs[i]), rules.Settled(&rs[i]), rs[i].Spec.Disabled))
	}
	return o
}

// sessionEvents are the run's stored ADK events, oldest first.
func (h *pgHarness) sessionEvents() []*session.Event {
	h.t.Helper()
	got, err := h.api.Service().Get(h.ctx, &session.GetRequest{AppName: AppName, UserID: h.id, SessionID: h.id})
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.Collect(got.Session.Events().All())
}

// apiEvents are the run's API events of type typ.
func (h *pgHarness) apiEvents(typ string) []Event {
	h.t.Helper()
	var out []Event
	for _, ev := range h.sessionEvents() {
		raw, ok := ev.CustomMetadata[eventsKey]
		if !ok {
			continue
		}
		b, _ := json.Marshal(raw)
		var items []Event
		if err := json.Unmarshal(b, &items); err != nil {
			h.t.Fatal(err)
		}
		for _, e := range items {
			if e.Type == typ {
				out = append(out, e)
			}
		}
	}
	return out
}

// uninterrupted runs the two-round interrogation with one leader.
func uninterrupted(t *testing.T) (runOutcome, int) {
	h := newPGHarness(t)
	h.start()
	st := h.drive(h.ctx, h.leader(nil), nil)
	return h.outcome(st), h.loop.instrumented(testWorkload)
}

// A new leader finds a run parked by the old one and answers its wait when
// due: no node runs again.
func TestResume_AtWait(t *testing.T) {
	want, wantInstrumented := uninterrupted(t)
	if want.Status != StatusCompleted || want.EndReason != EndDone || want.Rounds != 2 || len(want.Rules) != 1 {
		t.Fatalf("uninterrupted run %+v", want)
	}

	waits := []struct {
		name   string
		parked func(*State) bool
	}{
		{"baseline", parkedInRound("wait_observe", 1)},
		{"wait_apply", parkedIn("wait_apply")},
		{"wait_observe", parkedInRound("wait_observe", 2)},
	}
	for _, wait := range waits {
		t.Run(wait.name, func(t *testing.T) {
			h := newPGHarness(t)
			h.start()
			ctx, kill := h.killable()
			h.drive(ctx, h.leader(nil), wait.parked)
			kill()
			calls, creates := h.round.count(), h.loop.createCount()

			st := h.drive(h.ctx, h.leader(nil), nil)
			if got := h.outcome(st); !equalOutcome(got, want) {
				t.Errorf("outcome %+v, want %+v", got, want)
			}
			if n := h.loop.instrumented(testWorkload); n != wantInstrumented {
				t.Errorf("Instrumented called %d times, want %d", n, wantInstrumented)
			}
			if st.ModelCalls != 3 || h.round.count() != 3 || h.loop.createCount() != 1 {
				t.Errorf("model calls %d (%d sent, %d before the new leader), rules created %d (%d before); want 3 and 1",
					st.ModelCalls, h.round.count(), calls, h.loop.createCount(), creates)
			}
			if n := len(h.apiEvents(EventErrorRaised)); n != 0 {
				t.Errorf("%d error.raised events", n)
			}
		})
	}
}

func equalOutcome(a, b runOutcome) bool {
	return a.Status == b.Status && a.EndReason == b.EndReason && a.Rounds == b.Rounds &&
		slices.Equal(a.Probes, b.Probes) && slices.Equal(a.Rules, b.Rules) && a.Answer == b.Answer
}

// The old leader dies inside a step. The new leader resumes the run from its
// recorded step 20 s after its last update; the step repeats and the run ends
// as an uninterrupted one does, with no rule twice.
func TestResume_MidStep(t *testing.T) {
	want, _ := uninterrupted(t)

	killed := errors.New("leader killed")
	tests := []struct {
		name string
		// arm sets the kill point up on the old leader; kill ends it.
		arm func(h *pgHarness, kill func()) func(session.Service) session.Service
		// closed is whether the run closed before the kill.
		closed bool
	}{
		{name: "before entry's first event", arm: func(h *pgHarness, kill func()) func(session.Service) session.Service {
			return func(svc session.Service) session.Service {
				return hookedService{Service: svc, before: func(_ context.Context, ev *session.Event) error {
					if eventNode(ev) == nodeEntry {
						kill()
						return killed
					}
					return nil
				}}
			}
		}},
		{name: "during the model call", arm: func(h *pgHarness, kill func()) func(session.Service) session.Service {
			h.round.onCall = func(ctx context.Context, n int) error {
				if n == 0 {
					kill()
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			}
			return nil
		}},
		{name: "between the create and record", arm: func(h *pgHarness, kill func()) func(session.Service) session.Service {
			var once sync.Once
			h.loop.onCreate = func(context.Context, *odigosv1.InstrumentationRule) error {
				once.Do(kill)
				return nil
			}
			return nil
		}},
		{name: "during conclude", arm: func(h *pgHarness, kill func()) func(session.Service) session.Service {
			return func(svc session.Service) session.Service {
				return hookedService{Service: svc, before: func(_ context.Context, ev *session.Event) error {
					if eventNode(ev) == "conclude" {
						kill()
						return killed
					}
					return nil
				}}
			}
		}},
		{name: "right after the closing event", closed: true, arm: func(h *pgHarness, kill func()) func(session.Service) session.Service {
			return func(svc session.Service) session.Service {
				return hookedService{Service: svc, after: func(ev *session.Event) {
					if eventNode(ev) == "conclude" {
						kill()
					}
				}}
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newPGHarness(t)
			h.start()
			ctx, kill := h.killable()
			old := h.leader(tc.arm(h, kill))
			for i := 0; ctx.Err() == nil; i++ {
				if i == 100 {
					t.Fatal("the kill point was not reached")
				}
				h.drive(ctx, old, nil)
				if _, open := h.state(); !open && ctx.Err() == nil {
					t.Fatal("the run ended before the kill point")
				}
			}
			if _, open := h.state(); open == tc.closed {
				t.Fatalf("open = %v after the kill, want %v", open, !tc.closed)
			}
			h.round.onCall, h.loop.onCreate = nil, nil

			h.leaderLost()
			st := h.drive(h.ctx, h.leader(nil), nil)
			if got := h.outcome(st); !equalOutcome(got, want) {
				t.Errorf("outcome %+v, want %+v", got, want)
			}
			if rs, _ := h.loop.RunRules(h.ctx, h.id); len(rs) != 1 {
				t.Errorf("%d rules, want 1", len(rs))
			}
			if n := len(h.apiEvents(EventEnded)); n != 1 {
				t.Errorf("%d interrogation.ended events, want 1", n)
			}
		})
	}
}

// answersTo counts the stored answers to interrupt and reports whether a
// plain resume follows the last of them.
func (h *pgHarness) answersTo(interrupt string) (answers int, resumedAfter bool) {
	for _, ev := range h.sessionEvents() {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			switch {
			case p.FunctionResponse != nil && p.FunctionResponse.ID == interrupt:
				answers++
				resumedAfter = false
			case answers > 0 && ev.Author == "user" && p.Text == "resume":
				resumedAfter = true
			}
		}
	}
	return answers, resumedAfter
}

// The answer to a wait is stored and then not acted on: the old leader died
// before the wait node's event, or a second answer comes after the wait has
// passed. Either way the run goes on and no node runs twice.
func TestResume_AnswerConsumed(t *testing.T) {
	// The waits re-run on resume, and ADK retries a re-entry whose run failed
	// with the same answer, so the new leader's answer is taken.
	t.Run("wait node's event lost", func(t *testing.T) {
		h := newPGHarness(t)
		h.start()
		ctx, kill := h.killable()
		answered := false
		old := h.leader(func(svc session.Service) session.Service {
			return hookedService{Service: svc, before: func(_ context.Context, ev *session.Event) error {
				if answered && eventNode(ev) != "" {
					kill()
					return errors.New("leader killed")
				}
				if ev.Content != nil && slices.ContainsFunc(ev.Content.Parts, func(p *genai.Part) bool { return p.FunctionResponse != nil }) {
					answered = true
				}
				return nil
			}}
		})
		st := h.drive(ctx, old, parkedInRound("wait_observe", 1))
		interrupt := st.Wait.InterruptID
		h.clock.Set(st.Wait.Until)
		h.step(ctx, old)
		if !answered || ctx.Err() == nil {
			t.Fatal("the old leader did not die after storing the answer")
		}
		if st, _ := h.state(); st.Wait == nil || st.Wait.InterruptID != interrupt {
			t.Fatalf("wait %+v after the kill, want still %s", st.Wait, interrupt)
		}

		st = h.drive(h.ctx, h.leader(nil), nil)
		if st.Status != StatusCompleted || st.EndReason != EndDone {
			t.Fatalf("run ended %s/%s (%s)", st.Status, st.EndReason, st.Error)
		}
		if answers, _ := h.answersTo(interrupt); answers != 2 {
			t.Errorf("%d answers to %s, want the old leader's and the new one's", answers, interrupt)
		}
		if n := len(h.apiEvents(EventStarted)); n != 1 || h.round.count() != 3 {
			t.Errorf("%d started events, %d model calls; want 1 and 3", n, h.round.count())
		}
	})

	// A leader that read the run before another moved it on answers a wait
	// the run has left. ADK runs that wait again or matches the answer to no
	// waiting node, depending on how it orders the session's events; either
	// way the run does not change, also at that leader's next poll.
	t.Run("wait already passed", func(t *testing.T) {
		h := newPGHarness(t)
		h.start()
		s := h.leader(nil)
		st := h.drive(h.ctx, s, parkedInRound("wait_observe", 1))
		passed := *st.Wait
		before := h.drive(h.ctx, s, parkedIn("wait_apply"))

		stale := h.leader(nil)
		stale.launch(h.ctx, openRun{id: h.id, run: runHead{Wait: &passed}}, action{kind: actAnswer})
		res := <-stale.results
		if res.err != nil && !errors.Is(res.err, workflow.ErrNothingToResume) {
			t.Fatalf("invocation: %v", res.err)
		}
		stale.finished(res)
		h.step(h.ctx, stale)
		if answers, _ := h.answersTo(passed.InterruptID); answers != 2 {
			t.Fatalf("%d answers to %s stored, want 2", answers, passed.InterruptID)
		}
		after, open := h.state()
		if !open || after.Seq != before.Seq || after.Wait == nil || *after.Wait != *before.Wait || h.round.count() != 2 {
			t.Fatalf("the stale answer changed the run: seq %d -> %d, wait %+v -> %+v, model calls %d",
				before.Seq, after.Seq, before.Wait, after.Wait, h.round.count())
		}
		st = h.drive(h.ctx, s, nil)
		if st.Status != StatusCompleted || st.EndReason != EndDone || h.round.count() != 3 || h.loop.createCount() != 1 {
			t.Errorf("run ended %s/%s, %d model calls, %d rules created; want done, 3, 1", st.Status, st.EndReason, h.round.count(), h.loop.createCount())
		}
	})
}

// A stop written by another replica, its clock 2 s ahead, reaches a parked
// run with the answer to its wait and a running step by cancelling it.
func TestStop_FromOtherReplica(t *testing.T) {
	t.Run("parked", func(t *testing.T) {
		h := newPGHarness(t)
		h.start()
		s := h.leader(nil)
		h.drive(h.ctx, s, parkedInRound("wait_observe", 2))
		other := h.db.replica(t)
		ahead := platform.WithTimeProvider(context.Background(), func() time.Time { return h.clock.Now().Add(2 * time.Second) })
		if err := other.Stop(ahead, h.id, Stop{Changes: ChangesDisable, Actor: "alice", At: h.clock.Now()}); err != nil {
			t.Fatal(err)
		}
		h.step(h.ctx, s)
		st, open := h.state()
		if open || st.Status != StatusStopped || st.EndReason != EndStoppedByUser {
			t.Fatalf("after one poll: open %v, %s/%s", open, st.Status, st.EndReason)
		}
		if o := h.outcome(st); len(o.Rules) != 1 || !strings.HasSuffix(o.Rules[0], ":disable:disabled true") {
			t.Errorf("rules %v, want the probe's disabled", o.Rules)
		}
	})

	t.Run("mid-step", func(t *testing.T) {
		h := newPGHarness(t)
		h.start()
		s := h.leader(nil)
		h.drive(h.ctx, s, parkedInRound("wait_observe", 1))
		other := h.db.replica(t)
		ahead := platform.WithTimeProvider(context.Background(), func() time.Time { return h.clock.Now().Add(2 * time.Second) })
		h.round.onCall = func(ctx context.Context, n int) error {
			if err := other.Stop(ahead, h.id, Stop{Changes: ChangesKeep, Actor: "alice", At: h.clock.Now()}); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Second):
				return errors.New("the step was not cancelled")
			}
		}
		h.clock.Advance(baselineMinWait)
		ctx, cancel := context.WithCancel(h.ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
		if !waitFor(t, 10*time.Second, func() bool { _, open := h.state(); return !open }) {
			t.Fatal("the run did not close")
		}
		st, _ := h.state()
		if st.Status != StatusStopped || st.EndReason != EndStoppedByUser || st.Stop == nil || st.Stop.Actor != "alice" {
			t.Fatalf("run ended %s/%s, stop %+v", st.Status, st.EndReason, st.Stop)
		}
		if n := len(h.apiEvents(EventErrorRaised)); n != 0 {
			t.Errorf("the cancelled step counted as %d failures", n)
		}
	})
}

// The graph cannot append any more. closeGrace after the deadline, or after
// the stop, the supervisor closes the run itself and frees the workload.
func TestSupervisor_ClosesOverdueRun(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%v", stopped), func(t *testing.T) {
			h := newPGHarness(t)
			h.start()
			var failing bool
			s := h.leader(func(svc session.Service) session.Service {
				return hookedService{Service: svc, before: func(context.Context, *session.Event) error {
					if failing {
						return errors.New("disk full")
					}
					return nil
				}}
			})
			st := h.drive(h.ctx, s, parkedInRound("wait_observe", 2))
			failing = true
			if stopped {
				if err := h.api.Stop(h.ctx, h.id, Stop{Changes: ChangesKeep, Actor: "alice", At: h.clock.Now()}); err != nil {
					t.Fatal(err)
				}
			} else {
				h.clock.Set(st.DeadlineAt)
			}
			for range 3 {
				h.step(h.ctx, s)
				if rt := s.retries[h.id]; rt != nil {
					h.clock.Set(rt.at)
				}
			}
			if _, open := h.state(); !open {
				t.Fatal("closed before the grace")
			}
			if stopped {
				h.clock.Advance(closeGrace)
			} else {
				h.clock.Set(st.DeadlineAt.Add(closeGrace))
			}
			h.step(h.ctx, s)

			state := h.db.state(t, AppName, h.id)
			closed, _ := state["closed"].(map[string]any)
			switch {
			case state["open"] != false:
				t.Fatalf("still open: %v", state)
			case stopped && (closed["reason"] != string(repo.InterrogationStoppedByUser) || closed["actor"] != "alice" || closed["error"] != ""):
				t.Errorf("closed %v, want stopped_by_user by alice", closed)
			case !stopped && (closed["reason"] != string(repo.InterrogationInterrupted) ||
				!strings.HasPrefix(fmt.Sprint(closed["error"]), "did not finish by its deadline: ") || !strings.HasSuffix(fmt.Sprint(closed["error"]), "disk full")):
				t.Errorf("closed %v, want interrupted with the last error", closed)
			}
			events, _, err := h.repo.ListInterrogationEvents(h.ctx, h.id, 0, 1000)
			if err != nil || !events.Complete {
				t.Errorf("events complete %v (%v)", events.Complete, err)
			}
			in, _, err := h.repo.GetInterrogation(h.ctx, h.id)
			if status, _, _ := in.Status(); err != nil || status == repo.InterrogationRunning {
				t.Errorf("status %s (%v)", status, err)
			}
			// The close settles the run's rules as its stop says, else
			// disables them.
			want := testRunID + ":" + ChangesDisable
			if stopped {
				want = testRunID + ":" + ChangesKeep
			}
			if !slices.Equal(h.loop.settles, []string{want}) {
				t.Errorf("settled %v, want %s", h.loop.settles, want)
			}
			if err := h.api.Start(h.ctx, "next-run", newScript().st.Request); err != nil {
				t.Errorf("the workload is not free: %v", err)
			}
		})
	}
}

type fakeCloser struct {
	err    error
	closed []Closed
}

func (f *fakeCloser) CloseOverdue(_ context.Context, _ string, c Closed) error {
	if f.err != nil {
		return f.err
	}
	f.closed = append(f.closed, c)
	return nil
}

// openRunAt is an open run as ListOpenInterrogations reads it: started at
// start with a 600 s limit, and stop in its control session when not nil.
func openRunAt(t *testing.T, start time.Time, stop *Stop) repo.OpenInterrogation {
	t.Helper()
	state, err := json.Marshal(map[string]any{
		"request": repo.InterrogationRequest{Budget: repo.InterrogationBudget{TimeLimitSeconds: 600}},
		"run":     map[string]any{"v": StateVersion, "graph": GraphVersion, "started_at": start, "deadline_at": start.Add(600 * time.Second)},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctl, err := json.Marshal(control{Stop: stop})
	if err != nil {
		t.Fatal(err)
	}
	return repo.OpenInterrogation{ID: testRunID, State: state, UpdateTime: start, Control: ctl}
}

// The supervisor settles the rules of a run it closes as
// repo.Interrogation.ChangesOnEnd says, which the API and the sweep read too;
// a close that fails settles nothing.
func TestSupervisor_SettlesOnOverdueClose(t *testing.T) {
	commonlogger.Init("error", "insights-test")
	start := testStart
	deadline := start.Add(600 * time.Second)
	tests := []struct {
		name     string
		stop     *Stop
		now      time.Time
		closeErr error
		want     []string
	}{
		{name: "past its deadline", now: deadline.Add(closeGrace), want: []string{testRunID + ":" + ChangesDisable}},
		{name: "past its deadline, a keep stop recorded", stop: &Stop{Changes: ChangesKeep, At: deadline.Add(closeGrace - time.Second)},
			now: deadline.Add(closeGrace), want: []string{testRunID + ":" + ChangesKeep}},
		{name: "stopped with keep", stop: &Stop{Changes: ChangesKeep, At: start}, now: start.Add(closeGrace), want: []string{testRunID + ":" + ChangesKeep}},
		{name: "stopped with disable", stop: &Stop{Changes: ChangesDisable, At: start}, now: start.Add(closeGrace), want: []string{testRunID + ":" + ChangesDisable}},
		{name: "close failed", now: deadline.Add(closeGrace), closeErr: errors.New("connection reset")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &fakeLoop{}
			s := &Supervisor{
				closer: &fakeCloser{err: tt.closeErr}, loop: l, log: commonlogger.LoggerCompat(),
				running: map[string]activeRun{}, retries: map[string]*retry{},
			}
			s.decide(context.Background(), []repo.OpenInterrogation{openRunAt(t, start, tt.stop)}, tt.now)
			if !slices.Equal(l.settles, tt.want) {
				t.Errorf("settled %v, want %v", l.settles, tt.want)
			}
		})
	}
}

// An invocation that made more model calls than it may ends the run with
// max_model_calls: the supervisor's next message says so.
func TestSupervisor_CallLimitEndsRun(t *testing.T) {
	commonlogger.Init("error", "insights-test")
	h := newHarness(t)
	h.runConfig = agent.RunConfig{MaxLLMCalls: 3}
	h.reply(modelReply{calls: []*genai.FunctionCall{{Name: toolListChanges, Args: map[string]any{}}}, keepCalling: true})
	for range 50 {
		if h.step() || len(h.errs) > 0 {
			break
		}
	}
	var err error
	if len(h.errs) > 0 {
		err = h.errs[0]
	}
	if !errors.Is(err, agent.ErrLLMCallsLimitExceeded) {
		t.Fatalf("invocation error %v, want the call limit", err)
	}

	s := &Supervisor{log: commonlogger.LoggerCompat(), now: h.clock.Now, running: map[string]activeRun{}, retries: map[string]*retry{}}
	s.finished(result{id: h.id, err: err})
	rt := s.retries[h.id]
	if rt == nil || rt.resume == nil || !rt.resume.CallLimit {
		t.Fatalf("retry %+v, want a resume with the call limit", rt)
	}
	h.resume = rt.resume
	h.failed(h.send(plainMessage("resume")))
	st, open := h.state()
	if open {
		t.Fatal("the run is still open")
	}
	h.checkEnded(st, StatusCompleted, EndMaxModelCalls)
}

package interrogation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/workflow"
	"google.golang.org/genai"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/interrogation/loop"
	"github.com/odigos-io/odigos/insights/internal/interrogation/measure"
	apmodel "github.com/odigos-io/odigos/insights/internal/interrogation/model"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	apstore "github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// What the leader wires into Deps.
var (
	_ Loop     = (*loop.Manager)(nil)
	_ Evidence = (*apstore.Client)(nil)
)

// testClock is the time every node and fake reads.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.After(c.t) {
		c.t = t
	}
}

func (c *testClock) Advance(d time.Duration) { c.Set(c.Now().Add(d)) }

// fakeLoop stands in for *loop.Manager: the cluster's rules, and a stand-in
// instrumentor that puts a rule in the workload's InstrumentationConfig on
// the placeAfter-th read of it.
type fakeLoop struct {
	clock *testClock

	mu sync.Mutex
	// gone makes the workload uninstrumented from the given Instrumented
	// call on (1-based); 0 never.
	goneFrom     int
	instrumented int
	rules        []odigosv1.InstrumentationRule
	// placeAfter is the InstrumentationConfig read from which a rule is in
	// effect; 0 never.
	placeAfter int
	reads      map[string]int
	// probes are the probes other rules have in effect on the workload.
	probes []loop.CustomProbe
	// icErr and probesErr fail every read of the InstrumentationConfig and
	// of the probes in effect.
	icErr, probesErr error
	// onCreate runs before CreateRule writes r, without the lock; an error
	// fails the create.
	onCreate  func(ctx context.Context, r *odigosv1.InstrumentationRule) error
	creates   int
	settles   []string
	settleErr error
}

func (l *fakeLoop) Instrumented(context.Context, apstore.SourceKey) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.instrumented++
	return l.goneFrom == 0 || l.instrumented < l.goneFrom, nil
}

func (l *fakeLoop) ProbesInEffect(context.Context, apstore.SourceKey) ([]loop.CustomProbe, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.probes), l.probesErr
}

func (l *fakeLoop) InstrumentationConfig(context.Context, apstore.SourceKey) (*odigosv1.InstrumentationConfig, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.icErr != nil {
		return nil, l.icErr
	}
	if l.goneFrom != 0 && l.instrumented >= l.goneFrom {
		return nil, nil
	}
	traces := &agentsignalconfig.AgentTracesConfig{CustomInstrumentations: &instrumentationrules.CustomInstrumentations{}}
	var ids []string
	var rounds []int64
	for i := range l.rules {
		r := &l.rules[i]
		if l.reads[r.Name]++; r.Spec.Disabled || l.placeAfter == 0 || l.reads[r.Name] < l.placeAfter {
			continue
		}
		ids, rounds = append(ids, rules.RunID(r)), append(rounds, int64(rules.Round(r)))
		if ci := r.Spec.CustomInstrumentations; ci != nil {
			for _, p := range ci.Java {
				traces.CustomInstrumentations.Java = append(traces.CustomInstrumentations.Java, p.JavaCustomProbe)
			}
		}
		if k := r.Spec.KernelTraces; k != nil {
			traces.KernelTraces = k
		}
	}
	traces.AdditionalSpanAttributes = []agentsignalconfig.SpanAttribute{
		{Key: semconv.InterrogationIDs, StringArrayValue: ids},
		{Key: semconv.InterrogationRounds, IntArrayValue: rounds},
	}
	return &odigosv1.InstrumentationConfig{Spec: odigosv1.InstrumentationConfigSpec{
		Containers: []odigosv1.ContainerAgentConfig{{ContainerName: "app", Traces: traces}},
	}}, nil
}

func (l *fakeLoop) RunRules(_ context.Context, id string) ([]odigosv1.InstrumentationRule, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []odigosv1.InstrumentationRule
	for i := range l.rules {
		if rules.RunID(&l.rules[i]) == id {
			out = append(out, *l.rules[i].DeepCopy())
		}
	}
	return out, nil
}

func (l *fakeLoop) CreateRule(ctx context.Context, r *odigosv1.InstrumentationRule) error {
	l.mu.Lock()
	l.creates++
	hook := l.onCreate
	l.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, r); err != nil {
			return err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rule(r.Name) != nil {
		return nil
	}
	created := *r.DeepCopy()
	created.CreationTimestamp = metav1.NewTime(l.clock.Now())
	l.rules = append(l.rules, created)
	return nil
}

func (l *fakeLoop) SettleRules(_ context.Context, id, how string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.settles = append(l.settles, id+":"+how)
	for i := range l.rules {
		r := &l.rules[i]
		if rules.RunID(r) != id || rules.Settled(r) != "" {
			continue
		}
		r.Annotations[rules.SettledAnnotation] = how
		r.Spec.Disabled = r.Spec.Disabled || how == rules.Disable
	}
	if err := l.settleErr; err != nil {
		l.settleErr = nil
		return err
	}
	return nil
}

// rule is the rule named name, nil when there is none. The lock is held.
func (l *fakeLoop) rule(name string) *odigosv1.InstrumentationRule {
	i := slices.IndexFunc(l.rules, func(r odigosv1.InstrumentationRule) bool { return r.Name == name })
	if i < 0 {
		return nil
	}
	return &l.rules[i]
}

// get returns a copy of the rule named name.
func (l *fakeLoop) get(name string) (odigosv1.InstrumentationRule, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.rule(name); r != nil {
		return *r.DeepCopy(), true
	}
	return odigosv1.InstrumentationRule{}, false
}

// disable disables a rule as a person does.
func (l *fakeLoop) disable(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rule(name).Spec.Disabled = true
}

// remove deletes a rule as a person does.
func (l *fakeLoop) remove(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rules = slices.DeleteFunc(l.rules, func(r odigosv1.InstrumentationRule) bool { return r.Name == name })
}

func (l *fakeLoop) createCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.creates
}

// fakeSamples stands in for *engine.InterrogationSamples: every round stored
// the same requests, unless byRound has the round's. As the reader does, a
// read that succeeds has every transaction asked for.
type fakeSamples struct {
	mu       sync.Mutex
	requests map[int64][]SampledRequest
	byRound  map[int]map[int64][]SampledRequest
	full     bool
	// errs fails that many reads.
	errs int
	// reads is the round of each read, and scopes its transactions.
	reads  []int
	scopes [][]int64
}

func (f *fakeSamples) RoundSamples(_ context.Context, _ string, round int, transactionIDs []int64) (Sampled, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, round)
	f.scopes = append(f.scopes, slices.Clone(transactionIDs))
	if f.errs > 0 {
		f.errs--
		return Sampled{}, errors.New("read failed")
	}
	stored := f.requests
	if r, ok := f.byRound[round]; ok {
		stored = r
	}
	out := make(map[int64][]SampledRequest, len(transactionIDs))
	for _, id := range transactionIDs {
		out[id] = append([]SampledRequest{}, stored[id]...)
	}
	return Sampled{Requests: out, Full: f.full && len(transactionIDs) > 0}, nil
}

// fakeStore is the interrogation store's call trees.
type fakeStore struct {
	mu      sync.Mutex
	sources []apstore.SourceKey
	txs     map[string][]apstore.Transaction  // by container
	tries   map[string][]apstore.CallTreeNode // by container/transaction
	// onGet runs before the nth GetCallTree call reads, without the lock.
	onGet func(n int)
	gets  int
	// getErr fails every GetCallTree.
	getErr error
}

func newFakeStore() *fakeStore {
	return &fakeStore{txs: map[string][]apstore.Transaction{}, tries: map[string][]apstore.CallTreeNode{}}
}

// add stores a transaction of container with a call graph of edges.
func (s *fakeStore) add(ns, kind, name, container string, tx apstore.Transaction, edges ...[2]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src := apstore.SourceKey{Namespace: ns, WorkloadKind: kind, WorkloadName: name, ContainerName: container}
	if !slices.ContainsFunc(s.sources, func(k apstore.SourceKey) bool {
		return k.ContainerName == container && k.WorkloadName == name && k.Namespace == ns
	}) {
		s.sources = append(s.sources, src)
	}
	key := ns + "/" + kind + "/" + name + "/" + container
	s.txs[key] = append(s.txs[key], tx)
	s.tries[key+"/"+tx.ID] = trie(edges...)
}

// grow adds edges to a stored call graph.
func (s *fakeStore) grow(key string, edges ...[2]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries[key] = append(s.tries[key], trieWithPrefix(fmt.Sprintf("g%d-", len(s.tries[key])), edges...)...)
}

func (s *fakeStore) ListSourcesWithTransactions(context.Context) ([]apstore.SourceKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sources), nil
}

func (s *fakeStore) ListTransactions(_ context.Context, k apstore.SourceKey) ([]apstore.Transaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.txs[k.Namespace+"/"+k.WorkloadKind+"/"+k.WorkloadName+"/"+k.ContainerName]), nil
}

func (s *fakeStore) GetCallTree(_ context.Context, k apstore.SourceKey, id string) ([]apstore.CallTreeNode, error) {
	s.mu.Lock()
	s.gets++
	n, hook := s.gets, s.onGet
	s.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, s.getErr
	}
	return slices.Clone(s.tries[k.Namespace+"/"+k.WorkloadKind+"/"+k.WorkloadName+"/"+k.ContainerName+"/"+id]), nil
}

// trie is a call tree whose application call graph is edges.
func trie(edges ...[2]string) []apstore.CallTreeNode {
	return trieWithPrefix("", edges...)
}

func trieWithPrefix(prefix string, edges ...[2]string) []apstore.CallTreeNode {
	var nodes []apstore.CallTreeNode
	for i, e := range edges {
		parent := fmt.Sprintf("%s%d-caller", prefix, i)
		nodes = append(nodes,
			apstore.CallTreeNode{ID: parent, Name: e[0]},
			apstore.CallTreeNode{ID: fmt.Sprintf("%s%d-callee", prefix, i), ParentID: parent, Name: e[1]})
	}
	return nodes
}

// testCase is the one case the harness registers, answered by a fakeBlock.
const testCase = "test_case"

// fakeBlock answers a round with the next of its replies. With none left it
// has nothing to go on.
type fakeBlock struct {
	replies []*Reply
	// requests is what each call was asked.
	requests []Request
}

func (*fakeBlock) Revision() string { return "block=test/1" }

func (b *fakeBlock) Analyze(req Request) (*Reply, bool, error) {
	b.requests = append(b.requests, req)
	if len(b.replies) == 0 {
		return &Reply{}, false, nil
	}
	r := b.replies[0]
	b.replies = b.replies[1:]
	return r, true, nil
}

func blockReply(edit func(*Reply)) *Reply {
	r := validReply()
	if edit != nil {
		edit(&r)
	}
	return &r
}

// scriptedModel replies in turn with what the test scripted. A reply with
// calls makes those of them the request declares a tool for first, and gives
// its text once the tools answered.
type scriptedModel struct {
	clock *testClock
	// onCall runs before call n (0-based) is answered. A call that answers
	// tool results is not counted.
	onCall func(n int)

	mu       sync.Mutex
	replies  []modelReply
	requests []string
	// current is the reply whose tool calls are being answered.
	current modelReply
	// served counts every model call but the routing ones.
	served int
	// route is the case the model routes a question to. Routing calls are
	// answered apart from replies, so a test scripts only the rounds.
	route string
	// asks is the transaction the model reads a question as naming.
	asks   string
	routed []string
	// tools are the tools each counted call declared.
	tools [][]string
	// followUpTools counts the tools each call that answers tool results
	// declared and carried.
	followUpTools []int
	// followUpDeclared are the tools each call that answers tool results
	// declared.
	followUpDeclared [][]string
	// instructions are the system instructions of each counted call.
	instructions []string
}

type modelReply struct {
	text  string
	err   error
	calls []*genai.FunctionCall
	// keepCalling answers every tool result with another tool call.
	keepCalling bool
	// then are the calls of the turn after the calls' results: those of them
	// that request declares a tool for. The turn after them gives the text.
	then []*genai.FunctionCall
	// thenErr fails the turn that would give the text after the calls.
	thenErr error
}

func (m *scriptedModel) Name() string { return "scripted" }

func (m *scriptedModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.mu.Lock()
		var user string
		followUp := false
		if len(req.Contents) > 0 {
			last := req.Contents[len(req.Contents)-1]
			if len(last.Parts) > 0 {
				user = last.Parts[0].Text
			}
			followUp = slices.ContainsFunc(last.Parts, func(p *genai.Part) bool { return p.FunctionResponse != nil })
		}
		if sys := req.Config.SystemInstruction; sys != nil && len(sys.Parts) > 0 && sys.Parts[0].Text == routePrompt {
			m.routed = append(m.routed, user)
			route, asks := m.route, m.asks
			m.mu.Unlock()
			yield(&model.LLMResponse{
				Content:      genai.NewContentFromText(`{"case":"`+route+`","transaction":"`+asks+`"}`, genai.RoleModel),
				FinishReason: genai.FinishReasonStop,
				ModelVersion: "gpt-4o-mini",
				TurnComplete: true,
			}, nil)
			return
		}
		served := m.served
		m.served++
		n := len(m.requests)
		reply := modelReply{text: m.current.text, err: m.current.err}
		var calls []*genai.FunctionCall
		if followUp && m.current.keepCalling {
			calls = []*genai.FunctionCall{{ID: fmt.Sprintf("again-%d", served), Name: toolListChanges, Args: map[string]any{}}}
		}
		if followUp && len(m.current.then) > 0 {
			declared := declaredTools(req)
			for i, c := range m.current.then {
				if slices.Contains(declared, c.Name) {
					c := *c
					c.ID = fmt.Sprintf("then-%d-%d", served, i)
					calls = append(calls, &c)
				}
			}
			m.current.then = nil
		}
		if !followUp {
			m.requests = append(m.requests, user)
			declared := declaredTools(req)
			m.tools = append(m.tools, declared)
			m.instructions = append(m.instructions, systemText(req))
			reply = modelReply{err: errors.New("no reply scripted")}
			if n < len(m.replies) {
				reply = m.replies[n]
			}
			m.current = reply
			for i, c := range reply.calls {
				if slices.Contains(declared, c.Name) {
					c := *c
					if c.ID == "" {
						c.ID = fmt.Sprintf("call-%d-%d", n, i)
					}
					calls = append(calls, &c)
				}
			}
		}
		if followUp {
			m.followUpTools = append(m.followUpTools, len(declaredTools(req))+len(req.Tools))
			m.followUpDeclared = append(m.followUpDeclared, declaredTools(req))
			if len(calls) == 0 && m.current.thenErr != nil {
				reply.err = m.current.thenErr
			}
		}
		hook := m.onCall
		m.mu.Unlock()
		if hook != nil && !followUp {
			hook(n)
		}
		if err := ctx.Err(); err != nil {
			yield(nil, err)
			return
		}
		if !followUp {
			m.clock.Advance(20 * time.Second)
		}
		if reply.err != nil {
			yield(nil, reply.err)
			return
		}
		content := genai.NewContentFromText(reply.text, genai.RoleModel)
		if len(calls) > 0 {
			content = &genai.Content{Role: genai.RoleModel}
			for _, c := range calls {
				content.Parts = append(content.Parts, &genai.Part{FunctionCall: c})
			}
		}
		yield(&model.LLMResponse{
			Content:       content,
			FinishReason:  genai.FinishReasonStop,
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 8000 + int32(served), CandidatesTokenCount: 400},
			ModelVersion:  "gpt-4o-mini",
			TurnComplete:  true,
		}, nil)
	}
}

// systemText is the text of req's system instruction.
func systemText(req *model.LLMRequest) string {
	if req.Config == nil || req.Config.SystemInstruction == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range req.Config.SystemInstruction.Parts {
		if p != nil {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// declaredTools are the names of the functions req declares.
func declaredTools(req *model.LLMRequest) []string {
	var out []string
	if req.Config == nil {
		return nil
	}
	for _, t := range req.Config.Tools {
		for _, d := range t.FunctionDeclarations {
			out = append(out, d.Name)
		}
	}
	return out
}

func (m *scriptedModel) calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

func validReply() Reply {
	return Reply{
		AnalysisResponse: apschema.AnalysisResponse{
			SchemaVersion: apschema.Version,
			TransactionID: "8841",
			Recommendations: []apschema.Recommendation{{
				Category: apschema.CategoryObservability,
				Function: "com.claims.IntakeService.validate",
				Language: apschema.LangJava,
				Probe:    apschema.Probe{ClassName: "com.claims.IntakeService", MethodName: "validate"},
				Reason:   "IntakeService.validate is called from ClaimController.submit.",
			}},
		},
		Answer:    "Time goes to IntakeService.validate, called from ClaimController.submit.",
		Certainty: 45,
	}
}

// replyJSON is the model's reply: validReply edited, with its
// recommendations made as calls of add_custom_instrumentation, since the
// model's reply has none.
func replyJSON(t *testing.T, edit func(*Reply)) modelReply {
	t.Helper()
	r := validReply()
	if edit != nil {
		edit(&r)
	}
	var calls []*genai.FunctionCall
	for _, rec := range r.Recommendations {
		calls = append(calls, probeCall(rec.Probe.ClassName, rec.Probe.MethodName))
	}
	r.Recommendations = nil
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return modelReply{text: string(b), calls: calls}
}

// probeCall is a call of add_custom_instrumentation on class.method.
func probeCall(class, method string) *genai.FunctionCall {
	return &genai.FunctionCall{Name: toolAddCustomInstrumentation, Args: map[string]any{
		"language": "java", "class_name": class, "method_name": method,
		"reason": class + "." + method + " is called from ClaimController.submit.",
	}}
}

func done(certainty int) func(*Reply) {
	return func(r *Reply) { r.Done, r.Certainty, r.Recommendations = true, certainty, nil }
}

const (
	testNamespace = "claims-demo"
	testKind      = "Deployment"
	testWorkload  = "claims-intake"
	testTrieKey   = testNamespace + "/" + testKind + "/" + testWorkload + "/app/8841"
)

var testEdges = [][2]string{
	{"com.claims.ClaimController.submit", "com.claims.IntakeService.validate"},
	{"com.claims.IntakeService.validate", "com.claims.PolicyRepository.find"},
}

// chain is a call graph of n edges, each method calling the next.
func chain(prefix string, n int) [][2]string {
	edges := make([][2]string, n)
	for i := range edges {
		edges[i] = [2]string{fmt.Sprintf("com.claims.%s.m%d", prefix, i), fmt.Sprintf("com.claims.%s.m%d", prefix, i+1)}
	}
	return edges
}

// harness runs one interrogation on the real graph and ADK's in-memory
// session service, sending messages as the supervisor does.
type harness struct {
	t       *testing.T
	clock   *testClock
	loop    *fakeLoop
	pause   *modelPause
	samples *fakeSamples
	store   *fakeStore
	model   *scriptedModel
	block   *fakeBlock
	svc     session.Service
	runner  *runner.Runner
	id      string

	// runConfig is each invocation's, as the supervisor's limits it.
	runConfig agent.RunConfig
	// ctl is the run's control session; resume goes with the next plain
	// message only.
	ctl     Control
	resume  *Resume
	started bool
	// cancel stops the invocation in flight, as the supervisor does on a stop.
	cancel  context.CancelFunc
	errs    []error
	answers int
}

type harnessOption func(*harness, *repo.InterrogationRequest, *Deps)

func newHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()
	clock := &testClock{t: testStart}
	h := &harness{
		t:       t,
		clock:   clock,
		loop:    &fakeLoop{clock: clock, reads: map[string]int{}, placeAfter: 2},
		pause:   &modelPause{},
		samples: &fakeSamples{requests: probeSamples(observeSpans)},
		store:   newFakeStore(),
		model:   &scriptedModel{clock: clock},
		block:   &fakeBlock{},
		svc:     session.InMemoryService(),
		id:      testRunID,
	}
	h.store.add(testNamespace, testKind, testWorkload, "app", apstore.Transaction{ID: "8841", RootSpanName: "POST /claims", RootSpanKind: "server"}, testEdges...)
	req := newScript().st.Request
	dp := Deps{Model: h.model, Loop: h.loop, Samples: h.samples, Store: h.store, MaxModelCalls: maxModelCalls, Now: clock.Now,
		Cases: []Case{{ID: testCase, Goal: GoalObservability, Question: "Where does the time go?", Block: h.block}},
		Control: func(context.Context, string) (Control, error) {
			return Control{Stop: h.ctl.Stop, ExtendedSeconds: h.ctl.ExtendedSeconds}, nil
		},
	}
	for _, opt := range opts {
		opt(h, &req, &dp)
	}
	wf, err := BuildWorkflow(dp)
	if err != nil {
		t.Fatal(err)
	}
	h.runner, err = runner.New(runner.Config{AppName: AppName, Agent: wf, SessionService: h.svc})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(context.Background(), &session.CreateRequest{AppName: AppName, UserID: h.id, SessionID: h.id, State: map[string]any{
		"workload": req.Source.Workload(), openKey: true, requestKey: req,
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.checkRoutes)
	return h
}

func withRequest(edit func(*repo.InterrogationRequest)) harnessOption {
	return func(_ *harness, req *repo.InterrogationRequest, _ *Deps) { edit(req) }
}

func withMaxModelCalls(n int) harnessOption {
	return func(_ *harness, _ *repo.InterrogationRequest, dp *Deps) { dp.MaxModelCalls = n }
}

func (h *harness) reply(replies ...modelReply) {
	h.model.mu.Lock()
	defer h.model.mu.Unlock()
	h.model.replies = append(h.model.replies, replies...)
}

// send runs one invocation with the control attached, as the supervisor's
// messages carry it.
func (h *harness) send(msg *genai.Content) error {
	ctl := h.ctl
	ctl.Resume, h.resume = h.resume, nil
	// A graph that loops without parking fails the invocation, not the test
	// binary.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h.cancel = cancel
	var last error
	for _, err := range h.runner.Run(ctx, h.id, h.id, msg, h.runConfig, runner.WithStateDelta(map[string]any{ctlKey: ctl})) {
		if err != nil {
			last = err
		}
	}
	return last
}

func plainMessage(text string) *genai.Content { return genai.NewContentFromText(text, genai.RoleUser) }

func answerMessage(interruptID string) *genai.Content {
	return &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
		ID: interruptID, Name: workflow.WorkflowInputFunctionCallName, Response: map[string]any{"response": "wake"},
	}}}}
}

// session reads the run's session.
func (h *harness) session() session.Session {
	h.t.Helper()
	got, err := h.svc.Get(context.Background(), &session.GetRequest{AppName: AppName, UserID: h.id, SessionID: h.id})
	if err != nil {
		h.t.Fatal(err)
	}
	return got.Session
}

// state is the run's stored state and whether the run is open.
func (h *harness) state() (*State, bool) {
	sess := h.session()
	st, _, err := load(sess)
	if err != nil {
		h.t.Fatal(err)
	}
	open, _ := sess.State().Get(openKey)
	return st, open == true
}

// step sends the run its next message: the answer to its wait once the
// clock reaches the wait's end, or a plain message. It reports whether the
// run has ended.
func (h *harness) step() bool {
	st, open := h.state()
	if !open {
		return true
	}
	var err error
	switch {
	case st.Wait != nil:
		h.clock.Set(st.Wait.Until)
		err = h.deliver()
	case !h.started:
		h.started = true
		err = h.send(plainMessage("start"))
	default:
		err = h.send(plainMessage("resume"))
	}
	h.failed(err)
	return false
}

// deliver answers the run's wait now, as the supervisor does when the
// control changed.
func (h *harness) deliver() error {
	st, _ := h.state()
	h.answers++
	return h.send(answerMessage(st.Wait.InterruptID))
}

// failed records an invocation's error and resumes the run after it the way
// the supervisor does.
func (h *harness) failed(err error) {
	if err == nil {
		return
	}
	h.errs = append(h.errs, err)
	if errors.Is(err, context.Canceled) {
		return
	}
	var callErr *ModelCallError
	h.resume = &Resume{Error: err.Error(), ModelCall: errors.As(err, &callErr)}
}

// run drives the run until it ends and returns its state.
func (h *harness) run() *State {
	h.t.Helper()
	for range 100 {
		if h.step() {
			st, _ := h.state()
			return st
		}
	}
	h.t.Fatal("run did not end in 100 messages")
	return nil
}

// runUntil drives the run until cond holds for its state.
func (h *harness) runUntil(cond func(*State) bool) *State {
	h.t.Helper()
	for range 100 {
		st, open := h.state()
		if cond(st) {
			return st
		}
		if !open {
			h.t.Fatalf("run ended %s/%s before the condition held", st.Status, st.EndReason)
		}
		h.step()
	}
	h.t.Fatal("condition did not hold in 100 messages")
	return nil
}

// events is the run's API event log.
func (h *harness) events() []Event {
	h.t.Helper()
	var out []Event
	evs := h.session().Events()
	for ev := range evs.All() {
		raw, ok := ev.CustomMetadata[eventsKey]
		if !ok {
			continue
		}
		b, err := json.Marshal(raw)
		if err != nil {
			h.t.Fatal(err)
		}
		var items []Event
		if err := json.Unmarshal(b, &items); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, items...)
	}
	return out
}

func (h *harness) eventsOf(typ string) []Event {
	var out []Event
	for _, e := range h.events() {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// checkRoutes fails the test if a node emitted a route the table does not
// have: ADK would drop the run at that node.
func (h *harness) checkRoutes() {
	checked := 0
	for ev := range h.session().Events().All() {
		if ev.NodeInfo == nil || len(ev.Routes) == 0 {
			continue
		}
		name := nodeOf(ev.NodeInfo.Path)
		for _, route := range ev.Routes {
			checked++
			if _, ok := routes[name][route]; !ok {
				h.t.Errorf("node %s emitted route %q, which routes does not have", name, route)
			}
		}
	}
	if h.started && checked == 0 {
		h.t.Error("no routed event found: the route check reads no node paths")
	}
}

// nodeOf is the node name of an event's node path, e.g. "interrogation@1/gate@2".
func nodeOf(path string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	if i := strings.IndexByte(name, '@'); i >= 0 {
		name = name[:i]
	}
	return name
}

func (h *harness) checkEnded(st *State, status Status, reason EndReason) {
	h.t.Helper()
	if st.Status != status || st.EndReason != reason {
		h.t.Fatalf("run ended %s/%s (%s), want %s/%s; errors %v", st.Status, st.EndReason, st.Error, status, reason, h.errs)
	}
	evs := h.events()
	if last := evs[len(evs)-1]; last.Type != EventEnded {
		h.t.Errorf("last event %s, want %s", last.Type, EventEnded)
	}
	if st.Node != "" || st.Wait != nil {
		h.t.Errorf("ended run in node %q, wait %+v", st.Node, st.Wait)
	}
}

// A run of two rounds: the first adds a probe and observes, the second ends
// on the model's done.
func TestRun_TwoRounds(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, nil), replyJSON(t, func(r *Reply) {
		done(80)(r)
		r.Summary = "POST /claims waits on IntakeService.validate."
		r.Reasons = []ReplyReason{{
			Text: "IntakeService.validate is the only callee of ClaimController.submit.", Basis: "inferred",
			Targets: []string{"com.claims.IntakeService.validate", "com.claims.ClaimController.submit"}, TransactionIDs: []string{"8841", "1"},
		}}
	}))
	// The new probe's frames show up in the call tree during the observe
	// window: round 1 reads it twice, round 2 a third time.
	h.store.onGet = func(n int) {
		if n == 3 {
			h.store.grow(testTrieKey, [2]string{"com.claims.IntakeService.validate", "com.claims.RulesEngine.check"})
		}
	}
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	// Round 1's baseline reads its traces at baselineMinWait, already enough;
	// round 2 observes and reads the traces labelled with the probe applied
	// in round 1.
	if want := []int{1, 1, 2, 2}; !slices.Equal(h.samples.reads, want) {
		t.Errorf("read rounds %v, want %v", h.samples.reads, want)
	}
	if slices.ContainsFunc(h.samples.scopes, func(ids []int64) bool { return !slices.Equal(ids, []int64{8841}) }) {
		t.Errorf("read transactions %v, want the scope's 8841 each time", h.samples.scopes)
	}
	// The cited function links to the run's probe on it, the transaction to
	// the scope; the caller has no probe and 1 is not in scope.
	wantReasons := []AnswerReason{{
		Text: "IntakeService.validate is the only callee of ClaimController.submit.", Basis: apitypes.Inferred,
		ChangeIds: []string{st.Changes[0].Name}, TransactionIds: []string{"8841"},
	}}
	if !reflect.DeepEqual(st.Answer.Reasons, wantReasons) || !reflect.DeepEqual(st.Rounds[1].Reply.Reasons, wantReasons) {
		t.Errorf("reasons %+v, round 2 reply %+v, want %+v", st.Answer.Reasons, st.Rounds[1].Reply, wantReasons)
	}
	if st.Rounds[0].Reply.Summary != "" || st.Rounds[0].Reply.Reasons != nil {
		t.Errorf("round 1 reply %+v, want no summary or reasons from a reply without them", st.Rounds[0].Reply)
	}

	// The routing call, round 1's tool call and the reply after it, and
	// round 2's call.
	if len(st.Rounds) != 2 || st.Round != 2 || st.ModelCalls != 4 {
		t.Fatalf("rounds %d, round %d, model calls %d; want 2, 2, 4", len(st.Rounds), st.Round, st.ModelCalls)
	}
	if st.InputTokens != 24003 || st.OutputTokens != 1200 || st.Model != "gpt-4o-mini" {
		t.Errorf("usage %d/%d %q, want the three calls' usage and the served model", st.InputTokens, st.OutputTokens, st.Model)
	}
	if c := st.Changes; len(c) != 1 || c[0].AppliedAt.IsZero() || c[0].Round != 1 || c[0].Target != "com.claims.IntakeService.validate" {
		t.Errorf("changes %+v, want round 1's probe applied", c)
	}
	// The run ended without a stop: its rule is disabled.
	if r, _ := h.loop.get(st.Changes[0].Name); rules.Settled(&r) != rules.Disable || !r.Spec.Disabled || rules.Round(&r) != 2 {
		t.Errorf("rule %+v, want it labeled with round 2 and settled disabled", r)
	}
	if st.Answer == nil || !st.Answer.Final || st.Answer.Certainty != 80 {
		t.Errorf("answer %+v, want the final answer of round 2", st.Answer)
	}
	// Round 2's reading is the one after round 1's probe: observe only waits.
	if obs := st.Rounds[1].Observed; st.Rounds[0].ObservedAfter != nil || obs == nil || obs.NewEdges != 1 || obs.Edges != 3 {
		t.Errorf("round 1 observed after %+v, round 2 observed %+v; want the new edge in round 2", st.Rounds[0].ObservedAfter, obs)
	}
	// Round 2's request says the graph changed and names the applied probe.
	var second Request
	if err := json.Unmarshal([]byte(h.model.calls()[1]), &second); err != nil {
		t.Fatal(err)
	}
	if !second.Transactions[0].EvidenceChanged || len(second.AddedProbes) != 1 || second.AddedProbes[0].State != "applied" || second.Round != 2 {
		t.Errorf("round 2 request %+v, want changed evidence and the applied probe", second)
	}

	evs := h.events()
	for i, e := range evs {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var item map[string]json.RawMessage
		if err := json.Unmarshal(b, &item); err != nil {
			t.Fatal(err)
		}
		item["sequence"] = item["seq"]
		delete(item, "seq")
		wire, _ := json.Marshal(item)
		decodeStrict(t, e.Type+" event", wire, &apitypes.InterrogationEvent{})
		decodeStrict(t, e.Type+" payload", item["payload"], payloadTypes[e.Type]())
	}
	// Round timings keep transaction ids as session state does, a decimal
	// string; apimap maps them to the API's numbers.
	rounds := slices.Clone(st.Rounds)
	for i := range rounds {
		rounds[i].Timings = nil
	}
	for what, v := range map[string]any{"rounds": rounds, "answer": st.Answer} {
		b, _ := json.Marshal(v)
		switch what {
		case "rounds":
			decodeStrict(t, what, b, &[]apitypes.InterrogationRound{})
		case "answer":
			decodeStrict(t, what, b, &apitypes.InterrogationAnswer{})
		}
	}

	// A stored run is read back from these events, so the golden file pins
	// them. A rule's name hashes the invocation id, which ADK makes up.
	lines := make([]string, len(evs))
	for i, e := range evs {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines[i] = "  " + strings.ReplaceAll(string(b), st.Changes[0].Name, "interrogation-0b6f6c1e-rule")
	}
	golden(t, "run_two_rounds.json", []byte("{\"events\": [\n"+strings.Join(lines, ",\n")+"\n]}\n"))
}

// probeSamples is n requests of transaction 8841, each calling the probed
// IntakeService.validate once.
func probeSamples(n int) map[int64][]SampledRequest {
	reqs := make([]SampledRequest, n)
	for i := range reqs {
		reqs[i] = SampledRequest{
			TraceID: fmt.Sprintf("%032x", i),
			Entry:   measure.Sample{DurUs: 10000, SelfUs: 2000, Spans: 3},
			Sites:   SumProbes([]measure.Sample{{Site: "com.claims.IntakeService.validate", DurUs: 4000, SelfUs: 3000}}),
		}
	}
	return map[int64][]SampledRequest{8841: reqs}
}

// observe ends once the probe has observeSpans spans or the round stored all
// the traces it keeps, and after observeTimeout with what there is; either
// way the next round is sent what was measured. A failed read is tried again.
func TestRun_ObserveMeasures(t *testing.T) {
	tests := []struct {
		name    string
		spans   int
		full    bool
		errs    int
		wait    time.Duration
		outcome string
	}{
		{name: "enough spans", spans: observeSpans, wait: observeMin, outcome: WaitSatisfied},
		{name: "too few", spans: 5, wait: observeTimeout, outcome: WaitTimedOut},
		{name: "too few, round full", spans: 5, full: true, wait: observeMin, outcome: WaitSatisfied},
		{name: "read failed once", spans: observeSpans, errs: 1, wait: observeMin + observePoll, outcome: WaitSatisfied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.samples.requests = probeSamples(tt.spans)
			h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
			st := h.runUntil(parkedInRound("wait_observe", 2))
			h.samples.full, h.samples.errs = tt.full, tt.errs
			started := st.ObserveStarted
			st = h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			w := h.eventsOf(EventWaitFinished)
			last := w[len(w)-1]
			if last.Payload["reason"] != string(WaitObserve) || last.Payload["outcome"] != tt.outcome || !last.Time.Equal(started.Add(tt.wait)) {
				t.Errorf("observe wait finished %+v at %v, want %s after %v", last.Payload, last.Time, tt.outcome, tt.wait)
			}
			if m := h.eventsOf(EventChangeMeasured); len(m) != 1 || m[0].ChangeID != st.Changes[0].Name || m[0].Payload["spans"] != float64(tt.spans) {
				t.Errorf("change.measured %+v, want one with %d spans", m, tt.spans)
			}
			if got := st.Changes[0].Measured; got == nil || got.Spans != int64(tt.spans) || got.AvgMs != 4 || got.SelfAvgMs != 3 {
				t.Errorf("measured %+v, want %d spans averaging 4 ms, 3 ms of it self", got, tt.spans)
			}
			if got := st.Rounds[0].Timings; len(got) != 1 || got[0].Requests != int64(tt.spans) || got[0].UncoveredAvgMs != 2 || got[0].AvgSpans != 3 {
				t.Errorf("round timings %+v, want %d requests with 2 ms uncovered", got, tt.spans)
			}
			var second Request
			if err := json.Unmarshal([]byte(h.model.calls()[1]), &second); err != nil {
				t.Fatal(err)
			}
			if m := second.AddedProbes[0].Measured; m == nil || m.Spans != int64(tt.spans) {
				t.Errorf("round 2 added probes %+v, want the probe measured", second.AddedProbes)
			}
			if tm := second.Transactions[0].Timings; tm == nil || len(tm.Probes) != 1 || tm.Probes[0].Spans != int64(tt.spans) {
				t.Errorf("round 2 transactions %+v, want timings with the probe", second.Transactions)
			}
		})
	}
}

// Traces that cannot be read measure nothing: observe gives up at its
// timeout, and the probe has no measurement rather than one of no calls.
func TestRun_ObserveReadKeepsFailing(t *testing.T) {
	h := newHarness(t)
	h.samples.requests = probeSamples(observeSpans)
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.runUntil(parkedInRound("wait_observe", 2))
	h.samples.errs = math.MaxInt
	started := st.ObserveStarted
	st = h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	w := h.eventsOf(EventWaitFinished)
	if last := w[len(w)-1]; last.Payload["outcome"] != WaitTimedOut || !last.Time.Equal(started.Add(observeTimeout)) {
		t.Errorf("observe wait finished %+v at %v, want timed_out after %v", last.Payload, last.Time, observeTimeout)
	}
	if m := h.eventsOf(EventChangeMeasured); len(m) != 0 || st.Changes[0].Measured != nil {
		t.Errorf("change.measured %+v, measured %+v; want none", m, st.Changes[0].Measured)
	}
}

// probed marks requests as run with a probe of the run.
func probed(reqs map[int64][]SampledRequest) map[int64][]SampledRequest {
	for _, rs := range reqs {
		for i := range rs {
			rs[i].Probed = true
		}
	}
	return reqs
}

// Round 1 is the traffic before the run's probes: requests stored for it
// that already ran with one are left out of its timings. Round 2's requests
// all ran with the probe, and count.
func TestRun_BaselineLeavesOutProbedRequests(t *testing.T) {
	h := newHarness(t)
	round1 := probeSamples(observeSpans)
	late := probed(probeSamples(5))[8841]
	for i := range late {
		late[i].TraceID, late[i].Entry.DurUs = fmt.Sprintf("late%d", i), 90000
	}
	round1[8841] = append(round1[8841], late...)
	h.samples.byRound = map[int]map[int64][]SampledRequest{1: round1, 2: probed(probeSamples(observeSpans))}
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if tm := st.Rounds[0].Timings; len(tm) != 1 || tm[0].Requests != observeSpans || tm[0].AvgMs != 10 {
		t.Errorf("round 1 timings %+v, want the %d requests without the probe, averaging 10 ms", tm, observeSpans)
	}
	if tm := st.Rounds[1].Timings; len(tm) != 1 || tm[0].Requests != observeSpans {
		t.Errorf("round 2 timings %+v, want its %d probed requests", tm, observeSpans)
	}
}

// A round with no request stored measures the probe at no calls once observe
// gives up.
func TestRun_ObserveNoTraffic(t *testing.T) {
	h := newHarness(t)
	h.samples.byRound = map[int]map[int64][]SampledRequest{2: {}}
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.runUntil(parkedInRound("wait_observe", 2))
	started := st.ObserveStarted
	st = h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	w := h.eventsOf(EventWaitFinished)
	if last := w[len(w)-1]; last.Payload["outcome"] != WaitTimedOut || !last.Time.Equal(started.Add(observeTimeout)) {
		t.Errorf("observe wait finished %+v at %v, want timed_out after %v", last.Payload, last.Time, observeTimeout)
	}
	if m := st.Changes[0].Measured; m == nil || m.Spans != 0 {
		t.Errorf("measured %+v, want 0 spans", m)
	}
}

// Without Samples a run reads no timings: round 1 waits baselineMinWait, later
// rounds do not wait for spans, and no probe is measured.
func TestRun_WithoutSamples(t *testing.T) {
	h := newHarness(t, func(_ *harness, _ *repo.InterrogationRequest, dp *Deps) { dp.Samples = nil })
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if len(h.samples.reads) != 0 || st.Changes[0].Measured != nil || st.Rounds[0].Timings != nil {
		t.Errorf("%d reads, measured %+v, round 1 timings %+v; want none", len(h.samples.reads), st.Changes[0].Measured, st.Rounds[0].Timings)
	}
	w := h.eventsOf(EventWaitFinished)
	if len(w) == 0 || !w[0].Time.Equal(testStart.Add(baselineMinWait)) {
		t.Errorf("baseline wait finished %+v, want after %v", w, baselineMinWait)
	}
}

// A run routed to a case is answered by its block: round 1 adds the probe
// the block asks for, round 2 ends the run, with no model call but the
// routing one.
func TestRun_BlockAnswers(t *testing.T) {
	h := newHarness(t, withMaxModelCalls(1))
	h.model.route = testCase
	h.block.replies = []*Reply{blockReply(nil), blockReply(done(70))}

	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if calls := h.model.calls(); len(calls) != 0 || st.ModelCalls != 1 || len(h.eventsOf(EventModelCalled)) != 0 {
		t.Errorf("model called %d times for a round, counted %d: want none but the routing call", len(calls), st.ModelCalls)
	}
	if want := h.block.Revision(); st.Revision != want {
		t.Errorf("revision %q, want %q", st.Revision, want)
	}
	if len(st.Changes) != 1 || st.Changes[0].AppliedAt.IsZero() {
		t.Errorf("changes %+v, want the probe the block asked for applied", st.Changes)
	}
	if st.Round != 2 || st.Answer == nil || st.Answer.Certainty != 70 {
		t.Errorf("round %d, answer %+v: want the block's round 2 answer", st.Round, st.Answer)
	}
}

// The transaction a question names is the one the run is about: its scope,
// and the focus of every request. One the model made up is none.
func TestRun_RoutedTransaction(t *testing.T) {
	tests := []struct {
		name string
		// asks is what the model replies to the routing call.
		asks  string
		asked string
		scope int
		focus string
	}{
		{name: "named", asks: "8841", asked: "8841", scope: 1, focus: `"focus":["8841"]`},
		{name: "none named", scope: 2, focus: `"focus":[]`},
		{name: "a made up transaction is none", asks: "7", scope: 2, focus: `"focus":[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.store.add(testNamespace, testKind, testWorkload, "app", apstore.Transaction{ID: "9000", RootSpanName: "GET /claims", RootSpanKind: "server"}, testEdges...)
			h.model.asks = tt.asks
			h.reply(replyJSON(t, done(70)))

			st := h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			if routed := h.model.routed; len(routed) != 1 ||
				!strings.Contains(routed[0], `"transactions":[{"id":"8841","name":"POST /claims"},{"id":"9000","name":"GET /claims"}]`) {
				t.Errorf("routing calls %q, want one listing both transactions", routed)
			}
			if st.Asked != tt.asked || len(st.Scope) != tt.scope {
				t.Errorf("asked %q with scope %+v, want %q and %d in scope", st.Asked, st.Scope, tt.asked, tt.scope)
			}
			if tt.asked != "" && st.Scope[0].SelectedBy != selectedByUser {
				t.Errorf("scope %+v, want the named transaction selected by the user", st.Scope)
			}
			if calls := h.model.calls(); len(calls) != 1 || !strings.Contains(calls[0], tt.focus) {
				t.Errorf("model calls %q, want one with %s", calls, tt.focus)
			}
			ev := h.eventsOf(EventQuestionRouted)
			if len(ev) != 1 {
				t.Fatalf("question.routed events %+v, want one", ev)
			}
			if id, ok := ev[0].Payload["transaction_id"]; ok != (tt.asked != "") || ok && fmt.Sprint(id) != tt.asked {
				t.Errorf("question.routed payload %+v, want transaction %q", ev[0].Payload, tt.asked)
			}
		})
	}
}

// A run started with a case is answered by its block with no routing call
// and no model call, whatever it also asks and whether or not the model is
// paused.
func TestRun_StartedWithCase(t *testing.T) {
	h := newHarness(t, withGateway(), withRequest(func(r *repo.InterrogationRequest) { r.Case = testCase }))
	if until := h.pause.NoteModelError(&apmodel.HTTPError{StatusCode: 401, RetryAfter: time.Hour}, h.clock.Now()); until.IsZero() {
		t.Fatal("the model is not paused")
	}
	h.block.replies = []*Reply{blockReply(nil), blockReply(done(70))}

	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if len(h.model.routed) != 0 || len(h.model.calls()) != 0 || st.ModelCalls != 0 || st.Routed {
		t.Errorf("routed %q, model calls %q, counted %d: want none", h.model.routed, h.model.calls(), st.ModelCalls)
	}
	if ev := append(h.eventsOf(EventQuestionRouted), h.eventsOf(EventModelCalled)...); len(ev) != 0 {
		t.Errorf("events %+v, want no routing and no model call", ev)
	}
	if st.Case != testCase || st.Revision != h.block.Revision() {
		t.Errorf("case %q at revision %q, want %q at the block's", st.Case, st.Revision, testCase)
	}
	if st.Round != 2 || st.Answer == nil || st.Answer.Certainty != 70 {
		t.Errorf("round %d, answer %+v: want the block's round 2 answer", st.Round, st.Answer)
	}
}

// A block is told the limit that made its round final, and the run ends with
// the reason the block gives instead of done.
func TestRun_BlockEndReason(t *testing.T) {
	h := newHarness(t, withRequest(func(r *repo.InterrogationRequest) {
		r.Case = testCase
		r.Budget.MaxChanges = 1
	}))
	h.block.replies = []*Reply{
		blockReply(recommend("com.claims.PolicyRepository", "find")),
		blockReply(func(r *Reply) { done(70)(r); r.EndReason = EndChangeBudget }),
	}

	st := h.run()
	h.checkEnded(st, StatusCompleted, EndChangeBudget)
	if len(h.block.requests) != 2 || h.block.requests[0].FinalReason != "" || h.block.requests[1].FinalReason != EndChangeBudget {
		t.Errorf("block requests %+v, want the second final for the change budget", h.block.requests)
	}
}

// A model cannot choose how its run ends: a done reply ends it as done.
func TestRun_ModelEndReasonIgnored(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, func(r *Reply) { done(70)(r); r.EndReason = EndChangeBudget }))

	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
}

// A run that picks the slowest transactions has no timings before its scope
// is stored, so it picks the largest call graphs, and its first evidence event
// names that rule.
func TestRun_ScopeBySlowest(t *testing.T) {
	h := newHarness(t, withRequest(func(r *repo.InterrogationRequest) { r.Case, r.ScopeBy = testCase, repo.InterrogationScopeBySlowest }))
	for i := range maxTransactions {
		id := fmt.Sprint(9000 + i)
		h.store.add(testNamespace, testKind, testWorkload, "app", apstore.Transaction{ID: id, RootSpanName: "GET /" + id, RootSpanKind: "server"}, chain("T"+id, 10)...)
	}
	h.block.replies = []*Reply{blockReply(done(70))}

	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if len(st.Scope) != maxTransactions || slices.ContainsFunc(st.Scope, func(s ScopeTransaction) bool { return s.TransactionID == 8841 }) {
		t.Errorf("scope %+v, want the %d largest call graphs", st.Scope, maxTransactions)
	}
	if evs := h.eventsOf(EventEvidence); len(evs) == 0 || evs[0].Payload["scope_by"] != string(repo.InterrogationScopeByCallGraph) {
		t.Errorf("evidence events %+v, want the first to name the call graph rule", evs)
	}
}

// A run started with a case its block has nothing to go on for is handed to
// the model, which is not asked to route it back.
func TestRun_StartedWithCase_BackToTheModel(t *testing.T) {
	h := newHarness(t, withRequest(func(r *repo.InterrogationRequest) { r.Case = testCase }))
	h.reply(replyJSON(t, done(70)))

	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if len(h.model.routed) != 0 || st.ModelCalls != 1 || st.Case != "" {
		t.Errorf("routed %q, model calls %d, case %q: want the model's one answer", h.model.routed, st.ModelCalls, st.Case)
	}
}

// With no model a run is answered by its case's block as with one. A block
// with nothing to go on ends the run saying so, and a run with no case, which
// the API refuses, ends too.
func TestRun_NoModel(t *testing.T) {
	noModel := func(_ *harness, _ *repo.InterrogationRequest, dp *Deps) { dp.Model = nil }
	withCase := withRequest(func(r *repo.InterrogationRequest) { r.Case = testCase })

	h := newHarness(t, noModel, withCase)
	h.block.replies = []*Reply{blockReply(done(70))}
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if st.Answer == nil || st.ModelCalls != 0 {
		t.Errorf("answer %+v after %d model calls, want the block's and none", st.Answer, st.ModelCalls)
	}

	h = newHarness(t, noModel, withCase)
	st = h.run()
	h.checkEnded(st, StatusCompleted, EndCaseUnanswered)
	if !strings.Contains(st.Error, "No model is configured") || st.ModelCalls != 0 || st.Case != testCase {
		t.Errorf("error %q after %d model calls with case %q: want the block's run ended with no model", st.Error, st.ModelCalls, st.Case)
	}

	h = newHarness(t, noModel)
	st = h.run()
	h.checkEnded(st, StatusFailed, EndModelUnavailable)
	if !strings.Contains(st.Error, "no model is configured") || len(h.model.routed) != 0 {
		t.Errorf("error %q, routed %q: want it ended unrouted for the missing model", st.Error, h.model.routed)
	}
}

// A run with no model reads its timings from the stored traces as any run
// does: round 1's block gets the baseline, round 2's the traces that ran with
// the probe round 1 applied.
func TestRun_NoModelReadsStoredTraces(t *testing.T) {
	noModel := func(_ *harness, _ *repo.InterrogationRequest, dp *Deps) { dp.Model = nil }
	h := newHarness(t, noModel, withRequest(func(r *repo.InterrogationRequest) { r.Case = testCase }))
	h.samples.requests = probeSamples(observeSpans)
	h.block.replies = []*Reply{blockReply(nil), blockReply(done(70))}
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if st.ModelCalls != 0 || len(h.block.requests) != 2 {
		t.Fatalf("%d model calls, %d block calls; want none and two", st.ModelCalls, len(h.block.requests))
	}
	for i, req := range h.block.requests {
		if tm := req.Transactions[0].Timings; tm == nil || tm.Requests != observeSpans {
			t.Errorf("round %d block timings %+v, want the stored traces' %d requests", i+1, tm, observeSpans)
		}
	}
	if m := h.block.requests[1].AddedProbes; len(m) != 1 || m[0].Measured == nil || m[0].Measured.Spans != observeSpans {
		t.Errorf("round 2 added probes %+v, want the probe measured", m)
	}
	if reads := h.samples.reads; !slices.Contains(reads, 1) || !slices.Contains(reads, 2) {
		t.Errorf("read rounds %v, want rounds 1 and 2", reads)
	}
}

// A run that asks a question has the model say once which case it
// is. The case's block then answers; a question that is no case, or one the
// block has nothing to go on for, is the model's.
func TestRun_Routed(t *testing.T) {
	modelRevision, blockRevision := Revision(apmodel.LiteLLMModelName), (*fakeBlock)(nil).Revision()
	tests := []struct {
		name string
		// route is what the model replies to the routing call.
		route string
		// answers is whether the block has a reply for the round.
		answers  bool
		calls    int
		revision string
		routed   string
	}{
		{name: "to the case", route: testCase, answers: true, calls: 1, revision: blockRevision, routed: testCase},
		{name: "to no case", route: "", calls: 2, revision: modelRevision},
		{name: "a made up case is none", route: "speed", calls: 2, revision: modelRevision},
		{name: "back to the model", route: testCase, calls: 2, revision: modelRevision},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.model.route = tt.route
			if tt.answers {
				h.block.replies = []*Reply{blockReply(done(70))}
			}
			h.reply(replyJSON(t, done(70)))

			st := h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			if routed := h.model.routed; len(routed) != 1 || !strings.Contains(routed[0], `"cases":[{"id":"`+testCase+`"`) {
				t.Errorf("routing calls %q, want one listing the case", routed)
			}
			if calls := h.model.calls(); len(calls) != tt.calls-1 || st.ModelCalls != tt.calls {
				t.Errorf("model calls %q, counted %d: want %d with the routing call", calls, st.ModelCalls, tt.calls)
			}
			if !st.Routed || st.Case != tt.routed || st.Revision != tt.revision {
				t.Errorf("routed %v to %q at revision %q, want %q at %q", st.Routed, st.Case, st.Revision, tt.routed, tt.revision)
			}
			chosen := ""
			if tt.route == testCase {
				chosen = tt.route
			}
			if ev := h.eventsOf(EventQuestionRouted); len(ev) != 1 || ev[0].Payload["case"] != chosen {
				t.Errorf("question.routed events %+v, want one for case %q", ev, chosen)
			}
			if ev := h.eventsOf(EventModelCalled); len(ev) != tt.calls-1 {
				t.Errorf("model.called events %+v, want %d", ev, tt.calls-1)
			}
		})
	}
}

// A rule a person deletes while the run observes is reported reverted in
// the next round's request.
func TestRun_DeletedBetweenRounds(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	h.runUntil(parkedInRound("wait_observe", 2))
	h.loop.remove(h.probe())
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if c := st.Changes[0]; c.EndedAt.IsZero() {
		t.Fatalf("change %+v, want it ended", c)
	}
	var second Request
	if err := json.Unmarshal([]byte(h.model.calls()[1]), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.AddedProbes) != 1 || second.AddedProbes[0].State != "reverted" {
		t.Errorf("round 2 added probes %+v, want the probe reverted", second.AddedProbes)
	}
	if r := h.eventsOf(EventChangeReverted); len(r) != 1 || r[0].Round != 2 || r[0].Payload["end_reason"] != endedDeleted {
		t.Errorf("change.reverted %+v, want one in round 2 for the deleted rule", r)
	}
}

// Round 1 waits at least baselineMinWait for its baseline, then until every
// scoped transaction has baselineMinTransactionTraces traces or the scope
// holds all the traces it keeps, and at most baselineMaxWait.
func TestRun_BaselineWait(t *testing.T) {
	tests := []struct {
		name    string
		traces  int
		full    bool
		wait    time.Duration
		outcome string
	}{
		{name: "enough traces", traces: baselineMinTransactionTraces, wait: baselineMinWait, outcome: WaitSatisfied},
		{name: "too few, round full", traces: 1, full: true, wait: baselineMinWait, outcome: WaitSatisfied},
		{name: "too few", traces: baselineMinTransactionTraces - 1, wait: baselineMaxWait, outcome: WaitTimedOut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.samples.requests, h.samples.full = probeSamples(tt.traces), tt.full
			h.reply(replyJSON(t, done(70)))
			st := h.runUntil(parkedInRound("wait_observe", 1))
			started := st.ObserveStarted
			h.checkEnded(h.run(), StatusCompleted, EndDone)
			w := h.eventsOf(EventWaitFinished)
			if len(w) == 0 || w[0].Payload["outcome"] != tt.outcome || !w[0].Time.Equal(started.Add(tt.wait)) {
				t.Fatalf("baseline wait finished %+v, want %s after %v", w, tt.outcome, tt.wait)
			}
			if reads := h.samples.reads; len(reads) == 0 || slices.ContainsFunc(reads, func(r int) bool { return r != 1 }) {
				t.Errorf("read rounds %v, want only round 1", reads)
			}
		})
	}
}

// A rule disabled while the run observes adds no spans: observe stops
// waiting for its probe, and measures what it added.
func TestRun_ObserveStopsForDisabledProbe(t *testing.T) {
	h := newHarness(t)
	h.samples.requests = probeSamples(5)
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.runUntil(parkedInRound("wait_observe", 2))
	started := st.ObserveStarted
	h.loop.disable(h.probe())
	st = h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	w := h.eventsOf(EventWaitFinished)
	if last := w[len(w)-1]; last.Payload["outcome"] != WaitSatisfied || !last.Time.Equal(started.Add(observeMin)) {
		t.Errorf("observe wait finished %+v at %v, want satisfied after %v", last.Payload, last.Time, observeMin)
	}
	if m := h.eventsOf(EventChangeMeasured); len(m) != 1 || m[0].Payload["spans"] != 5.0 {
		t.Errorf("change.measured %+v, want the disabled probe's 5 spans", m)
	}
}

// A rule a person disables while the run observes is reported reverted in
// the next round's request, and still counts against the run's budget.
func TestRun_ChangeDisabledMidRun(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	h.runUntil(parkedInRound("wait_observe", 2))
	h.loop.disable(h.probe())
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if c := st.Changes[0]; c.EndedAt.IsZero() {
		t.Fatalf("change %+v, want it ended by the person", c)
	}
	var first, second Request
	for i, r := range []*Request{&first, &second} {
		if err := json.Unmarshal([]byte(h.model.calls()[i]), r); err != nil {
			t.Fatal(err)
		}
	}
	if len(second.AddedProbes) != 1 || second.AddedProbes[0].State != "reverted" {
		t.Errorf("round 2 added probes %+v, want the probe reverted", second.AddedProbes)
	}
	if second.ProbeBudget != first.ProbeBudget-1 {
		t.Errorf("budget %d after %d, want the disabled rule still counted", second.ProbeBudget, first.ProbeBudget)
	}
	if r := h.eventsOf(EventChangeReverted); len(r) != 1 || r[0].Payload["end_reason"] != endedDisabled {
		t.Errorf("change.reverted %+v, want one for the disabled rule", r)
	}
}

// A run that a binary with another graph left is not continued.
func TestRun_GraphVersionChanged(t *testing.T) {
	h := newHarness(t)
	st := h.runUntil(parkedInRound("wait_observe", 1))
	st.Graph = GraphVersion + 1
	if err := runnerAppend(context.Background(), h.svc, h.id, map[string]any{runKey: *st}); err != nil {
		t.Fatal(err)
	}
	h.failed(h.send(plainMessage("resume")))
	st = h.run()
	h.checkEnded(st, StatusFailed, EndInterrupted)
	if !strings.Contains(st.Error, "graph version") || len(h.model.calls()) != 0 {
		t.Fatalf("error %q after %d model calls, want the graph version named and no call", st.Error, len(h.model.calls()))
	}
}

func withoutEvidence() harnessOption {
	return func(h *harness, _ *repo.InterrogationRequest, _ *Deps) {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		h.store.sources = nil
	}
}

// withGateway puts the model behind the gateway wrapper and the run's pause.
func withGateway() harnessOption {
	return func(h *harness, _ *repo.InterrogationRequest, dp *Deps) {
		dp.Model = &Model{LLM: h.model, Pause: h.pause, now: h.clock.Now}
	}
}

func withLimit(seconds int) harnessOption {
	return withRequest(func(r *repo.InterrogationRequest) { r.Budget.TimeLimitSeconds = seconds })
}

// parkedIn is a condition: the run waits in node.
func parkedIn(node string) func(*State) bool {
	return func(st *State) bool { return st.Wait != nil && st.Wait.Node == node }
}

// parkedInRound is parkedIn node during round n.
func parkedInRound(node string, n int) func(*State) bool {
	return func(st *State) bool { return parkedIn(node)(st) && st.Round == n }
}

// probe is the name of the run's rule that probes IntakeService.validate.
func (h *harness) probe() string {
	h.t.Helper()
	st, _ := h.state()
	for _, c := range st.Changes {
		if c.Refused == "" && c.Target == "com.claims.IntakeService.validate" {
			return c.Name
		}
	}
	h.t.Fatal("no rule of the run probes IntakeService.validate")
	return ""
}

// recommend replies with a probe on function of class.
func recommend(class, method string) func(*Reply) {
	return func(r *Reply) {
		r.Recommendations[0].Function = class + "." + method
		r.Recommendations[0].Probe = apschema.Probe{ClassName: class, MethodName: method}
	}
}

func TestRun_SourceGone(t *testing.T) {
	tests := []struct {
		name string
		// goneFrom is the Instrumented call from which the workload is gone:
		// prepare makes the first, each gather one more. Round 1 gathers
		// before and after the baseline wait.
		goneFrom   int
		wantCalls  int
		wantRounds int
	}{
		{name: "at prepare", goneFrom: 1, wantCalls: 0, wantRounds: 0},
		{name: "before the first reading", goneFrom: 2, wantCalls: 0, wantRounds: 1},
		{name: "after the baseline wait", goneFrom: 3, wantCalls: 0, wantRounds: 1},
		{name: "in round 2", goneFrom: 4, wantCalls: 1, wantRounds: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.loop.goneFrom = tt.goneFrom
			h.reply(replyJSON(t, nil))
			st := h.run()
			h.checkEnded(st, StatusFailed, EndSourceGone)
			if len(h.model.calls()) != tt.wantCalls || len(st.Rounds) != tt.wantRounds {
				t.Fatalf("%d model calls, %d rounds; want %d, %d", len(h.model.calls()), len(st.Rounds), tt.wantCalls, tt.wantRounds)
			}
		})
	}
}

func TestRun_NoEvidence(t *testing.T) {
	h := newHarness(t, withoutEvidence())
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndNoEvidence)
	if n := len(h.model.calls()); n != 0 {
		t.Fatalf("model called %d times without evidence", n)
	}
	if !st.EndedAt.Equal(testStart.Add(baselineMinWait)) {
		t.Errorf("ended at %v, want after the baseline wait", st.EndedAt)
	}
	if e := h.eventsOf(EventEvidence); len(e) != 1 || e[0].Payload["transactions"] != 0.0 {
		t.Fatalf("evidence events %+v, want one reading of nothing", e)
	}
}

// A quota error pauses every model call; the run parks
// until the pause ends, or fails at its deadline.
func TestRun_GlobalPauseParks(t *testing.T) {
	quota := &apmodel.HTTPError{StatusCode: 429, Body: "rate limited"}
	tests := []struct {
		name       string
		retryAfter time.Duration
		status     Status
		reason     EndReason
	}{
		{name: "resumes after the pause", retryAfter: 10 * time.Minute, status: StatusCompleted, reason: EndDone},
		{name: "pause outlasts the deadline", retryAfter: 2 * time.Hour, status: StatusFailed, reason: EndModelUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, withGateway())
			err := *quota
			err.RetryAfter = tt.retryAfter
			h.reply(modelReply{err: &err}, replyJSON(t, done(70)))

			for len(h.errs) == 0 {
				h.step()
			}
			failedAt := h.clock.Now()
			if until := h.pause.ModelPausedUntil(failedAt); !until.Equal(failedAt.Add(tt.retryAfter)) {
				t.Fatalf("paused until %v, want %v", until, failedAt.Add(tt.retryAfter))
			}
			var callErr *ModelCallError
			if !errors.As(h.errs[0], &callErr) || !callErr.Paused {
				t.Fatalf("invocation error %v, want a paused model call", h.errs[0])
			}
			st := h.runUntil(parkedIn("wait_model"))
			if want := minTime(failedAt.Add(tt.retryAfter), st.DeadlineAt); !st.Wait.Until.Equal(want) {
				t.Fatalf("parked until %v, want %v", st.Wait.Until, want)
			}
			st = h.run()
			h.checkEnded(st, tt.status, tt.reason)
			if tt.reason == EndModelUnavailable && !strings.Contains(st.Error, "paused until") {
				t.Errorf("error %q, want the pause named", st.Error)
			}
			if w := h.eventsOf(EventWaitStarted); !slices.ContainsFunc(w, func(e Event) bool { return e.Payload["reason"] == string(WaitModelPaused) }) {
				t.Errorf("no model_paused wait in %+v", w)
			}
		})
	}
}

func TestRun_ParseRetry(t *testing.T) {
	bad := map[string]modelReply{
		"prose":  {text: "The intake is slow because of validation."},
		"fenced": {text: "```json\n" + replyJSON(t, nil).text + "\n```"},
	}
	for name, reply := range bad {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reply(reply, reply, reply)
			st := h.run()
			h.checkEnded(st, StatusFailed, EndError)
			// The routing call is counted with the attempts.
			if !strings.HasPrefix(st.Error, "model reply unusable: ") || st.ModelCalls != maxReplyAttempts+1 {
				t.Fatalf("error %q after %d calls, want unusable after %d", st.Error, st.ModelCalls, maxReplyAttempts+1)
			}
			called := h.eventsOf(EventModelCalled)
			for i, e := range called {
				if e.Payload["outcome"] != OutcomeInvalidReply || e.Payload["attempt"] != float64(i+1) {
					t.Errorf("model.called %d: %v", i, e.Payload)
				}
			}
			if len(called) != maxReplyAttempts {
				t.Errorf("%d model.called events, want %d", len(called), maxReplyAttempts)
			}
		})
	}
	t.Run("usable on the last attempt", func(t *testing.T) {
		h := newHarness(t)
		h.reply(bad["prose"], bad["fenced"], replyJSON(t, done(60)))
		st := h.run()
		h.checkEnded(st, StatusCompleted, EndDone)
		if st.ParseFailures != 0 || st.ModelCalls != 4 || len(h.eventsOf(EventModelCalled)) != 3 {
			t.Fatalf("parse failures %d, model calls %d", st.ParseFailures, st.ModelCalls)
		}
	})
}

// A round whose every change is refused ends the run: the model is not
// done, and asking again would be refused again.
func TestRun_AllRefused(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(h *harness)
		reply   func(t *testing.T) modelReply
		refused string
	}{
		{
			name:    "not in the call graph",
			reply:   func(t *testing.T) modelReply { return replyJSON(t, recommend("com.claims.Ledger", "post")) },
			refused: RefusedNotInCallGraph,
		},
		{
			name: "runtime code",
			setup: func(h *harness) {
				h.store.grow(testTrieKey, [2]string{"com.claims.IntakeService.validate", "java.util.HashMap.get"})
			},
			reply:   func(t *testing.T) modelReply { return replyJSON(t, recommend("java.util.HashMap", "get")) },
			refused: RefusedNotApplicationCode,
		},
		{
			name: "already probed by another rule",
			setup: func(h *harness) {
				h.loop.probes = []loop.CustomProbe{{Language: "java", Target: "com.claims.IntakeService.validate", RuleName: "team-probes", Object: "team-probes"}}
			},
			reply:   func(t *testing.T) modelReply { return replyJSON(t, nil) },
			refused: RefusedAlreadyProbed,
		},
		{
			name: "a forbidden argument",
			reply: func(t *testing.T) modelReply {
				r := replyJSON(t, nil)
				r.calls[0].Args["workload_name"] = "billing"
				r.calls[0].Args["otel_distros"] = []any{"java-community"}
				return r
			},
			refused: RefusedArgumentNotAllowed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			if tt.setup != nil {
				tt.setup(h)
			}
			h.reply(tt.reply(t))
			st := h.run()
			h.checkEnded(st, StatusCompleted, EndChangesDenied)
			if n := h.loop.createCount(); n != 0 {
				t.Fatalf("%d rules created, want none", n)
			}
			if len(st.Changes) != 1 || st.Changes[0].Refused != tt.refused || !strings.HasPrefix(st.Changes[0].Name, "refused-0b6f6c1e-") {
				t.Fatalf("changes %+v, want one refused for %s", st.Changes, tt.refused)
			}
			if d := h.eventsOf(EventChangeRefused); len(d) != 1 || d[0].ChangeID != st.Changes[0].Name || d[0].Payload["refused"] != tt.refused {
				t.Fatalf("change.refused %+v", d)
			}
		})
	}
}

// A run that may make no change offers the model no tool, and one whose
// budget is used up before a round makes that round final.
func TestRun_NoToolsOffered(t *testing.T) {
	tests := []struct {
		name   string
		opts   []harnessOption
		setup  func(h *harness)
		reason EndReason
	}{
		{
			name:   "no change allowed",
			opts:   []harnessOption{withRequest(func(r *repo.InterrogationRequest) { r.Changes = repo.InterrogationChanges{} })},
			reason: EndDone,
		},
		{
			name: "budget used",
			opts: []harnessOption{withRequest(func(r *repo.InterrogationRequest) { r.Budget.MaxChanges = 1 })},
			setup: func(h *harness) {
				h.loop.rules = append(h.loop.rules, *rules.New("interrogation-0b6f6c1e-earlier", rules.Change{
					InterrogationID: testRunID, Kind: rules.KindKernelSpans,
					Workload: k8sconsts.PodWorkload{Namespace: testNamespace, Kind: k8sconsts.WorkloadKindDeployment, Name: testWorkload},
				}))
			},
			reason: EndChangeBudget,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, tt.opts...)
			if tt.setup != nil {
				tt.setup(h)
			}
			h.reply(replyJSON(t, nil))
			st := h.run()
			h.checkEnded(st, StatusCompleted, tt.reason)
			if h.model.tools[0] != nil || h.loop.createCount() != 0 || len(h.eventsOf(EventChangeRefused)) != 0 {
				t.Fatalf("tools %v, %d rules created, refused %+v; want no tool and no change", h.model.tools, h.loop.createCount(), h.eventsOf(EventChangeRefused))
			}
		})
	}
}

// A run offers the tools for the kinds it may make, and list_interrogation_changes.
func TestRun_ToolsOfferedPerKind(t *testing.T) {
	h := newHarness(t, withRequest(func(r *repo.InterrogationRequest) {
		r.Changes = repo.InterrogationChanges{KernelSpans: &repo.InterrogationChangeKind{}, HeadersCollection: &repo.InterrogationChangeKind{}}
	}))
	h.reply(modelReply{text: replyJSON(t, nil).text, calls: []*genai.FunctionCall{{Name: toolCreateRule, Args: map[string]any{
		"rule_type": "kernel_traces", "kernel_cpu_delay": true, "reason": "Request time is spent off CPU.",
	}}}}, replyJSON(t, done(70)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if want := []string{toolCreateRule, toolListChanges, toolLoadSkill, "load_skill_resource"}; !slices.Equal(h.model.tools[0], want) {
		t.Fatalf("tools %v, want %v", h.model.tools[0], want)
	}
	c := st.Changes
	if len(c) != 1 || c[0].Kind != rules.KindKernelSpans || c[0].Args["kernel_cpu_delay"] != true || c[0].Refused != "" {
		t.Fatalf("changes %+v, want the kernel spans rule", c)
	}
	r, ok := h.loop.get(c[0].Name)
	if !ok || r.Spec.KernelTraces == nil || r.Spec.KernelTraces.CPUDelay == nil || rules.KindOf(&r) != rules.KindKernelSpans {
		t.Fatalf("rule %+v, want kernel CPU delay spans", r.Spec)
	}
	if want := "interrogation 0b6f6c1e round 1: kernel_spans "; !strings.HasPrefix(r.Spec.RuleName, want) {
		t.Errorf("rule name %q, want it to start with %q", r.Spec.RuleName, want)
	}
}

// A round after a change other than a probe has no span of its own to wait
// for: observe waits, as round 1 does, until each scoped transaction has
// enough traces of the round, up to observeTimeout.
func TestRun_ObserveWaitsForTrafficAfterOtherKinds(t *testing.T) {
	tests := []struct {
		name    string
		traces  int
		wait    time.Duration
		outcome string
	}{
		{name: "enough traces", traces: baselineMinTransactionTraces, wait: observeMin, outcome: WaitSatisfied},
		{name: "too few", traces: baselineMinTransactionTraces - 1, wait: observeTimeout, outcome: WaitTimedOut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, withRequest(func(r *repo.InterrogationRequest) {
				r.Changes = repo.InterrogationChanges{KernelSpans: &repo.InterrogationChangeKind{}}
			}))
			h.samples.byRound = map[int]map[int64][]SampledRequest{2: probeSamples(tt.traces)}
			h.reply(modelReply{text: replyJSON(t, nil).text, calls: []*genai.FunctionCall{{Name: toolCreateRule, Args: map[string]any{
				"rule_type": "kernel_traces", "kernel_cpu_delay": true, "reason": "Request time is spent off CPU.",
			}}}}, replyJSON(t, done(70)))
			st := h.runUntil(parkedInRound("wait_observe", 2))
			started := st.ObserveStarted
			st = h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			w := h.eventsOf(EventWaitFinished)
			last := w[len(w)-1]
			if last.Payload["reason"] != string(WaitObserve) || last.Payload["outcome"] != tt.outcome || !last.Time.Equal(started.Add(tt.wait)) {
				t.Errorf("observe wait finished %+v at %v, want %s after %v", last.Payload, last.Time, tt.outcome, tt.wait)
			}
			if st.Changes[0].Measured != nil {
				t.Errorf("measured %+v, want kernel spans left unmeasured", st.Changes[0].Measured)
			}
		})
	}
}

// A reply that says done in a round whose tools created a rule still goes
// on to apply and observe it, and a next round reads what it measured.
func TestRun_DoneAfterChangesObserves(t *testing.T) {
	h := newHarness(t)
	first := replyJSON(t, done(80))
	first.calls = []*genai.FunctionCall{probeCall("com.claims.IntakeService", "validate")}
	h.reply(first, replyJSON(t, done(90)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if len(st.Rounds) != 2 || len(st.Changes) != 1 {
		t.Fatalf("%d rounds, %d changes; want 2 and 1", len(st.Rounds), len(st.Changes))
	}
	if m := h.eventsOf(EventChangeMeasured); len(m) != 1 || m[0].ChangeID != st.Changes[0].Name || st.Changes[0].Measured == nil {
		t.Errorf("change.measured %+v, measured %+v; want the rule measured", m, st.Changes[0].Measured)
	}
	var second Request
	if err := json.Unmarshal([]byte(h.model.calls()[1]), &second); err != nil {
		t.Fatal(err)
	}
	if a := second.AddedProbes; second.Round != 2 || len(a) != 1 || a[0].State != "applied" || a[0].Measured == nil {
		t.Errorf("round %d added probes %+v, want round 2 with the applied, measured probe", second.Round, a)
	}
}

// A change tool that fails, here on a transient create error, fails the
// invocation instead of handing the model the error, and the supervisor's
// retry goes on from the cluster's rules: with the tools again when the
// round created none, else with only the reply.
func TestRun_ToolErrorFailsTheStep(t *testing.T) {
	tests := []struct {
		name string
		// calls is how many probes the first turn adds; its last create fails.
		calls     int
		retryTool bool
	}{
		{name: "nothing created", calls: 1, retryTool: true},
		{name: "a rule created", calls: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			transient := errors.New("etcdserver: request timed out")
			var once sync.Once
			h.loop.onCreate = func(context.Context, *odigosv1.InstrumentationRule) error {
				if h.loop.createCount() < tt.calls {
					return nil
				}
				var err error
				once.Do(func() { err = transient })
				return err
			}
			first := replyJSON(t, done(80))
			first.calls = []*genai.FunctionCall{probeCall("com.claims.IntakeService", "validate"), probeCall("com.claims.PolicyRepository", "find")}[:tt.calls]
			retry := replyJSON(t, done(80))
			if tt.retryTool {
				retry.calls = first.calls[:1]
			}
			h.reply(first, retry, replyJSON(t, done(90)))
			st := h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			if len(h.errs) != 1 || !errors.Is(h.errs[0], transient) {
				t.Fatalf("invocation errors %v, want the create error once", h.errs)
			}
			if got := len(h.model.tools[1]) > 0; got != tt.retryTool {
				t.Errorf("the retry declared %v", h.model.tools[1])
			}
			// The created rule is measured in round 2 rather than the run
			// ending done in round 1.
			created := st.createdIn(1)
			if len(st.Rounds) != 2 || len(created) != 1 || created[0].Measured == nil {
				t.Fatalf("%d rounds, round 1 created %+v; want 2 rounds and one measured rule", len(st.Rounds), created)
			}
		})
	}
}

// Once the model has made its calls, the call that answers their results is
// sent with no tools: it can only be the reply.
func TestRun_NoToolsAfterCalls(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
	if len(h.model.tools[0]) == 0 {
		t.Fatal("the first call of the round declared no tools")
	}
	if got := h.model.followUpTools; len(got) != 1 || got[0] != 0 {
		t.Fatalf("tools on the calls after tool results %v, want one call with none", got)
	}
}

// A reply that is rejected is retried with why in the request. A retry in a
// round that created changes has no tools and sees them in addedProbes; one
// in a round that created none keeps its tools.
func TestRun_RetryAfterInvalidReply(t *testing.T) {
	tests := []struct {
		name  string
		calls bool
	}{
		{name: "after changes", calls: true},
		{name: "without changes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			bad := modelReply{text: `{"summary":"no version"}`}
			if tt.calls {
				bad.calls = []*genai.FunctionCall{probeCall("com.claims.IntakeService", "validate")}
			}
			// A round that created a rule goes on to a round 2 that measures it.
			h.reply(bad, replyJSON(t, done(70)), replyJSON(t, done(80)))
			st := h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			if n := h.loop.createCount(); tt.calls && n != 1 || !tt.calls && n != 0 {
				t.Fatalf("%d rules created", n)
			}
			if got := len(h.model.tools[1]); tt.calls && got != 0 || !tt.calls && got == 0 {
				t.Errorf("the retry declared %v", h.model.tools[1])
			}
			var first, retry Request
			if err := json.Unmarshal([]byte(h.model.calls()[0]), &first); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(h.model.calls()[1]), &retry); err != nil {
				t.Fatal(err)
			}
			if first.PreviousReplyError != "" || !strings.Contains(retry.PreviousReplyError, "schemaVersion") {
				t.Errorf("previousReplyError %q then %q, want why the reply was rejected on the retry", first.PreviousReplyError, retry.PreviousReplyError)
			}
			if tt.calls && (len(retry.AddedProbes) != 1 || retry.AddedProbes[0].Target != "com.claims.IntakeService.validate" || retry.AddedProbes[0].Round != 1) {
				t.Errorf("the retry's addedProbes %+v, want the probe of this round", retry.AddedProbes)
			}
			if st.ReplyError != "" {
				t.Errorf("reply error %q kept after a reply was used", st.ReplyError)
			}
		})
	}
}

// A model that is not done but asks only for a probe the run already added
// ends the run: the repeat is refused, not created again.
func TestRun_RepeatedProbeRefused(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, nil), replyJSON(t, nil))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndChangesDenied)
	if n := h.loop.createCount(); n != 1 {
		t.Fatalf("%d rules created, want one", n)
	}
	if len(st.Changes) != 2 || st.Changes[0].AppliedAt.IsZero() || st.Changes[1].Refused != RefusedAlreadyCreated {
		t.Fatalf("changes %+v, want the applied probe and the repeat refused", st.Changes)
	}
	if r := st.Rounds[1]; r.Reply == nil || r.Reply.Done {
		t.Fatalf("round 2 %+v, want a reply that is not done", r)
	}
	d := h.eventsOf(EventChangeRefused)
	if len(d) != 1 || d[0].Round != 2 || d[0].Payload["refused"] != RefusedAlreadyCreated || d[0].Payload["detail"] != st.Changes[0].Name {
		t.Fatalf("change.refused %+v, want the repeat in round 2", d)
	}
}

// Two calls of one reply share the budget: the second past it is refused.
func TestRun_BudgetCountsEveryCall(t *testing.T) {
	h := newHarness(t, withRequest(func(r *repo.InterrogationRequest) { r.Budget.MaxChanges = 1 }))
	reply := replyJSON(t, nil)
	reply.calls = append(reply.calls, probeCall("com.claims.PolicyRepository", "find"))
	h.reply(reply, replyJSON(t, nil))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndChangeBudget)
	if n := h.loop.createCount(); n != 1 {
		t.Fatalf("%d rules created, want one", n)
	}
	// The calls run at once: either may be the one past the budget.
	refused := slices.IndexFunc(st.Changes, func(c Change) bool { return c.Refused == RefusedBudgetUsed })
	if len(st.Changes) != 2 || refused < 0 || st.Changes[1-refused].Refused != "" {
		t.Fatalf("changes %+v, want one created and one refused for the budget", st.Changes)
	}
}

func TestRun_ChangeNotInEffect(t *testing.T) {
	tests := []struct {
		name string
		// whileWait acts once the run waits for the rule.
		whileWait func(h *harness)
		failed    bool
		ended     string
	}{
		{name: "not in time", failed: true},
		{name: "disabled", whileWait: func(h *harness) { h.loop.disable(h.probe()) }, ended: endedDisabled},
		{name: "deleted", whileWait: func(h *harness) { h.loop.remove(h.probe()) }, ended: endedDeleted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.loop.placeAfter = 0
			h.reply(replyJSON(t, nil), replyJSON(t, done(60)))
			if tt.whileWait != nil {
				h.runUntil(parkedIn("wait_apply"))
				tt.whileWait(h)
			}
			st := h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			c := st.Changes[0]
			if c.AppliedAt.IsZero() != true || !c.GivenUpAt.IsZero() != tt.failed || !c.EndedAt.IsZero() != (tt.ended != "") {
				t.Fatalf("change %+v, want given up %v, ended %v", c, tt.failed, tt.ended != "")
			}
			if f := h.eventsOf(EventChangeFailed); tt.failed != (len(f) == 1) || tt.failed && f[0].Payload["reason"] != notAppliedInTime {
				t.Errorf("change.failed %+v", f)
			}
			if r := h.eventsOf(EventChangeReverted); tt.ended != "" && (len(r) != 1 || r[0].Payload["end_reason"] != tt.ended) {
				t.Errorf("change.reverted %+v, want one for %s", r, tt.ended)
			}
			if r := st.Rounds[0]; r.Outcome != RoundNoChangeApplied || len(st.Rounds) != 2 {
				t.Errorf("round 1 %s, %d rounds; want the next round after no change applied", r.Outcome, len(st.Rounds))
			}
		})
	}
}

func TestStop_Workflow(t *testing.T) {
	stopAt := testStart.Add(2 * time.Minute)
	tests := []struct {
		name  string
		drive func(t *testing.T, h *harness) *State
		// settles is how the run's rules were settled, each attempt.
		settles []string
		// settled is how the probe's rule ended up, "" for no rule.
		settled string
	}{
		{
			name: "parked, disable",
			drive: func(t *testing.T, h *harness) *State {
				h.runUntil(parkedInRound("wait_observe", 2))
				h.ctl.Stop = &Stop{Changes: ChangesDisable, Actor: "bob", At: stopAt}
				h.failed(h.deliver())
				st, open := h.state()
				if open {
					t.Fatal("run still open after the stop was delivered at its wait")
				}
				if w := h.eventsOf(EventWaitFinished); w[len(w)-1].Payload["outcome"] != WaitStopped {
					t.Errorf("last wait.finished %v, want stopped", w[len(w)-1].Payload)
				}
				return st
			},
			settles: []string{testRunID + ":disable"}, settled: rules.Disable,
		},
		{
			name: "parked, by a plain message",
			drive: func(t *testing.T, h *harness) *State {
				h.runUntil(parkedInRound("wait_observe", 2))
				h.ctl.Stop = &Stop{Changes: ChangesDisable, Actor: "bob", At: stopAt}
				h.failed(h.send(plainMessage("resume")))
				st, open := h.state()
				if open {
					t.Fatal("run still open after the stop reached it")
				}
				if w := h.eventsOf(EventWaitFinished); w[len(w)-1].Payload["reason"] != string(WaitObserve) || w[len(w)-1].Payload["outcome"] != WaitStopped {
					t.Errorf("last wait.finished %v, want the observe wait stopped", w[len(w)-1].Payload)
				}
				for _, n := range st.Rounds[1].Nodes {
					if n.Name == "wait_observe" && n.State != NodeDone {
						t.Errorf("wait_observe %s, want done", n.State)
					}
				}
				return st
			},
			settles: []string{testRunID + ":disable"}, settled: rules.Disable,
		},
		{
			name: "mid-step, at entry",
			drive: func(t *testing.T, h *harness) *State {
				h.model.onCall = func(n int) {
					if n == 0 {
						h.ctl.Stop = &Stop{Changes: ChangesKeep, Actor: "bob", At: stopAt}
						h.cancel()
					}
				}
				st := h.run()
				if len(h.errs) != 1 || !errors.Is(h.errs[0], context.Canceled) {
					t.Fatalf("errors %v, want the cancelled step", h.errs)
				}
				return st
			},
			settles: []string{testRunID + ":keep"},
		},
		{
			name: "twice, conclude repeated",
			drive: func(t *testing.T, h *harness) *State {
				h.runUntil(parkedInRound("wait_observe", 2))
				h.ctl.Stop = &Stop{Changes: ChangesDisable, Actor: "bob", At: stopAt}
				// The rules are settled and then the step fails: the next
				// invocation gets the same stop and repeats conclude.
				h.loop.settleErr = errors.New("connection reset")
				return h.run()
			},
			settles: []string{testRunID + ":disable", testRunID + ":disable"}, settled: rules.Disable,
		},
		{
			name: "keep, then a disable after the end",
			drive: func(t *testing.T, h *harness) *State {
				h.runUntil(parkedInRound("wait_observe", 2))
				h.ctl.Stop = &Stop{Changes: ChangesKeep, Actor: "bob", At: stopAt}
				st := h.run()
				// A message reaching the closed run changes nothing.
				n := len(h.events())
				h.ctl.Stop = &Stop{Changes: ChangesDisable, Actor: "carol", At: stopAt.Add(time.Minute)}
				if err := h.send(plainMessage("resume")); err != nil {
					t.Fatal(err)
				}
				after, open := h.state()
				if open || len(h.events()) != n || after.Stop.Changes != ChangesKeep || after.Status != StatusStopped {
					t.Fatalf("closed run changed: open %v, %d events (was %d), stop %+v", open, len(h.events()), n, after.Stop)
				}
				return st
			},
			settles: []string{testRunID + ":keep"}, settled: rules.Keep,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.reply(replyJSON(t, nil), replyJSON(t, done(60)))
			st := tt.drive(t, h)
			h.checkEnded(st, StatusStopped, EndStoppedByUser)
			if n := len(h.eventsOf(EventStopRequested)); n != 1 {
				t.Errorf("%d stop_requested events, want 1", n)
			}
			if !slices.Equal(h.loop.settles, tt.settles) {
				t.Errorf("settled %v, want %v", h.loop.settles, tt.settles)
			}
			if tt.settled == "" {
				if len(st.Changes) != 0 {
					t.Fatalf("changes %+v, want none", st.Changes)
				}
				return
			}
			r, _ := h.loop.get(st.Changes[0].Name)
			if rules.Settled(&r) != tt.settled || r.Spec.Disabled != (tt.settled == rules.Disable) {
				t.Fatalf("rule settled %q, disabled %v; want %q", rules.Settled(&r), r.Spec.Disabled, tt.settled)
			}
			// The run's own settle is not a person disabling the rule, also
			// when conclude ran again after it.
			if c := st.Changes[0]; !c.EndedAt.IsZero() {
				t.Errorf("change %+v ended", c)
			}
			if ev := h.eventsOf(EventChangeReverted); len(ev) != 0 {
				t.Errorf("change.reverted %+v, want none", ev)
			}
		})
	}
}

// A stop that cancels the second create of a round leaves the first rule:
// conclude finds it in the cluster, records it and settles it as the stop
// asks.
func TestStop_DuringCreate(t *testing.T) {
	for _, changes := range []string{ChangesKeep, ChangesDisable} {
		t.Run(changes, func(t *testing.T) {
			h := newHarness(t)
			// The model's calls run at once: the second is the one on
			// PolicyRepository.find.
			h.loop.onCreate = func(ctx context.Context, r *odigosv1.InstrumentationRule) error {
				if !slices.Contains(rules.JavaTargets(r), "com.claims.PolicyRepository.find") {
					return nil
				}
				h.cancel()
				<-ctx.Done()
				return ctx.Err()
			}
			reply := replyJSON(t, nil)
			reply.calls = append(reply.calls, probeCall("com.claims.PolicyRepository", "find"))
			h.reply(reply)
			for len(h.errs) == 0 {
				if h.step() {
					t.Fatal("run ended before the create was cancelled")
				}
			}
			h.ctl.Stop = &Stop{Changes: changes, Actor: "bob", At: h.clock.Now()}
			st := h.run()
			h.checkEnded(st, StatusStopped, EndStoppedByUser)
			if len(st.Changes) != 1 || st.Changes[0].Target != "com.claims.IntakeService.validate" {
				t.Fatalf("changes %+v, want the rule created before the stop", st.Changes)
			}
			r, _ := h.loop.get(st.Changes[0].Name)
			if rules.Settled(&r) != changes || r.Spec.Disabled != (changes == ChangesDisable) {
				t.Fatalf("rule settled %q, disabled %v; want %q", rules.Settled(&r), r.Spec.Disabled, changes)
			}
			if n := len(h.eventsOf(EventChangeCreated)); n != 1 {
				t.Fatalf("%d change.created events, want 1", n)
			}
		})
	}
}

// An extension delivered twice moves the deadline once, and a wait the old
// deadline cut short parks again until its own end.
func TestExtend_Idempotent(t *testing.T) {
	// The observe wait starts 60 s in and would end 80 s in.
	h := newHarness(t, withLimit(70))
	h.reply(replyJSON(t, nil), replyJSON(t, done(60)))
	st := h.runUntil(parkedInRound("wait_observe", 2))
	if !st.Wait.Until.Equal(st.DeadlineAt) {
		t.Fatalf("parked until %v, want the deadline %v", st.Wait.Until, st.DeadlineAt)
	}
	first, since := st.Wait.InterruptID, st.Wait.Since
	h.ctl.ExtendedSeconds = 600
	h.clock.Advance(10 * time.Second)
	for range 2 {
		h.failed(h.deliver())
	}
	st, _ = h.state()
	if want := testStart.Add(670 * time.Second); !st.DeadlineAt.Equal(want) {
		t.Fatalf("deadline %v, want %v", st.DeadlineAt, want)
	}
	if st.Wait == nil || st.Wait.InterruptID == first || !st.Wait.Until.Equal(st.WakeAt) || !st.Wait.Since.Equal(since) {
		t.Fatalf("wait %+v, want parked again since %v until the window ends (%v)", st.Wait, since, st.WakeAt)
	}
	ext := h.eventsOf(EventExtended)
	if len(ext) != 1 || ext[0].Payload["seconds"] != 600.0 {
		t.Fatalf("extended events %+v, want one of 600 s", ext)
	}
	st = h.run()
	h.checkEnded(st, StatusCompleted, EndDone)
}

// An extension recorded while a model call runs past the old deadline reaches
// the run before it counts a probe late or ends on the time limit.
func TestExtend_DuringModelCall(t *testing.T) {
	tests := []struct {
		name string
		// reply is the reply to the call the extension lands in.
		reply func(t *testing.T) modelReply
	}{
		{name: "confirm", reply: func(t *testing.T) modelReply { return replyJSON(t, recommend("com.claims.PolicyRepository", "find")) }},
		{name: "gate", reply: func(*testing.T) modelReply { return modelReply{text: "not json"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, withLimit(300))
			h.reply(replyJSON(t, nil), tt.reply(t), replyJSON(t, done(60)))
			st := h.runUntil(parkedInRound("wait_observe", 2))
			deadline := st.DeadlineAt
			h.model.onCall = func(n int) {
				if n == 1 {
					h.ctl.ExtendedSeconds = 1800
				}
			}
			h.clock.Set(deadline.Add(-10 * time.Second))
			st = h.run()
			h.checkEnded(st, StatusCompleted, EndDone)
			if want := deadline.Add(1800 * time.Second); !st.DeadlineAt.Equal(want) {
				t.Fatalf("deadline %v, want %v", st.DeadlineAt, want)
			}
			if n := len(h.eventsOf(EventExtended)); n != 1 {
				t.Fatalf("%d extended events, want 1", n)
			}
			for _, c := range st.Changes {
				if !c.GivenUpAt.IsZero() {
					t.Fatalf("change %s given up", c.Name)
				}
			}
		})
	}
}

func TestRun_TimeLimitWhileParked(t *testing.T) {
	tests := []struct {
		name  string
		limit int
		round int
		calls int
	}{
		{name: "baseline", limit: 20, round: 1, calls: 0},
		{name: "observe", limit: 70, round: 2, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, withLimit(tt.limit))
			h.reply(replyJSON(t, nil))
			st := h.runUntil(parkedInRound("wait_observe", tt.round))
			if !st.Wait.Until.Equal(st.DeadlineAt) {
				t.Fatalf("parked in round %d until %v, want the deadline %v", tt.round, st.Wait.Until, st.DeadlineAt)
			}
			st = h.run()
			h.checkEnded(st, StatusCompleted, EndTimeLimit)
			if !st.EndedAt.Equal(st.DeadlineAt) || len(h.model.calls()) != tt.calls {
				t.Fatalf("ended %v (deadline %v) after %d calls, want at the deadline after %d", st.EndedAt, st.DeadlineAt, len(h.model.calls()), tt.calls)
			}
		})
	}
}

// An apply that ends at the deadline opens no round: the run ends in the
// round that proposed the probe.
func TestRun_TimeLimitAtApply(t *testing.T) {
	h := newHarness(t, withLimit(60))
	h.reply(replyJSON(t, nil))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndTimeLimit)
	if len(st.Rounds) != 1 || st.Rounds[0].Outcome != RoundEnded || !st.EndedAt.Equal(st.DeadlineAt) {
		t.Fatalf("rounds %+v, ended %v; want round 1 ended at the deadline %v", st.Rounds, st.EndedAt, st.DeadlineAt)
	}
}

func TestRun_Limits(t *testing.T) {
	invalid := modelReply{text: "not json"}
	tests := []struct {
		name    string
		opts    []harnessOption
		replies func(t *testing.T) []modelReply
		reason  EndReason
		calls   int
		creates int
		// final is what each call's request says of the round.
		final []bool
	}{
		{
			name:    "one round",
			opts:    []harnessOption{withRequest(func(r *repo.InterrogationRequest) { r.Budget.MaxRounds = 1 })},
			replies: func(t *testing.T) []modelReply { return []modelReply{replyJSON(t, nil)} },
			reason:  EndMaxRounds, calls: 1, final: []bool{true},
		},
		{
			name: "max rounds",
			opts: []harnessOption{withRequest(func(r *repo.InterrogationRequest) { r.Budget.MaxRounds = 2 })},
			replies: func(t *testing.T) []modelReply {
				return []modelReply{replyJSON(t, nil), replyJSON(t, recommend("com.claims.PolicyRepository", "find"))}
			},
			reason: EndMaxRounds, calls: 2, creates: 1, final: []bool{false, true},
		},
		{
			name: "change budget",
			opts: []harnessOption{withRequest(func(r *repo.InterrogationRequest) { r.Budget.MaxChanges = 1 })},
			replies: func(t *testing.T) []modelReply {
				return []modelReply{replyJSON(t, nil), replyJSON(t, recommend("com.claims.PolicyRepository", "find"))}
			},
			reason: EndChangeBudget, calls: 2, creates: 1, final: []bool{false, true},
		},
		{
			name: "model calls, final round",
			// The routing call is one of the two.
			opts:    []harnessOption{withMaxModelCalls(2)},
			replies: func(t *testing.T) []modelReply { return []modelReply{replyJSON(t, nil)} },
			reason:  EndMaxModelCalls, calls: 1, final: []bool{true},
		},
		{
			name: "model calls, at the gate",
			// The routing call is one of the three.
			opts:    []harnessOption{withMaxModelCalls(3)},
			replies: func(*testing.T) []modelReply { return []modelReply{invalid, invalid} },
			// The retry is the run's last call.
			reason: EndMaxModelCalls, calls: 2, final: []bool{false, true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, tt.opts...)
			h.reply(tt.replies(t)...)
			st := h.run()
			h.checkEnded(st, StatusCompleted, tt.reason)
			calls := h.model.calls()
			if len(calls) != tt.calls || h.loop.createCount() != tt.creates {
				t.Fatalf("%d model calls and %d rules created, want %d and %d", len(calls), h.loop.createCount(), tt.calls, tt.creates)
			}
			for i, raw := range calls {
				var req Request
				if err := json.Unmarshal([]byte(raw), &req); err != nil {
					t.Fatal(err)
				}
				if req.Final != tt.final[i] {
					t.Errorf("call %d (round %d): final %v, want %v", i, req.Round, req.Final, tt.final[i])
				}
				// A final round offers no tool to make a change with.
				if req.Final != (h.model.tools[i] == nil) {
					t.Errorf("call %d (round %d): tools %v in a round final %v", i, req.Round, h.model.tools[i], req.Final)
				}
			}
			if r := h.eventsOf(EventChangeRefused); len(r) != 0 {
				t.Errorf("change.refused %+v, want none", r)
			}
		})
	}
}

func TestRun_ModelCallsCountedBeforeSend(t *testing.T) {
	h := newHarness(t)
	h.reply(replyJSON(t, nil), replyJSON(t, done(60)))
	var counted []int
	h.model.onCall = func(int) {
		st, _ := h.state()
		counted = append(counted, st.ModelCalls)
	}
	h.run()
	// The routing call came first, and round 1 called the model again after
	// its tool call.
	if !slices.Equal(counted, []int{2, 4}) {
		t.Fatalf("model_calls stored when each call was sent: %v, want [2 4]", counted)
	}
}

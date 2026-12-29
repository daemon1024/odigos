package interrogation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"

	"github.com/odigos-io/odigos/insights/internal/interrogation/loop"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	apstore "github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// changerTest is a changer on fakes, and a run in round 1 that may make
// every kind of change, with the call graph of transaction 8841 in scope.
type changerTest struct {
	c    *changer
	loop *fakeLoop
	st   *State
	ctl  Control
}

func newChangerTest(t *testing.T) *changerTest {
	t.Helper()
	clock := &testClock{t: testStart}
	store := newFakeStore()
	store.add(testNamespace, testKind, testWorkload, "app", apstore.Transaction{ID: "8841"},
		append(testEdges, [2]string{"com.claims.IntakeService.validate", "java.util.HashMap.get"})...)
	ct := &changerTest{loop: &fakeLoop{clock: clock, reads: map[string]int{}}}
	ct.c = &changer{loop: ct.loop, store: store, control: func(context.Context, string) (Control, error) { return ct.ctl, nil }}
	st := newScript().st
	st.Round, st.StartedAt, st.Status = 1, testStart, StatusRunning
	st.Request.Source.K8s = &repo.InterrogationK8sSource{Namespace: testNamespace, Kind: testKind, Name: testWorkload}
	st.Request.Changes = repo.InterrogationChanges{
		CustomInstrumentation: &repo.InterrogationChangeKind{}, KernelSpans: &repo.InterrogationChangeKind{},
		PayloadCollection: &repo.InterrogationChangeKind{}, HeadersCollection: &repo.InterrogationChangeKind{},
		CodeAttributes: &repo.InterrogationChangeKind{}, TraceVerbosity: &repo.InterrogationChangeKind{},
	}
	st.Transactions = []TransactionSummary{{ID: "8841", Container: "app"}}
	ct.st = st
	return ct
}

func probeArgs(class, method string) map[string]any {
	return map[string]any{"language": "java", "class_name": class, "method_name": method, "reason": "it is on the slow path"}
}

func (ct *changerTest) make(t *testing.T, kind rules.Kind, args map[string]any, name string) Change {
	t.Helper()
	c, err := ct.c.make(context.Background(), ct.st, kind, args, name, "refused-"+name, testStart.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestChanger_Refusals(t *testing.T) {
	validate := func() map[string]any { return probeArgs("com.claims.IntakeService", "validate") }
	with := func(args map[string]any, k string, v any) map[string]any { args[k] = v; return args }
	kernel := func() map[string]any { return map[string]any{"rule_type": "kernel_traces", "kernel_cpu_delay": true} }
	tests := []struct {
		name   string
		setup  func(ct *changerTest)
		kind   rules.Kind
		args   map[string]any
		reason string
	}{
		{name: "kind not allowed", setup: func(ct *changerTest) { ct.st.Request.Changes.KernelSpans = nil }, kind: rules.KindKernelSpans, args: kernel(), reason: RefusedKindNotAllowed},
		{name: "stopped", setup: func(ct *changerTest) { ct.ctl.Stop = &Stop{Changes: ChangesKeep} }, args: validate(), reason: RefusedRunNotOpen},
		{name: "past the deadline", setup: func(ct *changerTest) { ct.st.Request.Budget.TimeLimitSeconds = 30 }, args: validate(), reason: RefusedRunNotOpen},
		{name: "ended", setup: func(ct *changerTest) { ct.st.Status = StatusCompleted }, args: validate(), reason: RefusedRunNotOpen},
		{name: "final round", setup: func(ct *changerTest) { ct.st.Final = true }, args: validate(), reason: RefusedFinalRound},
		{name: "not a workload", setup: func(ct *changerTest) { ct.st.Request.Source.K8s.Name = "" }, args: validate(), reason: RefusedNotAWorkload},
		{name: "otel_distros", kind: rules.KindKernelSpans, args: with(kernel(), "otel_distros", []any{"java-community"}), reason: RefusedArgumentNotAllowed},
		{name: "trace_disabled", kind: rules.KindKernelSpans, args: with(kernel(), "trace_disabled", true), reason: RefusedArgumentNotAllowed},
		{name: "ebpf_log_capture_enabled", kind: rules.KindKernelSpans, args: with(kernel(), "ebpf_log_capture_enabled", true), reason: RefusedArgumentNotAllowed},
		{name: "kernel_record_command_args", kind: rules.KindKernelSpans, args: with(kernel(), "kernel_record_command_args", true), reason: RefusedArgumentNotAllowed},
		{name: "trace_verbosity_disabled_libraries", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_disabled_libraries": []any{map[string]any{"language": "java", "library_name": "jdbc"}},
		}, reason: RefusedArgumentNotAllowed},
		{name: "python captures", args: with(validate(), "captures", []any{"arg0"}), reason: RefusedArgumentNotAllowed},
		{name: "headers under another kind", kind: rules.KindKernelSpans, args: with(kernel(), "header_keys", []any{"Authorization"}), reason: RefusedArgumentNotAllowed},
		{name: "payload under another kind", kind: rules.KindHeadersCollection, args: map[string]any{
			"rule_type": "headers", "header_keys": []any{"X-Tenant"}, "http_request": true,
		}, reason: RefusedArgumentNotAllowed},
		{name: "payload length zero", kind: rules.KindPayloadCollection, args: map[string]any{
			"rule_type": "payload", "http_request": true, "max_payload_length": float64(0),
		}, reason: RefusedInvalidArguments},
		{name: "payload length past the agents' most", kind: rules.KindPayloadCollection, args: map[string]any{
			"rule_type": "payload", "http_request": true, "max_payload_length": float64(maxPayloadLength + 1),
		}, reason: RefusedInvalidArguments},
		{name: "payload length not whole", kind: rules.KindPayloadCollection, args: map[string]any{
			"rule_type": "payload", "http_request": true, "max_payload_length": 10.5,
		}, reason: RefusedInvalidArguments},
		{name: "too many header keys", kind: rules.KindHeadersCollection, args: map[string]any{
			"rule_type": "headers", "header_keys": headerKeys(maxHeaderKeys + 1),
		}, reason: RefusedInvalidArguments},
		{name: "trace verbosity enabling nothing", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_enabled_libraries": []any{},
		}, reason: RefusedInvalidArguments},
		{name: "trace verbosity dns false alone", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_dns": false,
		}, reason: RefusedInvalidArguments},
		{name: "trace verbosity tls not a bool", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_dns": true, "trace_verbosity_tls": "no",
		}, reason: RefusedInvalidArguments},
		{name: "trace verbosity language not lowercase", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_enabled_libraries": []any{map[string]any{"Language": "Java", "libraryName": "github.com/odigos-io/ebpf-java-instrumentation/java/net/dns"}},
		}, reason: RefusedInvalidArguments},
		{name: "trace verbosity java short name", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_dns": true,
			"trace_verbosity_enabled_libraries": []any{map[string]any{"Language": "java", "libraryName": "net"}},
		}, reason: RefusedInvalidArguments},
		{name: "trace verbosity library without a name", kind: rules.KindTraceVerbosity, args: map[string]any{
			"rule_type": "trace_verbosity", "trace_verbosity_enabled_libraries": []any{map[string]any{"Language": "javascript", "library_name": "fs"}},
		}, reason: RefusedInvalidArguments},
		{name: "not java", args: with(validate(), "language", "go"), reason: RefusedUnsupportedLanguage},
		{name: "no method", args: with(validate(), "method_name", ""), reason: RefusedInvalidArguments},
		{name: "not instrumented", setup: func(ct *changerTest) { ct.loop.goneFrom, ct.loop.instrumented = 1, 1 }, args: validate(), reason: RefusedNotInstrumented},
		{name: "not in the call graph", args: probeArgs("com.claims.Ledger", "post"), reason: RefusedNotInCallGraph},
		{name: "runtime code", args: probeArgs("java.util.HashMap", "get"), reason: RefusedNotApplicationCode},
		{name: "probed by another rule", setup: func(ct *changerTest) {
			ct.loop.probes = []loop.CustomProbe{{Language: "java", Target: "com.claims.IntakeService.validate", RuleName: "team", Object: "team"}}
		}, args: validate(), reason: RefusedAlreadyProbed},
		{name: "created by the run", setup: func(ct *changerTest) {
			ct.st.Changes = []Change{{Name: "earlier", Kind: rules.KindCustomInstrumentation, Target: "com.claims.IntakeService.validate"}}
		}, args: validate(), reason: RefusedAlreadyCreated},
		{name: "budget used by the cluster's rules", setup: func(ct *changerTest) {
			ct.st.Request.Budget.MaxChanges = 1
			ct.loop.rules = append(ct.loop.rules, *rules.New("interrogation-0b6f6c1e-other", rules.Change{InterrogationID: testRunID, Kind: rules.KindKernelSpans}))
		}, args: validate(), reason: RefusedBudgetUsed},
		{name: "budget used by the state's rules", setup: func(ct *changerTest) {
			ct.st.Request.Budget.MaxChanges = 1
			ct.st.Changes = []Change{{Name: "deleted-since", Kind: rules.KindKernelSpans}}
		}, args: validate(), reason: RefusedBudgetUsed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct := newChangerTest(t)
			if tt.setup != nil {
				tt.setup(ct)
			}
			kind := tt.kind
			if kind == "" {
				kind = rules.KindCustomInstrumentation
			}
			c := ct.make(t, kind, tt.args, "rule")
			if c.Refused != tt.reason || c.Name != "refused-rule" {
				t.Fatalf("change %+v, want refused for %s", c, tt.reason)
			}
			if n := ct.loop.createCount(); n != 0 {
				t.Fatalf("%d rules created", n)
			}
		})
	}
}

func headerKeys(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = fmt.Sprintf("X-Key-%d", i)
	}
	return out
}

// An argument of another kind is refused with how to ask for it: one call
// makes one rule of one kind.
func TestChanger_ArgumentOfAnotherKind(t *testing.T) {
	args := func() map[string]any {
		return map[string]any{"rule_type": "kernel_traces", "kernel_network": true, "trace_verbosity_tls": true,
			"reason": "it shows where the time goes", "workload_name": "billing"}
	}
	ct := newChangerTest(t)
	c, err := ct.c.make(context.Background(), ct.st, rules.KindKernelSpans, args(), "rule", "refused-rule", testStart)
	if err != nil || c.Refused != RefusedArgumentNotAllowed || !strings.Contains(c.Detail, "rule_type 'trace_verbosity'") {
		t.Fatalf("change %+v, err %v; want refused, naming trace_verbosity", c, err)
	}

	ct = newChangerTest(t)
	ct.st.Request.Changes.TraceVerbosity = nil
	c, err = ct.c.make(context.Background(), ct.st, rules.KindKernelSpans, args(), "rule", "refused-rule", testStart)
	if err != nil || c.Refused != RefusedArgumentNotAllowed || !strings.Contains(c.Detail, "may not make") {
		t.Fatalf("change %+v, err %v; want refused as a kind the run may not make", c, err)
	}
}

// A rule the API server finds invalid is a refusal the model is told about,
// not an error the run retries with the same call.
func TestChanger_InvalidRuleIsRefused(t *testing.T) {
	ct := newChangerTest(t)
	ct.loop.onCreate = func(context.Context, *odigosv1.InstrumentationRule) error {
		return fmt.Errorf("create instrumentation rule rule: %w", apierrors.NewInvalid(
			k8sschema.GroupKind{Group: "odigos.io", Kind: "InstrumentationRule"}, "rule",
			field.ErrorList{field.NotSupported(field.NewPath("spec", "traceVerbosity", "enabledLibraries").Index(0).Child("Language"), "Kotlin", []string{"java"})}))
	}
	args := map[string]any{"rule_type": "kernel_traces", "kernel_cpu_delay": true, "reason": "it shows where the time goes", "workload_name": "billing"}
	c, err := ct.c.make(context.Background(), ct.st, rules.KindKernelSpans, args, "rule", "refused-rule", testStart)
	if err != nil {
		t.Fatalf("err %v, want a refusal", err)
	}
	if c.Refused != RefusedInvalidArguments || c.Name != "refused-rule" || !strings.Contains(c.Detail, "Language") {
		t.Fatalf("change %+v, want refused with the API server's reason", c)
	}
}

// A read that fails is an error the call returns, not a refusal: the run
// records nothing and the budget counts nothing.
func TestChanger_ReadErrorsAreNotRefusals(t *testing.T) {
	failed := errors.New("connection reset")
	for name, setup := range map[string]func(ct *changerTest){
		"instrumentation config": func(ct *changerTest) { ct.loop.icErr = failed },
		"call tree":              func(ct *changerTest) { ct.c.store.(*fakeStore).getErr = failed },
		"probes in effect":       func(ct *changerTest) { ct.loop.probesErr = failed },
	} {
		t.Run(name, func(t *testing.T) {
			ct := newChangerTest(t)
			setup(ct)
			c, err := ct.c.make(context.Background(), ct.st, rules.KindCustomInstrumentation, probeArgs("com.claims.IntakeService", "validate"), "rule", "refused-rule", testStart)
			if !errors.Is(err, failed) || c.Name != "" {
				t.Fatalf("change %+v, err %v; want the read error", c, err)
			}
			if n := ct.loop.createCount(); n != 0 {
				t.Fatalf("%d rules created", n)
			}
		})
	}
}

// The reason is cut, not refused; the arguments a refused call keeps are bounded.
func TestChanger_BoundsWhatItKeeps(t *testing.T) {
	ct := newChangerTest(t)
	args := map[string]any{"rule_type": "kernel_traces", "kernel_cpu_delay": true, "reason": strings.Repeat("slow ", 400)}
	c := ct.make(t, rules.KindKernelSpans, args, "rule")
	r, ok := ct.loop.get("rule")
	if c.Refused != "" || !ok || len([]rune(c.Reason)) != MaxReason || r.Spec.Notes != c.Reason {
		t.Fatalf("change %+v (reason %d characters), rule notes %q; want the rule with reason cut to %d", c, len([]rune(c.Reason)), r.Spec.Notes, MaxReason)
	}
	if len([]rune(args["reason"].(string))) == MaxReason {
		t.Error("the call's own arguments were changed")
	}

	big := map[string]any{"rule_type": "kernel_traces", "kernel_cpu_delay": true, "otel_distros": []any{strings.Repeat("x", 10*maxArgsSize)}}
	c = ct.make(t, rules.KindKernelSpans, big, "big")
	b, _ := json.Marshal(c.Args)
	if c.Refused != RefusedArgumentNotAllowed || len(b) > 4*maxArgsSize {
		t.Fatalf("refused %q with %d bytes of arguments, want at most %d", c.Refused, len(b), 4*maxArgsSize)
	}
}

// A change past its checks is a rule of the run's workload, whatever
// workload the call names, labeled with the next round.
func TestChanger_CreatesPerKind(t *testing.T) {
	tests := []struct {
		kind  rules.Kind
		args  map[string]any
		check func(s odigosv1.InstrumentationRuleSpec) bool
	}{
		{rules.KindCustomInstrumentation, probeArgs("com.claims.IntakeService", "validate"), func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.CustomInstrumentations != nil && len(s.CustomInstrumentations.Java) == 1
		}},
		{rules.KindKernelSpans, map[string]any{"rule_type": "kernel_traces", "kernel_filesystem": true}, func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.KernelTraces != nil && s.KernelTraces.Filesystem != nil
		}},
		{rules.KindKernelSpans, map[string]any{"rule_type": "kernel_traces", "kernel_network": true}, func(s odigosv1.InstrumentationRuleSpec) bool {
			kt := s.KernelTraces
			return kt != nil && kt.Network != nil && kt.CPUDelay == nil && kt.Filesystem == nil && kt.Subprocesses == nil
		}},
		{rules.KindPayloadCollection, map[string]any{"rule_type": "payload", "http_request": true, "max_payload_length": float64(512)}, func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.PayloadCollection != nil && s.PayloadCollection.HttpRequest != nil
		}},
		{rules.KindHeadersCollection, map[string]any{"rule_type": "headers", "header_keys": []any{"X-Tenant"}}, func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.HeadersCollection != nil && slices.Equal(s.HeadersCollection.HeaderKeys, []string{"X-Tenant"})
		}},
		{rules.KindCodeAttributes, map[string]any{"rule_type": "code_attributes", "code_function": true}, func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.CodeAttributes != nil && s.CodeAttributes.Function != nil && *s.CodeAttributes.Function
		}},
		{rules.KindTraceVerbosity, map[string]any{"rule_type": "trace_verbosity", "trace_verbosity_enabled_libraries": []any{
			map[string]any{"Language": "javascript", "libraryName": "fs"},
		}}, func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.TraceVerbosity != nil && len(s.TraceVerbosity.EnabledLibraries) == 1 && s.TraceVerbosity.EnabledLibraries[0].LibraryName == "fs"
		}},
		{rules.KindTraceVerbosity, map[string]any{"rule_type": "trace_verbosity", "trace_verbosity_enabled_libraries": []any{
			map[string]any{"Language": "java", "libraryName": "github.com/odigos-io/ebpf-java-instrumentation/java/net/dns"},
		}}, func(s odigosv1.InstrumentationRuleSpec) bool {
			return s.TraceVerbosity != nil && len(s.TraceVerbosity.EnabledLibraries) == 1 &&
				s.TraceVerbosity.EnabledLibraries[0].LibraryName == "github.com/odigos-io/ebpf-java-instrumentation/java/net/dns"
		}},
		// false asks for nothing: the rule has DNS spans and no TLS setting.
		{rules.KindTraceVerbosity, map[string]any{"rule_type": "trace_verbosity", "trace_verbosity_dns": true, "trace_verbosity_tls": false}, func(s odigosv1.InstrumentationRuleSpec) bool {
			tv := s.TraceVerbosity
			return tv != nil && tv.Dns != nil && tv.Dns.Enabled != nil && *tv.Dns.Enabled && tv.Tls == nil
		}},
		{rules.KindTraceVerbosity, map[string]any{"rule_type": "trace_verbosity", "trace_verbosity_dns": true, "trace_verbosity_tls": true}, func(s odigosv1.InstrumentationRuleSpec) bool {
			tv := s.TraceVerbosity
			return tv != nil && len(tv.EnabledLibraries) == 0 &&
				tv.Dns != nil && tv.Dns.Enabled != nil && *tv.Dns.Enabled &&
				tv.Tls != nil && tv.Tls.Enabled != nil && *tv.Tls.Enabled
		}},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			ct := newChangerTest(t)
			tt.args["reason"] = "it shows where the time goes"
			tt.args["workload_name"] = "billing"
			c := ct.make(t, tt.kind, tt.args, "rule")
			if c.Refused != "" || c.Name != "rule" || c.Kind != tt.kind || c.Round != 1 {
				t.Fatalf("change %+v, want the rule created", c)
			}
			r, ok := ct.loop.get("rule")
			if !ok || !tt.check(r.Spec) {
				t.Fatalf("rule %+v, want the %s settings", r.Spec, tt.kind)
			}
			w, ok := rules.Workload(&r)
			want := k8sconsts.PodWorkload{Namespace: testNamespace, Kind: k8sconsts.WorkloadKindDeployment, Name: testWorkload}
			if !ok || w != want || rules.RunID(&r) != testRunID || rules.Round(&r) != 2 || rules.KindOf(&r) != tt.kind {
				t.Fatalf("rule on %+v of run %q round %d kind %s, want the run's workload, round 2", w, rules.RunID(&r), rules.Round(&r), rules.KindOf(&r))
			}
			if _, ok := c.Args["workload_name"]; ok {
				t.Errorf("args %v keep the workload", c.Args)
			}
		})
	}
}

// A change made again under its name, as a retried apply step makes a
// block's recommendation, finds its rule and creates nothing; it does not
// count twice against the budget.
func TestChanger_SameCallTwice(t *testing.T) {
	ct := newChangerTest(t)
	ct.st.Request.Budget.MaxChanges = 1
	args := map[string]any{"rule_type": "kernel_traces", "kernel_cpu_delay": true}
	for range 2 {
		if c := ct.make(t, rules.KindKernelSpans, args, "rule"); c.Refused != "" {
			t.Fatalf("change %+v, want the rule", c)
		}
	}
	if n := ct.loop.createCount(); n != 1 {
		t.Fatalf("%d creates, want 1", n)
	}
}

// Calls made at once share the budget: the lock holds each check with its
// create.
func TestChanger_ConcurrentCallsShareTheBudget(t *testing.T) {
	ct := newChangerTest(t)
	ct.st.Request.Budget.MaxChanges = 3
	edges := chain("Svc", 10)
	ct.c.store.(*fakeStore).add(testNamespace, testKind, testWorkload, "app", apstore.Transaction{ID: "9000"}, edges...)
	ct.st.Transactions = append(ct.st.Transactions, TransactionSummary{ID: "9000", Container: "app"})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var refused []string
	for i := range 10 {
		wg.Go(func() {
			c, err := ct.c.make(context.Background(), ct.st, rules.KindCustomInstrumentation, probeArgs("com.claims.Svc", fmt.Sprintf("m%d", i)),
				fmt.Sprintf("rule-%d", i), fmt.Sprintf("refused-%d", i), testStart)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if c.Refused != "" {
				refused = append(refused, c.Refused)
			}
		})
	}
	wg.Wait()
	if n := ct.loop.createCount(); n != 3 || len(refused) != 7 || slices.ContainsFunc(refused, func(r string) bool { return r != RefusedBudgetUsed }) {
		t.Fatalf("%d created, refused %v; want 3 and 7 for the budget", n, refused)
	}
}

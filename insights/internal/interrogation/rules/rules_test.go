package rules

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
)

const runID = "0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21"

var checkout = k8sconsts.PodWorkload{Namespace: "shop", Kind: k8sconsts.WorkloadKindDeployment, Name: "checkout"}

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := odigosv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func javaChange(round int, class, method string) Change {
	return Change{
		InterrogationID: runID, Round: round, Kind: KindCustomInstrumentation,
		Summary: class + "." + method, Reason: "sits between the entry and the database", Workload: checkout,
		Spec: odigosv1.InstrumentationRuleSpec{CustomInstrumentations: &instrumentationrules.CustomInstrumentationsWithMetadata{
			Java: []instrumentationrules.JavaCustomProbeWithMetadata{{JavaCustomProbe: instrumentationrules.JavaCustomProbe{ClassName: class, MethodName: method}}},
		}},
	}
}

func TestNewLabelsTheNextRound(t *testing.T) {
	r := New("interrogation-0b6f6c1e-abc", javaChange(2, "com.acme.Billing", "charge"))
	if RunID(r) != runID || Round(r) != 3 || KindOf(r) != KindCustomInstrumentation {
		t.Fatalf("labels %v annotations %v", r.Labels, r.Annotations)
	}
	if r.Labels[k8sconsts.OdigosProfilesManagedByLabel] != k8sconsts.OdigosInterrogationLoopManagedByValue {
		t.Fatalf("managed-by = %q", r.Labels[k8sconsts.OdigosProfilesManagedByLabel])
	}
	if r.Spec.RuleName != "interrogation 0b6f6c1e round 2: custom_instrumentation com.acme.Billing.charge" {
		t.Fatalf("rule name = %q", r.Spec.RuleName)
	}
	if r.Spec.Notes == "" || r.Spec.Scopes == nil || len(r.Spec.Scopes.Sources) != 1 || r.Spec.Scopes.Sources[0] != checkout {
		t.Fatalf("spec = %+v", r.Spec)
	}
	if w, ok := Workload(r); !ok || w != checkout {
		t.Fatalf("workload = %v %v", w, ok)
	}
	if got := JavaTargets(r); len(got) != 1 || got[0] != "com.acme.Billing.charge" {
		t.Fatalf("targets = %v", got)
	}
}

func TestCreateListSettle(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t)
	first := New(Name(runID, "a"), javaChange(1, "com.acme.Billing", "charge"))
	if err := Create(ctx, c, first); err != nil {
		t.Fatal(err)
	}
	if err := Create(ctx, c, New(Name(runID, "a"), javaChange(1, "com.acme.Billing", "charge"))); err != nil {
		t.Fatalf("a repeated create must find the rule, got %v", err)
	}
	second := New(Name(runID, "b"), javaChange(2, "com.acme.Billing", "refund"))
	otherChange := javaChange(1, "com.acme.Other", "run")
	otherChange.InterrogationID = "ffffffff-other"
	other := New(Name(otherChange.InterrogationID, "a"), otherChange)
	for _, r := range []*odigosv1.InstrumentationRule{second, other} {
		if err := Create(ctx, c, r); err != nil {
			t.Fatal(err)
		}
	}
	own, err := List(ctx, c, runID)
	if err != nil || len(own) != 2 {
		t.Fatalf("run's rules = %d, err %v", len(own), err)
	}
	if all, err := ListAll(ctx, c); err != nil || len(all) != 3 {
		t.Fatalf("every run's rules = %d, err %v", len(all), err)
	}

	n, err := Settle(ctx, c, []string{first.Name, "gone"}, Disable)
	if err != nil || n != 1 {
		t.Fatalf("settled %d, err %v", n, err)
	}
	n, err = Settle(ctx, c, []string{first.Name, second.Name}, Keep)
	if err != nil || n != 1 {
		t.Fatalf("a settled rule must be left alone: settled %d, err %v", n, err)
	}
	get := func(name string) *odigosv1.InstrumentationRule {
		var r odigosv1.InstrumentationRule
		if err := c.Get(ctx, client.ObjectKey{Namespace: env.GetCurrentNamespace(), Name: name}, &r); err != nil {
			t.Fatal(err)
		}
		return &r
	}
	if r := get(first.Name); !r.Spec.Disabled || Settled(r) != Disable {
		t.Fatalf("disabled rule: disabled=%v settled=%q", r.Spec.Disabled, Settled(r))
	}
	if r := get(second.Name); r.Spec.Disabled || Settled(r) != Keep {
		t.Fatalf("kept rule: disabled=%v settled=%q", r.Spec.Disabled, Settled(r))
	}

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if ok, err := SetEnabled(ctx, c, first.Name, true, Keep, "dana", now); !ok || err != nil {
		t.Fatalf("enable: %v %v", ok, err)
	}
	if r := get(first.Name); r.Spec.Disabled || r.Annotations[EnabledByAnnotation] != "dana" || r.Annotations[EnabledAtAnnotation] != "2026-12-18T10:00:00Z" || Settled(r) != Disable {
		t.Fatalf("enabled rule: %+v %v", r.Spec, r.Annotations)
	}
	if ok, err := SetEnabled(ctx, c, "gone", true, Keep, "dana", now); ok || err != nil {
		t.Fatalf("a rule that is gone: %v %v", ok, err)
	}
	if err := Delete(ctx, c, first.Name); err != nil {
		t.Fatal(err)
	}
	if err := Delete(ctx, c, first.Name); err != nil {
		t.Fatalf("deleting a rule that is gone: %v", err)
	}
}

// A name another run's rule holds is not taken for this run's rule.
func TestCreateRefusesAnotherRunsRule(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t)
	name := Name(runID, "a")
	if err := Create(ctx, c, New(name, javaChange(1, "com.acme.Billing", "charge"))); err != nil {
		t.Fatal(err)
	}
	other := javaChange(1, "com.acme.Billing", "charge")
	other.InterrogationID = "0b6f6c1e-0000-0000-0000-000000000000"
	if err := Create(ctx, c, New(name, other)); err == nil {
		t.Fatal("a rule of another run must not count as created")
	}
}

// A person who enables a rule its run's end did not settle settles it as the
// run's end says, so a later settle leaves the rule as the person set it.
func TestSetEnabledSettles(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t)
	r := New(Name(runID, "a"), javaChange(1, "com.acme.Billing", "charge"))
	r.Spec.Disabled = true
	if err := Create(ctx, c, r); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if ok, err := SetEnabled(ctx, c, r.Name, true, Disable, "dana", now); !ok || err != nil {
		t.Fatalf("enable: %v %v", ok, err)
	}
	if n, err := Settle(ctx, c, []string{r.Name}, Disable); n != 0 || err != nil {
		t.Fatalf("settled %d (%v), want the rule left alone", n, err)
	}
	var got odigosv1.InstrumentationRule
	if err := c.Get(ctx, client.ObjectKeyFromObject(r), &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Disabled || Settled(&got) != Disable {
		t.Fatalf("rule disabled=%v settled=%q, want enabled and settled", got.Spec.Disabled, Settled(&got))
	}
}

func TestInEffectPerKind(t *testing.T) {
	on := true
	roundAttrs := func(ids []string, rounds []int64) []agentsignalconfig.SpanAttribute {
		return []agentsignalconfig.SpanAttribute{
			{Key: semconv.InterrogationIDs, StringArrayValue: ids},
			{Key: semconv.InterrogationRounds, IntArrayValue: rounds},
		}
	}
	config := func(t *agentsignalconfig.AgentTracesConfig) *odigosv1.InstrumentationConfig {
		return &odigosv1.InstrumentationConfig{Spec: odigosv1.InstrumentationConfigSpec{Containers: []odigosv1.ContainerAgentConfig{
			{ContainerName: "sidecar"},
			{ContainerName: "app", Traces: t},
		}}}
	}
	rule := func(round int, kind Kind, spec odigosv1.InstrumentationRuleSpec) *odigosv1.InstrumentationRule {
		return New("r", Change{InterrogationID: runID, Round: round, Kind: kind, Workload: checkout, Spec: spec})
	}

	probe := New("p", javaChange(1, "com.acme.Billing", "charge"))
	traces := &agentsignalconfig.AgentTracesConfig{
		AdditionalSpanAttributes: roundAttrs([]string{"other", runID}, []int64{2, 2}),
		CustomInstrumentations: &instrumentationrules.CustomInstrumentations{
			Java: []instrumentationrules.JavaCustomProbe{{ClassName: "com.acme.Billing", MethodName: "charge"}},
		},
		KernelTraces:      &instrumentationrules.KernelTraces{CPUDelay: &instrumentationrules.KernelCPUDelayTraces{}},
		PayloadCollection: &instrumentationrules.PayloadCollection{HttpRequest: &instrumentationrules.HttpPayloadCollection{}},
		HeadersCollection: &instrumentationrules.HttpHeadersCollection{HeaderKeys: []string{"X-Tenant", "X-Request-Id"}},
		CodeAttributes:    &instrumentationrules.CodeAttributes{Function: &on},
		TraceVerbosity: &instrumentationrules.TraceVerbosity{EnabledLibraries: []instrumentationrules.InstrumentationLibrary{
			{Language: "javascript", LibraryName: "fs"},
		}, Dns: &instrumentationrules.DnsTraceVerbosity{Enabled: &on}},
	}
	ic := config(traces)

	cases := []struct {
		name string
		rule *odigosv1.InstrumentationRule
		want bool
	}{
		{"probe in the config", probe, true},
		{"another probe", New("q", javaChange(1, "com.acme.Billing", "refund")), false},
		{"another round of the run", New("p", javaChange(2, "com.acme.Billing", "charge")), false},
		{"kernel cpu delay", rule(1, KindKernelSpans, odigosv1.InstrumentationRuleSpec{KernelTraces: &instrumentationrules.KernelTraces{CPUDelay: &instrumentationrules.KernelCPUDelayTraces{}}}), true},
		{"kernel filesystem missing", rule(1, KindKernelSpans, odigosv1.InstrumentationRuleSpec{KernelTraces: &instrumentationrules.KernelTraces{Filesystem: &instrumentationrules.KernelFilesystemTraces{}}}), false},
		{"kernel network missing", rule(1, KindKernelSpans, odigosv1.InstrumentationRuleSpec{KernelTraces: &instrumentationrules.KernelTraces{Network: &instrumentationrules.KernelNetworkTraces{}}}), false},
		{"payload", rule(1, KindPayloadCollection, odigosv1.InstrumentationRuleSpec{PayloadCollection: &instrumentationrules.PayloadCollection{HttpRequest: &instrumentationrules.HttpPayloadCollection{}}}), true},
		{"payload db missing", rule(1, KindPayloadCollection, odigosv1.InstrumentationRuleSpec{PayloadCollection: &instrumentationrules.PayloadCollection{DbQuery: &instrumentationrules.DbQueryPayloadCollection{}}}), false},
		{"headers subset", rule(1, KindHeadersCollection, odigosv1.InstrumentationRuleSpec{HeadersCollection: &instrumentationrules.HttpHeadersCollection{HeaderKeys: []string{"X-Tenant"}}}), true},
		{"headers not all", rule(1, KindHeadersCollection, odigosv1.InstrumentationRuleSpec{HeadersCollection: &instrumentationrules.HttpHeadersCollection{HeaderKeys: []string{"X-Tenant", "Cookie"}}}), false},
		{"code function", rule(1, KindCodeAttributes, odigosv1.InstrumentationRuleSpec{CodeAttributes: &instrumentationrules.CodeAttributes{Function: &on}}), true},
		{"code lineno off", rule(1, KindCodeAttributes, odigosv1.InstrumentationRuleSpec{CodeAttributes: &instrumentationrules.CodeAttributes{LineNumber: &on}}), false},
		{"library enabled", rule(1, KindTraceVerbosity, odigosv1.InstrumentationRuleSpec{TraceVerbosity: &instrumentationrules.TraceVerbosity{EnabledLibraries: []instrumentationrules.InstrumentationLibrary{{Language: "javascript", LibraryName: "fs"}}}}), true},
		{"library not enabled", rule(1, KindTraceVerbosity, odigosv1.InstrumentationRuleSpec{TraceVerbosity: &instrumentationrules.TraceVerbosity{EnabledLibraries: []instrumentationrules.InstrumentationLibrary{{Language: "javascript", LibraryName: "dns"}}}}), false},
		{"dns on", rule(1, KindTraceVerbosity, odigosv1.InstrumentationRuleSpec{TraceVerbosity: &instrumentationrules.TraceVerbosity{Dns: &instrumentationrules.DnsTraceVerbosity{Enabled: &on}}}), true},
		{"tls not on", rule(1, KindTraceVerbosity, odigosv1.InstrumentationRuleSpec{TraceVerbosity: &instrumentationrules.TraceVerbosity{Tls: &instrumentationrules.TlsTraceVerbosity{Enabled: &on}}}), false},
	}
	for _, tc := range cases {
		if got := InEffect(ic, tc.rule); got != tc.want {
			t.Errorf("%s: in effect = %v, want %v", tc.name, got, tc.want)
		}
	}

	noRound := *traces
	noRound.AdditionalSpanAttributes = roundAttrs([]string{"other"}, []int64{2})
	if InEffect(config(&noRound), probe) {
		t.Fatal("a config without the run's round must not confirm the rule, even with the probe")
	}
	if InEffect(nil, probe) {
		t.Fatal("no config: not in effect")
	}
}

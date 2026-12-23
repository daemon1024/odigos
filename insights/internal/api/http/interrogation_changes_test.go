package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

func newRuleClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := odigosv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

// probeRule is the rule a run's tool creates to probe target on workload
// ns/Deployment/name, in round 1.
func probeRule(runID, name, target string) *odigosv1.InstrumentationRule {
	i := strings.LastIndex(target, ".")
	return rules.New(rules.Name(runID, target), rules.Change{
		InterrogationID: runID, Round: 1, Kind: rules.KindCustomInstrumentation, Summary: target,
		Reason:   "called from " + target,
		Workload: k8sconsts.PodWorkload{Namespace: "ns", Kind: k8sconsts.WorkloadKindDeployment, Name: name},
		Spec: odigosv1.InstrumentationRuleSpec{CustomInstrumentations: &instrumentationrules.CustomInstrumentationsWithMetadata{
			Java: []instrumentationrules.JavaCustomProbeWithMetadata{{JavaCustomProbe: instrumentationrules.JavaCustomProbe{
				ClassName: target[:i], MethodName: target[i+1:],
			}}},
		}},
	})
}

// stubRunRepo serves the runs it holds; nothing else is called.
type stubRunRepo struct {
	repo.Repository
	runs map[string]repo.Interrogation
	// errs fails the reads of these runs.
	errs map[string]error
}

func (r stubRunRepo) GetInterrogation(_ context.Context, id string) (repo.Interrogation, bool, error) {
	if err := r.errs[id]; err != nil {
		return repo.Interrogation{}, false, err
	}
	in, ok := r.runs[id]
	return in, ok, nil
}

const (
	openRunID  = "11111111-1111-4111-8111-111111111111"
	endedRunID = "22222222-2222-4222-8222-222222222222"
	otherRunID = "33333333-3333-4333-8333-333333333333"
)

// stubRun is a run on workload ns/Deployment/name, open or ended, whose state
// recorded changes.
func stubRun(t *testing.T, id, name string, open bool, changes ...interrogation.Change) repo.Interrogation {
	t.Helper()
	st := interrogation.State{V: interrogation.StateVersion, Status: "running", Changes: changes}
	for _, c := range changes {
		for len(st.Rounds) < c.Round {
			st.Rounds = append(st.Rounds, interrogation.Round{Round: len(st.Rounds) + 1})
		}
	}
	if !open {
		st.Status, st.EndedAt = "completed", time.Now()
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return repo.Interrogation{
		ID: id, Open: open, Started: true, Run: raw, RunStatus: repo.InterrogationStatus(st.Status),
		Request: repo.InterrogationRequest{Source: repo.InterrogationSource{
			Platform: repo.SourcePlatformK8s,
			K8s:      &repo.InterrogationK8sSource{Namespace: "ns", Kind: "Deployment", Name: name},
		}},
	}
}

// settled is r as its run's end leaves it, kept or disabled.
func settled(r *odigosv1.InstrumentationRule, how string) *odigosv1.InstrumentationRule {
	r.Annotations[rules.SettledAnnotation] = how
	r.Spec.Disabled = how == rules.Disable
	return r
}

func newChangesAPI(t *testing.T, runs []repo.Interrogation, objs ...client.Object) (http.Handler, client.Client) {
	t.Helper()
	byID := map[string]repo.Interrogation{}
	for _, in := range runs {
		byID[in.ID] = in
	}
	c := newRuleClient(t, objs...)
	commonlogger.Init("error", "insights-test")
	h, api := NewRouter(stubRunRepo{runs: byID}, commonlogger.LoggerCompat())
	api.SetInterrogations(InterrogationsConfig{Enabled: true, Rules: c, RuleWriter: c})
	return h, c
}

func getRule(t *testing.T, c client.Client, name string) odigosv1.InstrumentationRule {
	t.Helper()
	var r odigosv1.InstrumentationRule
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: env.GetCurrentNamespace(), Name: name}, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// While a run is open its rules are its own: enable and disable answer 409
// and leave the rule as it is.
func TestInterrogationChangeEnable_RunOpen(t *testing.T) {
	r := probeRule(openRunID, "app", "a.B.c")
	h, c := newChangesAPI(t, []repo.Interrogation{stubRun(t, openRunID, "app", true)}, r)
	for _, action := range []string{"enable", "disable"} {
		w := do(t, h, http.MethodPost, "/api/v1/interrogations/"+openRunID+"/changes/"+r.Name+"/"+action, `{"actor":"dana"}`)
		wantError(t, w, http.StatusConflict, reasonRunOpen)
	}
	if got := getRule(t, c, r.Name); got.Spec.Disabled || got.Annotations[rules.EnabledByAnnotation] != "" {
		t.Errorf("rule changed: disabled %v, annotations %v", got.Spec.Disabled, got.Annotations)
	}
}

func TestInterrogationChangeEnable(t *testing.T) {
	r := settled(probeRule(endedRunID, "app", "a.B.c"), rules.Disable)
	other := probeRule(otherRunID, "app", "a.B.other")
	h, c := newChangesAPI(t, []repo.Interrogation{stubRun(t, endedRunID, "app", false)}, r, other)
	path := "/api/v1/interrogations/" + endedRunID + "/changes/"

	w := do(t, h, http.MethodPost, path+r.Name+"/enable", `{"actor":"dana"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body.String())
	}
	got := decodeBody[apitypes.InterrogationChange](t, w)
	if got.RuleName != r.Name || got.State != "enabled_by_user" || got.EnabledBy != "dana" || got.EnabledAt == nil ||
		got.Settled != "disable" || got.SettledAt == nil || got.Interrogation == nil || got.Interrogation.Id != endedRunID {
		t.Errorf("enabled %+v", got)
	}
	if rule := getRule(t, c, r.Name); rule.Spec.Disabled {
		t.Error("the rule is still disabled")
	}

	w = do(t, h, http.MethodPost, path+r.Name+"/disable", "")
	if got := decodeBody[apitypes.InterrogationChange](t, w); w.Code != http.StatusOK || got.State != "disabled" {
		t.Errorf("disable: %d %s", w.Code, w.Body.String())
	}

	// A rule of another run, and one that does not exist, are not this run's.
	for _, name := range []string{other.Name, "nope"} {
		if w := do(t, h, http.MethodPost, path+name+"/enable", ""); w.Code != http.StatusNotFound {
			t.Errorf("enable %s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// A rule whose run retention deleted can still be disabled.
	w = do(t, h, http.MethodPost, "/api/v1/interrogations/"+otherRunID+"/changes/"+other.Name+"/disable", "")
	if got := decodeBody[apitypes.InterrogationChange](t, w); w.Code != http.StatusOK || got.State != "disabled" || got.Interrogation != nil {
		t.Errorf("disable the rule of a gone run: %d %s", w.Code, w.Body.String())
	}
	if rule := getRule(t, c, other.Name); !rule.Spec.Disabled || rules.Settled(&rule) != rules.Disable {
		t.Errorf("the gone run's rule: disabled %v, settled %q", rule.Spec.Disabled, rules.Settled(&rule))
	}
}

// A run's changes are its rules joined with what its state recorded, the
// changes it refused, the rules a person deleted, and the rules deleted
// after the run ended.
func TestInterrogationRunChanges(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	kept := settled(probeRule(endedRunID, "app", "a.B.kept"), rules.Keep)
	disabled := settled(probeRule(endedRunID, "app", "a.B.disabled"), rules.Disable)
	deleted := probeRule(endedRunID, "app", "a.B.deleted")
	run := stubRun(t, endedRunID, "app", false,
		interrogation.Change{Name: kept.Name, Kind: rules.KindCustomInstrumentation, Round: 1, Language: "java", Target: "a.B.kept",
			Reason: "on the slow path", CreatedAt: now, AppliedAt: now},
		interrogation.Change{Name: disabled.Name, Kind: rules.KindCustomInstrumentation, Round: 1, Language: "java", Target: "a.B.disabled",
			CreatedAt: now.Add(time.Second)},
		interrogation.Change{Name: deleted.Name, Kind: rules.KindCustomInstrumentation, Round: 1, Language: "java", Target: "a.B.deleted",
			CreatedAt: now.Add(2 * time.Second), EndedAt: now.Add(3 * time.Second)},
		interrogation.Change{Name: "refused-1", Kind: rules.KindKernelSpans, Round: 2, Args: map[string]any{"enabled": true},
			CreatedAt: now.Add(4 * time.Second), Refused: "kind_not_allowed"},
		// Disabled by the run's end and deleted by the sweep.
		interrogation.Change{Name: "swept", Kind: rules.KindCustomInstrumentation, Round: 2, Language: "java", Target: "a.B.swept",
			CreatedAt: now.Add(5 * time.Second), AppliedAt: now.Add(6 * time.Second)},
	)
	h, _ := newChangesAPI(t, []repo.Interrogation{run}, kept, disabled)

	w := do(t, h, http.MethodGet, "/api/v1/interrogations/"+endedRunID+"/changes", "")
	list := decodeBody[apitypes.InterrogationChangeList](t, w)
	if w.Code != http.StatusOK || list.Count != 5 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	want := []struct{ name, state string }{
		{kept.Name, "active"}, {disabled.Name, "disabled"}, {deleted.Name, "deleted"}, {"refused-1", "refused"}, {"swept", "deleted"},
	}
	for i, c := range list.Items {
		if c.RuleName != want[i].name || c.State != want[i].state || c.InterrogationId != endedRunID || c.Interrogation == nil {
			t.Errorf("%d: %s %s, want %s %s", i, c.RuleName, c.State, want[i].name, want[i].state)
		}
	}
	// Nothing checks a rule once its run has ended.
	if k := list.Items[0]; k.InEffect || k.AppliedAt == nil || k.Reason != "on the slow path" || k.Probe == nil || k.Probe.Target != "a.B.kept" || k.Settled != "keep" {
		t.Errorf("kept %+v", k)
	}
	if d := list.Items[1]; d.InEffect || d.Reason != "called from a.B.disabled" {
		t.Errorf("disabled %+v", d)
	}
	if d := list.Items[2]; d.EndReason != "deleted" || d.InEffect {
		t.Errorf("deleted %+v", d)
	}
	if r := list.Items[3]; r.Refused != "kind_not_allowed" || r.Kind != "kernel_spans" || r.Args["enabled"] != true || r.Round != 2 {
		t.Errorf("refused %+v", r)
	}
	if s := list.Items[4]; s.EndReason != "" || s.Settled != "disable" || s.SettledAt == nil || s.AppliedAt == nil || s.Probe == nil || s.InEffect {
		t.Errorf("swept %+v", s)
	}

	w = do(t, h, http.MethodGet, "/api/v1/interrogations/"+endedRunID, "")
	got := decodeBody[apitypes.Interrogation](t, w)
	if w.Code != http.StatusOK || len(got.Rounds) != 2 {
		t.Fatalf("run %d %s", w.Code, w.Body.String())
	}
	if r := got.Rounds[0]; !slices.Equal(r.Proposed, []string{kept.Name, disabled.Name, deleted.Name}) || !slices.Equal(r.Applied, []string{kept.Name}) {
		t.Errorf("round 1 proposed %v, applied %v", r.Proposed, r.Applied)
	}
	if r := got.Rounds[1]; !slices.Equal(r.Proposed, []string{"refused-1", "swept"}) || !slices.Equal(r.Applied, []string{"swept"}) {
		t.Errorf("round 2 proposed %v, applied %v", r.Proposed, r.Applied)
	}
}

// While the run is open, a rule it found in effect and that is still enabled
// is in effect.
func TestInterrogationRunChanges_InEffectWhileOpen(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	r := probeRule(openRunID, "app", "a.B.c")
	run := stubRun(t, openRunID, "app", true, interrogation.Change{
		Name: r.Name, Kind: rules.KindCustomInstrumentation, Round: 1, Language: "java", Target: "a.B.c", CreatedAt: now, AppliedAt: now,
	})
	h, _ := newChangesAPI(t, []repo.Interrogation{run}, r)
	w := do(t, h, http.MethodGet, "/api/v1/interrogations/"+openRunID+"/changes", "")
	list := decodeBody[apitypes.InterrogationChangeList](t, w)
	if w.Code != http.StatusOK || list.Count != 1 || !list.Items[0].InEffect || list.Items[0].State != "active" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// A run that cannot be read, or whose state cannot be decoded, does not fail
// the list across runs: its rules are listed from the cluster.
func TestInterrogationClusterChanges_UnreadableRun(t *testing.T) {
	unreadable := probeRule(openRunID, "app", "a.B.unreadable")
	undecodable := probeRule(otherRunID, "app", "a.B.undecodable")
	ended := probeRule(endedRunID, "app", "a.B.ended")
	bad := stubRun(t, otherRunID, "app", false)
	bad.Run = []byte(`{"v":`)
	c := newRuleClient(t, unreadable, undecodable, ended)
	commonlogger.Init("error", "insights-test")
	h, api := NewRouter(stubRunRepo{
		runs: map[string]repo.Interrogation{endedRunID: stubRun(t, endedRunID, "app", false), otherRunID: bad},
		errs: map[string]error{openRunID: errors.New("connection reset")},
	}, commonlogger.LoggerCompat())
	api.SetInterrogations(InterrogationsConfig{Enabled: true, Rules: c, RuleWriter: c})

	w := do(t, h, http.MethodGet, "/api/v1/interrogation-changes", "")
	list := decodeBody[apitypes.InterrogationChangeList](t, w)
	if w.Code != http.StatusOK || list.Count != 3 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, ch := range list.Items {
		if ch.RuleName == ended.Name && ch.Interrogation == nil {
			t.Errorf("the readable run's rule has no run: %+v", ch)
		}
	}
}

// The reads across runs are the rules in the cluster; disable-all disables
// the enabled ones of ended runs, of one source when given.
func TestInterrogationClusterChanges(t *testing.T) {
	open := probeRule(openRunID, "app", "a.B.open")
	kept := settled(probeRule(endedRunID, "app", "a.B.kept"), rules.Keep)
	disabled := settled(probeRule(endedRunID, "app", "a.B.disabled"), rules.Disable)
	// Created as its run ended, so the run's end did not settle it.
	late := probeRule(endedRunID, "app", "a.B.late")
	// Its run aged out of the server.
	orphan := settled(probeRule(otherRunID, "billing", "a.B.orphan"), rules.Keep)
	h, c := newChangesAPI(t, []repo.Interrogation{stubRun(t, openRunID, "app", true), stubRun(t, endedRunID, "app", false)},
		open, kept, disabled, late, orphan)

	w := do(t, h, http.MethodGet, "/api/v1/interrogation-changes", "")
	list := decodeBody[apitypes.InterrogationChangeList](t, w)
	if w.Code != http.StatusOK || list.Count != 5 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, ch := range list.Items {
		switch {
		case ch.RuleName == orphan.Name:
			if ch.Interrogation != nil || ch.Source.K8s == nil || ch.Source.K8s.Name != "billing" || ch.State != "active" {
				t.Errorf("orphan %+v", ch)
			}
		case ch.Interrogation == nil:
			t.Errorf("%s has no run", ch.RuleName)
		}
	}

	w = do(t, h, http.MethodGet, "/api/v1/interrogation-changes/summary", "")
	sum := decodeBody[apitypes.InterrogationChangesSummary](t, w)
	if w.Code != http.StatusOK || sum.Total != 5 || sum.Enabled != 4 || sum.Disabled != 1 || sum.ByKind["custom_instrumentation"] != 4 || len(sum.BySource) != 2 {
		t.Errorf("summary %d %s", w.Code, w.Body.String())
	}

	app := `{"source":{"platform":"k8s","k8s":{"namespace":"ns","kind":"Deployment","name":"app"}},"actor":"dana"}`
	w = do(t, h, http.MethodPost, "/api/v1/interrogation-changes/disable-all", app)
	if got := decodeBody[apitypes.InterrogationChangesDisabled](t, w); w.Code != http.StatusOK || got.Count != 2 {
		t.Fatalf("disable all of app: %d %s", w.Code, w.Body.String())
	}
	if r := getRule(t, c, kept.Name); !r.Spec.Disabled || r.Annotations[rules.EnabledByAnnotation] != "dana" {
		t.Errorf("kept rule %v %v", r.Spec.Disabled, r.Annotations)
	}
	if r := getRule(t, c, late.Name); !r.Spec.Disabled || rules.Settled(&r) != rules.Disable {
		t.Errorf("late rule: disabled %v, settled %q", r.Spec.Disabled, rules.Settled(&r))
	}
	if r := getRule(t, c, open.Name); r.Spec.Disabled {
		t.Error("disable-all disabled a rule of an open run")
	}
	w = do(t, h, http.MethodPost, "/api/v1/interrogation-changes/disable-all", "")
	if got := decodeBody[apitypes.InterrogationChangesDisabled](t, w); w.Code != http.StatusOK || got.Count != 1 {
		t.Errorf("disable all: %d %s", w.Code, w.Body.String())
	}
	if r := getRule(t, c, orphan.Name); !r.Spec.Disabled {
		t.Error("the orphan rule is still enabled")
	}
}

// A limit keeps the newest changes.
func TestInterrogationClusterChanges_LimitKeepsNewest(t *testing.T) {
	older := probeRule(otherRunID, "app", "a.B.older")
	newer := probeRule(otherRunID, "app", "a.B.newer")
	now := time.Now().UTC().Truncate(time.Second)
	older.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
	newer.CreationTimestamp = metav1.NewTime(now)
	h, _ := newChangesAPI(t, nil, older, newer)

	w := do(t, h, http.MethodGet, "/api/v1/interrogation-changes?limit=1", "")
	list := decodeBody[apitypes.InterrogationChangeList](t, w)
	if w.Code != http.StatusOK || list.Count != 1 || len(list.Items) != 1 || list.Items[0].RuleName != newer.Name {
		t.Fatalf("%d %s, want only %s", w.Code, w.Body.String(), newer.Name)
	}
}

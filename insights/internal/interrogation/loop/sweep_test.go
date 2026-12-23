package loop

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"

	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

type fakeRuns struct {
	runs map[string]repo.Interrogation
	err  error
	// errs fails the reads of these runs.
	errs map[string]error
}

func (f fakeRuns) GetInterrogation(_ context.Context, id string) (repo.Interrogation, bool, error) {
	if f.err != nil {
		return repo.Interrogation{}, false, f.err
	}
	if err := f.errs[id]; err != nil {
		return repo.Interrogation{}, false, err
	}
	in, ok := f.runs[id]
	return in, ok, nil
}

func sweepRule(name, runID, settled string, disabled bool) *odigosv1.InstrumentationRule {
	r := rules.New(name, rules.Change{
		InterrogationID: runID, Round: 1, Kind: rules.KindKernelSpans,
		Workload: k8sconsts.PodWorkload{Namespace: "shop", Kind: k8sconsts.WorkloadKindDeployment, Name: "checkout"},
	})
	if settled != "" {
		r.Annotations[rules.SettledAnnotation] = settled
	}
	r.Spec.Disabled = disabled
	return r
}

func sweepClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := odigosv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func getRule(t *testing.T, c client.Client, name string) (*odigosv1.InstrumentationRule, bool) {
	t.Helper()
	var r odigosv1.InstrumentationRule
	err := c.Get(context.Background(), client.ObjectKey{Namespace: env.GetCurrentNamespace(), Name: name}, &r)
	return &r, err == nil
}

// A run that cannot be read is skipped, not taken for gone, and does not
// hold up the rules of the runs after it.
func TestSweepSkipsAnUnreadableRun(t *testing.T) {
	c := sweepClient(t, sweepRule("unreadable", "run-unreadable", "", false), sweepRule("ended", "run-ended", "", false))
	runs := fakeRuns{
		runs: map[string]repo.Interrogation{"run-ended": {ID: "run-ended"}},
		errs: map[string]error{"run-unreadable": errors.New("decode failed")},
	}
	(&Manager{Direct: c, Runs: runs}).sweep(context.Background())
	if r, ok := getRule(t, c, "unreadable"); !ok || rules.Settled(r) != "" || r.Spec.Disabled {
		t.Errorf("the unreadable run's rule: present %v, settled %q, disabled %v; want it untouched", ok, rules.Settled(r), r.Spec.Disabled)
	}
	if r, _ := getRule(t, c, "ended"); rules.Settled(r) != rules.Disable || !r.Spec.Disabled {
		t.Errorf("the ended run's rule: settled %q, disabled %v; want it disabled", rules.Settled(r), r.Spec.Disabled)
	}
}

// A person who enables a rule its run's end did not settle, as when the
// supervisor's settle failed after it closed the run, keeps it enabled
// through the next sweep.
func TestSweepLeavesAPersonsEnable(t *testing.T) {
	c := sweepClient(t, sweepRule("rule", "run-closed", "", true))
	in := repo.Interrogation{ID: "run-closed", Closed: &repo.InterrogationClosed{Reason: repo.InterrogationInterrupted}}
	ctx := context.Background()
	if ok, err := rules.SetEnabled(ctx, c, "rule", true, in.ChangesOnEnd(), "dana", time.Now()); !ok || err != nil {
		t.Fatalf("enable: %v %v", ok, err)
	}
	(&Manager{Direct: c, Runs: fakeRuns{runs: map[string]repo.Interrogation{"run-closed": in}}}).sweep(ctx)
	if r, _ := getRule(t, c, "rule"); r.Spec.Disabled || rules.Settled(r) != rules.Disable {
		t.Errorf("settled %q, disabled %v; want the person's enable kept", rules.Settled(r), r.Spec.Disabled)
	}
}

func TestSweepSettlesEndedRunsAndDeletesOldDisabledRules(t *testing.T) {
	objs := []client.Object{
		sweepRule("open", "run-open", "", false),
		sweepRule("ended", "run-ended", "", false),
		sweepRule("kept", "run-kept", "", false),
		sweepRule("gone-unsettled", "run-gone", "", false),
		sweepRule("gone-disabled", "run-gone", rules.Disable, true),
		sweepRule("gone-enabled", "run-gone", rules.Disable, false),
		sweepRule("old-disabled", "run-old", rules.Disable, true),
		sweepRule("old-enabled", "run-old", rules.Keep, false),
		sweepRule("recent-disabled", "run-recent", rules.Disable, true),
	}
	c := sweepClient(t, objs...)
	day := 24 * time.Hour
	runs := fakeRuns{runs: map[string]repo.Interrogation{
		"run-open":  {ID: "run-open", Open: true},
		"run-ended": {ID: "run-ended"},
		"run-kept": {ID: "run-kept", Control: repo.InterrogationControl{
			Stop: &repo.InterrogationStop{Changes: repo.InterrogationChangesKeep},
		}},
		"run-old":    {ID: "run-old", RunEndedAt: time.Now().Add(-8 * day)},
		"run-recent": {ID: "run-recent", RunEndedAt: time.Now().Add(-6 * day)},
	}}
	ctx := context.Background()
	get := func(name string) (*odigosv1.InstrumentationRule, bool) {
		var r odigosv1.InstrumentationRule
		err := c.Get(ctx, client.ObjectKey{Namespace: env.GetCurrentNamespace(), Name: name}, &r)
		return &r, err == nil
	}

	(&Manager{Direct: c, Runs: fakeRuns{err: errors.New("database down")}}).sweep(ctx)
	if r, _ := get("gone-unsettled"); rules.Settled(r) != "" {
		t.Fatal("a failed read must not take a run for gone")
	}

	(&Manager{Direct: c, Runs: runs}).sweep(ctx)
	for _, tc := range []struct {
		name     string
		settled  string
		disabled bool
	}{
		{"open", "", false},
		{"ended", rules.Disable, true},
		{"kept", rules.Keep, false},
		{"gone-unsettled", rules.Disable, true},
		{"gone-enabled", rules.Disable, false},
		{"old-enabled", rules.Keep, false},
		{"recent-disabled", rules.Disable, true},
	} {
		r, ok := get(tc.name)
		if !ok {
			t.Errorf("%s: deleted", tc.name)
			continue
		}
		if rules.Settled(r) != tc.settled || r.Spec.Disabled != tc.disabled {
			t.Errorf("%s: settled %q disabled %v, want %q %v", tc.name, rules.Settled(r), r.Spec.Disabled, tc.settled, tc.disabled)
		}
	}
	if _, ok := get("gone-disabled"); ok {
		t.Error("a disabled rule of a run that is gone must be deleted")
	}
	if _, ok := get("old-disabled"); ok {
		t.Error("a disabled rule of a run that ended 8 days ago must be deleted")
	}

	(&Manager{Direct: c, Runs: runs}).sweep(ctx)
	if _, ok := get("gone-unsettled"); ok {
		t.Error("the next pass deletes the rule it disabled for a run that is gone")
	}
	if _, ok := get("ended"); !ok {
		t.Error("a run that still exists keeps its disabled rules")
	}
}

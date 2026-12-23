package apimap

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
)

// A rule the run gave up on counts by whether its rule is still enabled: a
// stop that kept the run's rules leaves it on.
func TestChangeCountsGivenUpByRule(t *testing.T) {
	rule := func(name string, disabled bool) odigosv1.InstrumentationRule {
		r := odigosv1.InstrumentationRule{ObjectMeta: metav1.ObjectMeta{Name: name}}
		r.Spec.Disabled = disabled
		return r
	}
	changes := []apitypes.InterrogationChange{
		{RuleName: "kept", State: stateGivenUp},
		{RuleName: "disabled", State: stateGivenUp},
		{RuleName: "deleted", State: stateGivenUp},
		{RuleName: "active", State: stateActive},
		{RuleName: "refused", State: stateRefused},
	}
	rs := []odigosv1.InstrumentationRule{rule("kept", false), rule("disabled", true), rule("active", false)}

	if got, want := changeCounts(changes, rs), (apitypes.InterrogationChangeCounts{Total: 5, Active: 2, Disabled: 2, Refused: 1}); got != want {
		t.Errorf("with rules: got %+v, want %+v", got, want)
	}
	if got, want := changeCounts(changes, nil), (apitypes.InterrogationChangeCounts{Total: 5, Active: 1, Refused: 1}); got != want {
		t.Errorf("cluster not read: got %+v, want %+v", got, want)
	}
}

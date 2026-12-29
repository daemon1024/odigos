package repo

import (
	"strings"
	"testing"
)

func TestInterrogationTriggerSettingsValidate(t *testing.T) {
	for _, tt := range []struct {
		name string
		s    InterrogationTriggerSettings
		ok   bool
	}{
		{"zero", InterrogationTriggerSettings{}, true},
		{"enabled", InterrogationTriggerSettings{Enabled: true, Namespaces: []string{"shop"}, AlertNames: "HighLatency|.*ErrorRate"}, true},
		{"disabled keeps its lists", InterrogationTriggerSettings{Namespaces: []string{"shop"}, AlertNames: "X"}, true},
		{"enabled without namespaces", InterrogationTriggerSettings{Enabled: true, AlertNames: "X"}, false},
		{"enabled without alert names", InterrogationTriggerSettings{Enabled: true, Namespaces: []string{"shop"}}, false},
		{"namespace not a label", InterrogationTriggerSettings{Namespaces: []string{"Shop"}}, false},
		{"empty namespace", InterrogationTriggerSettings{Namespaces: []string{""}}, false},
		{"too many namespaces", InterrogationTriggerSettings{Namespaces: make([]string, MaxInterrogationTriggerNamespaces+1)}, false},
		{"pattern does not compile", InterrogationTriggerSettings{AlertNames: "("}, false},
		{"pattern escapes the anchors", InterrogationTriggerSettings{AlertNames: "A)|(?:B"}, false},
		{"pattern too long", InterrogationTriggerSettings{AlertNames: strings.Repeat("a", MaxInterrogationTriggerAlertNames+1)}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.s.Validate(); (err == nil) != tt.ok {
				t.Errorf("Validate() = %v, want ok=%v", err, tt.ok)
			}
		})
	}
}

func TestInterrogationTriggerSettingsAlertNamesRegexp(t *testing.T) {
	re, err := InterrogationTriggerSettings{AlertNames: "HighLatency|.*ErrorRate"}.AlertNamesRegexp()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"HighLatency": true, "ClaimsErrorRate": true, "HighLatencyP99": false, "ErrorRateHigh": false} {
		if re.MatchString(name) != want {
			t.Errorf("%q matched = %v, want %v", name, !want, want)
		}
	}
	if re, err := (InterrogationTriggerSettings{}).AlertNamesRegexp(); re != nil || err != nil {
		t.Errorf("empty pattern = %v, %v; want nil, nil", re, err)
	}
}

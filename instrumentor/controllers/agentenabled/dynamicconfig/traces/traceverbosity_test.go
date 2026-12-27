package traces

import (
	"testing"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/distros/distro"
)

func dnsRule(enabled bool) odigosv1.InstrumentationRule {
	return odigosv1.InstrumentationRule{Spec: odigosv1.InstrumentationRuleSpec{
		TraceVerbosity: &instrumentationrules.TraceVerbosity{
			Dns: &instrumentationrules.DnsTraceVerbosity{Enabled: &enabled},
		},
	}}
}

func TestCalculateTraceVerbosityConfigDns(t *testing.T) {
	d := &distro.OtelDistro{
		Language: common.JavascriptProgrammingLanguage,
		Traces:   &distro.Traces{TraceVerbosity: &distro.TraceVerbosity{}},
	}
	otherLanguageLibrary := odigosv1.InstrumentationRule{Spec: odigosv1.InstrumentationRuleSpec{
		TraceVerbosity: &instrumentationrules.TraceVerbosity{
			DisabledLibraries: []instrumentationrules.InstrumentationLibrary{{Language: common.GoProgrammingLanguage, LibraryName: "net/http"}},
		},
	}}

	tests := []struct {
		name  string
		rules []odigosv1.InstrumentationRule
		want  *bool
	}{
		{name: "no rule", rules: nil, want: nil},
		{name: "rule without dns", rules: []odigosv1.InstrumentationRule{otherLanguageLibrary}, want: nil},
		{name: "enabled", rules: []odigosv1.InstrumentationRule{dnsRule(true)}, want: ptr(true)},
		{name: "disabled", rules: []odigosv1.InstrumentationRule{dnsRule(false)}, want: ptr(false)},
		{name: "enabling wins", rules: []odigosv1.InstrumentationRule{dnsRule(false), dnsRule(true), dnsRule(false)}, want: ptr(true)},
		{name: "kept beside a rule of another language", rules: []odigosv1.InstrumentationRule{dnsRule(false), otherLanguageLibrary}, want: ptr(false)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CalculateTraceVerbosityConfig(d, &tt.rules)
			var gotEnabled *bool
			if got != nil && got.Dns != nil {
				gotEnabled = got.Dns.Enabled
			}
			if (gotEnabled == nil) != (tt.want == nil) || (gotEnabled != nil && *gotEnabled != *tt.want) {
				t.Errorf("dns enabled = %v, want %v", deref(gotEnabled), deref(tt.want))
			}
		})
	}
}

func tlsRule(enabled bool) odigosv1.InstrumentationRule {
	return odigosv1.InstrumentationRule{Spec: odigosv1.InstrumentationRuleSpec{
		TraceVerbosity: &instrumentationrules.TraceVerbosity{
			Tls: &instrumentationrules.TlsTraceVerbosity{Enabled: &enabled},
		},
	}}
}

func TestCalculateTraceVerbosityConfigTls(t *testing.T) {
	d := &distro.OtelDistro{
		Language: common.JavaProgrammingLanguage,
		Traces:   &distro.Traces{TraceVerbosity: &distro.TraceVerbosity{}},
	}

	tests := []struct {
		name    string
		rules   []odigosv1.InstrumentationRule
		wantTls *bool
		wantDns *bool
	}{
		{name: "enabled", rules: []odigosv1.InstrumentationRule{tlsRule(true)}, wantTls: ptr(true)},
		{name: "enabling wins", rules: []odigosv1.InstrumentationRule{tlsRule(false), tlsRule(true)}, wantTls: ptr(true)},
		{name: "independent of dns", rules: []odigosv1.InstrumentationRule{tlsRule(true), dnsRule(false)}, wantTls: ptr(true), wantDns: ptr(false)},
		{name: "dns only", rules: []odigosv1.InstrumentationRule{dnsRule(true)}, wantDns: ptr(true)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CalculateTraceVerbosityConfig(d, &tt.rules)
			var gotTls, gotDns *bool
			if got != nil && got.Tls != nil {
				gotTls = got.Tls.Enabled
			}
			if got != nil && got.Dns != nil {
				gotDns = got.Dns.Enabled
			}
			if (gotTls == nil) != (tt.wantTls == nil) || (gotTls != nil && *gotTls != *tt.wantTls) {
				t.Errorf("tls enabled = %v, want %v", deref(gotTls), deref(tt.wantTls))
			}
			if (gotDns == nil) != (tt.wantDns == nil) || (gotDns != nil && *gotDns != *tt.wantDns) {
				t.Errorf("dns enabled = %v, want %v", deref(gotDns), deref(tt.wantDns))
			}
		})
	}
}

func ptr(b bool) *bool { return &b }

func deref(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

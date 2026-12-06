package traces

import (
	"math/rand/v2"
	"slices"
	"testing"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/distros/distro"
	"github.com/stretchr/testify/require"
)

func customRule(ci *instrumentationrules.CustomInstrumentationsWithMetadata) odigosv1.InstrumentationRule {
	return odigosv1.InstrumentationRule{Spec: odigosv1.InstrumentationRuleSpec{CustomInstrumentations: ci}}
}

func TestCalculateCustomInstrumentationsConfigPython(t *testing.T) {
	supported := &distro.Traces{CustomInstrumentations: &distro.CustomInstrumentations{Supported: true}}
	pythonDistro := &distro.OtelDistro{Language: common.PythonProgrammingLanguage, Traces: supported}
	billing := instrumentationrules.PythonCustomProbe{Module: "app.billing", Qualname: "Invoice.calculate"}
	handler := instrumentationrules.PythonCustomProbe{Module: "__main__", Qualname: "handler"}
	rules := []odigosv1.InstrumentationRule{
		customRule(&instrumentationrules.CustomInstrumentationsWithMetadata{
			Python: []instrumentationrules.PythonCustomProbeWithMetadata{{
				PythonCustomProbe:   billing,
				CustomProbeMetadata: instrumentationrules.CustomProbeMetadata{Notes: "checkout"},
			}},
			Java: []instrumentationrules.JavaCustomProbeWithMetadata{{
				JavaCustomProbe: instrumentationrules.JavaCustomProbe{ClassName: "com.acme.Pricing", MethodName: "calculate"},
			}},
		}),
		customRule(nil),
		customRule(&instrumentationrules.CustomInstrumentationsWithMetadata{
			Python: []instrumentationrules.PythonCustomProbeWithMetadata{{PythonCustomProbe: handler}},
		}),
	}

	got := CalculateCustomInstrumentationsConfig(pythonDistro, &rules)
	require.Equal(t, &instrumentationrules.CustomInstrumentations{
		Python: []instrumentationrules.PythonCustomProbe{handler, billing},
	}, got)

	javaDistro := &distro.OtelDistro{Language: common.JavaProgrammingLanguage, Traces: supported}
	require.Empty(t, CalculateCustomInstrumentationsConfig(javaDistro, &rules).Python)

	unsupported := &distro.OtelDistro{Language: common.PythonProgrammingLanguage}
	require.Nil(t, CalculateCustomInstrumentationsConfig(unsupported, &rules))
}

// Every language's probes are collected once each and sorted, whatever order
// the rules and their probes come in.
func TestCalculateCustomInstrumentationsConfigDedupesAndSorts(t *testing.T) {
	supported := &distro.Traces{CustomInstrumentations: &distro.CustomInstrumentations{Supported: true}}
	ci := func(fill func(*instrumentationrules.CustomInstrumentationsWithMetadata)) odigosv1.InstrumentationRule {
		c := &instrumentationrules.CustomInstrumentationsWithMetadata{}
		fill(c)
		return customRule(c)
	}
	java := func(class, method string) instrumentationrules.JavaCustomProbeWithMetadata {
		return instrumentationrules.JavaCustomProbeWithMetadata{JavaCustomProbe: instrumentationrules.JavaCustomProbe{ClassName: class, MethodName: method}}
	}
	golang := func(pkg, fn, recv, method string) instrumentationrules.GolangCustomProbeWithMetadata {
		return instrumentationrules.GolangCustomProbeWithMetadata{GolangCustomProbe: instrumentationrules.GolangCustomProbe{
			PackageName: pkg, FunctionName: fn, ReceiverName: recv, ReceiverMethodName: method,
		}}
	}
	php := func(class, fn string) instrumentationrules.PhpCustomProbeWithMetadata {
		return instrumentationrules.PhpCustomProbeWithMetadata{PhpCustomProbe: instrumentationrules.PhpCustomProbe{ClassName: class, FunctionName: fn}}
	}
	cpp := func(sig string) instrumentationrules.CppCustomProbeWithMetadata {
		return instrumentationrules.CppCustomProbeWithMetadata{CppCustomProbe: instrumentationrules.CppCustomProbe{Signature: sig}}
	}
	python := func(module, qualname string, captures ...string) instrumentationrules.PythonCustomProbeWithMetadata {
		p := instrumentationrules.PythonCustomProbe{Module: module, Qualname: qualname}
		for _, c := range captures {
			p.Captures = append(p.Captures, instrumentationrules.PythonCapture{Path: c})
		}
		return instrumentationrules.PythonCustomProbeWithMetadata{PythonCustomProbe: p}
	}
	rules := []odigosv1.InstrumentationRule{
		ci(func(c *instrumentationrules.CustomInstrumentationsWithMetadata) {
			c.Java = append(c.Java, java("com.acme.Pricing", "calculate"), java("com.acme.Auth", "check"))
			c.Golang = append(c.Golang, golang("net/http", "", "response", "WriteHeader"), golang("net/http", "ListenAndServe", "", ""))
			c.Php = append(c.Php, php("Cart", "add"), php("", "checkout"))
			c.Cpp = append(c.Cpp, cpp("std::vector::push_back"), cpp("SSL_write"))
			c.Python = append(c.Python, python("app.billing", "Invoice.calculate", "return"), python("app.billing", "Invoice.calculate"))
		}),
		customRule(nil),
		ci(func(c *instrumentationrules.CustomInstrumentationsWithMetadata) {
			c.Java = append(c.Java, java("com.acme.Auth", "check"), java("com.acme.Auth", "authorize"))
			c.Golang = append(c.Golang, golang("net/http", "ListenAndServe", "", ""))
			c.Php = append(c.Php, php("", "checkout"))
			c.Cpp = append(c.Cpp, cpp("SSL_write"))
			c.Python = append(c.Python, python("app.billing", "Invoice.calculate"), python("__main__", "handler"))
		}),
	}
	want := map[common.ProgrammingLanguage]*instrumentationrules.CustomInstrumentations{
		common.JavaProgrammingLanguage: {Java: []instrumentationrules.JavaCustomProbe{
			{ClassName: "com.acme.Auth", MethodName: "authorize"},
			{ClassName: "com.acme.Auth", MethodName: "check"},
			{ClassName: "com.acme.Pricing", MethodName: "calculate"},
		}},
		common.GoProgrammingLanguage: {Golang: []instrumentationrules.GolangCustomProbe{
			{PackageName: "net/http", ReceiverName: "response", ReceiverMethodName: "WriteHeader"},
			{PackageName: "net/http", FunctionName: "ListenAndServe"},
		}},
		common.PhpProgrammingLanguage: {Php: []instrumentationrules.PhpCustomProbe{
			{FunctionName: "checkout"},
			{ClassName: "Cart", FunctionName: "add"},
		}},
		common.CPlusPlusProgrammingLanguage: {Cpp: []instrumentationrules.CppCustomProbe{
			{Signature: "SSL_write"},
			{Signature: "std::vector::push_back"},
		}},
		// Probes with different captures are different probes.
		common.PythonProgrammingLanguage: {Python: []instrumentationrules.PythonCustomProbe{
			{Module: "__main__", Qualname: "handler"},
			{Module: "app.billing", Qualname: "Invoice.calculate"},
			{Module: "app.billing", Qualname: "Invoice.calculate", Captures: []instrumentationrules.PythonCapture{{Path: "return"}}},
		}},
	}
	for lang, w := range want {
		d := &distro.OtelDistro{Language: lang, Traces: supported}
		require.Equal(t, w, CalculateCustomInstrumentationsConfig(d, &rules), lang)

		// The same rules in another order give the same config.
		for range 10 {
			shuffled := slices.Clone(rules)
			rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
			for i := range shuffled {
				if c := shuffled[i].Spec.CustomInstrumentations; c != nil {
					c = c.DeepCopy()
					rand.Shuffle(len(c.Java), func(i, j int) { c.Java[i], c.Java[j] = c.Java[j], c.Java[i] })
					rand.Shuffle(len(c.Python), func(i, j int) { c.Python[i], c.Python[j] = c.Python[j], c.Python[i] })
					shuffled[i].Spec.CustomInstrumentations = c
				}
			}
			require.Equal(t, w, CalculateCustomInstrumentationsConfig(d, &shuffled), lang)
		}
	}
}

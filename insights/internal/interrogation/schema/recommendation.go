// Package schema holds the custom probes interrogations recommend, as the
// model returns them, and maps them onto InstrumentationRule custom probes.
package schema

import (
	"fmt"
	"strings"
	"time"

	"github.com/odigos-io/odigos/common/api/instrumentationrules"
)

const (
	CategoryObservability = "observability"
	CategorySecurity      = "security"
	CategoryPerformance   = "performance"

	LangJava = "java"
	LangGo   = "go"
	LangPHP  = "php"
	LangCpp  = "cpp"
)

// Recommendation is one custom-probe suggestion.
type Recommendation struct {
	Category string `json:"category" jsonschema:"required,enum=observability,enum=security,enum=performance"`
	Function string `json:"function" jsonschema:"required"`
	Language string `json:"language" jsonschema:"required,enum=java,enum=go,enum=php,enum=cpp"`
	Probe    Probe  `json:"probe" jsonschema:"required"`
	// Why must cite evidence (function name and a call-graph edge).
	Why string `json:"why" jsonschema:"required" jsonschema_description:"1-2 sentences citing the exact function name plus a caller→callee edge from the evidence; say what the identifier and graph position imply. No vague domain filler."`
}

// Probe is the language-specific target, matching add_custom_instrumentation.
// All fields are required in model JSON (empty string when unused) for strict json_schema.
type Probe struct {
	ClassName          string `json:"className" jsonschema:"required"`
	MethodName         string `json:"methodName" jsonschema:"required"`
	PackageName        string `json:"packageName" jsonschema:"required"`
	FunctionName       string `json:"functionName" jsonschema:"required"`
	ReceiverName       string `json:"receiverName" jsonschema:"required"`
	ReceiverMethodName string `json:"receiverMethodName" jsonschema:"required"`
	Signature          string `json:"signature" jsonschema:"required"`
}

// ToCustomInstrumentationsAt maps one recommendation onto the rule probe
// types. Why, category and addedAt are stored on the probe; agents do not
// receive that metadata. A fixed addedAt makes rebuilding a rule from stored
// probes yield the same spec.
func (r Recommendation) ToCustomInstrumentationsAt(addedAt time.Time) (*instrumentationrules.CustomInstrumentationsWithMetadata, error) {
	meta := r.probeMetadata(addedAt)
	ci := &instrumentationrules.CustomInstrumentationsWithMetadata{}
	switch r.Language {
	case LangJava:
		ci.Java = []instrumentationrules.JavaCustomProbeWithMetadata{{
			JavaCustomProbe: instrumentationrules.JavaCustomProbe{
				ClassName:  r.Probe.ClassName,
				MethodName: r.Probe.MethodName,
			},
			CustomProbeMetadata: meta,
		}}
	case LangGo:
		ci.Golang = []instrumentationrules.GolangCustomProbeWithMetadata{{
			GolangCustomProbe: instrumentationrules.GolangCustomProbe{
				PackageName:        r.Probe.PackageName,
				FunctionName:       r.Probe.FunctionName,
				ReceiverName:       r.Probe.ReceiverName,
				ReceiverMethodName: r.Probe.ReceiverMethodName,
			},
			CustomProbeMetadata: meta,
		}}
	case LangPHP:
		ci.Php = []instrumentationrules.PhpCustomProbeWithMetadata{{
			PhpCustomProbe: instrumentationrules.PhpCustomProbe{
				ClassName:    r.Probe.ClassName,
				FunctionName: r.Probe.FunctionName,
			},
			CustomProbeMetadata: meta,
		}}
	case LangCpp:
		ci.Cpp = []instrumentationrules.CppCustomProbeWithMetadata{{
			CppCustomProbe:      instrumentationrules.CppCustomProbe{Signature: r.Probe.Signature},
			CustomProbeMetadata: meta,
		}}
	default:
		return nil, fmt.Errorf("unknown language %q", r.Language)
	}
	return ci, nil
}

func (r Recommendation) probeMetadata(addedAt time.Time) instrumentationrules.CustomProbeMetadata {
	return instrumentationrules.CustomProbeMetadata{
		Notes:    strings.TrimSpace(r.Why),
		Category: instrumentationrules.CustomProbeCategory(r.Category),
		AddedAt:  addedAt.UTC().Format(time.RFC3339),
	}
}

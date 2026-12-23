// Package schema holds the parts of the model's request and reply that the
// interrogation workflow and its blocks share, and maps the custom probes the
// model recommends onto InstrumentationRule custom probes.
package schema

import (
	"errors"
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

// Version is the only schemaVersion a reply may carry.
const Version = "1"

// MaxPerCategory is how many recommendations of one category a reply may hold.
const MaxPerCategory = 5

// AnalysisResponse is the probes part of the model's reply.
type AnalysisResponse struct {
	SchemaVersion string `json:"schemaVersion" jsonschema:"required,enum=1"`
	TransactionID string `json:"transactionId" jsonschema:"required"`
	// maxItems=15 is the per-category cap (5×3); Validate enforces it as well.
	Recommendations []Recommendation `json:"recommendations" jsonschema:"required,maxItems=15"`
}

// Validate checks the version, the recommendations and their per-category
// cap.
func (r *AnalysisResponse) Validate() error {
	if r.SchemaVersion != Version {
		return fmt.Errorf("unsupported schemaVersion %q (want %q)", r.SchemaVersion, Version)
	}
	if strings.TrimSpace(r.TransactionID) == "" {
		return errors.New("transactionId is required")
	}
	counts := map[string]int{}
	for i, rec := range r.Recommendations {
		if err := rec.validate(); err != nil {
			return fmt.Errorf("recommendations[%d]: %w", i, err)
		}
		counts[rec.Category]++
		if counts[rec.Category] > MaxPerCategory {
			return fmt.Errorf("more than %d recommendations for category %q", MaxPerCategory, rec.Category)
		}
	}
	return nil
}

// Recommendation is one custom-probe suggestion.
type Recommendation struct {
	Category string `json:"category" jsonschema:"required,enum=observability,enum=security,enum=performance"`
	Function string `json:"function" jsonschema:"required"`
	Language string `json:"language" jsonschema:"required,enum=java,enum=go,enum=php,enum=cpp"`
	Probe    Probe  `json:"probe" jsonschema:"required"`
	// Reason must cite evidence (function name and a call-graph edge).
	Reason string `json:"reason" jsonschema:"required" jsonschema_description:"1-2 sentences citing the exact function name plus a caller→callee edge from the evidence; say what the identifier and graph position imply. No vague domain filler."`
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

// validate checks the category, the required text and the probe's shape.
func (r Recommendation) validate() error {
	switch r.Category {
	case CategoryObservability, CategorySecurity, CategoryPerformance:
	default:
		return fmt.Errorf("unknown category %q", r.Category)
	}
	if strings.TrimSpace(r.Function) == "" {
		return fmt.Errorf("function is required")
	}
	if strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("reason is required")
	}
	ci, err := r.ToCustomInstrumentationsAt(time.Now())
	if err != nil {
		return err
	}
	if err := ci.Verify(); err != nil {
		return err
	}
	if r.Language == LangCpp {
		if err := ci.Cpp[0].Verify(); err != nil {
			return err
		}
	}
	return nil
}

// ToCustomInstrumentationsAt maps one recommendation onto the rule probe
// types. Reason, category and addedAt are stored on the probe; agents do not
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
		Notes:    strings.TrimSpace(r.Reason),
		Category: instrumentationrules.CustomProbeCategory(r.Category),
		AddedAt:  addedAt.UTC().Format(time.RFC3339),
	}
}

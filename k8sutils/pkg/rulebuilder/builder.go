// Package rulebuilder turns the arguments of a tool call that creates an
// InstrumentationRule into the parts of its spec. The Odigos MCP server and
// the Insights interrogation agent both build rules with it.
package rulebuilder

import (
	"encoding/json"
	"errors"
	"fmt"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
)

// Probe languages.
const (
	LanguageJava   = "java"
	LanguageGo     = "go"
	LanguageCpp    = "cpp"
	LanguagePhp    = "php"
	LanguagePython = "python"
)

// Rule types.
const (
	RuleTypeHeaders        = "headers"
	RuleTypePayload        = "payload"
	RuleTypeCodeAttributes = "code_attributes"
	RuleTypeTraceConfig    = "trace_config"
	RuleTypeEbpfLogCapture = "ebpf_log_capture"
	RuleTypeKernelTraces   = "kernel_traces"
	RuleTypeTraceVerbosity = "trace_verbosity"
)

// ErrUnknownLanguage is a probe language BuildCustomInstrumentation does not
// build.
var ErrUnknownLanguage = errors.New("unknown language")

// BuildCustomInstrumentation is the probe args describe, and a one-line
// summary of its target.
func BuildCustomInstrumentation(args map[string]any) (*instrumentationrules.CustomInstrumentationsWithMetadata, string, error) {
	ci := &instrumentationrules.CustomInstrumentationsWithMetadata{}
	language := stringArg(args, "language")
	switch language {
	case LanguageJava:
		probe := instrumentationrules.JavaCustomProbeWithMetadata{
			JavaCustomProbe: instrumentationrules.JavaCustomProbe{
				ClassName:  stringArg(args, "class_name"),
				MethodName: stringArg(args, "method_name"),
			},
		}
		if err := probe.Verify(); err != nil {
			return nil, "", fmt.Errorf("invalid java probe: %w", err)
		}
		ci.Java = []instrumentationrules.JavaCustomProbeWithMetadata{probe}
		return ci, probe.String(), nil
	case LanguageGo:
		probe := instrumentationrules.GolangCustomProbeWithMetadata{
			GolangCustomProbe: instrumentationrules.GolangCustomProbe{
				PackageName:        stringArg(args, "package_name"),
				FunctionName:       stringArg(args, "function_name"),
				ReceiverName:       stringArg(args, "receiver_name"),
				ReceiverMethodName: stringArg(args, "receiver_method_name"),
			},
		}
		if err := probe.Verify(); err != nil {
			return nil, "", fmt.Errorf("invalid go probe: %w", err)
		}
		ci.Golang = []instrumentationrules.GolangCustomProbeWithMetadata{probe}
		if probe.FunctionName != "" {
			return ci, fmt.Sprintf("%s.%s", probe.PackageName, probe.FunctionName), nil
		}
		return ci, fmt.Sprintf("%s.(%s).%s", probe.PackageName, probe.ReceiverName, probe.ReceiverMethodName), nil
	case LanguageCpp:
		probe := instrumentationrules.CppCustomProbeWithMetadata{
			CppCustomProbe: instrumentationrules.CppCustomProbe{Signature: stringArg(args, "signature")},
		}
		if err := probe.Verify(); err != nil {
			return nil, "", fmt.Errorf("invalid cpp probe: %w", err)
		}
		ci.Cpp = []instrumentationrules.CppCustomProbeWithMetadata{probe}
		return ci, probe.Signature, nil
	case LanguagePhp:
		probe := instrumentationrules.PhpCustomProbeWithMetadata{
			PhpCustomProbe: instrumentationrules.PhpCustomProbe{
				ClassName:    stringArg(args, "class_name"),
				FunctionName: stringArg(args, "function_name"),
			},
		}
		if err := probe.Verify(); err != nil {
			return nil, "", fmt.Errorf("invalid php probe: %w", err)
		}
		ci.Php = []instrumentationrules.PhpCustomProbeWithMetadata{probe}
		return ci, probe.String(), nil
	case LanguagePython:
		var captures []instrumentationrules.PythonCapture
		if _, err := decodeArg(args, "captures", &captures); err != nil {
			return nil, "", fmt.Errorf("invalid python captures: %w", err)
		}
		probe := instrumentationrules.PythonCustomProbeWithMetadata{
			PythonCustomProbe: instrumentationrules.PythonCustomProbe{
				Module:   stringArg(args, "module"),
				Qualname: stringArg(args, "qualname"),
				Captures: captures,
			},
		}
		if err := probe.Verify(); err != nil {
			return nil, "", fmt.Errorf("invalid python probe: %w", err)
		}
		ci.Python = []instrumentationrules.PythonCustomProbeWithMetadata{probe}
		return ci, probe.String(), nil
	}
	return nil, "", fmt.Errorf("%w %q", ErrUnknownLanguage, language)
}

// ApplyRuleType writes the sub-config of ruleType from args into spec,
// replacing the one there. It checks that args name what the type needs.
func ApplyRuleType(args map[string]any, ruleType string, spec *odigosv1.InstrumentationRuleSpec) error {
	switch ruleType {
	case RuleTypeHeaders:
		keys := stringSliceArg(args, "header_keys")
		if len(keys) == 0 {
			return errors.New("headers requires non-empty header_keys")
		}
		spec.HeadersCollection = &instrumentationrules.HttpHeadersCollection{HeaderKeys: keys}
	case RuleTypePayload:
		httpReq := boolArg(args, "http_request")
		httpResp := boolArg(args, "http_response")
		dbQuery := boolArg(args, "db_query")
		messaging := boolArg(args, "messaging")
		if !httpReq && !httpResp && !dbQuery && !messaging {
			return errors.New("payload requires at least one of http_request, http_response, db_query, messaging")
		}
		maxLen := int64ArgPtr(args, "max_payload_length")
		pc := &instrumentationrules.PayloadCollection{}
		if httpReq {
			pc.HttpRequest = &instrumentationrules.HttpPayloadCollection{MaxPayloadLength: maxLen}
		}
		if httpResp {
			pc.HttpResponse = &instrumentationrules.HttpPayloadCollection{MaxPayloadLength: maxLen}
		}
		if dbQuery {
			pc.DbQuery = &instrumentationrules.DbQueryPayloadCollection{MaxPayloadLength: maxLen}
		}
		if messaging {
			pc.Messaging = &instrumentationrules.MessagingPayloadCollection{MaxPayloadLength: maxLen}
		}
		spec.PayloadCollection = pc
	case RuleTypeCodeAttributes:
		ca := &instrumentationrules.CodeAttributes{
			Column:     boolArgPtr(args, "code_column"),
			FilePath:   boolArgPtr(args, "code_filepath"),
			Function:   boolArgPtr(args, "code_function"),
			LineNumber: boolArgPtr(args, "code_lineno"),
			Namespace:  boolArgPtr(args, "code_namespace"),
			Stacktrace: boolArgPtr(args, "code_stacktrace"),
		}
		if ca.Column == nil && ca.FilePath == nil && ca.Function == nil && ca.LineNumber == nil && ca.Namespace == nil && ca.Stacktrace == nil {
			return errors.New("code_attributes requires at least one code_* flag")
		}
		spec.CodeAttributes = ca
	case RuleTypeTraceConfig:
		disabled := boolArgPtr(args, "trace_disabled")
		if disabled == nil {
			return errors.New("trace_config requires trace_disabled")
		}
		spec.TraceConfig = &instrumentationrules.TraceConfig{Disabled: disabled}
	case RuleTypeEbpfLogCapture:
		enabled := boolArgPtr(args, "ebpf_log_capture_enabled")
		if enabled == nil {
			return errors.New("ebpf_log_capture requires ebpf_log_capture_enabled")
		}
		spec.EbpfLogCapture = &instrumentationrules.EbpfLogCapture{Enabled: enabled}
	case RuleTypeKernelTraces:
		kt := &instrumentationrules.KernelTraces{}
		if boolArg(args, "kernel_cpu_delay") {
			kt.CPUDelay = &instrumentationrules.KernelCPUDelayTraces{}
		}
		if boolArg(args, "kernel_filesystem") {
			kt.Filesystem = &instrumentationrules.KernelFilesystemTraces{}
		}
		if boolArg(args, "kernel_subprocesses") {
			kt.Subprocesses = &instrumentationrules.KernelSubprocessTraces{RecordCommandArgs: boolArgPtr(args, "kernel_record_command_args")}
		}
		if boolArg(args, "kernel_network") {
			kt.Network = &instrumentationrules.KernelNetworkTraces{}
		}
		if kt.CPUDelay == nil && kt.Filesystem == nil && kt.Subprocesses == nil && kt.Network == nil {
			return errors.New("kernel_traces requires at least one of kernel_cpu_delay, kernel_filesystem, kernel_subprocesses, kernel_network")
		}
		spec.KernelTraces = kt
	case RuleTypeTraceVerbosity:
		// ApplyAdvancedFields writes the settings; the type only names them.
		if args["trace_verbosity_enabled_libraries"] == nil && args["trace_verbosity_disabled_libraries"] == nil &&
			boolArgPtr(args, "trace_verbosity_dns") == nil && boolArgPtr(args, "trace_verbosity_tls") == nil {
			return errors.New("trace_verbosity requires trace_verbosity_enabled_libraries, trace_verbosity_disabled_libraries, trace_verbosity_dns or trace_verbosity_tls")
		}
	default:
		return fmt.Errorf("unknown rule_type %q", ruleType)
	}
	return nil
}

// ApplyAdvancedFields writes the fields that apply to any rule type:
// instrumentation_libraries, otel_distros and trace_verbosity_*. It records
// every field it sets in changed, when that is not nil, so an update can tell
// whether it changed anything.
func ApplyAdvancedFields(args map[string]any, spec *odigosv1.InstrumentationRuleSpec, changed map[string]any) error {
	mark := func(k string, v any) {
		if changed != nil {
			changed[k] = v
		}
	}
	var libs []odigosv1.InstrumentationLibraryGlobalId
	if ok, err := decodeArg(args, "instrumentation_libraries", &libs); err != nil {
		return err
	} else if ok {
		spec.InstrumentationLibraries = &libs
		mark("instrumentationLibraries", len(libs))
	}
	if names := stringSliceArg(args, "otel_distros"); len(names) > 0 {
		spec.OtelDistros = &instrumentationrules.OtelDistros{OtelDistroNames: names}
		mark("otelDistros", names)
	}
	var disabled, enabled []instrumentationrules.InstrumentationLibrary
	hasDis, err := decodeArg(args, "trace_verbosity_disabled_libraries", &disabled)
	if err != nil {
		return err
	}
	hasEna, err := decodeArg(args, "trace_verbosity_enabled_libraries", &enabled)
	if err != nil {
		return err
	}
	dns := boolArgPtr(args, "trace_verbosity_dns")
	tls := boolArgPtr(args, "trace_verbosity_tls")
	if hasDis || hasEna || dns != nil || tls != nil {
		tv := &instrumentationrules.TraceVerbosity{DisabledLibraries: disabled, EnabledLibraries: enabled}
		if dns != nil {
			tv.Dns = &instrumentationrules.DnsTraceVerbosity{Enabled: dns}
		}
		if tls != nil {
			tv.Tls = &instrumentationrules.TlsTraceVerbosity{Enabled: tls}
		}
		spec.TraceVerbosity = tv
		mark("traceVerbosity", true)
	}
	return nil
}

func stringArg(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func boolArg(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

// boolArgPtr is nil when key is absent, to tell unset from false.
func boolArgPtr(args map[string]any, key string) *bool {
	if b, ok := args[key].(bool); ok {
		return &b
	}
	return nil
}

func int64ArgPtr(args map[string]any, key string) *int64 {
	if f, ok := args[key].(float64); ok {
		i := int64(f)
		return &i
	}
	return nil
}

// stringSliceArg is nil unless key holds strings only.
func stringSliceArg(args map[string]any, key string) []string {
	switch v := args[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil
			}
			out = append(out, s)
		}
		return out
	}
	return nil
}

// decodeArg decodes key into out through JSON, so the API types check it. It
// reports whether key was present.
func decodeArg(args map[string]any, key string, out any) (bool, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return false, nil
	}
	buf, err := json.Marshal(raw)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(buf, out); err != nil {
		return false, fmt.Errorf("invalid %q: %w", key, err)
	}
	return true, nil
}

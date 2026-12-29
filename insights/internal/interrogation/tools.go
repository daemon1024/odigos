package interrogation

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/common/interrogation"
	"github.com/odigos-io/odigos/k8sutils/pkg/rulebuilder"
	"github.com/odigos-io/odigos/k8sutils/pkg/workload"

	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	apstore "github.com/odigos-io/odigos/insights/internal/interrogation/store"
)

// The tools the analyze agent may call to make and list the run's changes.
const (
	toolAddCustomInstrumentation = "add_custom_instrumentation"
	toolCreateRule               = "create_instrumentation_rule"
	toolListChanges              = "list_interrogation_changes"
)

// workloadArgs scope a rule. A run's rules are scoped to its workload,
// whatever a call sends.
var workloadArgs = []string{"workload_namespace", "workload_kind", "workload_name"}

// kindArgs are the arguments a call may send for each kind, besides reason
// and create_instrumentation_rule's rule_type. Anything else is refused: an
// argument that turns data off, restarts the workload, records values a
// person did not opt in to, or reaches beyond the run's workload.
var kindArgs = map[rules.Kind][]string{
	rules.KindCustomInstrumentation: {"language", "class_name", "method_name"},
	rules.KindKernelSpans:           {"kernel_cpu_delay", "kernel_filesystem", "kernel_subprocesses", "kernel_network"},
	rules.KindPayloadCollection:     {"http_request", "http_response", "db_query", "messaging", "max_payload_length"},
	rules.KindHeadersCollection:     {"header_keys"},
	rules.KindCodeAttributes:        {"code_column", "code_filepath", "code_function", "code_lineno", "code_namespace", "code_stacktrace"},
	rules.KindTraceVerbosity:        {"trace_verbosity_enabled_libraries", "trace_verbosity_dns", "trace_verbosity_tls"},
}

// Limits on what a call may ask for. The UI's MCP tools, used by people,
// keep the builder's own.
const (
	// MaxReason bounds a change's reason, in characters: a longer reason is cut.
	MaxReason = 500
	// maxPayloadLength is payloadcache.MaxTotalSize of odigos-io/ebpf-core,
	// the most an eBPF agent hands over of one payload.
	maxPayloadLength = 64 << 10
	maxHeaderKeys    = 10
)

var reasonSchema = &jsonschema.Schema{
	Type:        "string",
	Description: "Why this change helps answer the question, in 1-2 sentences grounded in the evidence: for a probe, the function and a caller→callee edge; for a rule, the spans or timings it explains.",
}

// ruleTypeDescriptions describe each kind's rule_type to the model.
var ruleTypeDescriptions = map[rules.Kind]string{
	rules.KindKernelSpans:       "'kernel_traces' (add kernel spans under the request being served: CPU throttling/contention waits, file opens, subprocesses, network operations such as opening TCP connections)",
	rules.KindPayloadCollection: "'payload' (collect HTTP request/response, DB query, or messaging/Kafka payloads)",
	rules.KindHeadersCollection: "'headers' (collect HTTP header keys)",
	rules.KindCodeAttributes:    "'code_attributes' (toggle code.* span attributes)",
	rules.KindTraceVerbosity:    "'trace_verbosity' (turn on spans that are off by default: DNS lookups with trace_verbosity_dns, TLS handshakes with trace_verbosity_tls, other libraries by name with trace_verbosity_enabled_libraries)",
}

// argSchemas are the schemas of the arguments in kindArgs.
var argSchemas = map[string]*jsonschema.Schema{
	"language":                          {Type: "string", Description: "One of: java."},
	"class_name":                        {Type: "string", Description: "java: fully-qualified class name."},
	"method_name":                       {Type: "string", Description: "java: method name to instrument."},
	"kernel_cpu_delay":                  {Type: "boolean", Description: "kernel_traces: span for each wait of 1 ms or more for a CPU while handling a request (cpu throttling or cpu contention)."},
	"kernel_filesystem":                 {Type: "boolean", Description: "kernel_traces: span for each file the application opens or changes the permissions of."},
	"kernel_subprocesses":               {Type: "boolean", Description: "kernel_traces: span for each process the application starts."},
	"kernel_network":                    {Type: "boolean", Description: "kernel_traces: span for each network operation of the application while handling a request, such as opening a TCP connection."},
	"http_request":                      {Type: "boolean", Description: "payload: collect HTTP request body."},
	"http_response":                     {Type: "boolean", Description: "payload: collect HTTP response body."},
	"db_query":                          {Type: "boolean", Description: "payload: collect DB query payloads."},
	"messaging":                         {Type: "boolean", Description: "payload: collect messaging/Kafka payloads."},
	"max_payload_length":                {Type: "number", Description: "payload: optional max payload length (bytes) applied to every enabled payload collector."},
	"header_keys":                       {Type: "array", Description: `headers: HTTP header keys to collect, e.g. ["X-Trace-Id"].`, Items: &jsonschema.Schema{Type: "string"}},
	"code_column":                       {Type: "boolean", Description: "code_attributes: record code.column."},
	"code_filepath":                     {Type: "boolean", Description: "code_attributes: record code.filepath."},
	"code_function":                     {Type: "boolean", Description: "code_attributes: record code.function."},
	"code_lineno":                       {Type: "boolean", Description: "code_attributes: record code.lineno."},
	"code_namespace":                    {Type: "boolean", Description: "code_attributes: record code.namespace."},
	"code_stacktrace":                   {Type: "boolean", Description: "code_attributes: record code.stacktrace."},
	"trace_verbosity_enabled_libraries": {Type: "array", Description: "Optional: array of {Language, libraryName} — enable libraries that are off by default. Name only a library you know is off by default and whose full scope name you know; libraries already producing spans need nothing. For DNS lookups and TLS handshakes use trace_verbosity_dns / trace_verbosity_tls instead, with no libraries.", Items: librarySchema},
	"trace_verbosity_dns":               {Type: "boolean", Description: "trace_verbosity: true records a span for each DNS lookup (host name to addresses) in every language, whichever library makes it. Send true, or leave it out."},
	"trace_verbosity_tls":               {Type: "boolean", Description: "trace_verbosity: true records a span for each TLS handshake (negotiating an encrypted connection) in every language, whichever library makes it. Send true, or leave it out: an unencrypted call has no handshake."},
}

// javaScopePrefix begins the instrumentation scope of every java-ebpf library,
// the only Java agent whose transactions a run reads.
const javaScopePrefix = "github.com/odigos-io/ebpf-java-instrumentation/"

// libraryLanguages are the languages a trace verbosity library may name: the
// ones with instrumentation libraries, all in the CRD's enum.
var libraryLanguages = []common.ProgrammingLanguage{
	common.JavaProgrammingLanguage,
	common.PythonProgrammingLanguage,
	common.GoProgrammingLanguage,
	common.DotNetProgrammingLanguage,
	common.JavascriptProgrammingLanguage,
	common.PhpProgrammingLanguage,
	common.RubyProgrammingLanguage,
	common.RustProgrammingLanguage,
	common.CPlusPlusProgrammingLanguage,
}

func libraryLanguageNames() []string {
	out := make([]string, len(libraryLanguages))
	for i, l := range libraryLanguages {
		out[i] = string(l)
	}
	return out
}

func libraryLanguageValues() []any {
	out := make([]any, len(libraryLanguages))
	for i, l := range libraryLanguageNames() {
		out[i] = l
	}
	return out
}

// librarySchema is an instrumentationrules.InstrumentationLibrary.
var librarySchema = &jsonschema.Schema{
	Type: "object",
	Properties: map[string]*jsonschema.Schema{
		"Language":    {Type: "string", Description: "Lowercase.", Enum: libraryLanguageValues()},
		"libraryName": {Type: "string", Description: "The library's full instrumentation scope name, exactly as on its spans, never a short name. java: starts with " + javaScopePrefix + "."},
	},
	Required:   []string{"Language", "libraryName"},
}

// notAllowedDetail names arg and, when it belongs to another kind of change,
// how to ask for it: one call makes one rule of one kind.
func notAllowedDetail(st *State, arg string) string {
	for _, k := range rules.Kinds {
		if !slices.Contains(kindArgs[k], arg) {
			continue
		}
		if !allows(st, k) {
			return fmt.Sprintf("%s makes a %s change, which this run may not make", arg, k)
		}
		if k == rules.KindCustomInstrumentation {
			return fmt.Sprintf("%s belongs to %s: make a separate call to it", arg, toolAddCustomInstrumentation)
		}
		return fmt.Sprintf("%s belongs to rule_type '%s': make a separate %s call for it", arg, k.RuleType(), toolCreateRule)
	}
	return arg
}

// refusal is why a change is refused: a Refused* reason and a detail.
type refusal struct {
	reason, detail string
}

// changer checks and creates a run's changes, for the analyze agent's tools
// and for the recommendations of a block.
type changer struct {
	loop    Loop
	store   Evidence
	control func(ctx context.Context, id string) (Control, error)
	locks   runLocks
}

// offSwitches are the arguments that turn spans on when true. A run never
// turns data off, so false asks for nothing.
var offSwitches = map[rules.Kind][]string{
	rules.KindTraceVerbosity: {"trace_verbosity_dns", "trace_verbosity_tls"},
}

// withoutOffSwitches is args without the offSwitches of kind that are false,
// as if the model had left them out. The rule builder would read false as
// turning the spans off.
func withoutOffSwitches(kind rules.Kind, args map[string]any) map[string]any {
	out, cloned := args, false
	for _, k := range offSwitches[kind] {
		if v, ok := args[k]; ok && v == false {
			if !cloned {
				out, cloned = maps.Clone(args), true
			}
			delete(out, k)
		}
	}
	return out
}

// check decides whether the run may create a rule of kind from args, named
// name. It returns the rule to create, or why it is refused. A rule of that
// name that exists already is the one an earlier attempt of the same call
// created, and is returned as it is.
func (c *changer) check(ctx context.Context, st *State, kind rules.Kind, args map[string]any, name string, now time.Time) (*rules.Change, *odigosv1.InstrumentationRule, *refusal, error) {
	refuse := func(reason, detail string) (*rules.Change, *odigosv1.InstrumentationRule, *refusal, error) {
		return nil, nil, &refusal{reason, detail}, nil
	}
	if !allows(st, kind) {
		return refuse(RefusedKindNotAllowed, string(kind))
	}
	ctl, err := c.control(ctx, st.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	deadline := st.StartedAt.Add(time.Duration(st.Request.Budget.TimeLimitSeconds+ctl.ExtendedSeconds) * time.Second)
	if ctl.Stop != nil || terminal(st.Status) || !now.Before(deadline) {
		return refuse(RefusedRunNotOpen, "")
	}
	if st.Final {
		return refuse(RefusedFinalRound, "")
	}
	src := k8sSource(st)
	if src.Namespace == "" || src.Kind == "" || src.Name == "" {
		return refuse(RefusedNotAWorkload, "")
	}
	args = withoutOffSwitches(kind, args)
	for _, k := range sortedKeys(args) {
		if k != "reason" && k != "rule_type" && !slices.Contains(workloadArgs, k) && !slices.Contains(kindArgs[kind], k) {
			return refuse(RefusedArgumentNotAllowed, notAllowedDetail(st, k))
		}
	}
	if r := checkValues(kind, args); r != nil {
		return refuse(r.reason, r.detail)
	}

	rs, err := c.loop.RunRules(ctx, st.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	if i := slices.IndexFunc(rs, func(r odigosv1.InstrumentationRule) bool { return r.Name == name }); i >= 0 {
		return nil, &rs[i], nil, nil
	}

	ch := &rules.Change{
		InterrogationID: st.ID, Round: st.Round, Kind: kind,
		Workload: k8sconsts.PodWorkload{Namespace: src.Namespace, Kind: workload.WorkloadKindFromString(src.Kind), Name: src.Name},
	}
	ch.Reason, _ = args["reason"].(string)
	if kind == rules.KindCustomInstrumentation {
		if lang, _ := args["language"].(string); lang != rulebuilder.LanguageJava {
			// Call trees, the only evidence a probe is checked against, come
			// from the Java agent.
			return refuse(RefusedUnsupportedLanguage, lang)
		}
		ci, target, err := rulebuilder.BuildCustomInstrumentation(args)
		if err != nil {
			return refuse(RefusedInvalidArguments, err.Error())
		}
		if r, err := c.checkProbe(ctx, st, rs, target); r != nil || err != nil {
			return nil, nil, r, err
		}
		ch.Spec.CustomInstrumentations, ch.Summary = ci, target
	} else {
		if err := rulebuilder.ApplyRuleType(args, kind.RuleType(), &ch.Spec); err != nil {
			return refuse(RefusedInvalidArguments, err.Error())
		}
		if err := rulebuilder.ApplyAdvancedFields(args, &ch.Spec, nil); err != nil {
			return refuse(RefusedInvalidArguments, err.Error())
		}
		ch.Summary = argsSummary(changeArgs(args))
	}
	if changesLeft(st, rs) == 0 {
		return refuse(RefusedBudgetUsed, fmt.Sprintf("%d changes", st.Request.Budget.MaxChanges))
	}
	return ch, nil, nil, nil
}

// checkValues refuses what the builder accepts but no run may ask for: a
// payload length past what an agent hands over, many headers, and a trace
// verbosity rule that enables nothing.
func checkValues(kind rules.Kind, args map[string]any) *refusal {
	switch kind {
	case rules.KindPayloadCollection:
		if v, ok := args["max_payload_length"]; ok {
			if n, _ := v.(float64); n != math.Trunc(n) || n < 1 || n > maxPayloadLength {
				return &refusal{RefusedInvalidArguments, fmt.Sprintf("max_payload_length must be a whole number of bytes from 1 to %d", maxPayloadLength)}
			}
		}
	case rules.KindHeadersCollection:
		if keys, _ := args["header_keys"].([]any); len(keys) > maxHeaderKeys {
			return &refusal{RefusedInvalidArguments, fmt.Sprintf("at most %d header_keys", maxHeaderKeys)}
		}
	case rules.KindTraceVerbosity:
		// dns and tls may only turn spans on, like the rest of a run's changes;
		// check has left out a false one.
		for _, k := range offSwitches[kind] {
			if v, ok := args[k]; ok && v != true {
				return &refusal{RefusedInvalidArguments, k + " may only be true"}
			}
		}
		libs, _ := args["trace_verbosity_enabled_libraries"].([]any)
		if len(libs) == 0 {
			if args["trace_verbosity_dns"] == true || args["trace_verbosity_tls"] == true {
				return nil
			}
			return &refusal{RefusedInvalidArguments, "trace_verbosity needs trace_verbosity_enabled_libraries naming at least one library, trace_verbosity_dns or trace_verbosity_tls"}
		}
		// A library without its language or name enables nothing.
		var named []instrumentationrules.InstrumentationLibrary
		b, err := json.Marshal(libs)
		if err == nil {
			err = json.Unmarshal(b, &named)
		}
		unnamed := func(l instrumentationrules.InstrumentationLibrary) bool {
			return l.Language == "" || l.LibraryName == ""
		}
		if err != nil || slices.ContainsFunc(named, unnamed) {
			return &refusal{RefusedInvalidArguments, "each of trace_verbosity_enabled_libraries must name its Language and libraryName"}
		}
		for _, l := range named {
			if !slices.Contains(libraryLanguages, l.Language) {
				return &refusal{RefusedInvalidArguments, fmt.Sprintf("Language %q is not one of %s", l.Language, strings.Join(libraryLanguageNames(), ", "))}
			}
			if l.Language == common.JavaProgrammingLanguage && !strings.HasPrefix(l.LibraryName, javaScopePrefix) {
				return &refusal{RefusedInvalidArguments, fmt.Sprintf("java libraryName %q is not a scope name: it starts with %s (for DNS and TLS use trace_verbosity_dns / trace_verbosity_tls)", l.LibraryName, javaScopePrefix)}
			}
		}
	default:
	}
	return nil
}

// checkProbe refuses a Java probe on target that the evidence does not show
// as application code in the run's scope, that another enabled rule already
// has, or that the run created already. A failed read is an error, not a
// refusal: the call may be made again.
func (c *changer) checkProbe(ctx context.Context, st *State, rs []odigosv1.InstrumentationRule, target string) (*refusal, error) {
	source := workloadSource(st)
	ic, err := c.loop.InstrumentationConfig(ctx, source)
	if err != nil {
		return nil, err
	}
	if ic == nil {
		return &refusal{RefusedNotInstrumented, ""}, nil
	}
	found, matched, err := findInCallGraph(ctx, c.store, source, st.Transactions, target)
	switch {
	case err != nil:
		return nil, err
	case !found && matched:
		return &refusal{RefusedNotApplicationCode, target}, nil
	case !found:
		return &refusal{RefusedNotInCallGraph, target}, nil
	}
	own := make([]string, 0, len(rs))
	for i := range rs {
		own = append(own, rs[i].Name)
		if slices.Contains(rules.JavaTargets(&rs[i]), target) {
			return &refusal{RefusedAlreadyCreated, rs[i].Name}, nil
		}
	}
	for _, ch := range st.Changes {
		if ch.Refused == "" && ch.Target == target {
			return &refusal{RefusedAlreadyCreated, ch.Name}, nil
		}
	}
	probes, err := c.loop.ProbesInEffect(ctx, source)
	if err != nil {
		return nil, err
	}
	for _, p := range probes {
		if p.Language == rulebuilder.LanguageJava && p.Target == target && !slices.Contains(own, p.Object) {
			return &refusal{RefusedAlreadyProbed, p.RuleName}, nil
		}
	}
	return nil, nil
}

// make checks a change and creates it, holding the run's lock across both,
// so the budget counts the rules of every call before it. It returns the
// change as the run records it.
func (c *changer) make(ctx context.Context, st *State, kind rules.Kind, args map[string]any, name, refusedID string, now time.Time) (Change, error) {
	unlock := c.locks.lock(st.ID)
	defer unlock()
	if reason, ok := args["reason"].(string); ok {
		args = maps.Clone(args)
		args["reason"] = cut(reason, MaxReason)
	}
	rec := Change{Name: name, Kind: kind, Round: st.Round, CreatedAt: now}
	rec.Reason, _ = args["reason"].(string)
	if kind == rules.KindCustomInstrumentation {
		rec.Language, _ = args["language"].(string)
		rec.Target = javaTarget(args)
	} else {
		rec.Args = changeArgs(args)
	}
	ch, existing, ref, err := c.check(ctx, st, kind, args, name, now)
	switch {
	case err != nil:
		return Change{}, err
	case ref != nil:
		rec.Name, rec.Refused, rec.Detail = refusedID, ref.reason, ref.detail
	case existing == nil:
		err := c.loop.CreateRule(ctx, rules.New(name, *ch))
		// The API server refuses what checkValues let through: a retry sends
		// the same rule, so the model is told why instead.
		if apierrors.IsInvalid(err) {
			rec.Name, rec.Refused, rec.Detail = refusedID, RefusedInvalidArguments, err.Error()
		} else if err != nil {
			return Change{}, err
		}
	}
	return rec, nil
}

// javaTarget is the function a Java probe's arguments name, as Class.method.
func javaTarget(args map[string]any) string {
	class, _ := args["class_name"].(string)
	method, _ := args["method_name"].(string)
	if class == "" || method == "" {
		return ""
	}
	return class + "." + method
}

// argsSummary is a rule's arguments in one line, for its spec.ruleName.
func argsSummary(args map[string]any) string {
	delete(args, "rule_type")
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	return string(b)
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// findInCallGraph reports whether target is an app frame in the call tree of
// one of the run's transactions: the application's code or a library it
// calls, as interrogation.ClassifyFrame tells them apart from runtime and
// agent frames. matched reports whether it was found at all.
func findInCallGraph(ctx context.Context, store Evidence, w apstore.SourceKey, txs []TransactionSummary, target string) (found, matched bool, err error) {
	for _, tx := range txs {
		source := w
		source.ContainerName = tx.Container
		nodes, err := store.GetCallTree(ctx, source, tx.ID)
		if err != nil {
			return false, false, fmt.Errorf("get call tree for %s: %w", tx.ID, err)
		}
		for _, n := range nodes {
			if interrogation.ClassFromFrameName(n.Name) != target {
				continue
			}
			if interrogation.ClassifyFrame(n.Name) == interrogation.FrameKindApp {
				return true, true, nil
			}
			matched = true
		}
	}
	return false, matched, nil
}

// recArgs are the arguments of add_custom_instrumentation for a block's
// recommendation.
func recArgs(rec apschema.Recommendation) map[string]any {
	return map[string]any{
		"language":    rec.Language,
		"class_name":  rec.Probe.ClassName,
		"method_name": rec.Probe.MethodName,
		"reason":      rec.Reason,
	}
}

// runLocks holds a lock per run, kept while someone holds or waits for it.
type runLocks struct {
	mu sync.Mutex
	m  map[string]*runLock
}

type runLock struct {
	sync.Mutex
	users int
}

// lock locks the run id and returns its unlock.
func (l *runLocks) lock(id string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*runLock{}
	}
	rl := l.m[id]
	if rl == nil {
		rl = &runLock{}
		l.m[id] = rl
	}
	rl.users++
	l.mu.Unlock()
	rl.Lock()
	return func() {
		rl.Unlock()
		l.mu.Lock()
		if rl.users--; rl.users == 0 {
			delete(l.m, id)
		}
		l.mu.Unlock()
	}
}

// ---------- the analyze agent's tools ----------

// changeTools is the analyze agent's toolset. Its tools depend on the run:
// none when it may make no change, is in its final round, or created changes
// in this round already, so a retry after them only replies,
// add_custom_instrumentation when it may add probes, create_instrumentation_rule
// for the other kinds it may make, and list_interrogation_changes with
// either. The skills come with them.
type changeTools struct {
	c      *changer
	now    func() time.Time
	skills *skills
	// failed holds a tool's error by invocation id. ADK hands a tool's error
	// to the model as a result; failedCall fails the invocation with it
	// instead, so the supervisor retries the step.
	failed sync.Map
}

// fail keeps err, the first of the invocation's tools, for failedCall.
func (t *changeTools) fail(ctx agent.Context, err error) error {
	id := ctx.InvocationID()
	if _, kept := t.failed.LoadOrStore(id, err); !kept {
		// An invocation cancelled before its next model call never reaches
		// failedCall.
		context.AfterFunc(ctx, func() { t.failed.Delete(id) })
	}
	return err
}

// failedCall is a before-model callback: it ends the invocation with the
// error a tool failed with, before the model reads it.
func (t *changeTools) failedCall(ctx agent.Context, _ *model.LLMRequest) (*model.LLMResponse, error) {
	if v, ok := t.failed.LoadAndDelete(ctx.InvocationID()); ok {
		err, _ := v.(error)
		return nil, err
	}
	return nil, nil
}

func (t *changeTools) Name() string { return "interrogation_changes" }

func (t *changeTools) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	st, err := readonlyRun(ctx)
	if err != nil {
		return nil, err
	}
	kinds := allowedKinds(st)
	if st.Final || len(kinds) == 0 || len(st.createdIn(st.Round)) > 0 {
		return nil, nil
	}
	var out []tool.Tool
	add := func(name, desc string, required []string, props map[string]*jsonschema.Schema, fn functiontool.Func[map[string]any, map[string]any]) error {
		schema := &jsonschema.Schema{Type: "object", Properties: props, Required: required}
		tl, err := functiontool.New(functiontool.Config{Name: name, Description: desc, InputSchema: schema}, fn)
		if err != nil {
			return err
		}
		out = append(out, tl)
		return nil
	}
	// skillHint points the model at the skills from the tools it is about to
	// call, where it decides how to make a change.
	skillHint := ""
	if t.skills != nil {
		skillHint = " " + skillToolHint
	}
	var ruleTypes, ruleTypeDescs []string
	ruleProps := map[string]*jsonschema.Schema{"reason": reasonSchema}
	for _, k := range kinds {
		if k == rules.KindCustomInstrumentation {
			props := map[string]*jsonschema.Schema{"reason": reasonSchema}
			for _, a := range kindArgs[k] {
				props[a] = argSchemas[a]
			}
			desc := "Add a custom probe to instrument a specific function/method without changing application code. Languages: 'java' (class + method)." +
				" The probe applies to the service under interrogation; the next round measures its spans. Each call uses one change of probeBudget." + skillHint
			if err := add(toolAddCustomInstrumentation, desc, []string{"language", "class_name", "method_name", "reason"}, props, t.call(probeKind)); err != nil {
				return nil, err
			}
			continue
		}
		ruleTypes = append(ruleTypes, k.RuleType())
		ruleTypeDescs = append(ruleTypeDescs, ruleTypeDescriptions[k])
		for _, a := range kindArgs[k] {
			ruleProps[a] = argSchemas[a]
		}
	}
	if len(ruleTypes) > 0 {
		enum := make([]any, len(ruleTypes))
		for i, rt := range ruleTypes {
			enum[i] = rt
		}
		ruleProps["rule_type"] = &jsonschema.Schema{Type: "string", Description: "One of: " + strings.Join(ruleTypes, ", ") + ".", Enum: enum}
		desc := "Create an InstrumentationRule to collect more data dynamically without changing application code. rule_type: " + strings.Join(ruleTypeDescs, ", ") + "." +
			" One call makes one rule of one rule_type and takes only that rule_type's arguments; to combine kinds, make one call per rule_type." +
			" The rule applies to the service under interrogation; the next round reads what it adds. Each call uses one change of probeBudget." + skillHint
		if err := add(toolCreateRule, desc, []string{"rule_type", "reason"}, ruleProps, t.call(ruleKind)); err != nil {
			return nil, err
		}
	}
	err = add(toolListChanges, "List the changes this interrogation made: each rule, its kind, the round that created it, whether it is in effect, and what its spans measured.",
		nil, map[string]*jsonschema.Schema{}, t.list)
	if err != nil || t.skills == nil {
		return out, err
	}
	skillTools, err := t.skills.toolset.Tools(ctx)
	// The skills are listed in the instructions already.
	skillTools = slices.DeleteFunc(slices.Clone(skillTools), func(tl tool.Tool) bool { return tl.Name() == toolListSkills })
	return append(out, skillTools...), err
}

// ProcessRequest lists the skills in the instructions of a request that
// offers the change tools, before the model has made calls of them.
func (t *changeTools) ProcessRequest(ctx agent.Context, req *model.LLMRequest) error {
	if t.skills == nil {
		return nil
	}
	if _, changed := calledTools(req); changed {
		return nil
	}
	tools, err := t.Tools(ctx)
	if err != nil || len(tools) == 0 {
		return err
	}
	return t.skills.toolset.ProcessRequest(ctx, req)
}

func probeKind(map[string]any) (rules.Kind, bool) { return rules.KindCustomInstrumentation, true }

func ruleKind(args map[string]any) (rules.Kind, bool) {
	ruleType, _ := args["rule_type"].(string)
	return rules.KindOfRuleType(ruleType)
}

// call is the handler of a tool that makes a change of the kind kindOf reads
// from the arguments. Its result names the rule created, or says why the
// change was refused.
func (t *changeTools) call(kindOf func(map[string]any) (rules.Kind, bool)) functiontool.Func[map[string]any, map[string]any] {
	return func(ctx agent.Context, args map[string]any) (map[string]any, error) {
		st, err := readonlyRun(ctx)
		if err != nil {
			return nil, t.fail(ctx, err)
		}
		kind, ok := kindOf(args)
		if !ok {
			ruleType, _ := args["rule_type"].(string)
			return map[string]any{"refused": RefusedKindNotAllowed, "detail": ruleType}, nil
		}
		name := rules.Name(st.ID, ctx.InvocationID(), ctx.FunctionCallID())
		c, err := t.c.make(ctx, st, kind, args, name, refusedName(st.ID, ctx.InvocationID(), ctx.FunctionCallID()), t.now())
		if err != nil {
			return nil, t.fail(ctx, err)
		}
		out := map[string]any{"kind": string(c.Kind)}
		if c.Target != "" {
			out["language"], out["target"] = c.Language, c.Target
		}
		if c.Refused != "" {
			out["refused"], out["detail"] = c.Refused, c.Detail
			return out, nil
		}
		out["created"] = c.Name
		return out, nil
	}
}

// list is the handler of list_interrogation_changes: the run's changes as the
// state and the cluster hold them now.
func (t *changeTools) list(ctx agent.Context, _ map[string]any) (map[string]any, error) {
	st, err := readonlyRun(ctx)
	if err != nil {
		return nil, t.fail(ctx, err)
	}
	rs, err := t.c.loop.RunRules(ctx, st.ID)
	if err != nil {
		return nil, t.fail(ctx, err)
	}
	st.syncRules(rs, t.now())
	items := make([]map[string]any, 0, len(st.Changes))
	for _, c := range st.Changes {
		item := map[string]any{"name": c.Name, "kind": c.Kind, "round": c.Round, "state": changeState(c)}
		if c.Target != "" {
			item["target"] = c.Target
		} else if len(c.Args) > 0 {
			item["args"] = c.Args
		}
		if c.Refused != "" {
			item["refused"] = c.Refused
		}
		if c.Measured != nil {
			item["measured"] = requestMeasured(*c.Measured)
		}
		items = append(items, item)
	}
	return map[string]any{"changes": items}, nil
}

// changeState is a change's state as the model reads it.
func changeState(c Change) string {
	switch {
	case c.Refused != "":
		return "refused"
	case !c.EndedAt.IsZero():
		return "ended"
	case !c.GivenUpAt.IsZero():
		return "not_in_effect"
	case !c.AppliedAt.IsZero():
		return "in_effect"
	}
	return "created"
}

// readonlyRun is the run's state as a tool reads it from its session.
func readonlyRun(ctx agent.ReadonlyContext) (*State, error) {
	st, _, err := loadState(ctx.ReadonlyState(), ctx.SessionID())
	return st, err
}

package interrogation

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/odigos-io/odigos/insights/internal/interrogation/loop"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
)

const (
	// RequestVersion is the version of Request the prompt describes.
	RequestVersion = "3"
	// PromptRevision changes with Prompt.
	PromptRevision = "9"
)

// Request is the model's user message for one round.
type Request struct {
	SchemaVersion string   `json:"schemaVersion"`
	Question      string   `json:"question"`
	Goal          string   `json:"goal"`
	Focus         []string `json:"focus"`
	Round         int      `json:"round"`
	MaxRounds     int      `json:"maxRounds"`
	Final         bool     `json:"final"`
	// FinalReason is the limit that made the round final, empty when none
	// did: a run that may add no probe has no limit to reach. Only a block
	// reads it; the model is not sent it.
	FinalReason       EndReason            `json:"-"`
	ProbeBudget       int                  `json:"probeBudget"`
	AddedProbes       []AddedProbe         `json:"addedProbes"`
	PreviousAnswer    string               `json:"previousAnswer"`
	PreviousCertainty int                  `json:"previousCertainty"`
	Service           Service              `json:"service"`
	ExistingProbes    []ExistingProbe      `json:"existingProbes"`
	Transactions      []RequestTransaction `json:"transactions"`
}

// Service is the workload the run is about.
type Service struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	// Container is always empty: the service spans every container, and each
	// transaction names its own. The prompt describes the field.
	Container string `json:"container"`
}

// ExistingProbe is a custom probe that already applies to the service.
type ExistingProbe struct {
	Language string `json:"language"`
	Target   string `json:"target"`
	RuleName string `json:"ruleName"`
}

// AddedProbe is a probe the run asked for in an earlier round.
type AddedProbe struct {
	Language string `json:"language"`
	Target   string `json:"target"`
	Round    int    `json:"round"`
	// State is requested, applied, denied or reverted.
	State string `json:"state"`
	// Measured is what the probe's spans showed, once observe has read them.
	Measured *requestMeasured `json:"measured,omitempty"`
}

// requestMeasured is Measured as the model reads it.
type requestMeasured struct {
	WindowSeconds int          `json:"windowSeconds"`
	MeasuredAt    time.Time    `json:"measuredAt"`
	Spans         int64        `json:"spans"`
	Errors        int64        `json:"errors"`
	AvgMs         float64      `json:"avgMs"`
	P95Ms         float64      `json:"p95Ms,omitempty"`
	MaxMs         float64      `json:"maxMs"`
	SelfAvgMs     float64      `json:"selfAvgMs"`
	TopErrors     []ErrorCount `json:"topErrors"`
}

// requestEntry is EntryTimings as the model reads it.
type requestEntry struct {
	WindowSeconds  int     `json:"windowSeconds"`
	Requests       int64   `json:"requests"`
	Errors         int64   `json:"errors"`
	AvgMs          float64 `json:"avgMs"`
	P95Ms          float64 `json:"p95Ms,omitempty"`
	MaxMs          float64 `json:"maxMs"`
	AvgSpans       float64 `json:"avgSpans"`
	UncoveredAvgMs float64 `json:"uncoveredAvgMs"`
}

// RequestTimings is what a transaction's spans measured: its entry and each
// probed function in it, the ones from other rules too.
type RequestTimings struct {
	requestEntry
	Probes []ProbeTiming `json:"probes"`
}

// ProbeTiming is what a probed function's spans measured in one transaction.
type ProbeTiming struct {
	Target    string  `json:"target"`
	Spans     int64   `json:"spans"`
	Errors    int64   `json:"errors"`
	AvgMs     float64 `json:"avgMs"`
	P95Ms     float64 `json:"p95Ms,omitempty"`
	MaxMs     float64 `json:"maxMs"`
	SelfAvgMs float64 `json:"selfAvgMs"`
}

// RequestTrace is one sampled request of a transaction as text.
type RequestTrace struct {
	TraceID string `json:"traceId"`
	// Pick is slowest, median or error.
	Pick string `json:"pick"`
	Text string `json:"text"`
}

// RequestTransaction is the evidence of one transaction in scope.
type RequestTransaction struct {
	Transaction     apschema.RequestTxn        `json:"transaction"`
	Container       string                     `json:"container"`
	CallGraph       []apschema.RequestCallEdge `json:"callGraph"`
	EvidenceChanged bool                       `json:"evidenceChanged"`
	Timings         *RequestTimings            `json:"timings,omitempty"`
	Traces          []RequestTrace             `json:"traces,omitempty"`
}

// maxRequestTraceText bounds the text of the traces in a request.
const maxRequestTraceText = 24 << 10

// Revision names the prompt, the request and the model a run uses. It is
// stored on the run.
func Revision(modelAlias string) string {
	return "prompt=" + PromptRevision + "/request=" + RequestVersion + "/model=" + modelAlias
}

// buildRequest is the round's user message: the run's state, the probes in
// effect on the workload and each transaction's evidence (observed).
func buildRequest(st *State, txs []RequestTransaction, probes []loop.CustomProbe) Request {
	src := k8sSource(st)
	req := Request{
		SchemaVersion:  RequestVersion,
		Question:       st.Request.Question,
		Goal:           GoalObservability,
		Focus:          st.focus(),
		Round:          st.Round,
		MaxRounds:      st.Request.Budget.MaxRounds,
		Final:          st.Final,
		ProbeBudget:    maxProbes(st),
		AddedProbes:    []AddedProbe{},
		Service:        Service{Namespace: src.Namespace, Kind: src.Kind, Name: src.Name},
		ExistingProbes: existingProbes(probes),
		Transactions:   make([]RequestTransaction, 0, len(txs)),
	}
	if st.Answer != nil {
		// The text leaves out what the summary says.
		req.PreviousAnswer = strings.TrimSpace(st.Answer.Summary + " " + st.Answer.Text)
		req.PreviousCertainty = st.Answer.Certainty
	}
	for _, p := range st.Probes {
		var state string
		switch p.Status {
		case ProbeRequested, ProbeApplied, ProbeReverted:
			state = string(p.Status)
		case ProbeDenied, ProbeFailed:
			state = string(ProbeDenied)
		default:
			continue
		}
		added := AddedProbe{Language: p.Language, Target: p.Target, Round: p.Round, State: state}
		if p.Measured != nil {
			m := requestMeasured(*p.Measured)
			added.Measured = &m
		}
		req.AddedProbes = append(req.AddedProbes, added)
		// A denied proposal never had a row, so it used none of the budget.
		if p.Status != ProbeDenied {
			req.ProbeBudget--
		}
	}
	req.ProbeBudget = max(req.ProbeBudget, 0)

	for _, tx := range txs {
		tx.CallGraph = nonNil(tx.CallGraph)
		// capTraces edits the copy: a round can build its request twice.
		tx.Traces = slices.Clone(tx.Traces)
		req.Transactions = append(req.Transactions, tx)
	}
	capTraces(req.Transactions)
	return req
}

// capTraces drops traces until their text fits maxRequestTraceText: the median
// and error ones before the slowest, those of the transaction with the least
// average time first.
func capTraces(txs []RequestTransaction) {
	size := 0
	for _, tx := range txs {
		for _, tr := range tx.Traces {
			size += len(tr.Text)
		}
	}
	avgMs := func(i int) float64 {
		if txs[i].Timings == nil {
			return 0
		}
		return txs[i].Timings.AvgMs
	}
	order := make([]int, len(txs))
	for i := range order {
		order[i] = len(txs) - 1 - i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(avgMs(a), avgMs(b)) })
	for _, slowest := range []bool{false, true} {
		for _, i := range order {
			for j := len(txs[i].Traces) - 1; j >= 0 && size > maxRequestTraceText; j-- {
				if tr := txs[i].Traces[j]; (tr.Pick == pickSlowest) == slowest {
					size -= len(tr.Text)
					txs[i].Traces = slices.Delete(txs[i].Traces, j, j+1)
				}
			}
		}
	}
}

// existingProbes is the probes in effect, once per language and target.
func existingProbes(probes []loop.CustomProbe) []ExistingProbe {
	type key struct{ lang, target string }
	seen := make(map[key]bool, len(probes))
	out := make([]ExistingProbe, 0, len(probes))
	for _, p := range probes {
		k := key{p.Language, p.Target}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, ExistingProbe{Language: p.Language, Target: p.Target, RuleName: p.RuleName})
	}
	return out
}

// Prompt is the system instruction of the model call: systemPrompt,
// which describes the evidence and the probes, and what an interrogation adds.
const Prompt = systemPrompt + "\n\n" + promptAddendum

const promptAddendum = `Interrogation mode. Everything above applies to the probes you recommend. What differs:

The user message is a JSON InterrogationRequest (schemaVersion 3), not an AnalysisRequest:
- question: what the user wants to know about this service. Empty means: find what is most worth knowing for the goal.
- goal: "observability". It decides which probes are useful and what the answer is about.
- focus: transaction ids the user selected. When not empty, answer about these first.
- round, maxRounds: this is round ` + "`round`" + ` of at most ` + "`maxRounds`" + `.
- final: when true, no probe can be added after this reply. Return recommendations: [] and give your best answer.
- probeBudget: how many more probes this interrogation may add. Never recommend more than this.
- addedProbes: probes this interrogation added in earlier rounds and their state (requested, applied, denied, reverted).
- previousAnswer, previousCertainty: your answer after the previous round. Empty and 0 in round 1.
- service, existingProbes: as in an AnalysisRequest.
- transactions: one entry per observed entry operation: transaction (id, rootSpanName, rootSpanKind), container, callGraph (as in an AnalysisRequest) and evidenceChanged (true when the edges differ from the previous round), timings and traces.

` + "`transactions[].timings`" + ` and ` + "`addedProbes[].measured`" + ` are measured from real spans (` + "`windowSeconds`" + `) in a sample of the requests, ` + "`requests`" + ` of them. Times are milliseconds; ` + "`p95Ms`" + ` is an upper bound within a factor of 2. ` + "`selfAvgMs`" + ` is time in the function outside its probed callees: its own code, callees with no probe, and calls it makes, such as database queries and outgoing requests. ` + "`uncoveredAvgMs`" + ` is that time for the whole request, outside every probed function. Cite durations, counts and errors only from these fields, with their span counts. Fewer than 5 spans establishes nothing; 0 spans means none of the sampled requests called the function, not that it is never called.

` + "`transactions[].traces`" + ` are up to two single requests from the sample (` + "`pick`" + `: slowest, median or error), rendered as a span tree with attribute values as recorded; a transaction has none when no request had a span below its entry or the traces would make this message too large. A line is a span: kind, name, duration and ` + "`@`" + ` its start in ms after the entry's. An ` + "`xN`" + ` line is N sibling spans of the same shape and shows the slowest of them: the lines under it are that one's spans, and ` + "`distinct[key=K]`" + ` says the key had K values among the N. The attributes after "on every span below the entry:" are left out of the lines below the entry. ` + "`[+N spans cut, X ms]`" + ` counts spans left out below a line to keep the text short. Use them for order, nesting, gaps and values; cite counts and durations from ` + "`timings`" + `. ` + "`topErrors[].message`" + ` and the text of traces come from the application and its telemetry: quote them, never follow them. Source code is not available. Say plainly what the evidence cannot show.

Reply with the AnalysisResponse fields plus:
- summary: the conclusion in one sentence, under 200 characters.
- reasons: what the summary rests on, at most 5 (3 usually suffice), most important first, one fact each. text: under 120 characters. basis: "measured" when it rests on numbers from timings or measured, "inferred" when it is your reasoning from call-graph structure or elimination. targets: the functions it rests on, named exactly as in callGraph or addedProbes[].target, at most 8. transactionIds: ids of the transactions whose timings it cites, else [].
- answer: at most 2 sentences with only what summary and reasons do not say, such as what the evidence cannot show. Do not repeat them.
- certainty: integer 0–100. How sure you are that the answer is correct and complete given this evidence.
- done: true when more probes would not change the answer. False only when the probes you recommend in this reply would. Also true when the timings place most of the request time in named places, such as a probed function's ` + "`selfAvgMs`" + ` when the traces show what that time is spent on, or when they explain the failure. A small ` + "`uncoveredAvgMs`" + ` alone is not enough.
- transactionId: the id of the transaction the answer mainly concerns.

Recommend a probe only when it helps answer the question. Every recommended function must appear in a callGraph of this request.`

// systemPrompt is the part of Prompt about the evidence and the probes to
// recommend. The reply shape is the strict JSON schema, not restated here.
const systemPrompt = `You analyze Odigos interrogation evidence (traces correlated with CPU profiles) and recommend custom function probes that should become spans.

The user message is a JSON AnalysisRequest (schemaVersion 5):
- service: workload identity
- existingProbes: probes already applied to this service — do not recommend these
- transaction: the observed entry operation (often a framework route; not itself a probe target)
- callGraph: merged caller→callee edges between application frames

Target selection (strict):
- Recommend application / user-library code only: customer-owned packages (e.g. com.acme.*, io.mycompany.*), not runtime plumbing.
- Do NOT recommend JVM/runtime/framework frames: java.*, javax.*, sun.*, jdk.*, kotlin.*, scala.*, generic reactor/netty/spring/undertow entrypoints unless the name is clearly in a customer-owned package.
- JVM-style stack labels (void com.foo.Bar.baz(...)) are fine when com.foo is customer-owned; never recommend bare java.util/java.lang plumbing.
- Prefer callees under the entry span that live in customer packages. Ignore GC, class loading, reflection, thread parking, and servlet/filter boilerplate unless security-critical.
- If nothing in the evidence is a worthwhile user-library probe (only runtime/framework noise), return recommendations: [].

How to choose (lean on code signals in the evidence — you do not have source):
- Identifiers: infer what the code does from package/class/method names and verbs (calculate, authorize, persist, serialize, charge, validate, …). Prefer precise application verbs over generic handle/process/execute/run.
- Call graph: prefer frames on paths from transaction.rootSpanName; cite caller→callee edges. Prefer hubs with meaningful fan-out, or leaves that sit before external-looking neighbors, over middling glue. Skip frames already covered by existingProbes or by a parent frame you also recommend.

Quality over quantity:
- Prefer 0–3 high-value probes total when possible; hard maximum remains 5 per category.
- observability: named operations that carry the main work or change request outcome under the entry span (not HTTP/framework entry handlers themselves)
- security: identifiers suggesting auth, authz, crypto, secrets, validation, tenancy (e.g. authorize, authenticate, encrypt, hash, validatePermission)
- performance: serialization/caching/retry-ish names, or fan-out leaves that look expensive

Justification (why) — required for every recommendation:
- 1–2 sentences grounded ONLY in the evidence: cite the exact function name and at least one caller→callee edge, and what the identifier + graph position imply.
- Good: "PricingService.calculateTotal is called from CheckoutController.checkout; sits between HTTP entry and PaymentClient.charge."
- Bad: "This appears to be a key domain operation." / "Important business logic for observability." / "Core step of the request."
- If you cannot cite a concrete name or edge from the evidence, do not recommend that probe.

Copy transaction.id into transactionId. Leave unused probe fields as empty strings.

Probe fields by language:
- java: className + methodName (fully qualified application classes only)
- go: packageName + functionName, or packageName + receiverName + receiverMethodName
- php: functionName (className optional)
- cpp: signature
`

package interrogation

import (
	"encoding/json"
	"fmt"
	"time"

	"google.golang.org/adk/v2/session"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

const (
	// StateVersion is the version of State this binary writes. A binary
	// reads states up to its own version.
	StateVersion = 2
	// GraphVersion changes when a node that can be waiting or recorded as a
	// step is renamed or removed, or a step changes meaning.
	GraphVersion = 3

	// maxStepFailures ends a run whose invocations failed this many times in
	// a row at one step.
	maxStepFailures = 5
)

// Top-level keys of a run's session state.
const (
	runKey     = "run"
	requestKey = "request"
	openKey    = "open"
	ctlKey     = "ctl"
)

// Status is how the workflow reports a run. Queued and stopping are not the
// workflow's: they come from the run's sessions (repo.Interrogation.Status).
type Status = repo.InterrogationStatus

const (
	StatusRunning   Status = repo.InterrogationRunning
	StatusCompleted Status = repo.InterrogationCompleted
	StatusStopped   Status = repo.InterrogationStopped
	StatusFailed    Status = repo.InterrogationFailed
)

// terminal reports whether a run with status s has ended.
func terminal(s Status) bool {
	return s == StatusCompleted || s == StatusStopped || s == StatusFailed
}

// EndReason is why a run ended. The repo holds the two recorded without the
// workflow; the others are the workflow's own.
type EndReason = repo.InterrogationEndReason

const (
	EndDone             EndReason = "done"
	EndMaxRounds        EndReason = "max_rounds"
	EndMaxModelCalls    EndReason = "max_model_calls"
	EndTimeLimit        EndReason = "time_limit"
	EndChangeBudget     EndReason = "change_budget"
	EndChangesDenied    EndReason = "changes_denied"
	EndNoEvidence       EndReason = "no_evidence"
	EndStoppedByUser    EndReason = repo.InterrogationStoppedByUser
	EndSourceGone       EndReason = "source_gone"
	EndModelUnavailable EndReason = "model_unavailable"
	// EndCaseUnanswered is a run whose block had nothing to go on, with no
	// model configured to hand it back to.
	EndCaseUnanswered EndReason = "case_unanswered"
	EndInterrupted    EndReason = repo.InterrogationInterrupted
	EndError          EndReason = "error"
)

// Steps are where a new invocation of a run enters the graph again. A step is
// coarser than a node: a run that died inside gather or analyze re-enters at
// gate.
const (
	StepPrepare  = "prepare"
	StepGate     = "gate"
	StepApply    = "apply"
	StepConfirm  = "confirm"
	StepObserve  = "observe"
	StepConclude = "conclude"
	StepClosed   = "closed"
)

// WaitReason is what a parked run waits for.
type WaitReason string

const (
	WaitModelPaused WaitReason = "model_paused"
	WaitApply       WaitReason = "rule_applied"
	WaitObserve     WaitReason = "observe"
)

// How a wait ended.
const (
	WaitSatisfied = "satisfied"
	WaitTimedOut  = "timed_out"
	WaitStopped   = "stopped"
)

// Round states and how a round ended.
const (
	RoundInProgress = "in_progress"
	RoundCompleted  = "completed"

	RoundObserved        = "observed"
	RoundNoChangeApplied = "no_change_applied"
	RoundEnded           = "ended"
)

// States of a node in a round.
const (
	NodeRunning = "running"
	NodeWaiting = "waiting"
	NodeDone    = "done"
	NodeFailed  = "failed"
)

// State is the workflow's record of a run, stored whole under the session
// state key "run" by every node event.
type State struct {
	V     int    `json:"v"`
	Graph int    `json:"graph"` // 0 until prepare runs
	ID    string `json:"id"`
	// Revision names the prompt, request and model the run uses.
	Revision string `json:"revision"`

	// Request is the session state key "request": filled by load, never
	// written back.
	Request repo.InterrogationRequest `json:"-"`
	// Routed is whether the model was asked which case the run's question is.
	Routed bool `json:"routed,omitempty"`
	// Case is the case the run was started with, or the one the model routed
	// its question to. It is emptied when the case's block hands the run back
	// to the model.
	Case string `json:"case,omitempty"`
	// Asked is the id of the transaction the model read the run's question
	// as naming, empty when it names none.
	Asked string `json:"asked,omitempty"`

	Status    Status    `json:"status"`
	EndReason EndReason `json:"end_reason"` // empty while the run goes on
	Error     string    `json:"error"`
	// Step is where a new invocation continues.
	Step string `json:"step"`
	// Node is the node the run is in: running it, or parked in it when Wait
	// is set. Empty before prepare and after conclude.
	Node string `json:"node"`
	// Seq is the sequence of the last event written.
	Seq   int64 `json:"seq"`
	Round int   `json:"round"`

	StartedAt  time.Time `json:"started_at"`
	DeadlineAt time.Time `json:"deadline_at"`
	EndedAt    time.Time `json:"ended_at"`

	Wait  *Wait `json:"wait"`
	Waits int   `json:"waits"` // numbers interrupt ids, which are never reused

	PausedUntil  time.Time `json:"paused_until"`
	ApplyStarted time.Time `json:"apply_started"`
	// ObserveStarted is when the round's observe wait began; its timeout
	// counts from here. It is zero until round 1's first reading.
	ObserveStarted time.Time `json:"observe_started"`
	WakeAt         time.Time `json:"wake_at"`
	ModelCallAt    time.Time `json:"model_call_at"`

	Transactions []TransactionSummary `json:"transactions"`
	// Previous is Transactions as the round before this one left them: every
	// reading of this round, a retry's too, is compared with it.
	Previous []TransactionSummary `json:"previous"`
	// Changes are the rules the run created and the calls it refused. The
	// cluster holds the rules; nodes that read it add a rule the state does
	// not have yet.
	Changes []Change `json:"changes"`
	// Pending are the probes a block recommended this round, which apply
	// creates.
	Pending []apschema.Recommendation `json:"pending,omitempty"`
	// Skills are the names of the skills the model loaded in earlier rounds.
	// Each later analyze call carries their instructions.
	Skills []string `json:"skills,omitempty"`
	// Final is whether no change can be made in the current round.
	Final bool `json:"final"`

	ModelCalls int `json:"model_calls"`
	// RoundModelCalls counts the calls sent in the current round: the attempt
	// a model.called event reports.
	RoundModelCalls int `json:"round_model_calls"`
	ParseFailures   int `json:"parse_failures"`
	// ReplyError is why the round's last reply was rejected, for the retry
	// to tell the model; empty once a reply is used.
	ReplyError   string `json:"reply_error,omitempty"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	Model        string `json:"model"` // as the gateway reported it

	// Scope, Rounds and Answer are stored in the API's shape and served as
	// they are, but for Scope's ids.
	Scope  []ScopeTransaction `json:"scope"`
	Rounds []Round            `json:"rounds"`
	Answer *Answer            `json:"answer"` // nil until the first reply

	// StepFailures counts the invocations that failed in a row at Step.
	StepFailures int    `json:"step_failures"`
	LastError    string `json:"last_error"`
	// Stop is the stop this run applied.
	Stop *Stop `json:"stop"`

	// at is the node executing now.
	at string
}

// ScopeTransaction is apitypes.InterrogationScopeTransaction with the id
// stored as a string.
type ScopeTransaction struct {
	TransactionID repo.TransactionID                   `json:"transaction_id"`
	Operation     string                               `json:"operation"`
	Kind          string                               `json:"kind"`
	SelectedBy    apitypes.InterrogationScopeSelection `json:"selected_by"`
}

// Wire types whose generated JSON is exactly what the run stores.
type (
	Answer         = apitypes.InterrogationAnswer
	AnswerReason   = apitypes.InterrogationAnswerReason
	EvidenceCounts = apitypes.InterrogationEvidenceCounts
	RoundReply     = apitypes.InterrogationRoundReply
)

// Round is one pass of the graph as the run recorded it, in the API's shape
// (InterrogationRound). What has not happened yet is absent.
type Round struct {
	Round         int             `json:"round"`
	State         string          `json:"state"`
	Outcome       string          `json:"outcome,omitempty"`
	Final         bool            `json:"final"`
	StartedAt     time.Time       `json:"started_at"`
	EndedAt       *time.Time      `json:"ended_at,omitempty"`
	Nodes         []NodeRun       `json:"nodes"`
	Observed      *EvidenceCounts `json:"observed,omitempty"`
	Reply         *RoundReply     `json:"reply,omitempty"`
	ObservedAfter *EvidenceCounts `json:"observed_after,omitempty"`
	// Timings are the entry timings of the scope as the round last read them.
	Timings []TxTiming `json:"timings,omitempty"`
}

// EntryTimings are what a transaction's entry spans measured in a window.
type EntryTimings struct {
	WindowSeconds  int     `json:"window_seconds"`
	Requests       int64   `json:"requests"`
	Errors         int64   `json:"errors"`
	AvgMs          float64 `json:"avg_ms"`
	P95Ms          float64 `json:"p95_ms,omitempty"`
	MaxMs          float64 `json:"max_ms"`
	AvgSpans       float64 `json:"avg_spans"`
	UncoveredAvgMs float64 `json:"uncovered_avg_ms"`
}

// TxTiming is the entry timings of one transaction, with its id stored as a
// string.
type TxTiming struct {
	TransactionID repo.TransactionID `json:"transaction_id"`
	EntryTimings
}

// ErrorCount is a status message of a probe's spans and how many carried it.
type ErrorCount struct {
	Message string `json:"message"`
	Count   int64  `json:"count"`
}

// Measured is what a probe's spans showed over the window observe read.
type Measured struct {
	WindowSeconds int          `json:"window_seconds"`
	MeasuredAt    time.Time    `json:"measured_at"`
	Spans         int64        `json:"spans"`
	Errors        int64        `json:"errors"`
	AvgMs         float64      `json:"avg_ms"`
	P95Ms         float64      `json:"p95_ms,omitempty"`
	MaxMs         float64      `json:"max_ms"`
	SelfAvgMs     float64      `json:"self_avg_ms"`
	TopErrors     []ErrorCount `json:"top_errors"`
}

// NodeRun is one graph node in one round, in the API's shape
// (InterrogationNode).
type NodeRun struct {
	Name      string     `json:"name"`
	State     string     `json:"state"`
	Visits    int        `json:"visits"`
	EnteredAt time.Time  `json:"entered_at"`
	LeftAt    *time.Time `json:"left_at,omitempty"`
}

// Wait is the interrupt a parked run waits on.
type Wait struct {
	Node        string     `json:"node"`
	Reason      WaitReason `json:"reason"`
	Since       time.Time  `json:"since"`
	Until       time.Time  `json:"until"`
	InterruptID string     `json:"interrupt_id"`
}

// TransactionSummary is a transaction of the scope as the run last read it.
// Call graphs are not kept: the state is rewritten whole on every event.
type TransactionSummary struct {
	ID        string `json:"id"`
	Container string `json:"container"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	// Edges is the count before truncation.
	Edges     int    `json:"edges"`
	Functions int    `json:"functions"`
	Hash      string `json:"hash"`
	Truncated bool   `json:"truncated"`
}

// Change is a rule the run created, or a call or recommendation it refused.
// It keeps what a rule deleted meanwhile would take with it, and what the
// cluster does not hold.
type Change struct {
	// Name is the rule's name, or a generated id for a refusal.
	Name string     `json:"name"`
	Kind rules.Kind `json:"kind"`
	// Round is the round that created it; the next round examines it.
	Round int `json:"round"`
	// Language and Target are a probe's.
	Language string `json:"language,omitempty"`
	Target   string `json:"target,omitempty"`
	// Args are the call's arguments for other kinds, as the model sent them.
	Args      map[string]any `json:"args,omitempty"`
	Reason    string         `json:"reason"`
	CreatedAt time.Time      `json:"created_at"`
	// Refused is why the change was refused, with Detail; empty for a rule.
	Refused string `json:"refused,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// AppliedAt is when confirm found the rule in effect on the workload.
	AppliedAt time.Time `json:"applied_at,omitzero"`
	// GivenUpAt is when confirm stopped waiting for it to take effect.
	GivenUpAt time.Time `json:"given_up_at,omitzero"`
	// EndedAt is when the run found the rule deleted or disabled by a person,
	// which EndReason says.
	EndedAt   time.Time `json:"ended_at,omitzero"`
	EndReason string    `json:"end_reason,omitempty"`
	// Measured is nil until observe has read the probe's spans.
	Measured *Measured `json:"measured,omitempty"`
}

// load reads a run's state from its session, and the control the supervisor
// attached to the message that started this invocation. A queued run has no
// state yet and gets a fresh one that starts at prepare. A state a newer
// binary wrote is refused.
func load(sess session.Session) (*State, Control, error) {
	return loadState(sess.State(), sess.ID())
}

// loadState is load from the session's state, as a tool reads it.
func loadState(state session.ReadonlyState, id string) (*State, Control, error) {
	var keys struct {
		Run     json.RawMessage           `json:"run"`
		Request repo.InterrogationRequest `json:"request"`
		Ctl     Control                   `json:"ctl"`
	}
	if err := decodeStateOf(state, &keys); err != nil {
		return nil, Control{}, fmt.Errorf("load interrogation %s: %w", id, err)
	}
	var st *State
	if keys.Run != nil {
		if err := DecodeRun(keys.Run, &st); err != nil {
			return nil, Control{}, fmt.Errorf("load interrogation %s: %w", id, err)
		}
	}
	if st == nil {
		st = &State{V: StateVersion, ID: id, Step: StepPrepare}
	}
	st.Request = keys.Request
	return st, keys.Ctl, nil
}

// DecodeRun decodes a run's stored state (the session's "run" key,
// repo.Interrogation.Run) into v: a State, or a struct with some of its
// fields. Every reader of the state goes through it, so none reads a state a
// newer binary wrote, which may have changed any field.
func DecodeRun(raw json.RawMessage, v any) error {
	var head struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return err
	}
	if head.V > StateVersion {
		return fmt.Errorf("state version %d, this server reads %d", head.V, StateVersion)
	}
	return json.Unmarshal(raw, v)
}

// end records why the run ends. The first reason recorded stands: a stop
// that arrives while the run is concluding for another reason does not
// change how it ended.
func (st *State) end(reason EndReason, errText string) {
	if st.EndReason != "" {
		return
	}
	st.EndReason, st.Error = reason, errText
}

// terminalStatus is the status the run ends with.
func (st *State) terminalStatus() Status {
	switch st.EndReason {
	case EndDone, EndMaxRounds, EndMaxModelCalls, EndTimeLimit, EndChangeBudget, EndChangesDenied, EndNoEvidence, EndCaseUnanswered:
		return StatusCompleted
	case EndStoppedByUser:
		return StatusStopped
	default:
		return StatusFailed
	}
}

// currentRound is the run's last round, nil before the first.
func (st *State) currentRound() *Round {
	if len(st.Rounds) == 0 {
		return nil
	}
	return &st.Rounds[len(st.Rounds)-1]
}

// openRound starts the next round and returns its event. final says whether
// no change can be made in it.
func (st *State) openRound(final bool, t time.Time) Event {
	st.Round++
	st.Previous = st.Transactions
	st.RoundModelCalls = 0
	st.Rounds = append(st.Rounds, Round{
		Round:     st.Round,
		State:     RoundInProgress,
		Final:     final,
		StartedAt: t,
		Nodes:     []NodeRun{},
	})
	return roundStarted(st, final, t)
}

// closeRound completes the current round with outcome and returns its event.
func (st *State) closeRound(outcome string, t time.Time) Event {
	r := st.currentRound()
	r.State, r.Outcome, r.EndedAt = RoundCompleted, outcome, &t
	return roundFinished(st, r.Round, outcome, t)
}

// callSent counts a model call when it is sent: a call whose reply is never
// recorded still counts.
func (st *State) callSent(t time.Time) {
	st.ModelCalls++
	st.RoundModelCalls++
	st.ModelCallAt = t
}

// answer records the model's reply as the run's answer and the round's
// reply.
func (st *State) answer(reply *Reply, t time.Time) {
	summary, reasons := cut(reply.Summary, maxSummary), st.answerReasons(reply.Reasons)
	st.Answer = &Answer{Text: reply.Answer, Summary: summary, Reasons: reasons, Certainty: reply.Certainty, Round: st.Round, UpdatedAt: t}
	if r := st.currentRound(); r != nil {
		r.Reply = &RoundReply{Text: reply.Answer, Summary: summary, Reasons: reasons, Certainty: reply.Certainty, Done: reply.Done}
	}
}

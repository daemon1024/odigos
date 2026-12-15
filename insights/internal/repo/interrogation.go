package repo

import (
	"encoding/json"
	"slices"
	"strconv"
	"time"
)

// InterrogationRequest is a start request as accepted: validated, with the
// defaults applied. It is stored whole in the run's session and read back by
// the workflow and the API, so its JSON is the wire shape of the start but
// for the transaction ids.
type InterrogationRequest struct {
	Source InterrogationSource `json:"source"`
	// Case is the case the run was started with, empty when its question is
	// routed.
	Case string `json:"case,omitempty"`
	// Question may be empty when the run starts with a case.
	Question       string               `json:"question,omitempty"`
	TransactionIDs TransactionIDs       `json:"transaction_ids"`
	Changes        InterrogationChanges `json:"changes"`
	Budget         InterrogationBudget  `json:"budget"`
	Trigger        InterrogationTrigger `json:"trigger"`
	ScopeBy        InterrogationScopeBy `json:"scope_by,omitempty"`
}

// InterrogationChanges are the changes a run may make. A nil field is a kind
// it may not make.
type InterrogationChanges struct {
	CustomInstrumentation *InterrogationProbeChanges `json:"custom_instrumentation,omitempty"`
}

// InterrogationProbeChanges bounds the probes a run may add.
type InterrogationProbeChanges struct {
	MaxProbes int `json:"max_probes"`
}

// InterrogationScopeBy is how a run picks its transactions when its request
// names none: the slowest by average latency, or the largest call graphs.
// Empty picks by call graph.
type InterrogationScopeBy string

const (
	InterrogationScopeBySlowest   InterrogationScopeBy = "slowest"
	InterrogationScopeByCallGraph InterrogationScopeBy = "call_graph"
)

// TransactionID is a transaction id as a run's session stores it: a decimal
// string. ADK reads session state back into map[string]any, where a JSON
// number becomes a float64 and a 64-bit id above 2^53 loses its low digits.
type TransactionID int64

func (id TransactionID) MarshalJSON() ([]byte, error) {
	return json.Marshal(strconv.FormatInt(int64(id), 10))
}

func (id *TransactionID) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*id = TransactionID(v)
	return nil
}

// TransactionIDs are transaction ids stored as TransactionID is.
type TransactionIDs []int64

func (ids TransactionIDs) MarshalJSON() ([]byte, error) {
	if ids == nil {
		return []byte("null"), nil
	}
	out := make([]TransactionID, len(ids))
	for i, id := range ids {
		out[i] = TransactionID(id)
	}
	return json.Marshal(out)
}

func (ids *TransactionIDs) UnmarshalJSON(b []byte) error {
	var in []TransactionID
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	if in == nil {
		*ids = nil
		return nil
	}
	*ids = make(TransactionIDs, len(in))
	for i, id := range in {
		(*ids)[i] = int64(id)
	}
	return nil
}

// InterrogationSource is the workload an interrogation looks at, per
// platform as Source is. Only k8s workloads can be interrogated.
type InterrogationSource struct {
	Platform SourcePlatform `json:"platform"`
	// K8s is set when Platform is SourcePlatformK8s.
	K8s *InterrogationK8sSource `json:"k8s,omitempty"`
}

// InterrogationK8sSource is a k8s workload.
type InterrogationK8sSource struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
}

// Workload is a k8s source as namespace/Kind/name. A run's session stores it
// under the key the one-open-run-per-workload index reads, so it must be the
// same string for every run of the workload.
func (s InterrogationSource) Workload() string {
	if s.K8s == nil {
		return ""
	}
	return s.K8s.Namespace + "/" + s.K8s.Kind + "/" + s.K8s.Name
}

// InterrogationBudget bounds a run as a whole.
type InterrogationBudget struct {
	TimeLimitSeconds int `json:"time_limit_seconds"`
	MaxRounds        int `json:"max_rounds"`
}

// InterrogationTriggerKind is what started a run: only a person (manual)
// today.
type InterrogationTriggerKind string

const InterrogationTriggerManual InterrogationTriggerKind = "manual"

// InterrogationTrigger is what started a run and who did, as the caller gave
// it: Actor is not authenticated.
type InterrogationTrigger struct {
	Kind  InterrogationTriggerKind `json:"kind"`
	Actor string                   `json:"actor"`
}

// InterrogationStatus is how a run is doing or how it ended, as Status
// derives it: queued, running and stopping from the run's sessions, stopped
// and failed from the workflow or from Closed, completed only from the
// workflow.
type InterrogationStatus string

const (
	InterrogationQueued    InterrogationStatus = "queued"
	InterrogationRunning   InterrogationStatus = "running"
	InterrogationStopping  InterrogationStatus = "stopping"
	InterrogationCompleted InterrogationStatus = "completed"
	InterrogationStopped   InterrogationStatus = "stopped"
	InterrogationFailed    InterrogationStatus = "failed"
)

// InterrogationEndReason is why a run ended. These two are the ones recorded
// without the workflow (InterrogationClosed); the workflow has its own.
type InterrogationEndReason string

const (
	InterrogationStoppedByUser InterrogationEndReason = "stopped_by_user"
	InterrogationInterrupted   InterrogationEndReason = "interrupted"
)

// InterrogationStop is a stop as a run's control session records it.
type InterrogationStop struct {
	// Changes is "keep" or "revert".
	Changes string    `json:"changes"`
	Actor   string    `json:"actor"`
	At      time.Time `json:"at"`
}

// InterrogationClosed is an ending the workflow did not record itself: a run
// stopped or given up while queued, or closed by the leader when overdue. It
// is stored under the run session's key "closed".
type InterrogationClosed struct {
	Reason  InterrogationEndReason `json:"reason"`
	Error   string                 `json:"error"`
	Actor   string                 `json:"actor"`
	Changes string                 `json:"changes"`
	At      time.Time              `json:"at"`
}

// InterrogationControl is the state of a run's control session: the stop and
// extend requests. The API writes it from any replica and the leader's
// supervisor reads it; the workflow never writes it.
type InterrogationControl struct {
	Stop          *InterrogationStop `json:"stop"`
	ExtendSeconds int                `json:"extend_seconds"`
}

// Interrogation is one run as its two ADK sessions hold it.
type Interrogation struct {
	ID        string
	CreatedAt time.Time
	// Open is true from the start until the event that ends the run.
	Open    bool
	Request InterrogationRequest
	// Started is whether the workflow has written its state: false while the
	// run is queued.
	Started bool
	// Run is the workflow's state (interrogation.State) as stored. That type
	// lives with the workflow, which imports this package, so Go code decodes
	// Run only through the workflow's one function for it, which checks the
	// state's version. The postgres queries also read some of its keys
	// directly (status, end_reason, error, seq, round, model, started_at,
	// ended_at and the usage counts); renaming one means changing them too.
	Run json.RawMessage
	// RunStatus, RunEndReason and RunError are how the workflow's state says
	// the run is doing or ended.
	RunStatus    InterrogationStatus
	RunEndReason InterrogationEndReason
	RunError     string
	// Seq is the sequence of the last event the workflow wrote. The API
	// returns it as last_sequence, so a client can fetch the events after it
	// without duplicates.
	Seq int64
	// Round is the workflow's current round, 0 before the first.
	Round int
	// Closed is an ending the workflow did not record itself (stopped or
	// replaced while queued, closed by the leader when overdue). When set it
	// wins over RunStatus and RunEndReason (see Status).
	Closed *InterrogationClosed
	// Control holds the run's stop and extend requests.
	Control InterrogationControl
	// Changes counts the run's stored changes; denied proposals are only in
	// Run.
	Changes InterrogationChangeCounts
}

// Status derives the run's status, end reason and error from its two
// sessions, by the first rule that matches: a run with no workflow state is
// queued, an open run with a stop recorded is stopping, an open run is
// running, an ending recorded without the workflow comes from Closed, and any
// other ending is the workflow's own.
func (i Interrogation) Status() (status InterrogationStatus, endReason InterrogationEndReason, errText string) {
	switch {
	case i.Open && !i.Started:
		return InterrogationQueued, "", ""
	case i.Open && i.Control.Stop != nil:
		return InterrogationStopping, "", ""
	case i.Open:
		return InterrogationRunning, "", ""
	case i.Closed != nil && i.Closed.Reason == InterrogationStoppedByUser:
		return InterrogationStopped, InterrogationStoppedByUser, ""
	case i.Closed != nil:
		return InterrogationFailed, i.Closed.Reason, i.Closed.Error
	}
	return i.RunStatus, i.RunEndReason, i.RunError
}

// OpenInterrogation is an open run as the supervisor reads it on every poll:
// the run session's state and update time, and its control session's state.
// The states stay raw so that the supervisor can close a run whose request or
// control it cannot decode, instead of skipping it and holding the workload.
type OpenInterrogation struct {
	ID         string
	State      json.RawMessage
	UpdateTime time.Time
	Control    json.RawMessage
}

// InterrogationEvent is one item of a run's event log, as the workflow
// stored it.
type InterrogationEvent struct {
	Seq  int64
	JSON json.RawMessage
}

// InterrogationEvents is a page of a run's event log.
type InterrogationEvents struct {
	Items []InterrogationEvent
	// LastSequence is the sequence of the last item, or the one the page was
	// asked to start after when it is empty.
	LastSequence int64
	// Complete is true when the run has ended and no item is left after this
	// page.
	Complete bool
}

// InterrogationSourceStat is a workload with call-graph evidence, as the start
// form's picker lists it.
type InterrogationSourceStat struct {
	Source InterrogationSource
	// Transactions counts the workload's transactions with a call graph: the
	// ones a run on it can look at.
	Transactions int
	// LastSeen is the latest traffic on any of those transactions, so the
	// form can tell fresh evidence from stale.
	LastSeen time.Time
	// OpenID is the id of the workload's open run, empty when there is none.
	// The form marks such a workload busy: a start on it is refused.
	OpenID string
	// LiveChanges counts the workload's live interrogation changes, which the
	// form shows against the workload's probe cap.
	LiveChanges int
}

// InterrogationTransaction is one transaction of a workload with a call
// graph.
type InterrogationTransaction struct {
	TransactionID int64
	Operation     string
	Kind          TransactionKind
	// Volume is how many times the transaction was seen, as
	// TransactionStat.Volume.
	Volume   int64
	LastSeen time.Time
	// Functions counts the distinct functions in its call graph, application
	// or not, so the picker can show how much the model has to work with.
	Functions int
}

// InterrogationSummary is the interrogations page's header.
type InterrogationSummary struct {
	// Queued, Running and RunningSources are as of now; Running includes
	// runs that are stopping.
	Queued         int
	Running        int
	RunningSources []InterrogationSource
	// Total and Ended cover every run the server keeps.
	Total int
	Ended int
	// Averaged counts the ended runs that had started; AvgRounds and
	// AvgDurationSeconds are over those and mean nothing when it is zero.
	Averaged           int
	AvgRounds          float64
	AvgDurationSeconds float64
	ModelCalls         int64
	InputTokens        int64
	OutputTokens       int64
	// Model is the model of the run that was updated last.
	Model string
}

// InterrogationChangeCounts counts a run's stored changes by their wire state
// (InterrogationChange.State) at one time.
type InterrogationChangeCounts struct {
	// Stored counts every change the run stored, whatever its state.
	Stored int
	// Live counts the requested, blocked and active ones.
	Live int
	// Reverting counts the ended ones still in the workload's rule.
	Reverting int
	// Reverted, Expired and Failed count the ended ones out of the rule:
	// reverted by a person or a stop, expired, or never placed.
	Reverted int
	Expired  int
	Failed   int
	// NextExpiryAt is when the run's next temporary change ends, which the
	// list shows as "Ends"; zero when none is live.
	NextExpiryAt time.Time
}

// InterrogationChangesSummary counts the changes live in the cluster. Live is
// split into Temporary and Permanent; the next expiry is a temporary one's.
type InterrogationChangesSummary struct {
	Live               int
	Temporary          int
	Permanent          int
	NextExpiryAt       time.Time
	NextExpiryChangeID string
	BySource           []InterrogationSourceChanges
}

// InterrogationSourceChanges counts the live changes of one workload.
type InterrogationSourceChanges struct {
	Source   InterrogationSource
	Language string
	Live     int
}

// ChangeDesired is the desired state of a change, as stored.
type ChangeDesired string

const (
	ChangeApproved ChangeDesired = "approved"
	ChangeKept     ChangeDesired = "kept"
	ChangeReverted ChangeDesired = "reverted"
)

// ChangeState is the wire state of a change, derived from its row.
type ChangeState string

const (
	ChangeRequested ChangeState = "requested"
	ChangeBlocked   ChangeState = "blocked"
	ChangeActive    ChangeState = "active"
	ChangeReverting ChangeState = "reverting"
	ChangeExpired   ChangeState = "expired"
	ChangeFailed    ChangeState = "failed"
	// ChangeStateReverted is the wire state of a change reverted by a person
	// or a stop: the stored ChangeReverted.
	ChangeStateReverted ChangeState = "reverted"
)

// ChangeLifetime is whether a change expires.
type ChangeLifetime string

const (
	ChangeTemporary ChangeLifetime = "temporary"
	ChangePermanent ChangeLifetime = "permanent"
)

// ChangeAction is an action a person may take on a change. Revert and remove
// are also the end reasons of the changes they end.
type ChangeAction string

const (
	ChangeKeep   ChangeAction = "keep"
	ChangeRevert ChangeAction = "revert"
	ChangeRemove ChangeAction = "remove"
)

// ChangeNotAppliedInTime is the end reason of a change the reconciler did not
// place in time.
const ChangeNotAppliedInTime = "not_applied_in_time"

// ChangeFailureReasons are the end reasons of a change that never took
// effect: not placed in time, or given up on with the block reason the
// reconciler recorded.
var ChangeFailureReasons = []string{ChangeNotAppliedInTime, "rule_disabled"}

// InterrogationChange is a probe an interrogation requested: a row of
// interrogation_requested_probes.
type InterrogationChange struct {
	ChangeID        string
	InterrogationID string
	Round           int
	FirstSeen       time.Time
	Source          InterrogationSource
	Language        string
	Target          string
	Category        string
	// Why is the model's reason for the probe, as it sent it.
	Why string

	ClassName          string
	MethodName         string
	PackageName        string
	FunctionName       string
	ReceiverName       string
	ReceiverMethodName string
	Signature          string

	Desired   ChangeDesired
	ExpiresAt time.Time
	KeptBy    string
	KeptAt    time.Time
	EndReason string

	// What the reconciler observed.
	InRule      bool
	AppliedAt   time.Time
	RemovedAt   time.Time
	BlockReason string

	UpdatedAt time.Time

	// Interrogation is the change's run without its workflow state and change
	// counts; nil once the run is gone. Reads of one run's changes leave it
	// nil.
	Interrogation *Interrogation
}

// Live reports whether the change should be in the workload's rule at now.
func (c InterrogationChange) Live(now time.Time) bool {
	return c.Desired == ChangeKept || (c.Desired == ChangeApproved && c.ExpiresAt.After(now))
}

// State derives the change's wire state at now from its row. A stored state
// this binary does not know is returned as it is.
func (c InterrogationChange) State(now time.Time) ChangeState {
	live := c.Live(now)
	switch {
	case live && c.InRule:
		return ChangeActive
	case live && c.BlockReason != "":
		return ChangeBlocked
	case live:
		return ChangeRequested
	case c.InRule:
		return ChangeReverting
	case c.Desired == ChangeReverted && slices.Contains(ChangeFailureReasons, c.EndReason):
		return ChangeFailed
	case c.Desired == ChangeReverted:
		return ChangeStateReverted
	case c.Desired == ChangeApproved:
		return ChangeExpired
	}
	return ChangeState(c.Desired)
}

// Lifetime is ChangePermanent for a change a person kept, also after it was
// removed, and ChangeTemporary otherwise.
func (c InterrogationChange) Lifetime() ChangeLifetime {
	if c.Desired == ChangeKept || c.Desired == ChangeReverted && c.EndReason == string(ChangeRemove) {
		return ChangePermanent
	}
	return ChangeTemporary
}

// Actions lists what a person may do with the change at now.
func (c InterrogationChange) Actions(now time.Time) []ChangeAction {
	switch {
	case c.Desired == ChangeKept:
		return []ChangeAction{ChangeRemove}
	case c.Live(now):
		return []ChangeAction{ChangeKeep, ChangeRevert}
	}
	return []ChangeAction{}
}

// InterrogationSampleReason builds the sample_reason tag
// ("interrogation:<id>:<round>") of the traces kept of the transactions an
// interrogation covers, in the round it was in when they were seen.
func InterrogationSampleReason(interrogationID string, round int) string {
	return "interrogation:" + interrogationID + ":" + strconv.Itoa(round)
}

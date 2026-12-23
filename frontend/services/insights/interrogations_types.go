package insights

import "encoding/json"

// Wire types of the Insights interrogations API (/api/v1/interrogations and
// /api/v1/interrogation-changes), as insights/api/openapi.yaml defines them. Only
// the fields the UI reads are decoded; the enums are open sets, so they stay
// strings.

// InterrogationSource identifies a source per platform: K8s is set when
// Platform is k8s.
type InterrogationSource struct {
	Platform string                  `json:"platform"`
	K8s      *InterrogationK8sSource `json:"k8s,omitempty"`
}

type InterrogationK8sSource struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
}

// InterrogationChanges are the kinds of change a run may make, keyed by kind: a
// present kind is allowed. The kinds have no settings yet. With none the run is
// read-only.
type InterrogationChanges map[string]struct{}

type InterrogationBudget struct {
	TimeLimitSeconds int `json:"time_limit_seconds,omitempty"`
	MaxChanges       int `json:"max_changes,omitempty"`
	MaxRounds        int `json:"max_rounds,omitempty"`
}

type InterrogationTrigger struct {
	Kind  string `json:"kind"`
	Actor string `json:"actor,omitempty"`
}

type InterrogationStopRequest struct {
	RequestedAt string `json:"requested_at"`
	Changes     string `json:"changes"`
	Actor       string `json:"actor,omitempty"`
}

type InterrogationScopeTransaction struct {
	TransactionID int64  `json:"transaction_id"`
	Operation     string `json:"operation"`
	Kind          string `json:"kind"`
	SelectedBy    string `json:"selected_by"`
}

type InterrogationWait struct {
	Reason     string  `json:"reason"`
	Since      string  `json:"since"`
	DeadlineAt *string `json:"deadline_at,omitempty"`
}

type InterrogationProgress struct {
	Round     int                `json:"round"`
	MaxRounds int                `json:"max_rounds"`
	Node      string             `json:"node,omitempty"`
	Wait      *InterrogationWait `json:"wait,omitempty"`
}

type InterrogationAnswer struct {
	Text      string                      `json:"text"`
	Summary   string                      `json:"summary,omitempty"`
	Reasons   []InterrogationAnswerReason `json:"reasons,omitempty"`
	Certainty int                         `json:"certainty"`
	Final     bool                        `json:"final"`
	Round     int                         `json:"round"`
	UpdatedAt string                      `json:"updated_at"`
}

// InterrogationAnswerReason is one fact the answer's summary rests on: measured (by the run's probes or the entry
// spans) or inferred, with the run's changes and the scope's transactions it cites.
type InterrogationAnswerReason struct {
	Text           string   `json:"text"`
	Basis          string   `json:"basis"`
	ChangeIds      []string `json:"change_ids"`
	TransactionIds []string `json:"transaction_ids"`
}

type InterrogationChangeCounts struct {
	Total         int `json:"total"`
	Active        int `json:"active"`
	Disabled      int `json:"disabled"`
	EnabledByUser int `json:"enabled_by_user"`
	Refused       int `json:"refused"`
}

type InterrogationUsage struct {
	Rounds          int    `json:"rounds"`
	DurationSeconds int    `json:"duration_seconds"`
	ChangesUsed     int    `json:"changes_used"`
	MaxChanges      int    `json:"max_changes"`
	ModelCalls      int    `json:"model_calls"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	Model           string `json:"model,omitempty"`
}

type InterrogationNode struct {
	Name      string  `json:"name"`
	State     string  `json:"state"`
	Visits    int     `json:"visits"`
	EnteredAt string  `json:"entered_at"`
	LeftAt    *string `json:"left_at,omitempty"`
}

type InterrogationEvidenceCounts struct {
	Transactions int `json:"transactions"`
	Functions    int `json:"functions"`
	Edges        int `json:"edges"`
	NewEdges     int `json:"new_edges"`
}

type InterrogationRoundReply struct {
	Text      string                      `json:"text"`
	Summary   string                      `json:"summary,omitempty"`
	Reasons   []InterrogationAnswerReason `json:"reasons,omitempty"`
	Certainty int                         `json:"certainty"`
	Done      bool                        `json:"done"`
}

type InterrogationRound struct {
	Round         int                               `json:"round"`
	State         string                            `json:"state"`
	Outcome       string                            `json:"outcome,omitempty"`
	Final         bool                              `json:"final"`
	StartedAt     string                            `json:"started_at"`
	EndedAt       *string                           `json:"ended_at,omitempty"`
	Nodes         []InterrogationNode               `json:"nodes"`
	Observed      *InterrogationEvidenceCounts      `json:"observed,omitempty"`
	Reply         *InterrogationRoundReply          `json:"reply,omitempty"`
	Proposed      []string                          `json:"proposed"`
	Applied       []string                          `json:"applied"`
	ObservedAfter *InterrogationEvidenceCounts      `json:"observed_after,omitempty"`
	Timings       []InterrogationTransactionTimings `json:"timings,omitempty"`
}

type InterrogationTransactionTimings struct {
	TransactionID  int64    `json:"transaction_id"`
	WindowSeconds  int      `json:"window_seconds"`
	Requests       int      `json:"requests"`
	Errors         int      `json:"errors"`
	AvgMs          float64  `json:"avg_ms"`
	P95Ms          *float64 `json:"p95_ms,omitempty"`
	MaxMs          float64  `json:"max_ms"`
	AvgSpans       float64  `json:"avg_spans"`
	UncoveredAvgMs float64  `json:"uncovered_avg_ms"`
}

type InterrogationErrorCount struct {
	Message string `json:"message"`
	Count   int    `json:"count"`
}

type InterrogationChangeMeasured struct {
	WindowSeconds int                       `json:"window_seconds"`
	MeasuredAt    string                    `json:"measured_at"`
	Spans         int                       `json:"spans"`
	Errors        int                       `json:"errors"`
	AvgMs         float64                   `json:"avg_ms"`
	P95Ms         *float64                  `json:"p95_ms,omitempty"`
	MaxMs         float64                   `json:"max_ms"`
	SelfAvgMs     float64                   `json:"self_avg_ms"`
	TopErrors     []InterrogationErrorCount `json:"top_errors"`
}

// InterrogationRunChange is a change as the run's detail embeds it. Only what
// it measured is read; /changes has the rest.
type InterrogationRunChange struct {
	RuleName string                       `json:"rule_name"`
	Measured *InterrogationChangeMeasured `json:"measured,omitempty"`
}

type Interrogation struct {
	ID              string                          `json:"id"`
	DisplayID       string                          `json:"display_id"`
	Title           string                          `json:"title"`
	Source          InterrogationSource             `json:"source"`
	Question        string                          `json:"question"`
	TransactionIDs  []int64                         `json:"transaction_ids"`
	AllowedChanges  InterrogationChanges            `json:"allowed_changes"`
	Budget          InterrogationBudget             `json:"budget"`
	Trigger         InterrogationTrigger            `json:"trigger"`
	Status          string                          `json:"status"`
	EndReason       string                          `json:"end_reason"`
	Error           string                          `json:"error,omitempty"`
	CreatedAt       string                          `json:"created_at"`
	StartedAt       *string                         `json:"started_at,omitempty"`
	DeadlineAt      *string                         `json:"deadline_at,omitempty"`
	ExtendedSeconds int                             `json:"extended_seconds,omitempty"`
	EndedAt         *string                         `json:"ended_at,omitempty"`
	Stop            *InterrogationStopRequest       `json:"stop,omitempty"`
	Scope           []InterrogationScopeTransaction `json:"scope"`
	Progress        InterrogationProgress           `json:"progress"`
	Certainty       *int                            `json:"certainty,omitempty"`
	Answer          *InterrogationAnswer            `json:"answer,omitempty"`
	ChangeCounts    InterrogationChangeCounts       `json:"change_counts"`
	Usage           InterrogationUsage              `json:"usage"`
	LastSequence    int64                           `json:"last_sequence"`
	Rounds          []InterrogationRound            `json:"rounds,omitempty"`
	// Detail only: the run\'s changes with what each measured.
	Changes []InterrogationRunChange `json:"changes,omitempty"`
}

type InterrogationProbe struct {
	Language string `json:"language"`
	Target   string `json:"target"`
}

type InterrogationChangeRef struct {
	ID        string               `json:"id"`
	DisplayID string               `json:"display_id"`
	Title     string               `json:"title"`
	Status    string               `json:"status"`
	Round     int                  `json:"round"`
	Trigger   InterrogationTrigger `json:"trigger"`
}

// InterrogationChange is an InstrumentationRule a run created, or a change it
// refused (Refused set, RuleName an id of its own).
type InterrogationChange struct {
	RuleName        string                       `json:"rule_name"`
	InterrogationID string                       `json:"interrogation_id"`
	Interrogation   *InterrogationChangeRef      `json:"interrogation,omitempty"`
	Kind            string                       `json:"kind"`
	Round           int                          `json:"round"`
	Source          InterrogationSource          `json:"source"`
	State           string                       `json:"state"`
	InEffect        bool                         `json:"in_effect"`
	CreatedAt       string                       `json:"created_at"`
	AppliedAt       *string                      `json:"applied_at,omitempty"`
	Settled         string                       `json:"settled,omitempty"`
	SettledAt       *string                      `json:"settled_at,omitempty"`
	EndedAt         *string                      `json:"ended_at,omitempty"`
	EndReason       string                       `json:"end_reason,omitempty"`
	EnabledBy       string                       `json:"enabled_by,omitempty"`
	EnabledAt       *string                      `json:"enabled_at,omitempty"`
	Probe           *InterrogationProbe          `json:"probe,omitempty"`
	Args            json.RawMessage              `json:"args,omitempty"`
	Reason          string                       `json:"reason"`
	Refused         string                       `json:"refused,omitempty"`
	RefusedDetail   string                       `json:"refused_detail,omitempty"`
	Measured        *InterrogationChangeMeasured `json:"measured,omitempty"`
}

type InterrogationChangesBySource struct {
	Source   InterrogationSource `json:"source"`
	Total    int                 `json:"total"`
	Enabled  int                 `json:"enabled"`
	Disabled int                 `json:"disabled"`
}

type InterrogationChangesSummary struct {
	Total    int                            `json:"total"`
	Enabled  int                            `json:"enabled"`
	Disabled int                            `json:"disabled"`
	ByKind   map[string]int                 `json:"by_kind"`
	BySource []InterrogationChangesBySource `json:"by_source"`
}

type InterrogationModelUsage struct {
	Calls        int    `json:"calls"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	Model        string `json:"model"`
}

type InterrogationSummary struct {
	Queued             int                         `json:"queued"`
	Running            int                         `json:"running"`
	RunningSources     []InterrogationSource       `json:"running_sources"`
	Total              int                         `json:"total"`
	Concluded          int                         `json:"concluded"`
	AvgRounds          *float64                    `json:"avg_rounds,omitempty"`
	AvgDurationSeconds *int                        `json:"avg_duration_seconds,omitempty"`
	Changes            InterrogationChangesSummary `json:"changes"`
	ModelUsage         InterrogationModelUsage     `json:"model_usage"`
}

type InterrogationBudgetOption struct {
	Supported bool  `json:"supported"`
	Default   *int  `json:"default,omitempty"`
	Min       *int  `json:"min,omitempty"`
	Max       *int  `json:"max,omitempty"`
	Choices   []int `json:"choices"`
}

type InterrogationCase struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

type InterrogationScopeByOption struct {
	Value               string `json:"value"`
	DefaultWithCase     bool   `json:"default_with_case"`
	DefaultWithQuestion bool   `json:"default_with_question"`
}

type InterrogationOptions struct {
	Enabled         bool                         `json:"enabled"`
	ModelConfigured bool                         `json:"model_configured"`
	Cases           []InterrogationCase          `json:"cases"`
	Changes         InterrogationChangeOptions   `json:"changes"`
	ScopeBy         []InterrogationScopeByOption `json:"scope_by"`
	MaxRounds       int                          `json:"max_rounds"`
	MaxTxIDs        int                          `json:"max_transaction_ids"`
	Budget          InterrogationBudgetOptions   `json:"budget"`
	Extend          InterrogationExtendOptions   `json:"extend"`
}

type InterrogationChangeOptions struct {
	Kinds []string `json:"kinds"`
}

type InterrogationBudgetOptions struct {
	TimeLimitSeconds InterrogationBudgetOption `json:"time_limit_seconds"`
	MaxChanges       InterrogationBudgetOption `json:"max_changes"`
}

type InterrogationExtendOptions struct {
	DefaultSeconds  int `json:"default_seconds"`
	MaxTotalSeconds int `json:"max_total_seconds"`
}

// Request bodies. `Actor` is set by the server from the signed-in user, never by
// the browser.

type InterrogationStartRequest struct {
	Source         InterrogationSource  `json:"source"`
	Case           string               `json:"case,omitempty"`
	Question       string               `json:"question,omitempty"`
	TransactionIDs []int64              `json:"transaction_ids,omitempty"`
	ScopeBy        string               `json:"scope_by,omitempty"`
	Changes        InterrogationChanges `json:"changes,omitempty"`
	Budget         *InterrogationBudget `json:"budget,omitempty"`
	Actor          string               `json:"actor,omitempty"`
}

type InterrogationStopBody struct {
	// "keep" or "disable".
	Changes string `json:"changes,omitempty"`
	Actor   string `json:"actor,omitempty"`
}

type InterrogationExtendBody struct {
	Seconds int    `json:"seconds"`
	Actor   string `json:"actor,omitempty"`
}

type InterrogationChangeActionBody struct {
	Actor string `json:"actor,omitempty"`
}

type InterrogationDisableAllBody struct {
	Source *InterrogationSource `json:"source,omitempty"`
	Actor  string               `json:"actor,omitempty"`
}

type InterrogationDisableAllResult struct {
	Count int `json:"count"`
}

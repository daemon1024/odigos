package apimap

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/blocks"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

const (
	// sourceLanguage is the language of every source with evidence: call
	// graphs exist for Java only.
	sourceLanguage = "java"
	// maxReason bounds a change's reason: model text about code, asked to be
	// one or two sentences.
	maxReason = interrogation.MaxReason
)

// InterrogationTitle is the run's question, else the question of the case it
// was started with, else the default question.
func InterrogationTitle(req repo.InterrogationRequest) string {
	if req.Question != "" {
		return req.Question
	}
	for _, c := range blocks.Cases() {
		if c.ID == req.Case {
			return c.Question
		}
	}
	return "What is worth instrumenting in " + k8sSource(req.Source).Name + "?"
}

// DisplayID is a run's label: INT- and the first eight hex digits of its id
// in upper case. It is not unique; the id is.
func DisplayID(id string) string {
	hex := strings.ReplaceAll(id, "-", "")
	if len(hex) > 8 {
		hex = hex[:8]
	}
	return "INT-" + strings.ToUpper(hex)
}

// FromInterrogation maps a run, read from its two sessions, to the wire type
// at now. rs are the run's rules as the cluster has them, nil when they could
// not be read: the run's changes are then what its state recorded. The list
// leaves out the rounds, the answer and the changes; detail adds them.
func FromInterrogation(in repo.Interrogation, rs []odigosv1.InstrumentationRule, detail bool, now time.Time) (apitypes.Interrogation, error) {
	st, err := decodeRun(in)
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	status, endReason, errText := in.Status()
	req := in.Request
	// A queued run has no state yet.
	if st.Graph == 0 {
		st.Case = req.Case
	}
	var maxChanges int
	if len(req.Changes.Allowed()) > 0 {
		maxChanges = req.Budget.MaxChanges
	}
	changes := runChanges(in, st, rs)
	out := apitypes.Interrogation{
		Id:              in.ID,
		DisplayId:       DisplayID(in.ID),
		Title:           InterrogationTitle(req),
		Source:          fromInterrogationSource(req.Source),
		Case:            st.Case,
		Question:        req.Question,
		TransactionIds:  nonNil(req.TransactionIDs),
		AllowedChanges:  fromInterrogationChanges(req.Changes),
		Budget:          apitypes.InterrogationBudget{TimeLimitSeconds: req.Budget.TimeLimitSeconds, MaxRounds: req.Budget.MaxRounds, MaxChanges: req.Budget.MaxChanges},
		Trigger:         fromInterrogationTrigger(req.Trigger),
		Status:          string(status),
		EndReason:       string(endReason),
		Error:           errText,
		CreatedAt:       in.CreatedAt,
		ExtendedSeconds: in.Control.ExtendSeconds,
		Stop:            fromInterrogationStop(in),
		Scope:           fromInterrogationScope(st.Scope),
		Progress:        apitypes.InterrogationProgress{Round: st.Round, MaxRounds: req.Budget.MaxRounds},
		ChangeCounts:    changeCounts(changes, rs),
		Usage: apitypes.InterrogationUsage{
			Rounds:       st.Round,
			ChangesUsed:  changesUsed(changes),
			MaxChanges:   maxChanges,
			ModelCalls:   st.ModelCalls,
			InputTokens:  st.InputTokens,
			OutputTokens: st.OutputTokens,
			Model:        st.Model,
		},
		LastSequence: in.Seq,
	}
	if !st.StartedAt.IsZero() {
		out.StartedAt = &st.StartedAt
		deadline := st.StartedAt.Add(time.Duration(req.Budget.TimeLimitSeconds+in.Control.ExtendSeconds) * time.Second)
		out.DeadlineAt = &deadline
	}
	switch {
	case in.Closed != nil:
		out.EndedAt = &in.Closed.At
	case !st.EndedAt.IsZero():
		out.EndedAt = &st.EndedAt
	}
	if out.StartedAt != nil {
		end := now
		if out.EndedAt != nil {
			end = *out.EndedAt
		}
		out.Usage.DurationSeconds = max(0, int(end.Sub(*out.StartedAt)/time.Second))
	}
	if in.Open {
		out.Progress.Node = st.Node
		if w := st.Wait; w != nil {
			out.Progress.Wait = &apitypes.InterrogationWait{Reason: string(w.Reason), Since: w.Since, DeadlineAt: timePtr(w.Until)}
		}
	}
	if st.Answer != nil {
		certainty := st.Answer.Certainty
		out.Certainty = &certainty
	}
	if detail {
		out.Answer = st.Answer
		out.Rounds = make([]apitypes.InterrogationRound, len(st.Rounds))
		for i, r := range st.Rounds {
			out.Rounds[i] = fromInterrogationRound(r, st.Changes)
		}
		out.Changes = changes
	}
	return out, nil
}

func decodeRun(in repo.Interrogation) (interrogation.State, error) {
	var st interrogation.State
	if len(in.Run) > 0 {
		if err := interrogation.DecodeRun(in.Run, &st); err != nil {
			return interrogation.State{}, fmt.Errorf("decode interrogation %s: %w", in.ID, err)
		}
	}
	return st, nil
}

// endedAt is when the run ended, zero while it is open.
func endedAt(in repo.Interrogation, st interrogation.State) time.Time {
	switch {
	case in.Open:
		return time.Time{}
	case in.Closed != nil:
		return in.Closed.At
	}
	return st.EndedAt
}

// fromInterrogationStop is the stop recorded in the run's control session, or
// the one that closed it while it was queued.
func fromInterrogationStop(in repo.Interrogation) *apitypes.InterrogationStopRequest {
	switch s, c := in.Control.Stop, in.Closed; {
	case s != nil:
		return &apitypes.InterrogationStopRequest{Changes: apitypes.InterrogationStopRequestChanges(s.Changes), Actor: s.Actor, RequestedAt: s.At}
	case c != nil && c.Reason == repo.InterrogationStoppedByUser:
		return &apitypes.InterrogationStopRequest{Changes: apitypes.InterrogationStopRequestChanges(c.Changes), Actor: c.Actor, RequestedAt: c.At}
	}
	return nil
}

// fromInterrogationRound maps r. Its proposed and applied changes are the
// run's changes of that round.
func fromInterrogationRound(r interrogation.Round, changes []interrogation.Change) apitypes.InterrogationRound {
	proposed, applied := []string{}, []string{}
	for _, c := range changes {
		if c.Round != r.Round {
			continue
		}
		proposed = append(proposed, c.Name)
		if !c.AppliedAt.IsZero() {
			applied = append(applied, c.Name)
		}
	}
	nodes := make([]apitypes.InterrogationNode, len(r.Nodes))
	for i, n := range r.Nodes {
		nodes[i] = apitypes.InterrogationNode{Name: n.Name, State: n.State, Visits: n.Visits, EnteredAt: n.EnteredAt, LeftAt: n.LeftAt}
	}
	return apitypes.InterrogationRound{
		Round:         r.Round,
		State:         r.State,
		Outcome:       r.Outcome,
		Final:         r.Final,
		StartedAt:     r.StartedAt,
		EndedAt:       r.EndedAt,
		Nodes:         nodes,
		Observed:      r.Observed,
		Reply:         r.Reply,
		Proposed:      proposed,
		Applied:       applied,
		ObservedAfter: r.ObservedAfter,
		Timings:       fromTimings(r.Timings),
	}
}

func fromTimings(timings []interrogation.TxTiming) []apitypes.InterrogationTransactionTimings {
	var out []apitypes.InterrogationTransactionTimings
	for _, t := range timings {
		out = append(out, apitypes.InterrogationTransactionTimings{
			TransactionId: int64(t.TransactionID), WindowSeconds: t.WindowSeconds, Requests: t.Requests, Errors: t.Errors,
			AvgMs: float32(t.AvgMs), P95Ms: float32(t.P95Ms), MaxMs: float32(t.MaxMs), AvgSpans: float32(t.AvgSpans), UncoveredAvgMs: float32(t.UncoveredAvgMs),
		})
	}
	return out
}

func fromMeasured(m *interrogation.Measured) *apitypes.InterrogationChangeMeasured {
	if m == nil {
		return nil
	}
	errs := make([]apitypes.InterrogationErrorCount, len(m.TopErrors))
	for i, e := range m.TopErrors {
		errs[i] = apitypes.InterrogationErrorCount{Message: e.Message, Count: e.Count}
	}
	return &apitypes.InterrogationChangeMeasured{
		WindowSeconds: m.WindowSeconds, MeasuredAt: m.MeasuredAt, Spans: m.Spans, Errors: m.Errors,
		AvgMs: float32(m.AvgMs), P95Ms: float32(m.P95Ms), MaxMs: float32(m.MaxMs), SelfAvgMs: float32(m.SelfAvgMs), TopErrors: errs,
	}
}

func fromInterrogationScope(scope []interrogation.ScopeTransaction) []apitypes.InterrogationScopeTransaction {
	out := make([]apitypes.InterrogationScopeTransaction, len(scope))
	for i, s := range scope {
		out[i] = apitypes.InterrogationScopeTransaction{TransactionId: int64(s.TransactionID), Operation: s.Operation, Kind: s.Kind, SelectedBy: s.SelectedBy}
	}
	return out
}

func fromInterrogationSource(s repo.InterrogationSource) apitypes.InterrogationSource {
	out := apitypes.InterrogationSource{Platform: string(s.Platform)}
	if k := s.K8s; k != nil {
		out.K8s = &apitypes.InterrogationK8sSource{Namespace: k.Namespace, Kind: k.Kind, Name: k.Name}
	}
	return out
}

// k8sSource is the k8s workload of s, zero for a source on another platform.
func k8sSource(s repo.InterrogationSource) repo.InterrogationK8sSource {
	if s.K8s == nil {
		return repo.InterrogationK8sSource{}
	}
	return *s.K8s
}

func fromInterrogationChanges(c repo.InterrogationChanges) apitypes.InterrogationChanges {
	allowed := func(k *repo.InterrogationChangeKind) *apitypes.InterrogationChangeAllowed {
		if k == nil {
			return nil
		}
		return &apitypes.InterrogationChangeAllowed{}
	}
	return apitypes.InterrogationChanges{
		CustomInstrumentation: allowed(c.CustomInstrumentation),
		KernelSpans:           allowed(c.KernelSpans),
		PayloadCollection:     allowed(c.PayloadCollection),
		HeadersCollection:     allowed(c.HeadersCollection),
		CodeAttributes:        allowed(c.CodeAttributes),
		TraceVerbosity:        allowed(c.TraceVerbosity),
	}
}

func fromInterrogationTrigger(t repo.InterrogationTrigger) apitypes.InterrogationTrigger {
	out := apitypes.InterrogationTrigger{Kind: string(t.Kind), Actor: t.Actor}
	if a := t.Alert; a != nil {
		out.Alert = &apitypes.InterrogationAlert{Name: a.Name, Key: a.Key, StartedAt: a.StartedAt, Url: a.URL, Summary: a.Summary}
	}
	return out
}

// Change states.
const (
	stateActive        = "active"
	stateDisabled      = "disabled"
	stateEnabledByUser = "enabled_by_user"
	stateRefused       = "refused"
	stateGivenUp       = "given_up"
	stateDeleted       = "deleted"
)

// Why a rule stopped counting while its run was open.
const (
	endNotAppliedInTime = "not_applied_in_time"
	endDeleted          = "deleted"
	endDisabled         = "disabled"
)

// changeCounts counts changes by state. A rule the run gave up on stays as the
// run left it, so it counts as active or disabled by its rule in rs; it isn't
// counted when the cluster wasn't read (rs is nil).
func changeCounts(changes []apitypes.InterrogationChange, rs []odigosv1.InstrumentationRule) apitypes.InterrogationChangeCounts {
	out := apitypes.InterrogationChangeCounts{Total: len(changes)}
	for _, c := range changes {
		switch c.State {
		case stateActive:
			out.Active++
		case stateDisabled, stateDeleted:
			out.Disabled++
		case stateGivenUp:
			if rs == nil {
				continue
			}
			i := slices.IndexFunc(rs, func(r odigosv1.InstrumentationRule) bool { return r.Name == c.RuleName })
			if i >= 0 && !rs[i].Spec.Disabled {
				out.Active++
			} else {
				out.Disabled++
			}
		case stateEnabledByUser:
			out.EnabledByUser++
		case stateRefused:
			out.Refused++
		}
	}
	return out
}

// changesUsed counts the rules the run created: every change but the
// refused ones, as the run's budget counts them.
func changesUsed(changes []apitypes.InterrogationChange) int {
	n := 0
	for _, c := range changes {
		if c.State != stateRefused {
			n++
		}
	}
	return n
}

// InterrogationList maps a page of runs to the wire list. byRun are the
// rules of every run by its id, nil when they could not be read.
func InterrogationList(runs []repo.Interrogation, byRun map[string][]odigosv1.InstrumentationRule, now time.Time) (apitypes.InterrogationList, error) {
	items := make([]apitypes.Interrogation, len(runs))
	for i, in := range runs {
		var rs []odigosv1.InstrumentationRule
		if byRun != nil {
			rs = nonNil(byRun[in.ID])
		}
		var err error
		if items[i], err = FromInterrogation(in, rs, false, now); err != nil {
			return apitypes.InterrogationList{}, err
		}
	}
	return apitypes.InterrogationList{Count: len(items), Items: items}, nil
}

// storedEvent is an event as the workflow stored it. Its payload is served as
// stored.
type storedEvent struct {
	interrogation.Event
	Payload json.RawMessage `json:"payload"`
}

func decodeEvent(ev repo.InterrogationEvent) (storedEvent, error) {
	var s storedEvent
	if err := json.Unmarshal(ev.JSON, &s); err != nil {
		return storedEvent{}, fmt.Errorf("decode interrogation event %d: %w", ev.Seq, err)
	}
	return s, nil
}

// InterrogationEventList maps a page of a run's event log to the wire list.
func InterrogationEventList(page repo.InterrogationEvents) (apitypes.InterrogationEventList, error) {
	items := make([]apitypes.InterrogationEvent, len(page.Items))
	for i, ev := range page.Items {
		s, err := decodeEvent(ev)
		if err != nil {
			return apitypes.InterrogationEventList{}, err
		}
		payload := s.Payload
		if len(payload) == 0 {
			payload = json.RawMessage(`{}`)
		}
		items[i] = apitypes.InterrogationEvent{
			Sequence: s.Seq,
			Type:     s.Type,
			Time:     s.Time,
			Round:    s.Round,
			Node:     s.Node,
			ChangeId: s.ChangeID,
			Message:  s.Message,
			Payload:  payload,
		}
	}
	return apitypes.InterrogationEventList{
		Count:        len(items),
		Items:        items,
		LastSequence: page.LastSequence,
		Complete:     page.Complete,
	}, nil
}

// runChanges lists every change of a run, oldest first: its rules as rs has
// them, joined by name with what its state recorded, and the changes it
// refused. With rs nil the rules are what the state recorded.
func runChanges(in repo.Interrogation, st interrogation.State, rs []odigosv1.InstrumentationRule) []apitypes.InterrogationChange {
	ended := endedAt(in, st)
	src := fromInterrogationSource(in.Request.Source)
	byName := make(map[string]*interrogation.Change, len(st.Changes))
	for i := range st.Changes {
		byName[st.Changes[i].Name] = &st.Changes[i]
	}
	out := make([]apitypes.InterrogationChange, 0, len(rs)+len(st.Changes))
	inCluster := make(map[string]bool, len(rs))
	for i := range rs {
		inCluster[rs[i].Name] = true
		ch := ruleChange(&rs[i], byName[rs[i].Name], ended)
		ch.Source = src
		out = append(out, ch)
	}
	for i := range st.Changes {
		c := &st.Changes[i]
		if inCluster[c.Name] {
			continue
		}
		ch := stateChange(in, c, rs != nil, ended)
		ch.Source = src
		out = append(out, ch)
	}
	sortChanges(out)
	return out
}

func sortChanges(changes []apitypes.InterrogationChange) {
	slices.SortStableFunc(changes, func(a, b apitypes.InterrogationChange) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RuleName, b.RuleName))
	})
}

// ruleChange is a rule of a run as the cluster has it, with what the run
// recorded of it, nil when it recorded nothing. ended is when the run ended,
// zero while it is open or unknown. The caller sets the source.
func ruleChange(r *odigosv1.InstrumentationRule, c *interrogation.Change, ended time.Time) apitypes.InterrogationChange {
	out := apitypes.InterrogationChange{
		RuleName:        r.Name,
		InterrogationId: rules.RunID(r),
		Kind:            string(rules.KindOf(r)),
		Round:           max(rules.Round(r)-1, 0),
		CreatedAt:       r.CreationTimestamp.Time,
		Settled:         apitypes.InterrogationChangeSettled(rules.Settled(r)),
		EnabledBy:       r.Annotations[rules.EnabledByAnnotation],
		Reason:          changeReason(r.Spec.Notes),
	}
	if at, err := time.Parse(time.RFC3339, r.Annotations[rules.EnabledAtAnnotation]); err == nil {
		out.EnabledAt = &at
	}
	if out.Settled != "" {
		out.SettledAt = timePtr(ended)
	}
	if targets := rules.JavaTargets(r); len(targets) > 0 {
		out.Probe = &apitypes.InterrogationProbe{Language: sourceLanguage, Target: targets[0]}
	}
	if c != nil {
		recorded(&out, c)
	}
	switch {
	case !r.Spec.Disabled && out.Settled != "" && out.EnabledBy != "":
		out.State = stateEnabledByUser
	case c != nil && !c.GivenUpAt.IsZero():
		out.State = stateGivenUp
	case r.Spec.Disabled:
		out.State = stateDisabled
	default:
		out.State = stateActive
	}
	if c == nil {
		return out
	}
	endedByPerson := !c.EndedAt.IsZero()
	if endedByPerson && c.GivenUpAt.IsZero() {
		out.EndReason = endDisabled
	}
	// The run checks the source's agents only while it waits for a rule, so
	// a rule is in effect when the run found it so and it is still enabled;
	// once the run has ended nothing checks it.
	out.InEffect = ended.IsZero() && !r.Spec.Disabled && !c.AppliedAt.IsZero() && (!endedByPerson || out.State == stateEnabledByUser)
	return out
}

// stateChange is a change the run recorded whose rule is not in the cluster:
// one it refused, or, when inCluster says the cluster was read, a rule
// deleted: by a person while the run was open, which the run recorded, or
// after the run ended, by a person or by the sweep once it was disabled.
// ended is when the run ended, zero while it is open. The caller sets the
// source.
func stateChange(in repo.Interrogation, c *interrogation.Change, inCluster bool, ended time.Time) apitypes.InterrogationChange {
	out := apitypes.InterrogationChange{
		RuleName:        c.Name,
		InterrogationId: in.ID,
		Kind:            string(c.Kind),
		Round:           c.Round,
		CreatedAt:       c.CreatedAt,
	}
	recorded(&out, c)
	switch {
	case c.Refused != "":
		out.State, out.Refused, out.RefusedDetail = stateRefused, c.Refused, c.Detail
	case !c.GivenUpAt.IsZero():
		out.State = stateGivenUp
	case inCluster && c.EndedAt.IsZero() && !ended.IsZero():
		out.State = stateDeleted
		out.Settled = apitypes.InterrogationChangeSettled(in.ChangesOnEnd())
		out.SettledAt = timePtr(ended)
	case inCluster:
		// A state written before the run recorded why reads as a deletion.
		out.State, out.EndReason = stateDeleted, cmp.Or(c.EndReason, endDeleted)
	case !c.EndedAt.IsZero():
		out.State, out.EndReason = stateDisabled, endDisabled
	default:
		out.State = stateActive
		out.InEffect = ended.IsZero() && !c.AppliedAt.IsZero()
	}
	return out
}

// recorded adds to out what the run recorded of the change.
func recorded(out *apitypes.InterrogationChange, c *interrogation.Change) {
	if !c.CreatedAt.IsZero() {
		out.CreatedAt = c.CreatedAt
	}
	if c.Reason != "" {
		out.Reason = changeReason(c.Reason)
	}
	if c.Target != "" {
		out.Probe = &apitypes.InterrogationProbe{Language: cmp.Or(c.Language, sourceLanguage), Target: c.Target}
	}
	if len(c.Args) > 0 {
		out.Args = c.Args
	}
	out.AppliedAt = timePtr(c.AppliedAt)
	out.EndedAt = timePtr(c.EndedAt)
	if !c.GivenUpAt.IsZero() {
		out.EndedAt, out.EndReason = timePtr(c.GivenUpAt), endNotAppliedInTime
	}
	out.Measured = fromMeasured(c.Measured)
}

// changeReason is the model's reason for a change, cut to maxReason
// characters.
func changeReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if r := []rune(reason); len(r) > maxReason {
		return string(r[:maxReason-1]) + "…"
	}
	return reason
}

func changeRef(in repo.Interrogation) *apitypes.InterrogationChangeRef {
	status, _, _ := in.Status()
	return &apitypes.InterrogationChangeRef{
		Id:        in.ID,
		DisplayId: DisplayID(in.ID),
		Title:     InterrogationTitle(in.Request),
		Status:    string(status),
		Round:     in.Round,
		Trigger:   fromInterrogationTrigger(in.Request.Trigger),
	}
}

// InterrogationRunChanges lists every change of one run, oldest first, each
// with its run. rs are the run's rules, nil when they could not be read.
func InterrogationRunChanges(in repo.Interrogation, rs []odigosv1.InstrumentationRule) (apitypes.InterrogationChangeList, error) {
	st, err := decodeRun(in)
	if err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	items := runChanges(in, st, rs)
	ref := changeRef(in)
	for i := range items {
		items[i].Interrogation = ref
	}
	return apitypes.InterrogationChangeList{Count: len(items), Items: items}, nil
}

// RuleChange is one rule of a run as the change it is, with its run.
func RuleChange(in repo.Interrogation, r *odigosv1.InstrumentationRule) (apitypes.InterrogationChange, error) {
	st, err := decodeRun(in)
	if err != nil {
		return apitypes.InterrogationChange{}, err
	}
	return runRuleChange(in, st, r), nil
}

// runRuleChange is r, a rule of the run in, with what st recorded of it.
func runRuleChange(in repo.Interrogation, st interrogation.State, r *odigosv1.InstrumentationRule) apitypes.InterrogationChange {
	var c *interrogation.Change
	if i := slices.IndexFunc(st.Changes, func(c interrogation.Change) bool { return c.Name == r.Name }); i >= 0 {
		c = &st.Changes[i]
	}
	ch := ruleChange(r, c, endedAt(in, st))
	ch.Source = fromInterrogationSource(in.Request.Source)
	ch.Interrogation = changeRef(in)
	return ch
}

// ClusterChangeList maps the rules every run made that are in the cluster
// to the wire list, oldest first. runs are the runs the server still has, by
// id; a rule of a run that aged out has no run and no record of its own.
func ClusterChangeList(rs []odigosv1.InstrumentationRule, runs map[string]repo.Interrogation) apitypes.InterrogationChangeList {
	states := map[string]interrogation.State{}
	items := make([]apitypes.InterrogationChange, 0, len(rs))
	for i := range rs {
		r := &rs[i]
		in, ok := runs[rules.RunID(r)]
		if !ok {
			items = append(items, RunlessRuleChange(r))
			continue
		}
		st, seen := states[in.ID]
		if !seen {
			// A state that cannot be decoded does not fail the page: the
			// run's rules are listed without what it recorded.
			st, _ = decodeRun(in)
			states[in.ID] = st
		}
		items = append(items, runRuleChange(in, st, r))
	}
	sortChanges(items)
	return apitypes.InterrogationChangeList{Count: len(items), Items: items}
}

// RunlessRuleChange is r, a rule whose run the server no longer has, as the
// change it is.
func RunlessRuleChange(r *odigosv1.InstrumentationRule) apitypes.InterrogationChange {
	ch := ruleChange(r, nil, time.Time{})
	ch.Source = ruleSource(r)
	return ch
}

// ruleSource is the workload a rule is scoped to as a source; zero for a
// rule that is not scoped to one workload.
func ruleSource(r *odigosv1.InstrumentationRule) apitypes.InterrogationSource {
	w, ok := rules.Workload(r)
	if !ok {
		return apitypes.InterrogationSource{}
	}
	return apitypes.InterrogationSource{
		Platform: string(repo.SourcePlatformK8s),
		K8s:      &apitypes.InterrogationK8sSource{Namespace: w.Namespace, Kind: string(w.Kind), Name: w.Name},
	}
}

// FromInterrogationChangesSummary sums up the rules every run made that are
// in the cluster.
func FromInterrogationChangesSummary(rs []odigosv1.InstrumentationRule) apitypes.InterrogationChangesSummary {
	out := apitypes.InterrogationChangesSummary{ByKind: map[string]int{}, BySource: []apitypes.InterrogationChangesBySource{}}
	bySource := map[string]int{}
	for i := range rs {
		r := &rs[i]
		src := ruleSource(r)
		key := ""
		if src.K8s != nil {
			key = src.K8s.Namespace + "/" + src.K8s.Kind + "/" + src.K8s.Name
		}
		j, ok := bySource[key]
		if !ok {
			j = len(out.BySource)
			bySource[key] = j
			out.BySource = append(out.BySource, apitypes.InterrogationChangesBySource{Source: src})
		}
		b := &out.BySource[j]
		out.Total++
		b.Total++
		if r.Spec.Disabled {
			out.Disabled++
			b.Disabled++
			continue
		}
		out.Enabled++
		b.Enabled++
		out.ByKind[string(rules.KindOf(r))]++
	}
	return out
}

// FromInterrogationSummary maps the list page's counters to the wire type.
func FromInterrogationSummary(s repo.InterrogationSummary, changes apitypes.InterrogationChangesSummary) apitypes.InterrogationSummary {
	running := make([]apitypes.InterrogationSource, len(s.RunningSources))
	for i, src := range s.RunningSources {
		running[i] = fromInterrogationSource(src)
	}
	out := apitypes.InterrogationSummary{
		Queued:         s.Queued,
		Running:        s.Running,
		RunningSources: running,
		Total:          s.Total,
		Concluded:      s.Ended,
		Changes:        changes,
		ModelUsage: apitypes.InterrogationModelUsage{
			Calls:        int(s.ModelCalls),
			InputTokens:  s.InputTokens,
			OutputTokens: s.OutputTokens,
			Model:        s.Model,
		},
	}
	if s.Averaged > 0 {
		rounds, seconds := float32(s.AvgRounds), int(s.AvgDurationSeconds)
		out.AvgRounds, out.AvgDurationSeconds = &rounds, &seconds
	}
	return out
}

// InterrogationSourceList maps the workloads with evidence to the picker's
// list.
func InterrogationSourceList(sources []repo.InterrogationSourceStat) apitypes.InterrogationSourceList {
	items := make([]apitypes.InterrogationPickerSource, len(sources))
	for i, s := range sources {
		k := k8sSource(s.Source)
		items[i] = apitypes.InterrogationPickerSource{
			Namespace:    k.Namespace,
			Kind:         k.Kind,
			Name:         k.Name,
			Language:     sourceLanguage,
			Transactions: s.Transactions,
			LastSeen:     timePtr(s.LastSeen),
			Busy:         s.OpenID != "",
		}
		if s.OpenID != "" {
			items[i].ActiveInterrogationId = s.OpenID
			items[i].ActiveDisplayId = DisplayID(s.OpenID)
		}
	}
	return apitypes.InterrogationSourceList{Count: len(items), Items: items}
}

// InterrogationSourceTransactionList maps a workload's transactions to the
// Focus list.
func InterrogationSourceTransactionList(txs []repo.InterrogationTransaction) apitypes.InterrogationSourceTransactionList {
	items := make([]apitypes.InterrogationSourceTransaction, len(txs))
	for i, tx := range txs {
		items[i] = apitypes.InterrogationSourceTransaction{
			TransactionId: tx.TransactionID,
			Operation:     tx.Operation,
			Kind:          string(tx.Kind),
			Volume:        tx.Volume,
			LastSeen:      timePtr(tx.LastSeen),
			Functions:     tx.Functions,
		}
	}
	return apitypes.InterrogationSourceTransactionList{Count: len(items), Items: items}
}

// timePtr is t, or nil for an unset time, which the wire omits.
func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// nonNil is s, or an empty slice for nil, so it is written as [] and not
// null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

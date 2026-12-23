package insights

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/odigos-io/odigos/frontend/graph/model"
)

// The change kinds the API takes, and whether the start form turns each on by
// default. Kinds that collect values (payloads, headers) are left for the
// person starting the run to opt in to. A kind the API adds later starts off,
// and a start that allows it is refused, until it is listed here.
var interrogationChangeKindDefaults = map[string]bool{
	"custom_instrumentation": true,
	"kernel_spans":           true,
	"code_attributes":        true,
	"trace_verbosity":        true,
	"payload_collection":     false,
	"headers_collection":     false,
}

// InterrogationSourceToModel maps the API's k8s source to the GraphQL id; a
// source on another platform has no k8s part and maps to an empty id. The API
// writes kinds as Kubernetes does (Deployment); a kind in another case still
// maps, and one GraphQL doesn't know is kept as it came.
func InterrogationSourceToModel(source InterrogationSource) *model.K8sWorkloadID {
	if source.K8s == nil {
		return &model.K8sWorkloadID{}
	}
	workload := source.K8s
	kind := model.K8sResourceKind(workload.Kind)
	for _, known := range model.AllK8sResourceKind {
		if strings.EqualFold(string(known), workload.Kind) {
			kind = known
			break
		}
	}
	return &model.K8sWorkloadID{Namespace: workload.Namespace, Kind: kind, Name: workload.Name}
}

// InterrogationSourceFromModel is the API's k8s source for a GraphQL id.
func InterrogationSourceFromModel(source *model.K8sWorkloadIDInput) InterrogationSource {
	if source == nil {
		return InterrogationSource{}
	}
	return InterrogationSource{
		Platform: string(model.ComputePlatformTypeK8s),
		K8s:      &InterrogationK8sSource{Namespace: source.Namespace, Kind: string(source.Kind), Name: source.Name},
	}
}

// ParseInterrogationTransactionIDs reads the GraphQL transaction ids (strings,
// as they are 64-bit) into the API's integers.
func ParseInterrogationTransactionIDs(ids []string) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		parsed, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: transaction id %q is not a number", ErrBadRequest, id)
		}
		out = append(out, parsed)
	}
	return out, nil
}

func optionalText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func optionalCount(value int) *int {
	if value == 0 {
		return nil
	}
	return &value
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// interrogationChangeKinds lists the kinds of change a run may make, as GraphQL
// names them in allowChanges, sorted so they stay in order from poll to poll.
func interrogationChangeKinds(changes InterrogationChanges) []string {
	kinds := make([]string, 0, len(changes))
	for kind := range changes {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

func interrogationTriggerToModel(trigger InterrogationTrigger) *model.InterrogationTrigger {
	return &model.InterrogationTrigger{Kind: trigger.Kind, Actor: optionalText(trigger.Actor)}
}

func interrogationReadingToModel(reading *InterrogationEvidenceCounts) *model.InterrogationCallGraphReading {
	if reading == nil {
		return nil
	}
	return &model.InterrogationCallGraphReading{
		Transactions: reading.Transactions,
		Functions:    reading.Functions,
		Edges:        reading.Edges,
		NewEdges:     reading.NewEdges,
	}
}

func interrogationRoundToModel(round InterrogationRound) *model.InterrogationRound {
	nodes := make([]*model.InterrogationRoundNode, 0, len(round.Nodes))
	for _, node := range round.Nodes {
		nodes = append(nodes, &model.InterrogationRoundNode{
			Name:      node.Name,
			State:     node.State,
			Visits:    node.Visits,
			EnteredAt: node.EnteredAt,
			LeftAt:    node.LeftAt,
		})
	}
	var reply *model.InterrogationModelReply
	if round.Reply != nil {
		reply = &model.InterrogationModelReply{
			Text:      round.Reply.Text,
			Summary:   optionalText(round.Reply.Summary),
			Reasons:   interrogationReasonsToModel(round.Reply.Reasons),
			Certainty: round.Reply.Certainty,
			Done:      round.Reply.Done,
		}
	}
	return &model.InterrogationRound{
		Round:         round.Round,
		State:         round.State,
		Outcome:       optionalText(round.Outcome),
		Final:         round.Final,
		StartedAt:     round.StartedAt,
		EndedAt:       round.EndedAt,
		Nodes:         nodes,
		Observed:      interrogationReadingToModel(round.Observed),
		Reply:         reply,
		Proposed:      nonNilStrings(round.Proposed),
		Applied:       nonNilStrings(round.Applied),
		ObservedAfter: interrogationReadingToModel(round.ObservedAfter),
		Timings:       interrogationTimingsToModel(round.Timings),
	}
}

func interrogationTimingsToModel(timings []InterrogationTransactionTimings) []*model.InterrogationTransactionTimings {
	if timings == nil {
		return nil
	}
	out := make([]*model.InterrogationTransactionTimings, 0, len(timings))
	for _, timing := range timings {
		out = append(out, &model.InterrogationTransactionTimings{
			TransactionID:  strconv.FormatInt(timing.TransactionID, 10),
			WindowSeconds:  timing.WindowSeconds,
			Requests:       timing.Requests,
			Errors:         timing.Errors,
			AvgMs:          timing.AvgMs,
			P95Ms:          timing.P95Ms,
			MaxMs:          timing.MaxMs,
			AvgSpans:       timing.AvgSpans,
			UncoveredAvgMs: timing.UncoveredAvgMs,
		})
	}
	return out
}

// interrogationReasonsToModel keeps absent reasons absent (nil).
func interrogationReasonsToModel(reasons []InterrogationAnswerReason) []*model.InterrogationAnswerReason {
	if reasons == nil {
		return nil
	}
	out := make([]*model.InterrogationAnswerReason, 0, len(reasons))
	for _, reason := range reasons {
		out = append(out, &model.InterrogationAnswerReason{
			Text:           reason.Text,
			Basis:          reason.Basis,
			ChangeIds:      nonNilStrings(reason.ChangeIds),
			TransactionIds: nonNilStrings(reason.TransactionIds),
		})
	}
	return out
}

func interrogationMeasuredToModel(measured *InterrogationChangeMeasured) *model.InterrogationChangeMeasured {
	if measured == nil {
		return nil
	}
	topErrors := make([]*model.InterrogationErrorCount, 0, len(measured.TopErrors))
	for _, topError := range measured.TopErrors {
		topErrors = append(topErrors, &model.InterrogationErrorCount{Message: topError.Message, Count: topError.Count})
	}
	return &model.InterrogationChangeMeasured{
		WindowSeconds: measured.WindowSeconds,
		MeasuredAt:    measured.MeasuredAt,
		Spans:         measured.Spans,
		Errors:        measured.Errors,
		AvgMs:         measured.AvgMs,
		P95Ms:         measured.P95Ms,
		MaxMs:         measured.MaxMs,
		SelfAvgMs:     measured.SelfAvgMs,
		TopErrors:     topErrors,
	}
}

// InterrogationToModel maps a run. `rounds` is nil on the list, where the API
// leaves it out.
func InterrogationToModel(run Interrogation) *model.Interrogation {
	transactionIDs := make([]string, 0, len(run.TransactionIDs))
	for _, id := range run.TransactionIDs {
		transactionIDs = append(transactionIDs, strconv.FormatInt(id, 10))
	}
	scope := make([]*model.InterrogationScopeTransaction, 0, len(run.Scope))
	for _, tx := range run.Scope {
		scope = append(scope, &model.InterrogationScopeTransaction{
			TransactionID: strconv.FormatInt(tx.TransactionID, 10),
			Operation:     tx.Operation,
			Kind:          tx.Kind,
			SelectedBy:    tx.SelectedBy,
		})
	}

	var stop *model.InterrogationStop
	if run.Stop != nil {
		stop = &model.InterrogationStop{RequestedAt: run.Stop.RequestedAt, Changes: run.Stop.Changes, Actor: optionalText(run.Stop.Actor)}
	}
	var wait *model.InterrogationWait
	if run.Progress.Wait != nil {
		wait = &model.InterrogationWait{Reason: run.Progress.Wait.Reason, Since: run.Progress.Wait.Since, DeadlineAt: run.Progress.Wait.DeadlineAt}
	}
	var answer *model.InterrogationAnswer
	if run.Answer != nil {
		answer = &model.InterrogationAnswer{
			Text:      run.Answer.Text,
			Summary:   optionalText(run.Answer.Summary),
			Reasons:   interrogationReasonsToModel(run.Answer.Reasons),
			Certainty: run.Answer.Certainty,
			Final:     run.Answer.Final,
			Round:     run.Answer.Round,
			UpdatedAt: run.Answer.UpdatedAt,
		}
	}
	var rounds []*model.InterrogationRound
	if run.Rounds != nil {
		rounds = make([]*model.InterrogationRound, 0, len(run.Rounds))
		for _, round := range run.Rounds {
			rounds = append(rounds, interrogationRoundToModel(round))
		}
	}
	var changes []*model.InterrogationRunChange
	if run.Changes != nil {
		changes = make([]*model.InterrogationRunChange, 0, len(run.Changes))
		for _, change := range run.Changes {
			changes = append(changes, &model.InterrogationRunChange{RuleName: change.RuleName, Measured: interrogationMeasuredToModel(change.Measured)})
		}
	}

	// Goal stays empty: the API has no goals.
	return &model.Interrogation{
		ID:             run.ID,
		DisplayID:      run.DisplayID,
		Title:          run.Title,
		Source:         InterrogationSourceToModel(run.Source),
		Question:       run.Question,
		TransactionIds: transactionIDs,
		AllowChanges:   interrogationChangeKinds(run.AllowedChanges),
		Budget: &model.InterrogationBudget{
			MaxChanges:       run.Budget.MaxChanges,
			TimeLimitSeconds: run.Budget.TimeLimitSeconds,
			MaxRounds:        run.Budget.MaxRounds,
		},
		Trigger:         interrogationTriggerToModel(run.Trigger),
		Status:          run.Status,
		EndReason:       run.EndReason,
		Error:           optionalText(run.Error),
		CreatedAt:       run.CreatedAt,
		StartedAt:       run.StartedAt,
		DeadlineAt:      run.DeadlineAt,
		ExtendedSeconds: optionalCount(run.ExtendedSeconds),
		EndedAt:         run.EndedAt,
		Stop:            stop,
		Scope:           scope,
		Progress: &model.InterrogationProgress{
			Round:     run.Progress.Round,
			MaxRounds: run.Progress.MaxRounds,
			Node:      optionalText(run.Progress.Node),
			Wait:      wait,
		},
		Certainty: run.Certainty,
		ChangeCounts: &model.InterrogationChangeCounts{
			Total:         run.ChangeCounts.Total,
			Active:        run.ChangeCounts.Active,
			Disabled:      run.ChangeCounts.Disabled,
			EnabledByUser: run.ChangeCounts.EnabledByUser,
			Refused:       run.ChangeCounts.Refused,
		},
		Usage: &model.InterrogationUsage{
			Rounds:          run.Usage.Rounds,
			DurationSeconds: run.Usage.DurationSeconds,
			ChangesUsed:     run.Usage.ChangesUsed,
			MaxChanges:      run.Usage.MaxChanges,
			ModelCalls:      run.Usage.ModelCalls,
			InputTokens:     int(run.Usage.InputTokens),
			OutputTokens:    int(run.Usage.OutputTokens),
			Model:           optionalText(run.Usage.Model),
		},
		LastSequence: int(run.LastSequence),
		Answer:       answer,
		Rounds:       rounds,
		Changes:      changes,
	}
}

func InterrogationsToModel(runs []Interrogation) []*model.Interrogation {
	out := make([]*model.Interrogation, 0, len(runs))
	for _, run := range runs {
		out = append(out, InterrogationToModel(run))
	}
	return out
}

func InterrogationChangeToModel(change InterrogationChange) *model.InterrogationChange {
	var ref *model.InterrogationChangeRef
	if change.Interrogation != nil {
		ref = &model.InterrogationChangeRef{
			ID:        change.Interrogation.ID,
			DisplayID: change.Interrogation.DisplayID,
			Title:     change.Interrogation.Title,
			Status:    change.Interrogation.Status,
			Round:     change.Interrogation.Round,
			Trigger:   interrogationTriggerToModel(change.Interrogation.Trigger),
		}
	}
	var probe *model.InterrogationProbe
	if change.Probe != nil {
		probe = &model.InterrogationProbe{Language: change.Probe.Language, Target: change.Probe.Target}
	}
	var args *string
	if string(change.Args) != "null" {
		args = optionalText(string(change.Args))
	}
	return &model.InterrogationChange{
		RuleName:        change.RuleName,
		InterrogationID: change.InterrogationID,
		Interrogation:   ref,
		Kind:            change.Kind,
		Round:           change.Round,
		Source:          InterrogationSourceToModel(change.Source),
		State:           change.State,
		InEffect:        change.InEffect,
		CreatedAt:       change.CreatedAt,
		AppliedAt:       change.AppliedAt,
		Settled:         optionalText(change.Settled),
		SettledAt:       change.SettledAt,
		EndedAt:         change.EndedAt,
		EndReason:       optionalText(change.EndReason),
		EnabledBy:       optionalText(change.EnabledBy),
		EnabledAt:       change.EnabledAt,
		Probe:           probe,
		Args:            args,
		Reason:          change.Reason,
		Refused:         optionalText(change.Refused),
		RefusedDetail:   optionalText(change.RefusedDetail),
		Measured:        interrogationMeasuredToModel(change.Measured),
	}
}

func InterrogationChangesToModel(changes []InterrogationChange) []*model.InterrogationChange {
	out := make([]*model.InterrogationChange, 0, len(changes))
	for _, change := range changes {
		out = append(out, InterrogationChangeToModel(change))
	}
	return out
}

// InterrogationChangesSummaryToModel maps the totals. The API's `by_kind` is an
// object keyed by kind; GraphQL gets it as a list, by kind name, so it stays in
// the same order from poll to poll.
func InterrogationChangesSummaryToModel(summary InterrogationChangesSummary) *model.InterrogationChangesSummary {
	kinds := make([]string, 0, len(summary.ByKind))
	for kind := range summary.ByKind {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	byKind := make([]*model.InterrogationChangesByKind, 0, len(kinds))
	for _, kind := range kinds {
		byKind = append(byKind, &model.InterrogationChangesByKind{Kind: kind, Enabled: summary.ByKind[kind]})
	}
	bySource := make([]*model.InterrogationChangesBySource, 0, len(summary.BySource))
	for _, source := range summary.BySource {
		bySource = append(bySource, &model.InterrogationChangesBySource{
			Source:   InterrogationSourceToModel(source.Source),
			Total:    source.Total,
			Enabled:  source.Enabled,
			Disabled: source.Disabled,
		})
	}
	return &model.InterrogationChangesSummary{
		Total:    summary.Total,
		Enabled:  summary.Enabled,
		Disabled: summary.Disabled,
		ByKind:   byKind,
		BySource: bySource,
	}
}

func InterrogationSummaryToModel(summary InterrogationSummary) *model.InterrogationSummary {
	runningSources := make([]*model.K8sWorkloadID, 0, len(summary.RunningSources))
	for _, source := range summary.RunningSources {
		runningSources = append(runningSources, InterrogationSourceToModel(source))
	}
	return &model.InterrogationSummary{
		Queued:             summary.Queued,
		Running:            summary.Running,
		RunningSources:     runningSources,
		Total:              summary.Total,
		Concluded:          summary.Concluded,
		AvgRounds:          summary.AvgRounds,
		AvgDurationSeconds: summary.AvgDurationSeconds,
		Changes:            InterrogationChangesSummaryToModel(summary.Changes),
		ModelUsage: &model.InterrogationModelUsage{
			Calls:        summary.ModelUsage.Calls,
			InputTokens:  int(summary.ModelUsage.InputTokens),
			OutputTokens: int(summary.ModelUsage.OutputTokens),
			Model:        summary.ModelUsage.Model,
		},
	}
}

func interrogationBudgetOptionToModel(option InterrogationBudgetOption) *model.InterrogationBudgetOption {
	choices := option.Choices
	if choices == nil {
		choices = []int{}
	}
	return &model.InterrogationBudgetOption{
		Supported: option.Supported,
		Default:   option.Default,
		Min:       option.Min,
		Max:       option.Max,
		Choices:   choices,
	}
}

// InterrogationOptionsToModel maps the start form's options. The API has no
// goals and no added-span cap, so goals is empty and maxAddedSpansPerMin is
// unsupported. A change kind the API offers has no default there; the form
// preselects those interrogationChangeKindDefaults turns on, since it has no
// control for the kinds and a run without any is read-only.
func InterrogationOptionsToModel(options InterrogationOptions) *model.InterrogationOptions {
	cases := make([]*model.InterrogationCase, 0, len(options.Cases))
	for _, c := range options.Cases {
		cases = append(cases, &model.InterrogationCase{ID: c.ID, Question: c.Question})
	}
	scopeBy := make([]*model.InterrogationScopeByOption, 0, len(options.ScopeBy))
	for _, o := range options.ScopeBy {
		scopeBy = append(scopeBy, &model.InterrogationScopeByOption{Value: o.Value, DefaultWithCase: o.DefaultWithCase, DefaultWithQuestion: o.DefaultWithQuestion})
	}
	changeKinds := make([]*model.InterrogationOption, 0, len(options.Changes.Kinds))
	for _, kind := range options.Changes.Kinds {
		changeKinds = append(changeKinds, &model.InterrogationOption{Value: kind, Supported: true, Default: interrogationChangeKindDefaults[kind]})
	}
	return &model.InterrogationOptions{
		Enabled:         options.Enabled,
		ModelConfigured: options.ModelConfigured,
		Goals:           []*model.InterrogationOption{},
		Cases:           cases,
		ChangeKinds:     changeKinds,
		ScopeBy:         scopeBy,
		Budget: &model.InterrogationBudgetOptions{
			MaxChanges:          interrogationBudgetOptionToModel(options.Budget.MaxChanges),
			MaxAddedSpansPerMin: interrogationBudgetOptionToModel(InterrogationBudgetOption{}),
			TimeLimitSeconds:    interrogationBudgetOptionToModel(options.Budget.TimeLimitSeconds),
		},
		MaxRounds: options.MaxRounds,
		Extend: &model.InterrogationExtendOptions{
			DefaultSeconds:  options.Extend.DefaultSeconds,
			MaxTotalSeconds: options.Extend.MaxTotalSeconds,
		},
		MaxTransactionIds: options.MaxTxIDs,
	}
}

// InterrogationStartRequestFromModel builds the start body from the GraphQL
// input. The actor is the signed-in user, set by the server. The API has no
// goals, so a goal is refused. The API ignores a change kind it doesn't know,
// which would start a read-only run, so an unknown kind is refused here too.
// The API validates the limits.
func InterrogationStartRequestFromModel(input model.StartInterrogationInput, actor string) (InterrogationStartRequest, error) {
	transactionIDs, err := ParseInterrogationTransactionIDs(input.TransactionIds)
	if err != nil {
		return InterrogationStartRequest{}, err
	}
	if input.Goal != nil && *input.Goal != "" {
		return InterrogationStartRequest{}, fmt.Errorf("%w: unknown goal %q", ErrBadRequest, *input.Goal)
	}
	request := InterrogationStartRequest{
		Source:         InterrogationSourceFromModel(input.Source),
		TransactionIDs: transactionIDs,
		Actor:          actor,
	}
	if len(input.AllowChanges) > 0 {
		request.Changes = InterrogationChanges{}
		for _, kind := range input.AllowChanges {
			if _, known := interrogationChangeKindDefaults[kind]; !known {
				return InterrogationStartRequest{}, fmt.Errorf("%w: unknown change kind %q", ErrBadRequest, kind)
			}
			request.Changes[kind] = struct{}{}
		}
	}
	if input.Case != nil {
		request.Case = *input.Case
	}
	if input.Question != nil {
		request.Question = strings.TrimSpace(*input.Question)
	}
	if input.ScopeBy != nil {
		request.ScopeBy = *input.ScopeBy
	}
	if budget := input.Budget; budget != nil && (budget.TimeLimitSeconds != nil || budget.MaxChanges != nil) {
		request.Budget = &InterrogationBudget{}
		if budget.TimeLimitSeconds != nil {
			request.Budget.TimeLimitSeconds = *budget.TimeLimitSeconds
		}
		if budget.MaxChanges != nil {
			request.Budget.MaxChanges = *budget.MaxChanges
		}
	}
	return request, nil
}

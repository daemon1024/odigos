package insights

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/odigos-io/odigos/frontend/graph/model"
)

const interrogationChangeKindCustomInstrumentation = "custom_instrumentation"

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
// names them in allowChanges.
func interrogationChangeKinds(changes InterrogationChanges) []string {
	kinds := []string{}
	if changes.CustomInstrumentation != nil {
		kinds = append(kinds, interrogationChangeKindCustomInstrumentation)
	}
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
			changes = append(changes, &model.InterrogationRunChange{ID: change.ID, Measured: interrogationMeasuredToModel(change.Measured)})
		}
	}

	maxProbes := 0
	if run.AllowedChanges.CustomInstrumentation != nil {
		maxProbes = run.AllowedChanges.CustomInstrumentation.MaxProbes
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
			MaxProbes:        maxProbes,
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
			Total:        run.ChangeCounts.Total,
			Live:         run.ChangeCounts.Live,
			Reverting:    run.ChangeCounts.Reverting,
			Reverted:     run.ChangeCounts.Reverted,
			Expired:      run.ChangeCounts.Expired,
			Failed:       run.ChangeCounts.Failed,
			Denied:       run.ChangeCounts.Denied,
			NextExpiryAt: run.ChangeCounts.NextExpiryAt,
		},
		Usage: &model.InterrogationUsage{
			Rounds:          run.Usage.Rounds,
			DurationSeconds: run.Usage.DurationSeconds,
			ProbesUsed:      run.Usage.ProbesUsed,
			MaxProbes:       run.Usage.MaxProbes,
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
		probe = &model.InterrogationProbe{
			Language:           change.Probe.Language,
			ClassName:          optionalText(change.Probe.ClassName),
			MethodName:         optionalText(change.Probe.MethodName),
			PackageName:        optionalText(change.Probe.PackageName),
			FunctionName:       optionalText(change.Probe.FunctionName),
			ReceiverName:       optionalText(change.Probe.ReceiverName),
			ReceiverMethodName: optionalText(change.Probe.ReceiverMethodName),
			Signature:          optionalText(change.Probe.Signature),
		}
	}
	return &model.InterrogationChange{
		ID:              change.ID,
		InterrogationID: change.InterrogationID,
		Interrogation:   ref,
		Source:          InterrogationSourceToModel(change.Source),
		Round:           change.Round,
		Target:          change.Target,
		Probe:           probe,
		State:           change.State,
		Lifetime:        change.Lifetime,
		Reason:          change.Reason,
		Category:        optionalText(change.Category),
		Checks:          nonNilStrings(change.Checks),
		DenyReason:      optionalText(change.DenyReason),
		BlockReason:     optionalText(change.BlockReason),
		Actions:         nonNilStrings(change.Actions),
		ProposedAt:      change.ProposedAt,
		AppliedAt:       change.AppliedAt,
		ExpiresAt:       change.ExpiresAt,
		KeptAt:          change.KeptAt,
		KeptBy:          optionalText(change.KeptBy),
		EndedAt:         change.EndedAt,
		EndReason:       optionalText(change.EndReason),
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
		byKind = append(byKind, &model.InterrogationChangesByKind{Kind: kind, Live: summary.ByKind[kind]})
	}
	bySource := make([]*model.InterrogationChangesBySource, 0, len(summary.BySource))
	for _, source := range summary.BySource {
		bySource = append(bySource, &model.InterrogationChangesBySource{
			Source:    InterrogationSourceToModel(source.Source),
			Language:  source.Language,
			Live:      source.Live,
			Probes:    source.Probes,
			MaxProbes: source.MaxProbes,
		})
	}
	return &model.InterrogationChangesSummary{
		Live:               summary.Live,
		Temporary:          summary.Temporary,
		Permanent:          summary.Permanent,
		ByKind:             byKind,
		NextExpiryAt:       summary.NextExpiryAt,
		NextExpiryChangeID: optionalText(summary.NextExpiryChangeID),
		BySource:           bySource,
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
// unsupported. A change kind the API offers has no default there; it is
// preselected, as custom instrumentation always was, since the form has no
// control for it and a run without it is read-only.
func InterrogationOptionsToModel(options InterrogationOptions) *model.InterrogationOptions {
	cases := make([]*model.InterrogationCase, 0, len(options.Cases))
	for _, c := range options.Cases {
		cases = append(cases, &model.InterrogationCase{ID: c.ID, Question: c.Question})
	}
	scopeBy := make([]*model.InterrogationScopeByOption, 0, len(options.ScopeBy))
	for _, o := range options.ScopeBy {
		scopeBy = append(scopeBy, &model.InterrogationScopeByOption{Value: o.Value, DefaultWithCase: o.DefaultWithCase, DefaultWithQuestion: o.DefaultWithQuestion})
	}
	return &model.InterrogationOptions{
		Enabled:         options.Enabled,
		ModelConfigured: options.ModelConfigured,
		Goals:           []*model.InterrogationOption{},
		Cases:           cases,
		ChangeKinds: []*model.InterrogationOption{
			{Value: interrogationChangeKindCustomInstrumentation, Supported: true, Default: true},
		},
		ScopeBy: scopeBy,
		Budget: &model.InterrogationBudgetOptions{
			MaxProbes:           interrogationBudgetOptionToModel(options.Changes.CustomInstrumentation.MaxProbes),
			MaxAddedSpansPerMin: interrogationBudgetOptionToModel(InterrogationBudgetOption{}),
			TimeLimitSeconds:    interrogationBudgetOptionToModel(options.Budget.TimeLimitSeconds),
		},
		MaxRounds: options.MaxRounds,
		Extend: &model.InterrogationExtendOptions{
			DefaultSeconds:  options.Extend.DefaultSeconds,
			MaxTotalSeconds: options.Extend.MaxTotalSeconds,
		},
		MaxOpen:           options.MaxOpen,
		MaxTransactionIds: options.MaxTxIDs,
	}
}

// InterrogationStartRequestFromModel builds the start body from the GraphQL
// input. The actor is the signed-in user, set by the server. The API has no
// goals, so a goal is refused; budget.maxProbes is the probe limit of
// custom_instrumentation and is dropped when the run may not add probes.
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
	for _, kind := range input.AllowChanges {
		if kind != interrogationChangeKindCustomInstrumentation {
			return InterrogationStartRequest{}, fmt.Errorf("%w: unknown change kind %q", ErrBadRequest, kind)
		}
		request.Changes = &InterrogationChanges{CustomInstrumentation: &InterrogationProbeChanges{}}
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
	if input.Budget != nil {
		if input.Budget.MaxProbes != nil && request.Changes != nil {
			request.Changes.CustomInstrumentation.MaxProbes = *input.Budget.MaxProbes
		}
		if input.Budget.TimeLimitSeconds != nil {
			request.Budget = &InterrogationBudget{TimeLimitSeconds: *input.Budget.TimeLimitSeconds}
		}
	}
	return request, nil
}

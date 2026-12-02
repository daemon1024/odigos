package apimap

import (
	"fmt"
	"slices"
	"time"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

// severityFor is the wire severity tier ("high", "critical", ...) for a score.
func severityFor(score int) apitypes.Severity {
	return apitypes.Severity(risk.SeverityForScore(score))
}

// ruleLabel is the human label for a guardrail rule key, or the raw key.
func ruleLabel(key repo.RuleKey) string {
	if rule, ok := risk.GuardrailRuleByKey(key); ok {
		return rule.Label
	}
	return string(key)
}

// FromAnomalyIssueSummary maps one repo.AnomalyIssue to the list wire type
// (no evidence). Severity is derived from max_score.
func FromAnomalyIssueSummary(a repo.AnomalyIssue) apitypes.AnomalyIssueSummary {
	classes := make([]apitypes.DeviationClass, len(a.TriggeredClasses))
	for i, c := range a.TriggeredClasses {
		classes[i] = apitypes.DeviationClass(c)
	}
	name, dims := wireOperationIdentity(a.Operation)
	return apitypes.AnomalyIssueSummary{
		TransactionId:      a.TransactionID,
		Signature:          a.Signature,
		Service:            a.Service,
		Namespace:          a.Namespace,
		Operation:          a.Operation,
		OperationName:      name,
		IdentityDimensions: dims,
		Kind:               apitypes.TransactionKind(a.Kind),
		TriggeredClasses:   classes,
		Offending:          a.Offending,
		PolicyId:           a.PolicyID,
		Occurrences:        a.Occurrences,
		MaxScore:           a.MaxScore,
		Severity:           severityFor(a.MaxScore),
		FirstSeen:          a.FirstSeen,
		LastSeen:           a.LastSeen,
		LastTraceId:        a.LastTraceID,
		Status:             apitypes.AnomalyStatus(a.Status),
	}
}

// FromAnomalyIssue maps one repo.AnomalyIssue to the detail wire type, including
// evidence. Risk, class_findings, and compare traces are attached by
// GetAnomalyIssueDetail (investigate enrichment).
func FromAnomalyIssue(anomaly repo.AnomalyIssue) apitypes.AnomalyIssue {
	classes := make([]apitypes.DeviationClass, len(anomaly.TriggeredClasses))
	for i, c := range anomaly.TriggeredClasses {
		classes[i] = apitypes.DeviationClass(c)
	}
	name, dimensions := wireOperationIdentity(anomaly.Operation)
	return apitypes.AnomalyIssue{
		TransactionId:      anomaly.TransactionID,
		Signature:          anomaly.Signature,
		CausedByVersion:    anomaly.CausedByTag,
		Service:            anomaly.Service,
		Namespace:          anomaly.Namespace,
		Operation:          anomaly.Operation,
		OperationName:      name,
		IdentityDimensions: dimensions,
		Kind:               apitypes.TransactionKind(anomaly.Kind),
		TriggeredClasses:   classes,
		Offending:          anomaly.Offending,
		Evidence:           anomaly.Evidence,
		PolicyId:           anomaly.PolicyID,
		Occurrences:        anomaly.Occurrences,
		MaxScore:           anomaly.MaxScore,
		Severity:           severityFor(anomaly.MaxScore),
		FirstSeen:          anomaly.FirstSeen,
		LastSeen:           anomaly.LastSeen,
		LastTraceId:        anomaly.LastTraceID,
		Status:             apitypes.AnomalyStatus(anomaly.Status),
		ClassFindings:      []apitypes.AnomalyClassFinding{},
	}
}

// AnomalyIssueList wraps repo.AnomalyIssue rows as AnomalyIssueSummary items.
func AnomalyIssueList(in []repo.AnomalyIssue) apitypes.AnomalyIssueList {
	items := make([]apitypes.AnomalyIssueSummary, len(in))
	for i, a := range in {
		items[i] = FromAnomalyIssueSummary(a)
	}
	return apitypes.AnomalyIssueList{Count: len(items), Items: items}
}

// FromGuardrailViolation maps one repo.GuardrailViolationGroup to its wire type.
func FromGuardrailViolation(g repo.GuardrailViolationGroup) apitypes.GuardrailViolation {
	return apitypes.GuardrailViolation{
		Service:     g.Service,
		Namespace:   g.Namespace,
		ScopeKey:    g.ScopeKey,
		RuleKey:     string(g.RuleKey),
		RuleLabel:   ruleLabel(g.RuleKey),
		Offending:   g.Offending,
		Occurrences: g.Occurrences,
		MaxScore:    g.MaxScore,
		Severity:    severityFor(g.MaxScore),
		FirstSeen:   g.FirstSeen,
		LastSeen:    g.LastSeen,
		Status:      apitypes.ViolationStatus(g.Status),
	}
}

// GuardrailViolationList wraps repo violation groups in the wire list envelope.
func GuardrailViolationList(in []repo.GuardrailViolationGroup) apitypes.GuardrailViolationList {
	items := make([]apitypes.GuardrailViolation, len(in))
	for i, g := range in {
		items[i] = FromGuardrailViolation(g)
	}
	return apitypes.GuardrailViolationList{Count: len(items), Items: items}
}

// FromGuardrailViolationDetail maps a group to the investigate wire type (list
// fields plus summary). Span highlights and evidence_trace are attached by
// GetGuardrailViolationDetail.
func FromGuardrailViolationDetail(g repo.GuardrailViolationGroup) apitypes.GuardrailViolationDetail {
	v := FromGuardrailViolation(g)
	return apitypes.GuardrailViolationDetail{
		Service:     v.Service,
		Namespace:   v.Namespace,
		ScopeKey:    v.ScopeKey,
		RuleKey:     v.RuleKey,
		RuleLabel:   v.RuleLabel,
		Offending:   v.Offending,
		Occurrences: v.Occurrences,
		MaxScore:    v.MaxScore,
		Severity:    v.Severity,
		FirstSeen:   v.FirstSeen,
		LastSeen:    v.LastSeen,
		Status:      v.Status,
		Summary:     ViolationSummary(g.RuleKey, g.Offending),
	}
}

// ViolationSummary is the render-ready investigate/list sentence for a guardrail
// violation. The UI should display it as-is. Shared with the notifier via risk.
func ViolationSummary(key repo.RuleKey, offending string) string {
	return risk.ViolationSummary(key, offending)
}

// AnomalySummary is the render-ready list sentence for an anomaly finding.
// Shared with the notifier via risk.
func AnomalySummary(summary string, classes []repo.DeviationClass) string {
	return risk.AnomalySummary(summary, classes)
}

// FromServiceGuardrail maps one repo.ServiceGuardrail to its wire type, walking
// the rule catalog so output order is stable and every rule carries its label.
func FromServiceGuardrail(g repo.ServiceGuardrail) apitypes.ServiceGuardrail {
	var rules []apitypes.GuardrailRuleConfig
	for _, rule := range risk.GuardrailRules {
		list, hasList := g.RuleLists[rule.Key]
		mode, hasMode := g.RuleModes[rule.Key]
		if !hasList && !hasMode {
			continue
		}
		rules = append(rules, apitypes.GuardrailRuleConfig{
			Key:          string(rule.Key),
			Label:        rule.Label,
			Mode:         apitypes.RuleMode(repo.NormalizeRuleMode(mode)),
			Allowlist:    list,
			LearnedFrom:  learnedFrom(list, g.RuleLearned[rule.Key]),
			Correlations: fromCorrelationSpecs(g.RuleCorrelations[rule.Key]),
			Origin:       g.RuleOrigins[rule.Key],
		})
	}
	return apitypes.ServiceGuardrail{
		Scope:          apitypes.PolicyScope(repo.NormalizePolicyScope(g.Scope)),
		ScopeKey:       g.ScopeKey,
		Rules:          rules,
		Delivery:       FromDeliverySettings(g.Delivery),
	}
}

// learnedFrom keeps the release tags of items still in the allowlist: an
// operator may have removed one since.
func learnedFrom(list []string, learned map[string]string) map[string]string {
	var out map[string]string
	for _, item := range list {
		if release, ok := learned[item]; ok {
			if out == nil {
				out = map[string]string{}
			}
			out[item] = release
		}
	}
	return out
}

// fromCorrelationSpecs maps repo correlation specs to their wire form. Returns
// nil for an empty input so the field stays omitted on rules that don't use it.
func fromCorrelationSpecs(specs []repo.CorrelationSpec) []apitypes.CorrelationSpec {
	if len(specs) == 0 {
		return nil
	}
	out := make([]apitypes.CorrelationSpec, len(specs))
	for i, s := range specs {
		out[i] = apitypes.CorrelationSpec{
			Name:     s.Name,
			Left:     fromCorrelationSelector(s.Left),
			Right:    fromCorrelationSelector(s.Right),
			Relation: apitypes.CorrelationSpecRelation(s.Relation),
			Severity: apitypes.Severity(s.Severity),
			Why:      s.Why,
		}
	}
	return out
}

func fromCorrelationSelector(sel repo.CorrelationSelector) apitypes.CorrelationSelector {
	return apitypes.CorrelationSelector{
		Service: sel.Service,
		Span:    sel.Span,
		Attr:    sel.Attr,
		Extract: sel.Extract,
	}
}

// ServiceGuardrailList wraps repo guardrails in the wire list envelope.
func ServiceGuardrailList(in []repo.ServiceGuardrail) apitypes.ServiceGuardrailList {
	items := make([]apitypes.ServiceGuardrail, len(in))
	for i, g := range in {
		items[i] = FromServiceGuardrail(g)
	}
	return apitypes.ServiceGuardrailList{Count: len(items), Items: items}
}

// FromLearningPolicy maps one repo.LearningPolicy to its wire type.
func FromLearningPolicy(p repo.LearningPolicy) apitypes.LearningPolicy {
	conditions := make([]apitypes.LearningCondition, len(p.Conditions))
	for i, c := range p.Conditions {
		conditions[i] = apitypes.LearningCondition{
			Type:               apitypes.LearningConditionType(c.Type),
			MinObservations:    c.MinObservations,
			MinDurationMinutes: c.MinDurationMinutes,
			StableObservations: c.StableObservations,
			StableMinutes:      c.StableMinutes,
		}
	}
	return apitypes.LearningPolicy{
		Class:      apitypes.DeviationClass(p.Class),
		Mode:       apitypes.LearningMode(p.Mode),
		Conditions: conditions,
		MinMatches: p.MinMatches,
		Scope:      apitypes.PolicyScope(repo.NormalizePolicyScope(p.Scope)),
		ScopeKey:   p.ScopeKey,
	}
}

// LearningPolicyList wraps repo learning policies in the wire list envelope.
func LearningPolicyList(in []repo.LearningPolicy) apitypes.LearningPolicyList {
	items := make([]apitypes.LearningPolicy, len(in))
	for i, p := range in {
		items[i] = FromLearningPolicy(p)
	}
	return apitypes.LearningPolicyList{Count: len(items), Items: items}
}

// FindingFromAnomaly flattens an anomaly issue into a unified Finding row.
func FindingFromAnomaly(a repo.AnomalyIssue) apitypes.Finding {
	classes := make([]apitypes.DeviationClass, len(a.TriggeredClasses))
	for i, class := range a.TriggeredClasses {
		classes[i] = apitypes.DeviationClass(class)
	}
	name, dims := wireOperationIdentity(a.Operation)
	return apitypes.Finding{
		Kind:               apitypes.Anomaly,
		Service:            a.Service,
		Namespace:          a.Namespace,
		Title:              name,
		Summary:            AnomalySummary(a.Summary, a.TriggeredClasses),
		Operation:          a.Operation,
		OperationName:      name,
		IdentityDimensions: dims,
		Offending:          a.Offending,
		Score:              a.MaxScore,
		Severity:           severityFor(a.MaxScore),
		Occurrences:        a.Occurrences,
		FirstSeen:          a.FirstSeen,
		LastSeen:           a.LastSeen,
		Status:             string(a.Status),
		TransactionId:      a.TransactionID,
		Signature:          a.Signature,
		TriggeredClasses:   classes,
		CausedByVersion:    a.CausedByTag,
		ReleaseRelation:    releaseRelation(a.CausedByTag, a.Relation),
		FindingKey:         repo.AnomalyFindingKey(a.TransactionID, a.Signature),
	}
}

// A release finding stands for the changes inside it, so it takes the worst
// of their scores.
func FindingFromUpgrade(u repo.Upgrade, now time.Time) apitypes.Finding {
	return apitypes.Finding{
		Kind:            apitypes.UpgradeKind,
		Service:         u.Service,
		Namespace:       u.Namespace,
		Title:           u.Service + " " + u.Tag + " released",
		Summary:         UpgradeSummary(u.Changes),
		Score:           u.MaxScore,
		Severity:        severityFor(u.MaxScore),
		FirstSeen:       u.FirstSeen,
		LastSeen:        u.LastChangeAt,
		Status:          UpgradeStatus(u, now),
		Version:         u.Tag,
		PreviousVersion: u.PreviousTag,
		Changes:         u.Changes,
	}
}

// UpgradeStatus is open while the upgrade has a change that needs a decision,
// so an accepted one reopens when a new change arrives in its window. With
// nothing to decide it is open until reviewed, and closes on its own
// repo.UpgradeFindingOpenFor after its window.
func UpgradeStatus(u repo.Upgrade, now time.Time) string {
	switch {
	case u.ReviewDecision == repo.UpgradeRejected:
		return string(repo.AnomalyIssueDismissed)
	case u.Pending > 0:
		return string(repo.AnomalyIssueOpen)
	case u.ReviewDecision == repo.UpgradeAccepted:
		return string(repo.AnomalyIssueAccepted)
	case now.After(u.FirstSeen.Add(repo.UpgradeWindow + repo.UpgradeFindingOpenFor)):
		return string(repo.AnomalyIssueAccepted)
	default:
		return string(repo.AnomalyIssueOpen)
	}
}

func UpgradeSummary(changes int) string {
	if changes == 1 {
		return "1 change"
	}
	return fmt.Sprintf("%d changes", changes)
}

func FromUpgrade(u repo.Upgrade) apitypes.Upgrade {
	out := apitypes.Upgrade{
		Namespace:       u.Namespace,
		Service:         u.Service,
		ContainerName:   u.ContainerName,
		Version:         u.Tag,
		PreviousVersion: u.PreviousTag,
		FirstSeen:       u.FirstSeen,
		LastSeen:        u.LastSeen,
		Changes:         u.Changes,
		Score:           u.MaxScore,
		Severity:        severityFor(u.MaxScore),
		Held:            u.Held,
		Pending:         u.Pending,
		LearningEndsAt:  u.FirstSeen.Add(repo.UpgradeWindow),
	}
	if u.Changes > 0 {
		out.LastChangeAt = u.LastChangeAt
	}
	if u.ReviewDecision != "" {
		out.ReviewDecision = apitypes.UpgradeReviewDecision(u.ReviewDecision)
		out.ReviewedAt = u.ReviewedAt
	}
	return out
}

func UpgradeList(in []repo.Upgrade) apitypes.UpgradeList {
	items := make([]apitypes.Upgrade, 0, len(in))
	for _, u := range in {
		items = append(items, FromUpgrade(u))
	}
	return apitypes.UpgradeList{Count: len(items), Items: items}
}

func FromUpgradeDetail(u repo.Upgrade, anomalies []repo.AnomalyIssue, violations []repo.GuardrailViolationGroup, known func(service string) ServiceBehavior, libraryCalls func(a repo.AnomalyIssue) map[string][]string) apitypes.UpgradeDetail {
	// Findings that only refer to the release are not its changes: the possibly
	// related ones are listed apart, the rest belong to the feed alone.
	anomalies, laterAnomalies := partitionByRelation(anomalies, func(a repo.AnomalyIssue) repo.ReleaseRelation { return a.Relation })
	violations, laterViolations := partitionByRelation(violations, func(v repo.GuardrailViolationGroup) repo.ReleaseRelation { return v.Relation })
	rejected := u.ReviewDecision == repo.UpgradeRejected
	rows := make([]apitypes.Finding, 0, len(anomalies)+len(violations))
	for _, a := range anomalies {
		f := FindingFromAnomaly(a)
		f.ReleaseStatus = findingStatus(a.HeldForReview, a.Learned, string(a.Status), rejected)
		rows = append(rows, f)
	}
	for _, v := range violations {
		f := FindingFromViolation(v)
		f.ReleaseStatus = findingStatus(v.HeldForReview, v.Learned, string(v.Status), rejected)
		rows = append(rows, f)
	}
	later := make([]apitypes.Finding, 0, len(laterAnomalies)+len(laterViolations))
	for _, a := range laterAnomalies {
		later = append(later, FindingFromAnomaly(a))
	}
	for _, v := range laterViolations {
		later = append(later, FindingFromViolation(v))
	}
	byScore := func(a, b apitypes.Finding) int { return b.Score - a.Score }
	slices.SortStableFunc(rows, byScore)
	slices.SortStableFunc(later, byScore)
	return apitypes.UpgradeDetail{Upgrade: FromUpgrade(u), Changes: rows, Later: later, ReleaseChanges: BuildReleaseChanges(u, anomalies, violations, known, libraryCalls)}
}

// partitionByRelation splits a release's findings into its own changes and the
// possibly related ones.
func partitionByRelation[T any](findings []T, relation func(T) repo.ReleaseRelation) (own, possible []T) {
	for _, f := range findings {
		switch relation(f) {
		case "":
			own = append(own, f)
		case repo.ReleasePossiblyRelated:
			possible = append(possible, f)
		}
	}
	return own, possible
}

// FindingFromViolation flattens a guardrail violation into a unified Finding row.
func FindingFromViolation(g repo.GuardrailViolationGroup) apitypes.Finding {
	return apitypes.Finding{
		Kind:            apitypes.Violation,
		Service:         g.Service,
		Namespace:       g.Namespace,
		Title:           risk.ViolationTitle(g.RuleKey),
		Summary:         ViolationSummary(g.RuleKey, g.Offending),
		Offending:       g.Offending,
		Score:           g.MaxScore,
		Severity:        severityFor(g.MaxScore),
		Occurrences:     g.Occurrences,
		FirstSeen:       g.FirstSeen,
		LastSeen:        g.LastSeen,
		Status:          string(g.Status),
		ScopeKey:        g.ScopeKey,
		RuleKey:         string(g.RuleKey),
		CausedByVersion: g.CausedByTag,
		ReleaseRelation: releaseRelation(g.CausedByTag, g.Relation),
		FindingKey:      repo.ViolationFindingKey(g.ScopeKey, g.RuleKey, g.Offending),
	}
}

// releaseRelation is empty for a finding no recent release is named on.
func releaseRelation(tag string, relation repo.ReleaseRelation) apitypes.ReleaseRelation {
	switch {
	case tag == "":
		return ""
	case relation == "":
		return apitypes.Related
	default:
		return apitypes.ReleaseRelation(relation)
	}
}

// FindingList wraps already-built Finding rows in the wire list envelope.
func FindingList(items []apitypes.Finding) apitypes.FindingList {
	return apitypes.FindingList{Count: len(items), Items: items}
}

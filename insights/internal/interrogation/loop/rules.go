package loop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
)

// reconcileRules converges the interrogation InstrumentationRules: one per
// interrogation and workload, holding exactly the live probes it requested.
// It covers every workload with requested probes plus every workload an
// interrogation rule names, so a deleted rule is recreated and a rule for a
// removed workload is deleted.
func (m *Manager) reconcileRules(ctx context.Context) {
	if m.Client == nil {
		return
	}
	now := time.Now()
	requested, err := m.listRequestedProbes(ctx, now)
	if err != nil {
		// Reconciling without them would take every requested probe out of its rule.
		m.logWarn("failed to list requested probes for rule reconcile", "error", err)
		return
	}
	workloads, err := m.ruleWorkloads(ctx)
	if err != nil {
		m.logWarn("failed to list workloads for rule reconcile", "error", err)
		return
	}
	byWorkload, requestedWorkloads := requestedByWorkload(requested)
	for _, k := range requestedWorkloads {
		if !slices.ContainsFunc(workloads, func(w store.SourceKey) bool { return workloadKeyOf(w) == k }) {
			workloads = append(workloads, k.source())
		}
	}
	for _, w := range workloads {
		if err := m.reconcileRule(ctx, w, byWorkload[workloadKeyOf(w)], now); err != nil {
			m.logWarn("failed to reconcile interrogation rule",
				"namespace", w.Namespace,
				"kind", w.WorkloadKind,
				"name", w.WorkloadName,
				"error", err,
			)
		}
	}
}

// ruleWorkloads returns the workloads named by interrogation rules, as
// container-less keys.
func (m *Manager) ruleWorkloads(ctx context.Context) ([]store.SourceKey, error) {
	var rules odigosv1.InstrumentationRuleList
	if err := m.Client.List(ctx, &rules,
		client.InNamespace(env.GetCurrentNamespace()),
		client.MatchingLabels{k8sconsts.OdigosProfilesManagedByLabel: k8sconsts.OdigosInterrogationLoopManagedByValue},
	); err != nil {
		return nil, fmt.Errorf("list interrogation rules: %w", err)
	}

	seen := map[workloadKey]bool{}
	var out []store.SourceKey
	for i := range rules.Items {
		w, ok := ruleWorkload(&rules.Items[i])
		if !ok || seen[workloadKeyOf(w)] {
			continue
		}
		seen[workloadKeyOf(w)] = true
		out = append(out, w)
	}
	return out, nil
}

// ruleWorkload reads the workload an interrogation rule targets from its scope.
func ruleWorkload(rule *odigosv1.InstrumentationRule) (store.SourceKey, bool) {
	if rule.Spec.Scopes == nil || len(rule.Spec.Scopes.Sources) != 1 {
		return store.SourceKey{}, false
	}
	s := rule.Spec.Scopes.Sources[0]
	return store.SourceKey{Namespace: s.Namespace, WorkloadKind: string(s.Kind), WorkloadName: s.Name}, true
}

// workloadRules are a workload's interrogation rules, keyed by interrogation
// id, found by the interrogation label.
type workloadRules map[string]*odigosv1.InstrumentationRule

// objectNames are the names of the rules, which other rules are told apart from.
func (r workloadRules) objectNames() []string {
	var names []string
	for _, rule := range r {
		names = append(names, rule.Name)
	}
	return names
}

func (m *Manager) getWorkloadRules(ctx context.Context, w store.SourceKey) (workloadRules, error) {
	rules := workloadRules{}
	var list odigosv1.InstrumentationRuleList
	if err := m.Client.List(ctx, &list,
		client.InNamespace(env.GetCurrentNamespace()),
		client.MatchingLabels{
			k8sconsts.OdigosProfilesManagedByLabel: k8sconsts.OdigosInterrogationLoopManagedByValue,
			interrogationRuleLabelKey:              workloadLabelValue(w),
		},
		client.HasLabels{k8sconsts.OdigosInterrogationIDLabel},
	); err != nil {
		return rules, fmt.Errorf("list interrogation rules: %w", err)
	}
	for i := range list.Items {
		rule := &list.Items[i]
		if rw, ok := ruleWorkload(rule); !ok || workloadKeyOf(rw) != workloadKeyOf(w) {
			continue
		}
		id := rule.Labels[k8sconsts.OdigosInterrogationIDLabel]
		// Names are derived from the id, so a second rule with the same label
		// was not written here. The one first in name order is used.
		if prev, ok := rules[id]; ok && prev.Name < rule.Name {
			continue
		}
		rules[id] = rule
	}
	return rules, nil
}

// reconcileRule writes one workload's interrogation rules, each with exactly
// the live probes its interrogation requested. requested are the workload's
// requested probes that are live or still in a rule; each path that settles a
// rule records which of them it holds.
func (m *Manager) reconcileRule(ctx context.Context, w store.SourceKey, requested []store.RequestedProbe, now time.Time) error {
	rules, err := m.getWorkloadRules(ctx, w)
	if err != nil {
		return err
	}
	if _, err := instrumentationConfigForSource(ctx, m.Client, w); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		// The workload is no longer instrumented.
		requested, err = m.endRequested(ctx, w, requested, now)
		if err != nil {
			return err
		}
		for _, rule := range rules {
			if err := m.deleteRule(ctx, rule, true); err != nil {
				return err
			}
		}
		return m.settleRequested(ctx, requested, nil, now)
	}

	byInterrogation := requestedByInterrogation(requested)
	ids := make([]string, 0, len(byInterrogation)+len(rules))
	for id := range byInterrogation {
		ids = append(ids, id)
	}
	for id := range rules {
		if _, ok := byInterrogation[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)

	var errs []error
	for _, id := range ids {
		errs = append(errs, m.reconcileInterrogationRule(ctx, w, rules[id], byInterrogation[id], now))
	}
	return errors.Join(errs...)
}

// reconcileInterrogationRule writes an interrogation's rule for the workload:
// exactly the live probes it requested. rows are its requested probes that
// are live or still in the rule; rule is nil when there is none. A disabled
// rule is left alone, and every row read for it is blocked.
func (m *Manager) reconcileInterrogationRule(ctx context.Context, w store.SourceKey, rule *odigosv1.InstrumentationRule, rows []store.RequestedProbe, now time.Time) error {
	if rule != nil && rule.Spec.Disabled {
		return m.blockRequested(ctx, rows)
	}
	found := rule != nil
	var desired *instrumentationrules.CustomInstrumentationsWithMetadata
	// round is the round that examines the rule's newest probes: the one after
	// the round that proposed them, which a row records.
	round := 0
	if live := liveRows(rows, now); len(live) > 0 {
		for _, p := range live {
			round = max(round, p.Round+1)
		}
		var err error
		if desired, err = customInstrumentations(live); err != nil {
			return err
		}
	}
	if !found {
		if desired == nil {
			return m.settleRequested(ctx, rows, nil, now)
		}
		id := rows[0].InterrogationID
		rule = &odigosv1.InstrumentationRule{ObjectMeta: metav1.ObjectMeta{
			Name:      InterrogationRuleObjectName(w, id),
			Namespace: env.GetCurrentNamespace(),
		}}
	}
	var name string
	var labels map[string]string
	if len(rows) > 0 {
		id := rows[0].InterrogationID
		name, labels = interrogationRuleName(w, id), interrogationRuleLabels(w, id, round)
	}
	return m.writeRule(ctx, rule, found, name, labels, w, desired, rows, now)
}

// writeRule creates, updates or deletes one rule so it holds desired, with the
// rule name and labels given. rows are the requested probes whose outcome the
// write settles.
func (m *Manager) writeRule(ctx context.Context, rule *odigosv1.InstrumentationRule, found bool, ruleName string, labels map[string]string,
	w store.SourceKey, desired *instrumentationrules.CustomInstrumentationsWithMetadata, rows []store.RequestedProbe, now time.Time) error {
	settle := func() error {
		return m.settleRequested(ctx, rows, desired, now)
	}
	if desired == nil {
		if err := m.deleteRule(ctx, rule, found); err != nil {
			return err
		}
		return settle()
	}

	if !found {
		created := rule.DeepCopy()
		created.Labels = labels
		created.Spec = odigosv1.InstrumentationRuleSpec{
			RuleName:               ruleName,
			CustomInstrumentations: desired,
			Scopes:                 workloadScopes(w),
		}
		if ok, err := m.markBeingPlaced(ctx, rows, desired); !ok || err != nil {
			return err
		}
		if err := m.Client.Create(ctx, created); err != nil {
			if apierrors.IsAlreadyExists(err) {
				// The cache has not seen our earlier create yet. Its event
				// triggers another reconcile.
				return nil
			}
			return fmt.Errorf("create instrumentation rule: %w", err)
		}
		m.logInfo("created interrogation rule", "rule", created.Name, "probes", probeCount(desired))
		return settle()
	}

	updated := rule.DeepCopy()
	updated.Spec.RuleName = ruleName
	updated.Spec.CustomInstrumentations = desired
	updated.Spec.Scopes = workloadScopes(w)
	if updated.Labels == nil {
		updated.Labels = map[string]string{}
	}
	for k, v := range labels {
		updated.Labels[k] = v
	}
	if apiequality.Semantic.DeepEqual(rule.Spec, updated.Spec) && apiequality.Semantic.DeepEqual(rule.Labels, updated.Labels) {
		return settle()
	}
	if ok, err := m.markBeingPlaced(ctx, rows, desired); !ok || err != nil {
		return err
	}
	if err := m.Client.Update(ctx, updated); err != nil {
		if apierrors.IsConflict(err) {
			// Stale cache. The newer version's event triggers another reconcile.
			return nil
		}
		return fmt.Errorf("update instrumentation rule: %w", err)
	}
	m.logInfo("updated interrogation rule", "rule", updated.Name, "probes", probeCount(desired))
	return settle()
}

func (m *Manager) deleteRule(ctx context.Context, rule *odigosv1.InstrumentationRule, found bool) error {
	if !found {
		return nil
	}
	if err := m.Client.Delete(ctx, rule); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete instrumentation rule: %w", err)
	}
	m.logInfo("deleted interrogation rule", "rule", rule.Name)
	return nil
}

// customInstrumentations turns requested probes into a rule's probes, keeping
// each one's FirstSeen as its AddedAt. It returns nil for none.
func customInstrumentations(rows []store.RequestedProbe) (*instrumentationrules.CustomInstrumentationsWithMetadata, error) {
	out := &instrumentationrules.CustomInstrumentationsWithMetadata{}
	for _, p := range rows {
		ci, err := p.Recommendation.ToCustomInstrumentationsAt(p.FirstSeen)
		if err != nil {
			return nil, fmt.Errorf("requested probe %s %s: %w", p.Recommendation.Language, p.Target, err)
		}
		out.Java = append(out.Java, ci.Java...)
		out.Golang = append(out.Golang, ci.Golang...)
		out.Php = append(out.Php, ci.Php...)
		out.Cpp = append(out.Cpp, ci.Cpp...)
	}
	if probeCount(out) == 0 {
		return nil, nil
	}
	if err := out.Verify(); err != nil {
		return nil, err
	}
	return out, nil
}

func probeCount(ci *instrumentationrules.CustomInstrumentationsWithMetadata) int {
	if ci == nil {
		return 0
	}
	return len(ci.Java) + len(ci.Golang) + len(ci.Php) + len(ci.Cpp)
}

package loop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/common/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
)

// ProbeRequest is one probe an on-demand interrogation asks for.
type ProbeRequest struct {
	InterrogationID string
	// Source is the workload. ContainerName is ignored: a run covers every
	// container.
	Source store.SourceKey
	// Transactions are the run's scope. Call trees are stored per container
	// and transaction, so each entry names both.
	Transactions   []ProbeTransaction
	Round          int
	Recommendation schema.Recommendation
	// ChangesAllowed is the run's opt-in to custom instrumentation.
	ChangesAllowed bool
	// RunMaxProbes is the run's probe budget.
	RunMaxProbes int
}

// ProbeTransaction is one transaction of a run's scope.
type ProbeTransaction struct {
	ContainerName string
	// TransactionID is the Insights transaction id in decimal, as the trie
	// tables store it.
	TransactionID string
}

// DenyReason says why a requested probe was refused.
type DenyReason string

const (
	DenyChangesNotAllowed DenyReason = "changes_not_allowed"
	// DenyFinalRound is given by the workflow, which knows the round, before
	// it calls RequestProbe. It is here so the set has one home.
	DenyFinalRound          DenyReason = "final_round"
	DenyUnsupportedLanguage DenyReason = "unsupported_language"
	DenyInvalidProbe        DenyReason = "invalid_probe"
	DenyNotInCallGraph      DenyReason = "not_in_call_graph"
	// DenyNotApplicationCode is a target found only as runtime or agent
	// frames. The profiles exporter drops those before a call tree is
	// written, so only rows from an exporter that classifies differently
	// give it.
	DenyNotApplicationCode    DenyReason = "not_application_code"
	DenySourceNotInstrumented DenyReason = "source_not_instrumented"
	DenyRuleDisabled          DenyReason = "rule_disabled"
	DenyAlreadyProbed         DenyReason = "already_probed"
	DenyAlreadyRequested      DenyReason = "already_requested"
	DenyWorkloadCap           DenyReason = "workload_cap_reached"
	DenyRunBudget             DenyReason = "run_budget_exceeded"
)

// ProbeDeniedError reports why a requested probe was refused.
type ProbeDeniedError struct {
	Reason DenyReason
	Detail string
}

func (e *ProbeDeniedError) Error() string {
	if e.Detail == "" {
		return "probe denied: " + string(e.Reason)
	}
	return fmt.Sprintf("probe denied: %s: %s", e.Reason, e.Detail)
}

// BlockRuleDisabled is the block reason of a live probe whose interrogation
// rule is disabled: the reconciler leaves the rule alone.
const BlockRuleDisabled = "rule_disabled"

// probeChecks are the checks RequestProbe reports, in the order it runs them.
var probeChecks = []string{
	"changes_allowed",
	"in_call_graph",
	"application_code",
	"not_already_probed",
	"within_workload_cap",
	"within_run_budget",
}

// PassedChecks lists, in order, the checks a probe passed: all of them for
// reason "" (a stored row), those before the failing one otherwise.
func PassedChecks(reason DenyReason) []string {
	var n int
	switch reason {
	case "":
		n = len(probeChecks)
	case DenyChangesNotAllowed:
		n = 0
	case DenyFinalRound, DenyUnsupportedLanguage, DenyInvalidProbe, DenyNotInCallGraph:
		n = 1
	case DenyNotApplicationCode:
		n = 2
	case DenySourceNotInstrumented, DenyRuleDisabled, DenyAlreadyRequested, DenyAlreadyProbed:
		n = 3
	case DenyWorkloadCap:
		n = 4
	case DenyRunBudget:
		n = 5
	}
	return slices.Clone(probeChecks[:n])
}

// ChangeID is the id of the change an interrogation makes for one probe. A
// repeated request of the same run gives the same id.
func ChangeID(interrogationID, language, target string) string {
	h := sha256.Sum256([]byte(interrogationID + "\x00" + language + "\x00" + target))
	return "chg_" + hex.EncodeToString(h[:])[:20]
}

// requestedProbeStore is the part of the database client that holds probes
// interrogations asked for, and the call trees they are checked against.
// Tests substitute it.
type requestedProbeStore interface {
	GetCallTree(ctx context.Context, source store.SourceKey, transactionID string) ([]store.CallTreeNode, error)
	InsertRequestedProbe(ctx context.Context, p store.RequestedProbe, runMaxProbes int, now time.Time) (store.RequestedProbe, error)
	GetRequestedProbe(ctx context.Context, changeID string) (store.RequestedProbe, bool, error)
	ListRequestedProbes(ctx context.Context, now time.Time) ([]store.RequestedProbe, error)
	MarkRequestedProbesBeingPlaced(ctx context.Context, rows []store.RequestedProbe) (bool, error)
	SettleRequestedProbes(ctx context.Context, read []store.RequestedProbe, placed []string, now time.Time) error
	BlockRequestedProbes(ctx context.Context, ids []string, reason string) error
	EndWorkloadProbes(ctx context.Context, w store.SourceKey, now time.Time) error
}

// requestedProbes returns the store, or nil when there is none: then no probe
// was requested.
func (m *Manager) requestedProbes() requestedProbeStore {
	if m.requested != nil {
		return m.requested
	}
	if m.Store != nil {
		return m.Store
	}
	return nil
}

func (m *Manager) listRequestedProbes(ctx context.Context, now time.Time) ([]store.RequestedProbe, error) {
	ps := m.requestedProbes()
	if ps == nil {
		return nil, nil
	}
	return ps.ListRequestedProbes(ctx, now)
}

// RequestProbe validates one probe and records it as desired state. It writes
// no rule: the reconciler applies it. Asking again for a live probe of the
// same run returns the stored row. A refusal is a *ProbeDeniedError. It fails
// with store.ErrRunNotOpen when the run ended or was stopped with revert in
// the meantime.
func (m *Manager) RequestProbe(ctx context.Context, req ProbeRequest) (store.RequestedProbe, error) {
	ps := m.requestedProbes()
	if ps == nil {
		return store.RequestedProbe{}, errors.New("requested probe store is not configured")
	}
	now := time.Now()
	rec := req.Recommendation
	w := workloadKeyOf(req.Source).source()
	deny := func(reason DenyReason, detail string) (store.RequestedProbe, error) {
		return store.RequestedProbe{}, &ProbeDeniedError{Reason: reason, Detail: detail}
	}

	if !req.ChangesAllowed {
		return deny(DenyChangesNotAllowed, "")
	}
	// Call trees, the only evidence, come from the Java agent.
	if rec.Language != schema.LangJava {
		return deny(DenyUnsupportedLanguage, rec.Language)
	}
	if rec.Probe.ClassName == "" || rec.Probe.MethodName == "" {
		return deny(DenyInvalidProbe, "class and method are required")
	}
	ci, err := rec.ToCustomInstrumentationsAt(now)
	if err == nil {
		err = ci.Verify()
	}
	if err != nil {
		return deny(DenyInvalidProbe, err.Error())
	}
	target := ProbeTarget(rec)
	probeKey := rec.Language + "|" + target

	tx, matched, err := findInCallGraph(ctx, ps, w, req.Transactions, target)
	if err != nil {
		return store.RequestedProbe{}, err
	}
	if tx == nil {
		if matched {
			return deny(DenyNotApplicationCode, target)
		}
		return deny(DenyNotInCallGraph, target)
	}

	if _, err := instrumentationConfigForSource(ctx, m.Client, w); err != nil {
		if apierrors.IsNotFound(err) {
			return deny(DenySourceNotInstrumented, "")
		}
		return store.RequestedProbe{}, err
	}
	rules, err := m.getWorkloadRules(ctx, w)
	if err != nil {
		return store.RequestedProbe{}, err
	}
	if own := rules[req.InterrogationID]; own != nil && own.Spec.Disabled {
		return deny(DenyRuleDisabled, own.Name)
	}

	changeID := ChangeID(req.InterrogationID, rec.Language, target)
	if prev, ok, err := ps.GetRequestedProbe(ctx, changeID); err != nil {
		return store.RequestedProbe{}, err
	} else if ok {
		if prev.Live(now) {
			return prev, nil
		}
		return deny(DenyAlreadyRequested, prev.State)
	}

	// Probes of other interrogations' rules are no reason to refuse: each
	// interrogation's rule holds exactly what it asked for.
	others, err := listCustomProbesForSource(ctx, m.Client, w, rules.objectNames()...)
	if err != nil {
		return store.RequestedProbe{}, err
	}
	for _, p := range others {
		if p.Language+"|"+p.Target == probeKey {
			return deny(DenyAlreadyProbed, p.RuleName)
		}
	}
	rows, err := ps.ListRequestedProbes(ctx, now)
	if err != nil {
		return store.RequestedProbe{}, err
	}
	rows = workloadRows(rows, w)

	inEffect := slices.Concat(others, liveProbes(w, rows, now), []CustomProbe{{Language: rec.Language, Target: target}})
	if uniqueProbeCount(inEffect) > m.maxProbes() {
		return deny(DenyWorkloadCap, fmt.Sprintf("%d probes", m.maxProbes()))
	}

	row, err := ps.InsertRequestedProbe(ctx, store.RequestedProbe{
		Probe:           storedProbe(w, *tx, rec, now),
		ChangeID:        changeID,
		InterrogationID: req.InterrogationID,
		Round:           req.Round,
	}, req.RunMaxProbes, now)
	if errors.Is(err, store.ErrRunBudgetUsed) {
		return deny(DenyRunBudget, fmt.Sprintf("%d probes", req.RunMaxProbes))
	}
	return row, err
}

// storedProbe is rec as a requested row holds it, found in tx of the
// workload w.
func storedProbe(w store.SourceKey, tx ProbeTransaction, rec schema.Recommendation, firstSeen time.Time) store.Probe {
	rec.Why = strings.TrimSpace(rec.Why)
	return store.Probe{
		FirstSeen:      firstSeen,
		Namespace:      w.Namespace,
		WorkloadKind:   w.WorkloadKind,
		WorkloadName:   w.WorkloadName,
		ContainerName:  tx.ContainerName,
		TransactionID:  tx.TransactionID,
		Target:         ProbeTarget(rec),
		Recommendation: rec,
	}
}

// findInCallGraph looks for target in the call trees of txs, in order, and
// returns the first transaction where it is an app frame: the application's
// code or a library it calls, as interrogation.ClassifyFrame tells them apart
// from runtime and agent frames. matched reports whether it was found at all.
func findInCallGraph(ctx context.Context, ps requestedProbeStore, w store.SourceKey, txs []ProbeTransaction, target string) (*ProbeTransaction, bool, error) {
	matched := false
	for i, tx := range txs {
		source := w
		source.ContainerName = tx.ContainerName
		nodes, err := ps.GetCallTree(ctx, source, tx.TransactionID)
		if err != nil {
			return nil, false, fmt.Errorf("get call tree for %s: %w", tx.TransactionID, err)
		}
		for _, n := range nodes {
			if interrogation.ClassFromFrameName(n.Name) != target {
				continue
			}
			if interrogation.ClassifyFrame(n.Name) == interrogation.FrameKindApp {
				return &txs[i], true, nil
			}
			matched = true
		}
	}
	return nil, matched, nil
}

// ProbesInEffect returns the probes that apply to the workload now or will
// once the reconciler runs: every enabled rule's probes plus live requested
// rows. It is what an interrogation tells the model already exists.
func (m *Manager) ProbesInEffect(ctx context.Context, w store.SourceKey) ([]CustomProbe, error) {
	probes, err := listCustomProbesForSource(ctx, m.Client, w, "")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	rows, err := m.listRequestedProbes(ctx, now)
	if err != nil {
		return nil, err
	}
	have := map[CustomProbe]bool{}
	for _, p := range probes {
		have[p] = true
	}
	for _, p := range liveProbes(w, workloadRows(rows, w), now) {
		if !have[p] {
			have[p] = true
			probes = append(probes, p)
		}
	}
	sortCustomProbes(probes)
	return probes, nil
}

// workloadKey is a comparable workload identity. SourceKey carries an
// attributes map and cannot be a map key.
type workloadKey struct{ namespace, kind, name string }

func workloadKeyOf(s store.SourceKey) workloadKey {
	return workloadKey{s.Namespace, s.WorkloadKind, s.WorkloadName}
}

func rowWorkload(p store.RequestedProbe) workloadKey {
	return workloadKey{p.Namespace, p.WorkloadKind, p.WorkloadName}
}

func (k workloadKey) source() store.SourceKey {
	return store.SourceKey{Namespace: k.namespace, WorkloadKind: k.kind, WorkloadName: k.name}
}

// requestedByWorkload groups rows by workload, in the order the workloads first appear.
func requestedByWorkload(rows []store.RequestedProbe) (map[workloadKey][]store.RequestedProbe, []workloadKey) {
	by := map[workloadKey][]store.RequestedProbe{}
	var order []workloadKey
	for _, p := range rows {
		k := rowWorkload(p)
		if _, ok := by[k]; !ok {
			order = append(order, k)
		}
		by[k] = append(by[k], p)
	}
	return by, order
}

func workloadRows(rows []store.RequestedProbe, w store.SourceKey) []store.RequestedProbe {
	k := workloadKeyOf(w)
	var out []store.RequestedProbe
	for _, p := range rows {
		if rowWorkload(p) == k {
			out = append(out, p)
		}
	}
	return out
}

// requestedByInterrogation groups a workload's rows by interrogation id.
func requestedByInterrogation(rows []store.RequestedProbe) map[string][]store.RequestedProbe {
	by := map[string][]store.RequestedProbe{}
	for _, p := range rows {
		by[p.InterrogationID] = append(by[p.InterrogationID], p)
	}
	return by
}

func liveRows(rows []store.RequestedProbe, now time.Time) []store.RequestedProbe {
	var out []store.RequestedProbe
	for _, p := range rows {
		if p.Live(now) {
			out = append(out, p)
		}
	}
	return out
}

// liveProbes are the live rows as probes of their interrogation's rule, which
// is where the reconciler puts them.
func liveProbes(w store.SourceKey, rows []store.RequestedProbe, now time.Time) []CustomProbe {
	var out []CustomProbe
	for _, p := range liveRows(rows, now) {
		out = append(out, CustomProbe{RuleName: interrogationRuleName(w, p.InterrogationID), Language: p.Recommendation.Language, Target: p.Target})
	}
	return out
}

func probeKeys(probes []CustomProbe) map[string]bool {
	out := make(map[string]bool, len(probes))
	for _, p := range probes {
		out[p.Language+"|"+p.Target] = true
	}
	return out
}

// markBeingPlaced flags, before a rule write, the requested rows whose probes
// desired holds. The outcome is settled after the write; if that settle is
// lost and the row then ends, the flag still lists the row, so the next pass
// takes the probe out. Flagging bumps each row's
// PlaceGen, in the store and in requested, so this write's settle applies and
// one from an older read does not. It reports false when a row was flagged
// since it was read, and the write must wait for the next pass.
func (m *Manager) markBeingPlaced(ctx context.Context, requested []store.RequestedProbe, desired *instrumentationrules.CustomInstrumentationsWithMetadata) (bool, error) {
	ps := m.requestedProbes()
	if len(requested) == 0 || ps == nil {
		return true, nil
	}
	inRule := probeKeys(probesFromCustomInstrumentations("", desired))
	var marked []int
	var rows []store.RequestedProbe
	for i, p := range requested {
		if inRule[p.Recommendation.Language+"|"+p.Target] {
			marked = append(marked, i)
			rows = append(rows, p)
		}
	}
	ok, err := ps.MarkRequestedProbesBeingPlaced(ctx, rows)
	if !ok || err != nil {
		return false, err
	}
	for _, i := range marked {
		requested[i].PlaceGen++
	}
	return true, nil
}

// settleRequested records which requested probes their interrogation's rule
// now holds: a live row whose probe is in desired. A row that is not live is
// never placed.
func (m *Manager) settleRequested(ctx context.Context, requested []store.RequestedProbe, desired *instrumentationrules.CustomInstrumentationsWithMetadata, now time.Time) error {
	ps := m.requestedProbes()
	if len(requested) == 0 || ps == nil {
		return nil
	}
	inRule := probeKeys(probesFromCustomInstrumentations("", desired))
	var placed []string
	for _, p := range requested {
		if p.Live(now) && inRule[p.Recommendation.Language+"|"+p.Target] {
			placed = append(placed, p.ChangeID)
		}
	}
	return ps.SettleRequestedProbes(ctx, requested, placed, now)
}

// blockRequested records on every row read for a disabled rule that the rule
// was left alone, which also keeps the poll from retrying them every interval.
func (m *Manager) blockRequested(ctx context.Context, requested []store.RequestedProbe) error {
	ps := m.requestedProbes()
	if len(requested) == 0 || ps == nil {
		return nil
	}
	ids := make([]string, 0, len(requested))
	for _, p := range requested {
		ids = append(ids, p.ChangeID)
	}
	return ps.BlockRequestedProbes(ctx, ids, BlockRuleDisabled)
}

// endRequested ends the requested probes of a workload that is no longer
// instrumented, and returns the rows as they now are.
func (m *Manager) endRequested(ctx context.Context, w store.SourceKey, requested []store.RequestedProbe, now time.Time) ([]store.RequestedProbe, error) {
	ps := m.requestedProbes()
	if len(requested) == 0 || ps == nil {
		return requested, nil
	}
	if err := ps.EndWorkloadProbes(ctx, w, now); err != nil {
		return nil, err
	}
	out := slices.Clone(requested)
	for i := range out {
		if out[i].State == store.ProbeApproved || out[i].State == store.ProbeKept {
			out[i].State = store.ProbeReverted
		}
	}
	return out, nil
}

// probeRetry is the poll's backoff for one workload whose rule write failed.
type probeRetry struct {
	failures int
	next     time.Time
}

// probeRetryDelay doubles from probePollInterval per consecutive failure, up
// to tickInterval: a rule write that keeps failing costs what it does in the
// tick.
func probeRetryDelay(failures int) time.Duration {
	d := probePollInterval
	for i := 1; i < failures && d < tickInterval; i++ {
		d *= 2
	}
	return min(d, tickInterval)
}

// reconcilePendingProbes reconciles only the workloads with a requested probe
// that is live and not in its rule, in its rule and no longer live, or being
// placed by a write whose outcome was not recorded. Rows with a block reason
// wait for the next full pass, so a probe that cannot be placed does not cost
// a reconcile every interval.
func (m *Manager) reconcilePendingProbes(ctx context.Context, backoff map[workloadKey]probeRetry, now time.Time) {
	ps := m.requestedProbes()
	if ps == nil || m.Client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, tickInterval)
	defer cancel()
	rows, err := ps.ListRequestedProbes(ctx, now)
	if err != nil {
		m.logWarn("failed to list requested probes", "error", err)
		return
	}
	byWorkload, order := requestedByWorkload(rows)
	var pending []workloadKey
	for _, k := range order {
		if slices.ContainsFunc(byWorkload[k], func(p store.RequestedProbe) bool {
			return (p.BeingPlaced || p.InRule != p.Live(now)) && p.BlockReason == ""
		}) {
			pending = append(pending, k)
		}
	}
	if len(pending) == 0 {
		return
	}
	for _, k := range pending {
		if b, ok := backoff[k]; ok && now.Before(b.next) {
			continue
		}
		if err := m.reconcileRule(ctx, k.source(), byWorkload[k], now); err != nil {
			b := backoff[k]
			b.failures++
			b.next = now.Add(probeRetryDelay(b.failures))
			backoff[k] = b
			m.logWarn("failed to reconcile interrogation rule for requested probes",
				"namespace", k.namespace,
				"kind", k.kind,
				"name", k.name,
				"retry_in", b.next.Sub(now).String(),
				"error", err,
			)
			continue
		}
		delete(backoff, k)
	}
}

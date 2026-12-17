package postgres_test

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

// versionedService stores one transaction for a fresh service and returns the
// service and its source id.
func versionedService(t *testing.T, r interface {
	UpsertTransaction(context.Context, string, string, string, repo.TransactionKind, map[string]string) (repo.Transaction, error)
}, prefix string) (string, int64) {
	t.Helper()
	svc := uniqueService(prefix)
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	if _, err := r.UpsertTransaction(context.Background(), svc, "ns", "GET /", repo.KindHTTP, identity); err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	return svc, repo.HashSourceID(identity)
}

func TestSourceVersionsMergeAcrossReplicas(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "versions-merge")
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)

	// Two replicas saw the same version over different spans of time.
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0.Add(time.Minute), LastSeen: t0.Add(time.Hour)}}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0.Add(time.Minute)},
		// A source that is not stored, e.g. wiped by an inventory reset.
		{SourceID: sourceID + 1, Tag: "9.9.9", FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err := r.ListServiceVersions(ctx, "ns", svc)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("versions = %v, want one", got)
	}
	v := got[0]
	if v.Tag != "2.4.1" || v.ContainerName != "app" || !v.FirstSeen.Equal(t0) || !v.LastSeen.Equal(t0.Add(time.Hour)) {
		t.Errorf("version = %+v, want 2.4.1 in container app seen %v..%v", v, t0, t0.Add(time.Hour))
	}
}

// An issue is caused by the upgrade of its earliest occurrence, whichever replica
// flushes first.
func TestAnomalyIssueKeepsTheCauseOfItsFirstOccurrence(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, _ := versionedService(t, r, "versions-anomaly")
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "GET /", repo.KindHTTP, map[string]string{"k8s.namespace.name": "ns", "odigos.workload.name": svc})
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	record := func(firstSeen time.Time, causedByTag string) {
		t.Helper()
		if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{{
			TransactionID: tx.ID, Signature: "sig", Occurrences: 1, FirstSeen: firstSeen, LastSeen: firstSeen, CausedByTag: causedByTag,
		}}); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	// A later occurrence lands first, then the replica holding the earliest one
	// flushes; after that, later occurrences never change it.
	record(t0.Add(time.Minute), "")
	record(t0, "2.4.1")
	record(t0.Add(2*time.Minute), "")
	if err := r.ResolveAnomalyIssue(ctx, tx.ID, "sig", repo.AnomalyResolveAccept); err != nil {
		t.Fatalf("accept: %v", err)
	}

	issue, ok, err := r.GetAnomalyIssue(ctx, tx.ID, "sig")
	if err != nil || !ok {
		t.Fatalf("get issue: ok=%v err=%v", ok, err)
	}
	if issue.CausedByTag != "2.4.1" {
		t.Errorf("issue caused by %q, want 2.4.1", issue.CausedByTag)
	}
}

func TestListUpgradesCountsCreditedFindings(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc := uniqueService("upgrades")
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	sourceID := repo.HashSourceID(identity)
	refunds, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	checkout, err := r.UpsertTransaction(ctx, svc, "ns", "POST /checkout", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour), LastSeen: t0},
		{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0.Add(time.Hour)},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{
		{TransactionID: refunds.ID, Signature: "new-call", Occurrences: 3, MaxScore: 45, FirstSeen: t0, LastSeen: t0.Add(time.Minute), CausedByTag: "2.4.1"},
		{TransactionID: checkout.ID, Signature: "latency", Occurrences: 1, MaxScore: 30, FirstSeen: t0, LastSeen: t0.Add(2 * time.Minute), CausedByTag: "2.4.1"},
		// Not from the upgrade: not one of its changes.
		{TransactionID: checkout.ID, Signature: "old", Occurrences: 1, MaxScore: 90, FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("record anomalies: %v", err)
	}
	// The upgrade made it a new caller of another service.
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{{
		Scope: repo.ScopeService, ScopeKey: "ns/" + svc + "-inventory", RuleKey: "allowed_callers", Offending: "ns/" + svc,
		Occurrences: 1, MaxScore: 60, FirstSeen: t0, LastSeen: t0.Add(3 * time.Minute), CausedBySourceID: sourceID, CausedByTag: "2.4.1",
	}}); err != nil {
		t.Fatalf("record violation: %v", err)
	}

	all, err := r.ListUpgrades(ctx, "ns", svc)
	if err != nil {
		t.Fatalf("list upgrades: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("upgrades = %+v, want 2.4.1 and 2.4.0", all)
	}
	u := all[0]
	if u.Tag != "2.4.1" || u.PreviousTag != "2.4.0" || u.Changes != 3 || u.MaxScore != 60 ||
		u.ContainerName != "app" || u.Service != svc || u.Namespace != "ns" || !u.LastChangeAt.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("newest upgrade = %+v, want 2.4.0 -> 2.4.1 with 3 changes, worst 60", u)
	}
	if all[1].Tag != "2.4.0" || all[1].PreviousTag != "" || all[1].Changes != 0 {
		t.Errorf("first version = %+v, want 2.4.0 with no previous version and no changes", all[1])
	}

	if other, err := r.ListUpgrades(ctx, "other-ns", svc); err != nil || len(other) != 0 {
		t.Errorf("upgrades in another namespace = %+v (err %v), want none", other, err)
	}

	changes, err := r.ListUpgradeChanges(ctx, "ns", svc, "2.4.1")
	if err != nil {
		t.Fatalf("list changes: %v", err)
	}
	if len(changes) != 2 || changes[0].Signature != "new-call" || changes[1].Signature != "latency" || changes[0].Service != svc {
		t.Errorf("changes = %+v, want new-call then latency", changes)
	}
	violations, err := r.ListUpgradeViolations(ctx, "ns", svc, "2.4.1")
	if err != nil {
		t.Fatalf("list violations: %v", err)
	}
	if len(violations) != 1 || violations[0].Service != svc+"-inventory" || violations[0].CausedByTag != "2.4.1" {
		t.Errorf("violations = %+v, want the new caller on %s-inventory", violations, svc)
	}
}

func TestListUpgradesSkipsSourcesWithoutTransactions(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc := uniqueService("upgrades-deleted")
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	sourceID := repo.HashSourceID(identity)
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "GET /", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0}}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	listed := func() bool {
		t.Helper()
		all, err := r.ListUpgrades(ctx, "", "")
		if err != nil {
			t.Fatalf("list upgrades: %v", err)
		}
		return slices.ContainsFunc(all, func(u repo.Upgrade) bool { return u.SourceID == sourceID })
	}
	if !listed() {
		t.Fatalf("upgrade of %s not listed", svc)
	}

	if err := r.DeleteTransaction(ctx, tx.ID); err != nil {
		t.Fatalf("delete transaction: %v", err)
	}
	if listed() {
		t.Fatalf("upgrade of %s listed after its transactions were deleted", svc)
	}

	if _, err := r.UpsertTransaction(ctx, svc, "ns", "GET /", repo.KindHTTP, identity); err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	if !listed() {
		t.Fatalf("upgrade of %s not listed after new transactions", svc)
	}
}

func TestRetentionKeepsNewestVersionsPerSource(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "versions-retention")
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

	var versions []repo.SourceVersion
	for i, tag := range []string{"1.0.0", "1.1.0", "1.2.0", "1.3.0", "1.4.0"} {
		at := t0.AddDate(0, 0, i)
		versions = append(versions, repo.SourceVersion{SourceID: sourceID, Tag: tag, FirstSeen: at, LastSeen: at})
	}
	if err := r.UpsertSourceVersions(ctx, versions); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := r.PruneExpired(ctx, time.Now()); err != nil {
		t.Fatalf("prune: %v", err)
	}

	got, err := r.ListServiceVersions(ctx, "ns", svc)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var tags []string
	for _, v := range got {
		tags = append(tags, v.Tag)
	}
	if want := []string{"1.4.0", "1.3.0", "1.2.0"}; len(tags) != len(want) || tags[0] != want[0] || tags[1] != want[1] || tags[2] != want[2] {
		t.Fatalf("kept versions = %v, want %v", tags, want)
	}
}

// A finding held for review stays out of the feed and the notifier until its
// upgrade is accepted or rejected.
func TestHeldFindingsHiddenUntilTheUpgradeIsReviewed(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc := uniqueService("review")
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	sourceID := repo.HashSourceID(identity)
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour), LastSeen: t0},
		{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{
		{TransactionID: tx.ID, Signature: "held", Occurrences: 1, MaxScore: 45, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", HeldForReview: true},
		{TransactionID: tx.ID, Signature: "critical", Occurrences: 1, MaxScore: 90, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1"},
		{TransactionID: tx.ID, Signature: "attack", Occurrences: 1, MaxScore: 95, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", InRelease: true},
	}); err != nil {
		t.Fatalf("record anomalies: %v", err)
	}
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{{
		Scope: repo.ScopeService, ScopeKey: "ns/" + svc + "-inventory", RuleKey: "allowed_callers", Offending: "ns/" + svc,
		Occurrences: 1, MaxScore: 50, FirstSeen: t0, LastSeen: t0, CausedBySourceID: sourceID, CausedByTag: "2.4.1", HeldForReview: true,
	}}); err != nil {
		t.Fatalf("record violation: %v", err)
	}
	visible := func() (anomalies []string, violations int) {
		t.Helper()
		filter := repo.FindingListSince(t0.Add(-time.Hour), 100)
		issues, err := r.ListAnomalyIssues(ctx, filter)
		if err != nil {
			t.Fatalf("list anomalies: %v", err)
		}
		for _, i := range issues {
			if i.TransactionID == tx.ID {
				anomalies = append(anomalies, i.Signature)
			}
		}
		groups, err := r.ListGuardrailViolations(ctx, filter)
		if err != nil {
			t.Fatalf("list violations: %v", err)
		}
		for _, g := range groups {
			if g.Offending == "ns/"+svc {
				violations++
			}
		}
		return anomalies, violations
	}

	if anomalies, violations := visible(); len(anomalies) != 1 || anomalies[0] != "critical" || violations != 0 {
		t.Fatalf("undecided: visible anomalies %v and %d violations, want only the critical anomaly", anomalies, violations)
	}
	if err := r.SetUpgradeReviewDecision(ctx, "ns", svc, "2.4.1", repo.UpgradeRejected); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if anomalies, violations := visible(); len(anomalies) != 3 || violations != 1 {
		t.Fatalf("rejected: visible anomalies %v and %d violations, want the held, critical and attack anomalies and the violation", anomalies, violations)
	}
	upgrades, err := r.ListUpgrades(ctx, "ns", svc)
	if err != nil {
		t.Fatalf("list upgrades: %v", err)
	}
	if upgrades[0].Tag != "2.4.1" || upgrades[0].ReviewDecision != repo.UpgradeRejected || upgrades[0].ReviewedAt.IsZero() {
		t.Errorf("upgrade = %+v, want 2.4.1 rejected", upgrades[0])
	}
	if upgrades[0].Held != 0 || upgrades[0].Pending != 0 {
		t.Errorf("rejected upgrade held %d, pending %d, want nothing left to decide", upgrades[0].Held, upgrades[0].Pending)
	}
}

// A change that arrives after its release was accepted stays inside the release
// and makes it need a decision again. A finding that only refers to the release
// is an ordinary one: in the feed, and not one of the release's changes.
func TestAcceptedReleaseReopensOnALateChange(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc := uniqueService("reopen")
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	sourceID := repo.HashSourceID(identity)
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour), LastSeen: t0},
		{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	record := func(signature string, held bool, relation repo.ReleaseRelation) {
		t.Helper()
		if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{{TransactionID: tx.ID, Signature: signature, Occurrences: 1, MaxScore: 45,
			FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", HeldForReview: held, Relation: relation}}); err != nil {
			t.Fatalf("record %s: %v", signature, err)
		}
	}
	state := func() (pending, changes int, inFeed []string) {
		t.Helper()
		upgrades, err := r.ListUpgrades(ctx, "ns", svc)
		if err != nil {
			t.Fatalf("list upgrades: %v", err)
		}
		issues, err := r.ListAnomalyIssues(ctx, repo.FindingListSince(t0.Add(-time.Hour), 100))
		if err != nil {
			t.Fatalf("list anomalies: %v", err)
		}
		for _, i := range issues {
			if i.TransactionID == tx.ID {
				inFeed = append(inFeed, i.Signature)
			}
		}
		return upgrades[0].Pending, upgrades[0].Changes, inFeed
	}

	record("first", true, "")
	if pending, changes, inFeed := state(); pending != 1 || changes != 1 || len(inFeed) != 0 {
		t.Fatalf("undecided: pending %d, changes %d, feed %v, want 1, 1 and nothing in the feed", pending, changes, inFeed)
	}
	if err := r.ResolveAnomalyIssue(ctx, tx.ID, "first", repo.AnomalyResolveAccept); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := r.SetUpgradeReviewDecision(ctx, "ns", svc, "2.4.1", repo.UpgradeAccepted); err != nil {
		t.Fatalf("accept release: %v", err)
	}
	if pending, _, inFeed := state(); pending != 0 || len(inFeed) != 0 {
		t.Fatalf("accepted: pending %d, feed %v, want nothing pending and nothing in the feed", pending, inFeed)
	}

	record("late", true, "")
	if pending, changes, inFeed := state(); pending != 1 || changes != 2 || len(inFeed) != 0 {
		t.Fatalf("late change: pending %d, changes %d, feed %v, want 1 pending inside the release", pending, changes, inFeed)
	}
	if upgrades, err := r.ListUpgrades(ctx, "ns", svc); err != nil || upgrades[0].Held != 1 {
		t.Fatalf("late change: held = %+v (%v), want only the late change counted as waiting", upgrades, err)
	}

	record("possible", false, repo.ReleasePossiblyRelated)
	pending, changes, inFeed := state()
	if pending != 1 || changes != 2 || !slices.Equal(inFeed, []string{"possible"}) {
		t.Fatalf("possibly related: pending %d, changes %d, feed %v, want it only in the feed", pending, changes, inFeed)
	}
	listed, err := r.ListUpgradeChanges(ctx, "ns", svc, "2.4.1")
	if err != nil {
		t.Fatalf("list changes: %v", err)
	}
	if i := slices.IndexFunc(listed, func(a repo.AnomalyIssue) bool { return a.Signature == "possible" }); i < 0 || listed[i].Relation != repo.ReleasePossiblyRelated {
		t.Fatalf("release findings = %+v, want the possibly related one listed with its relation", listed)
	}
}

func TestLearnedChangesAreAcceptedOnArrival(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "learned")
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, map[string]string{
		"k8s.namespace.name": "ns", "k8s.container.name": "app", "odigos.workload.kind": "Deployment", "odigos.workload.name": svc,
	})
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour), LastSeen: t0},
		{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{
		{TransactionID: tx.ID, Signature: "learned", Occurrences: 1, MaxScore: 45, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", Learned: true},
		{TransactionID: tx.ID, Signature: "held", Occurrences: 1, MaxScore: 45, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", HeldForReview: true},
	}); err != nil {
		t.Fatalf("record anomalies: %v", err)
	}
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{{
		Scope: repo.ScopeService, ScopeKey: "ns/" + svc, RuleKey: "allowed_callees", Offending: "ns/fraud",
		Occurrences: 1, MaxScore: 50, FirstSeen: t0, LastSeen: t0, CausedBySourceID: sourceID, CausedByTag: "2.4.1", Learned: true,
	}}); err != nil {
		t.Fatalf("record violation: %v", err)
	}

	filter := repo.FindingListSince(t0.Add(-time.Hour), 100)
	issues, err := r.ListAnomalyIssues(ctx, filter)
	if err != nil {
		t.Fatalf("list anomalies: %v", err)
	}
	if slices.ContainsFunc(issues, func(i repo.AnomalyIssue) bool { return i.TransactionID == tx.ID }) {
		t.Errorf("feed lists the release's learned or held anomalies: %+v", issues)
	}
	groups, err := r.ListGuardrailViolations(ctx, filter)
	if err != nil {
		t.Fatalf("list violations: %v", err)
	}
	if slices.ContainsFunc(groups, func(g repo.GuardrailViolationGroup) bool { return g.ScopeKey == "ns/"+svc && g.CausedByTag == "2.4.1" }) {
		t.Errorf("feed lists the release's learned violation: %+v", groups)
	}
	changes, err := r.ListUpgradeChanges(ctx, "ns", svc, "2.4.1")
	if err != nil || len(changes) != 2 {
		t.Fatalf("release changes = %+v (err=%v), want both anomalies", changes, err)
	}

	issue, ok, err := r.GetAnomalyIssue(ctx, tx.ID, "learned")
	if err != nil || !ok || issue.Status != repo.AnomalyIssueAccepted {
		t.Fatalf("learned issue = %+v (ok=%v err=%v), want accepted", issue, ok, err)
	}
	upgrades, err := r.ListUpgrades(ctx, "ns", svc)
	if err != nil {
		t.Fatalf("list upgrades: %v", err)
	}
	if upgrades[0].Tag != "2.4.1" || upgrades[0].Changes != 3 || upgrades[0].Held != 1 {
		t.Errorf("upgrade = %+v, want 2.4.1 with 3 changes, 1 held", upgrades[0])
	}
}

// An item a release learned joins the rule's allowlist once, tagged with the
// release, however many replicas flush it; an item it did not learn never does.
func TestLearnedViolationsJoinTheAllowlist(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "learn")
	if _, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, map[string]string{
		"k8s.namespace.name": "ns", "k8s.container.name": "app", "odigos.workload.kind": "Deployment", "odigos.workload.name": svc,
	}); err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	scopeKey := "ns/" + svc
	if err := r.UpsertServiceGuardrail(ctx, repo.ServiceGuardrail{
		Scope: repo.ScopeService, ScopeKey: scopeKey,
		RuleLists: map[repo.RuleKey][]string{"allowed_callees": {"ns/sanctions"}},
		RuleModes: map[repo.RuleKey]repo.RuleMode{"allowed_callees": repo.RuleModeEnforce},
	}); err != nil {
		t.Fatalf("upsert guardrail: %v", err)
	}
	hit := func(offending string, learned bool) repo.GuardrailViolationHit {
		return repo.GuardrailViolationHit{Scope: repo.ScopeService, ScopeKey: scopeKey, RuleKey: "allowed_callees", Offending: offending,
			Occurrences: 1, MaxScore: 50, CausedBySourceID: sourceID, CausedByTag: "2.4.1", Learned: learned}
	}
	for range 2 {
		if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{hit("ns/fraud", true), hit("ns/attacker", false), hit("ns/sanctions", true)}); err != nil {
			t.Fatalf("record violations: %v", err)
		}
	}
	guardrails, err := r.ListServiceGuardrails(ctx)
	if err != nil {
		t.Fatalf("list guardrails: %v", err)
	}
	g := guardrails[slices.IndexFunc(guardrails, func(g repo.ServiceGuardrail) bool { return g.ScopeKey == scopeKey })]
	if got := g.RuleLists["allowed_callees"]; !slices.Equal(got, []string{"ns/sanctions", "ns/fraud"}) {
		t.Errorf("allowed_callees = %v, want the learned item added once", got)
	}
	if got := g.RuleLearned["allowed_callees"]; len(got) != 1 || got["ns/fraud"] != svc+" 2.4.1" {
		t.Errorf("learned = %v, want only ns/fraud tagged %q", got, svc+" 2.4.1")
	}
}

// A violation group that was already open before the release keeps the cause of
// its earliest occurrence, so auto-learn must leave it alone: its item is not
// the release's to add to the allowlist, and the release does not accept it.
func TestOldViolationIsNotLearnedByALaterRelease(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "old-violation")
	scopeKey := "ns/" + svc
	if err := r.UpsertServiceGuardrail(ctx, repo.ServiceGuardrail{
		Scope: repo.ScopeService, ScopeKey: scopeKey,
		RuleLists: map[repo.RuleKey][]string{"allowed_callees": {"ns/sanctions"}},
		RuleModes: map[repo.RuleKey]repo.RuleMode{"allowed_callees": repo.RuleModeEnforce},
	}); err != nil {
		t.Fatalf("upsert guardrail: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	hit := func(at time.Time, learned bool) repo.GuardrailViolationHit {
		h := repo.GuardrailViolationHit{
			Scope: repo.ScopeService, ScopeKey: scopeKey, RuleKey: "allowed_callees", Offending: "ns/fraud",
			Occurrences: 1, MaxScore: 50, FirstSeen: at, LastSeen: at, Learned: learned,
		}
		if learned {
			h.CausedBySourceID, h.CausedByTag = sourceID, "2.4.1"
		}
		return h
	}
	// Three days of an open, untriaged violation, then the service is redeployed
	// and the same violation re-fires inside the new release's window.
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{hit(now.Add(-72*time.Hour), false)}); err != nil {
		t.Fatalf("record violation: %v", err)
	}
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{hit(now, true)}); err != nil {
		t.Fatalf("record violation during the release: %v", err)
	}

	group, ok, err := r.GetGuardrailViolation(ctx, scopeKey, "allowed_callees", "ns/fraud")
	if err != nil || !ok {
		t.Fatalf("get violation: ok=%v err=%v", ok, err)
	}
	if group.CausedByTag != "" || group.Learned {
		t.Fatalf("violation caused by %q learned=%v, want the cause of its earliest occurrence: none",
			group.CausedByTag, group.Learned)
	}
	if group.Status != repo.GuardrailViolationOpen {
		t.Errorf("violation status = %v, want it still open: the release did not cause it", group.Status)
	}

	guardrails, err := r.ListServiceGuardrails(ctx)
	if err != nil {
		t.Fatalf("list guardrails: %v", err)
	}
	g := guardrails[slices.IndexFunc(guardrails, func(g repo.ServiceGuardrail) bool { return g.ScopeKey == scopeKey })]
	if got := g.RuleLists["allowed_callees"]; !slices.Equal(got, []string{"ns/sanctions"}) {
		t.Errorf("allowed_callees = %v, want the pre-existing violation left out of the allowlist", got)
	}
	if got := g.RuleLearned["allowed_callees"]; len(got) != 0 {
		t.Errorf("learned = %v, want nothing credited to the release", got)
	}
}

// The same for an anomaly issue: a release it did not come from never accepts it.
func TestOldAnomalyIsNotAcceptedByALaterRelease(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc := uniqueService("old-anomaly")
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	occurrence := func(at time.Time, learned bool) repo.AnomalyOccurrence {
		o := repo.AnomalyOccurrence{
			TransactionID: tx.ID, Signature: "sig", Occurrences: 1, MaxScore: 90,
			FirstSeen: at, LastSeen: at, Learned: learned,
		}
		if learned {
			o.CausedByTag = "2.4.1"
		}
		return o
	}
	if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{occurrence(now.Add(-72*time.Hour), false)}); err != nil {
		t.Fatalf("record anomaly: %v", err)
	}
	if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{occurrence(now, true)}); err != nil {
		t.Fatalf("record anomaly during the release: %v", err)
	}

	issue, ok, err := r.GetAnomalyIssue(ctx, tx.ID, "sig")
	if err != nil || !ok {
		t.Fatalf("get issue: ok=%v err=%v", ok, err)
	}
	if issue.CausedByTag != "" || issue.Learned {
		t.Fatalf("issue caused by %q learned=%v, want the cause of its earliest occurrence: none",
			issue.CausedByTag, issue.Learned)
	}
	if issue.Status != repo.AnomalyIssueOpen {
		t.Errorf("issue status = %v, want it still open: the release did not cause it", issue.Status)
	}
}

func TestAcceptedReleaseItemIsTaggedOnTheAllowlist(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "review")
	if _, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, map[string]string{
		"k8s.namespace.name": "ns", "k8s.container.name": "app", "odigos.workload.kind": "Deployment", "odigos.workload.name": svc,
	}); err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	scopeKey := "ns/" + svc
	if err := r.UpsertServiceGuardrail(ctx, repo.ServiceGuardrail{
		Scope: repo.ScopeService, ScopeKey: scopeKey,
		RuleLists: map[repo.RuleKey][]string{"allowed_callees": {"ns/sanctions"}},
		RuleModes: map[repo.RuleKey]repo.RuleMode{"allowed_callees": repo.RuleModeEnforce},
	}); err != nil {
		t.Fatalf("upsert guardrail: %v", err)
	}
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{{
		Scope: repo.ScopeService, ScopeKey: scopeKey, RuleKey: "allowed_callees", Offending: "ns/fraud",
		Occurrences: 1, MaxScore: 50, CausedBySourceID: sourceID, CausedByTag: "2.4.1", HeldForReview: true,
	}}); err != nil {
		t.Fatalf("record violation: %v", err)
	}
	learned := func() (list []string, tags map[string]string) {
		t.Helper()
		guardrails, err := r.ListServiceGuardrails(ctx)
		if err != nil {
			t.Fatalf("list guardrails: %v", err)
		}
		g := guardrails[slices.IndexFunc(guardrails, func(g repo.ServiceGuardrail) bool { return g.ScopeKey == scopeKey })]
		return g.RuleLists["allowed_callees"], g.RuleLearned["allowed_callees"]
	}
	if list, tags := learned(); len(list) != 1 || len(tags) != 0 {
		t.Fatalf("held violation changed the allowlist: %v %v", list, tags)
	}
	for range 2 {
		if err := r.LearnGuardrailItem(ctx, repo.ScopeService, scopeKey, "allowed_callees", "ns/fraud"); err != nil {
			t.Fatalf("learn item: %v", err)
		}
	}
	list, tags := learned()
	if !slices.Equal(list, []string{"ns/sanctions", "ns/fraud"}) {
		t.Errorf("allowed_callees = %v, want the accepted item added once", list)
	}
	if len(tags) != 1 || tags["ns/fraud"] != svc+" 2.4.1" {
		t.Errorf("learned = %v, want ns/fraud tagged %q", tags, svc+" 2.4.1")
	}
}

// An attack a release caused is left out of the feed, but integrations are
// still told about it.
func TestReleaseAttacksAreNotifiedButNotInTheFeed(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc, sourceID := versionedService(t, r, "attack")
	scopeKey := "ns/" + svc
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "1.0.0", FirstSeen: t0.Add(-72 * time.Hour), LastSeen: t0},
		{SourceID: sourceID, Tag: "1.1.0", FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{{
		Scope: repo.ScopeService, ScopeKey: scopeKey, RuleKey: "allowed_egress", Offending: "169.254.169.254:80",
		Occurrences: 1, MaxScore: 90, FirstSeen: t0, LastSeen: t0, CausedBySourceID: sourceID, CausedByTag: "1.1.0", InRelease: true,
	}}); err != nil {
		t.Fatalf("record violation: %v", err)
	}
	listed := func(f repo.FindingListFilter) bool {
		t.Helper()
		groups, err := r.ListGuardrailViolations(ctx, f)
		if err != nil {
			t.Fatalf("list violations: %v", err)
		}
		return slices.ContainsFunc(groups, func(g repo.GuardrailViolationGroup) bool { return g.ScopeKey == scopeKey })
	}
	feed := repo.FindingListSince(t0.Add(-time.Hour), 500)
	notifications := feed
	notifications.ForNotifications = true
	if listed(feed) {
		t.Error("the feed lists an attack shown inside its release")
	}
	if !listed(notifications) {
		t.Error("notifications miss an attack shown inside its release")
	}
}

// Retention keeps only the newest repo.MaxVersionsPerSource versions of a
// source, so a release the list no longer shows cannot hold its findings: they
// belong back in the feed, as the ones it held for review already do.
func TestFindingsReturnToTheFeedWhenTheirReleaseIsPruned(t *testing.T) {
	r := testRepo(t)
	ctx := context.Background()
	svc := uniqueService("pruned-release")
	identity := maps.Clone(testSourceIdentity)
	identity["odigos.workload.name"] = svc
	sourceID := repo.HashSourceID(identity)
	tx, err := r.UpsertTransaction(ctx, svc, "ns", "POST /refunds", repo.KindHTTP, identity)
	if err != nil {
		t.Fatalf("upsert transaction: %v", err)
	}
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour), LastSeen: t0},
		{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	if err := r.RecordAnomalyOccurrences(ctx, []repo.AnomalyOccurrence{
		{TransactionID: tx.ID, Signature: "attack", Occurrences: 1, MaxScore: 95, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", InRelease: true},
		{TransactionID: tx.ID, Signature: "held", Occurrences: 1, MaxScore: 45, FirstSeen: t0, LastSeen: t0, CausedByTag: "2.4.1", HeldForReview: true},
	}); err != nil {
		t.Fatalf("record anomalies: %v", err)
	}
	if err := r.RecordGuardrailViolations(ctx, []repo.GuardrailViolationHit{{
		Scope: repo.ScopeService, ScopeKey: "ns/" + svc, RuleKey: "allowed_egress", Offending: "169.254.169.254:80",
		Occurrences: 1, MaxScore: 95, FirstSeen: t0, LastSeen: t0, CausedBySourceID: sourceID, CausedByTag: "2.4.1", InRelease: true,
	}}); err != nil {
		t.Fatalf("record violation: %v", err)
	}
	feed := func() (anomalies []string, violations int) {
		t.Helper()
		filter := repo.FindingListSince(t0.Add(-time.Hour), 500)
		issues, err := r.ListAnomalyIssues(ctx, filter)
		if err != nil {
			t.Fatalf("list anomalies: %v", err)
		}
		for _, i := range issues {
			if i.TransactionID == tx.ID {
				anomalies = append(anomalies, i.Signature)
			}
		}
		groups, err := r.ListGuardrailViolations(ctx, filter)
		if err != nil {
			t.Fatalf("list violations: %v", err)
		}
		for _, g := range groups {
			if g.ScopeKey == "ns/"+svc {
				violations++
			}
		}
		slices.Sort(anomalies)
		return anomalies, violations
	}
	if anomalies, violations := feed(); len(anomalies) != 0 || violations != 0 {
		t.Fatalf("inside the release: feed lists %v and %d violations, want nothing", anomalies, violations)
	}

	// Three more deploys, then an hourly retention pass: 2.4.1 is no longer one
	// of the source's newest versions, so the release list drops it.
	if err := r.UpsertSourceVersions(ctx, []repo.SourceVersion{
		{SourceID: sourceID, Tag: "2.4.2", FirstSeen: t0.Add(time.Hour), LastSeen: t0.Add(time.Hour)},
		{SourceID: sourceID, Tag: "2.4.3", FirstSeen: t0.Add(2 * time.Hour), LastSeen: t0.Add(2 * time.Hour)},
		{SourceID: sourceID, Tag: "2.4.4", FirstSeen: t0.Add(3 * time.Hour), LastSeen: t0.Add(3 * time.Hour)},
	}); err != nil {
		t.Fatalf("upsert versions: %v", err)
	}
	if err := r.PruneExpired(ctx, time.Now()); err != nil {
		t.Fatalf("prune: %v", err)
	}
	upgrades, err := r.ListUpgrades(ctx, "ns", svc)
	if err != nil {
		t.Fatalf("list upgrades: %v", err)
	}
	if slices.ContainsFunc(upgrades, func(u repo.Upgrade) bool { return u.Tag == "2.4.1" }) {
		t.Fatalf("releases = %+v, want 2.4.1 pruned", upgrades)
	}
	anomalies, violations := feed()
	if !slices.Equal(anomalies, []string{"attack", "held"}) || violations != 1 {
		t.Fatalf("pruned release: feed lists %v and %d violations, want the attack and the held finding back", anomalies, violations)
	}
}

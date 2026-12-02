package engine

import (
	"context"
	"maps"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

func TestVersionTracker_UpgradeVersion(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	v := newVersionTracker()

	if got := v.upgradeVersion(1, "2.4.0", t0); got != "" {
		t.Errorf("a source's first tag = %q, want not an upgrade", got)
	}
	if got := v.upgradeVersion(1, "2.4.1", t0.Add(time.Hour)); got != "2.4.1" {
		t.Errorf("new tag = %q, want 2.4.1", got)
	}
	if got := v.upgradeVersion(1, "2.4.1", t0.Add(time.Hour+repo.UpgradeWindow-time.Second)); got != "2.4.1" {
		t.Errorf("new tag inside its window = %q, want 2.4.1", got)
	}
	if got := v.upgradeVersion(1, "2.4.1", t0.Add(time.Hour+repo.UpgradeWindow)); got != "" {
		t.Errorf("new tag after its window = %q, want not an upgrade", got)
	}
	if got := v.upgradeVersion(1, "2.4.0", t0.Add(2*time.Hour)); got != "" {
		t.Errorf("rollback to the first version = %q, want not an upgrade", got)
	}
	if got := v.upgradeVersion(2, "2.4.1", t0); got != "" {
		t.Errorf("another source's first tag = %q, want not an upgrade", got)
	}
}

func TestVersionTracker_KeepsNewestVersions(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	v := newVersionTracker()
	for i, tag := range []string{"1.0", "1.1", "1.2", "1.3"} {
		v.upgradeVersion(1, tag, t0.Add(time.Duration(i)*time.Minute))
	}
	// 1.0 was dropped, so 1.1 is now the oldest kept: where history starts.
	if got := v.upgradeVersion(1, "1.1", t0.Add(10*time.Minute)); got != "" {
		t.Errorf("oldest kept version = %q, want not an upgrade", got)
	}
	if got := len(v.bySource[1]); got != repo.MaxVersionsPerSource {
		t.Errorf("kept %d versions, want %d", got, repo.MaxVersionsPerSource)
	}
}

func TestVersionTracker_ReplaceTakesStoredFirstSeen(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	v := newVersionTracker()
	v.upgradeVersion(1, "2.4.0", t0.Add(-48*time.Hour))
	// This replica first saw 2.4.1 now, another replica a day ago.
	v.upgradeVersion(1, "2.4.1", t0)
	v.upgradeVersion(1, "2.5.0", t0)
	v.replace([]repo.SourceVersion{
		{SourceID: 1, Tag: "2.4.0", FirstSeen: t0.Add(-48 * time.Hour)},
		{SourceID: 1, Tag: "2.4.1", FirstSeen: t0.Add(-repo.UpgradeWindow)},
	})

	if got := v.upgradeVersion(1, "2.4.1", t0); got != "" {
		t.Errorf("2.4.1 after the stored window = %q, want not an upgrade", got)
	}
	if got := v.upgradeVersion(1, "2.5.0", t0); got != "2.5.0" {
		t.Errorf("unflushed local 2.5.0 = %q, want it kept as an upgrade", got)
	}
}

// A service's new caller is the caller's change: the violation is caused by
// the caller's upgrade, not by the called service.
func TestEngine_NewCallerViolationIsCausedByTheCallersUpgrade(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, callerTag, wantVersion string
	}{
		{name: "upgraded caller", callerTag: "2.4.1", wantVersion: "2.4.1"},
		{name: "caller on its old version", callerTag: "2.4.0", wantVersion: ""},
		{name: "caller without a tag", callerTag: "", wantVersion: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeRepo()
			eng := New(r, nil, nil, nil)
			eng.clock = func() time.Time { return t0 }
			eng.SetGuardrailConfig(guardrailConfigFrom(enforceCallersGuardrail("ns/inventory", "frontend")))

			callerAttrs := k8sResourceAttrs("ns")
			callerAttrs["odigos.workload.name"] = "checkout"
			checkoutID := repo.HashSourceID(eng.sourceIdentity(callerAttrs))
			eng.versions.replace([]repo.SourceVersion{
				{SourceID: checkoutID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour)},
				{SourceID: checkoutID, Tag: "2.4.1", FirstSeen: t0.Add(-time.Hour)},
			})
			if tc.callerTag != "" {
				callerAttrs[semconv.ContainerImageTag] = tc.callerTag
			}

			tr := mkCallTrace("checkout", "inventory")
			tr.Root.ResourceAttrs, tr.Root.SourceIdentity = callerAttrs, eng.sourceIdentity(callerAttrs)
			eng.Process(context.Background(), tr)
			if err := eng.Flush(context.Background()); err != nil {
				t.Fatalf("flush: %v", err)
			}

			if len(r.guardrailHits) != 1 {
				t.Fatalf("violations = %+v, want one new-caller violation", r.guardrailHits)
			}
			hit := r.guardrailHits[0]
			if hit.ScopeKey != "ns/inventory" || hit.CausedByTag != tc.wantVersion {
				t.Errorf("violation on %s caused by %q, want ns/inventory caused by %q", hit.ScopeKey, hit.CausedByTag, tc.wantVersion)
			}
			if tc.wantVersion != "" && hit.CausedBySourceID != checkoutID {
				t.Errorf("causing source = %d, want checkout's %d", hit.CausedBySourceID, checkoutID)
			}
		})
	}
}

func TestEngine_CreditsAnomalyToTheUpgradeThatCausedIt(t *testing.T) {
	for _, tc := range []struct {
		name, attackTag, wantVersion string
	}{
		{name: "upgraded version", attackTag: "2.4.1", wantVersion: "2.4.1"},
		{name: "same version", attackTag: "2.4.0", wantVersion: ""},
		{name: "no tag", attackTag: "", wantVersion: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeRepo()
			eng := New(r, nil, countOnlyConfig(DefaultMinObservations), alertConfigFrom(repo.Policy{ID: 1, Enabled: true, FireAtScore: 1}))
			eng.clock = func() time.Time { return time.Unix(0, 0).UTC() }
			attrs := func(tag string) map[string]string {
				a := maps.Clone(k8sResourceAttrs("shop"))
				if tag != "" {
					a[semconv.ContainerImageTag] = tag
				}
				return a
			}

			for i := int64(0); i < DefaultMinObservations; i++ {
				tr := mkTrace(withRoot("POST /checkout", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil),
					withChild("root", "inventory.reserve", tracepb.Span_SPAN_KIND_CLIENT, nil, "okhttp3"))
				tr.Root.ResourceAttrs = attrs("2.4.0")
				tr.Root.SourceIdentity = eng.sourceIdentity(tr.Root.ResourceAttrs)
				eng.Process(context.Background(), tr)
			}
			if err := eng.Flush(context.Background()); err != nil {
				t.Fatalf("flush: %v", err)
			}
			if err := eng.ReloadVersions(context.Background()); err != nil {
				t.Fatalf("reload versions: %v", err)
			}

			attack := mkTrace(withRoot("POST /checkout", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil),
				withChild("root", "fraud.score", tracepb.Span_SPAN_KIND_CLIENT, nil, "okhttp3"))
			attack.Root.ResourceAttrs = attrs(tc.attackTag)
			attack.Root.SourceIdentity = eng.sourceIdentity(attack.Root.ResourceAttrs)
			eng.Process(context.Background(), attack)
			if err := eng.Flush(context.Background()); err != nil {
				t.Fatalf("flush: %v", err)
			}

			if len(r.anomalies) != 1 {
				t.Fatalf("got %d anomalies, want 1", len(r.anomalies))
			}
			if got := r.anomalies[0].CausedByTag; got != tc.wantVersion {
				t.Errorf("anomaly caused by %q, want %q", got, tc.wantVersion)
			}
		})
	}
}

func TestEngine_FindingCauseFollowsTheUpgradeMode(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	attrs := k8sResourceAttrs("shop")
	attrs[semconv.ContainerImageTag] = "2.4.1"
	for _, tc := range []struct {
		name        string
		mode        repo.UpgradeMode
		attack        bool
		wantHeld      bool
		wantLearned   bool
		wantInRelease bool
	}{
		{name: "review holds", mode: repo.UpgradeModeReview, wantHeld: true},
		{name: "review alerts an attack from inside the release", mode: repo.UpgradeModeReview, attack: true, wantInRelease: true},
		{name: "auto-learn learns", mode: repo.UpgradeModeAutoLearn, wantLearned: true},
		{name: "auto-learn alerts an attack from inside the release", mode: repo.UpgradeModeAutoLearn, attack: true, wantInRelease: true},
		{name: "always anomaly neither holds nor learns", mode: repo.UpgradeModeAlwaysAnomaly},
		{name: "always anomaly keeps an attack in the feed", mode: repo.UpgradeModeAlwaysAnomaly, attack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := New(newFakeRepo(), nil, nil, alertConfigFrom(repo.Policy{ID: 1, Enabled: true, FireAtScore: 1, UpgradeMode: tc.mode}))
			eng.clock = func() time.Time { return t0 }
			span := &Span{ResourceAttrs: attrs, SourceIdentity: eng.sourceIdentity(attrs)}
			sourceID := repo.HashSourceID(span.SourceIdentity)
			eng.versions.replace([]repo.SourceVersion{
				{SourceID: sourceID, Tag: "2.4.0", FirstSeen: t0.Add(-72 * time.Hour)},
				{SourceID: sourceID, Tag: "2.4.1", FirstSeen: t0.Add(-time.Hour)},
			})
			tx := repo.NewTransaction("checkout", "shop", "POST /refunds", repo.KindHTTP, span.SourceIdentity)

			cause := eng.findingCause(span, tx, tc.attack)
			if cause.tag != "2.4.1" || cause.heldForReview != tc.wantHeld || cause.learned != tc.wantLearned || cause.inRelease != tc.wantInRelease {
				t.Errorf("cause = %+v, want 2.4.1 held=%v learned=%v inRelease=%v", cause, tc.wantHeld, tc.wantLearned, tc.wantInRelease)
			}
		})
	}
}

// In auto-learn, the upgrade's new behaviour is recorded once as learned and
// then stops firing.
func TestEngine_AutoLearnWidensTheBaseline(t *testing.T) {
	r := newFakeRepo()
	eng := New(r, nil, countOnlyConfig(DefaultMinObservations),
		alertConfigFrom(repo.Policy{ID: 1, Enabled: true, FireAtScore: 1, UpgradeMode: repo.UpgradeModeAutoLearn}))
	eng.clock = func() time.Time { return time.Unix(0, 0).UTC() }
	trace := func(tag, call string) *Trace {
		tr := mkTrace(withRoot("POST /checkout", "checkout", tracepb.Span_SPAN_KIND_SERVER, nil),
			withChild("root", call, tracepb.Span_SPAN_KIND_CLIENT, nil, "okhttp3"))
		tr.Root.ResourceAttrs = maps.Clone(k8sResourceAttrs("shop"))
		tr.Root.ResourceAttrs[semconv.ContainerImageTag] = tag
		tr.Root.SourceIdentity = eng.sourceIdentity(tr.Root.ResourceAttrs)
		return tr
	}
	for i := int64(0); i < DefaultMinObservations; i++ {
		eng.Process(context.Background(), trace("2.4.0", "inventory.reserve"))
	}
	if err := eng.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if err := eng.ReloadVersions(context.Background()); err != nil {
		t.Fatalf("reload versions: %v", err)
	}

	eng.Process(context.Background(), trace("2.4.1", "fraud.score"))
	eng.Process(context.Background(), trace("2.4.1", "fraud.score"))
	if err := eng.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if len(r.anomalies) != 1 {
		t.Fatalf("got %d anomaly occurrences, want the first one only", len(r.anomalies))
	}
	if a := r.anomalies[0]; !a.Learned || a.CausedByTag != "2.4.1" || a.Occurrences != 1 {
		t.Errorf("occurrence = %+v, want one learned change caused by 2.4.1", a)
	}
	// The same call from the old version is now learned as well.
	eng.Process(context.Background(), trace("2.4.0", "fraud.score"))
	if err := eng.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if len(r.anomalies) != 1 {
		t.Errorf("the widened baseline fired again: %+v", r.anomalies)
	}
}

// A release never learns egress to a metadata address or a suspicious port: the
// violation alerts as an attack instead of joining the allowlist.
func TestEngine_EgressAttackIsNeverLearned(t *testing.T) {
	eng := New(newFakeRepo(), nil, nil, alertConfigFrom(repo.Policy{ID: 1, Enabled: true, FireAtScore: 1}))
	tx := repo.NewTransaction("notification-api", "rowan", "POST /documents", repo.KindHTTP, nil)
	for destination, want := range map[string]bool{
		"169.254.169.254:80":           true,
		"evil.example.com:4444":        true,
		"www.treasury.gov:443":         false,
		"statement-render-worker:8080": false,
	} {
		if got := eng.egressAttack(tx, destination); got != want {
			t.Errorf("egressAttack(%q) = %v, want %v", destination, got, want)
		}
	}
}

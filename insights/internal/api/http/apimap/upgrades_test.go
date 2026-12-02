package apimap

import (
	"testing"
	"time"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

func TestFindingFromUpgrade(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	u := repo.Upgrade{
		SourceVersion: repo.SourceVersion{SourceID: 7, Tag: "2.4.1", FirstSeen: t0},
		Namespace:     "shop", Service: "checkout", PreviousTag: "2.4.0",
		Changes: 6, MaxScore: 70, LastChangeAt: t0.Add(time.Hour),
	}
	got := FindingFromUpgrade(u, t0)
	want := apitypes.Finding{
		Kind: apitypes.UpgradeKind, Service: "checkout", Namespace: "shop",
		Title: "checkout 2.4.1 released", Summary: "6 changes", Score: 70,
		Severity: apitypes.SeverityHigh, FirstSeen: t0, LastSeen: t0.Add(time.Hour), Status: "open",
		Version: "2.4.1", PreviousVersion: "2.4.0", Changes: 6,
	}
	if got.Kind != want.Kind || got.Title != want.Title || got.Summary != want.Summary || got.Severity != want.Severity ||
		got.Score != want.Score || got.Version != want.Version || got.PreviousVersion != want.PreviousVersion ||
		got.Changes != want.Changes || !got.LastSeen.Equal(want.LastSeen) || got.Status != want.Status {
		t.Errorf("FindingFromUpgrade = %+v, want %+v", got, want)
	}
}

func TestUpgradeStatus(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	closesAt := t0.Add(repo.UpgradeWindow + repo.UpgradeFindingOpenFor)
	learned := repo.Upgrade{SourceVersion: repo.SourceVersion{FirstSeen: t0}, Changes: 3}
	held := learned
	held.Held, held.Pending = 2, 2
	rejected := held
	rejected.ReviewDecision = repo.UpgradeRejected
	accepted := learned
	accepted.Held, accepted.ReviewDecision = 2, repo.UpgradeAccepted
	reopened := accepted
	reopened.Pending = 1
	for _, tc := range []struct {
		name string
		u    repo.Upgrade
		now  time.Time
		want string
	}{
		{name: "learned, still open", u: learned, now: closesAt, want: "open"},
		{name: "learned, closes on its own", u: learned, now: closesAt.Add(time.Second), want: "accepted"},
		{name: "held never closes on its own", u: held, now: closesAt.Add(365 * 24 * time.Hour), want: "open"},
		{name: "rejected", u: rejected, now: t0, want: "dismissed"},
		{name: "accepted", u: accepted, now: t0, want: "accepted"},
		{name: "accepted, reopened by a new change", u: reopened, now: t0, want: "open"},
	} {
		if got := UpgradeStatus(tc.u, tc.now); got != tc.want {
			t.Errorf("%s: status = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFromUpgrade_SilentUpgradeHasNoLastChange(t *testing.T) {
	got := FromUpgrade(repo.Upgrade{SourceVersion: repo.SourceVersion{Tag: "0.14.1"}, LastChangeAt: time.Unix(0, 0)})
	if !got.LastChangeAt.IsZero() || got.Severity != apitypes.SeverityInfo {
		t.Errorf("silent upgrade = %+v, want no last_change_at and info severity", got)
	}
}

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
	got := FindingFromUpgrade(u)
	want := apitypes.Finding{
		Kind: apitypes.UpgradeKind, Service: "checkout", Namespace: "shop",
		Title: "checkout upgraded", Summary: "6 changes since the upgrade",
		Severity: apitypes.SeverityInfo, FirstSeen: t0, LastSeen: t0.Add(time.Hour), Status: "open",
		Version: "2.4.1", PreviousVersion: "2.4.0", Changes: 6,
	}
	if got.Kind != want.Kind || got.Title != want.Title || got.Summary != want.Summary || got.Severity != want.Severity ||
		got.Score != 0 || got.Version != want.Version || got.PreviousVersion != want.PreviousVersion ||
		got.Changes != want.Changes || !got.LastSeen.Equal(want.LastSeen) || got.Status != want.Status {
		t.Errorf("FindingFromUpgrade = %+v, want %+v", got, want)
	}
}

func TestFromUpgrade_SilentUpgradeHasNoLastChange(t *testing.T) {
	got := FromUpgrade(repo.Upgrade{SourceVersion: repo.SourceVersion{Tag: "0.14.1"}, LastChangeAt: time.Unix(0, 0)})
	if !got.LastChangeAt.IsZero() || got.Severity != apitypes.SeverityInfo {
		t.Errorf("silent upgrade = %+v, want no last_change_at and info severity", got)
	}
}

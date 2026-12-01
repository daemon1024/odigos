package postgres_test

import (
	"context"
	"maps"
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

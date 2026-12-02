package engine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

// UpgradeWindow is how long after a source starts running a new version the
// changes it causes are credited to that version.
const UpgradeWindow = 24 * time.Hour

// versionTracker holds each source's newest versions: the stored ones, plus
// tags this replica met that are not flushed yet.
type versionTracker struct {
	mu sync.RWMutex
	// Oldest first.
	bySource map[int64][]repo.SourceVersion
}

func newVersionTracker() *versionTracker {
	return &versionTracker{bySource: map[int64][]repo.SourceVersion{}}
}

// upgradeVersion returns tag when a trace running it at now belongs to a recent
// upgrade of the source, or "" when it does not: the source's first version,
// a version older than UpgradeWindow, or a rollback to one of the kept
// versions.
func (v *versionTracker) upgradeVersion(sourceID int64, tag string, now time.Time) string {
	v.mu.RLock()
	known, upgrade := v.lookup(sourceID, tag, now)
	v.mu.RUnlock()
	if !known {
		v.mu.Lock()
		// Another trace may have added it since the read.
		if known, upgrade = v.lookup(sourceID, tag, now); !known {
			versions := v.bySource[sourceID]
			v.bySource[sourceID] = keepNewestVersions(append(versions, repo.SourceVersion{SourceID: sourceID, Tag: tag, FirstSeen: now, LastSeen: now}))
			// A source's first tag is where its history starts, not an upgrade.
			upgrade = len(versions) > 0
		}
		v.mu.Unlock()
	}
	if !upgrade {
		return ""
	}
	return tag
}

// The oldest kept version is where the source's history starts, not an
// upgrade. Caller holds v.mu.
func (v *versionTracker) lookup(sourceID int64, tag string, now time.Time) (known, upgrade bool) {
	versions := v.bySource[sourceID]
	i := slices.IndexFunc(versions, func(sv repo.SourceVersion) bool { return sv.Tag == tag })
	if i < 0 {
		return false, false
	}
	return true, i > 0 && now.Sub(versions[i].FirstSeen) < UpgradeWindow
}

// replace installs the stored versions, keeping the ones this replica learned
// that are not flushed yet. Stored first_seen wins: it is the earliest across
// replicas.
func (v *versionTracker) replace(stored []repo.SourceVersion) {
	bySource := map[int64][]repo.SourceVersion{}
	for _, sv := range stored {
		bySource[sv.SourceID] = append(bySource[sv.SourceID], sv)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for sourceID, local := range v.bySource {
		for _, sv := range local {
			if !slices.ContainsFunc(bySource[sourceID], func(s repo.SourceVersion) bool { return s.Tag == sv.Tag }) {
				bySource[sourceID] = append(bySource[sourceID], sv)
			}
		}
	}
	for sourceID, versions := range bySource {
		bySource[sourceID] = keepNewestVersions(versions)
	}
	v.bySource = bySource
}

// keepNewestVersions keeps the versions retention keeps, oldest first.
func keepNewestVersions(versions []repo.SourceVersion) []repo.SourceVersion {
	slices.SortFunc(versions, func(a, b repo.SourceVersion) int {
		if c := a.FirstSeen.Compare(b.FirstSeen); c != 0 {
			return c
		}
		return strings.Compare(a.Tag, b.Tag)
	})
	if len(versions) > repo.MaxVersionsPerSource {
		versions = versions[len(versions)-repo.MaxVersionsPerSource:]
	}
	return versions
}

// upgradeCause is the recent upgrade that caused a finding. The zero value is
// none.
type upgradeCause struct {
	sourceID      int64
	tag           string
	heldForReview bool
}

func (e *Engine) upgradeCauseOf(span *Span) upgradeCause {
	if span == nil {
		return upgradeCause{}
	}
	tag := span.ResourceAttrs[semconv.ContainerImageTag]
	if tag == "" {
		return upgradeCause{}
	}
	sourceID := repo.HashSourceID(span.SourceIdentity)
	if e.versions.upgradeVersion(sourceID, tag, e.clock()) == "" {
		return upgradeCause{}
	}
	return upgradeCause{sourceID: sourceID, tag: tag}
}

// A finding waits for the review of the upgrade that caused it when tx's
// policy reviews upgrades, unless it is critical: those always alert.
func (e *Engine) findingCause(span *Span, tx repo.Transaction, score int) upgradeCause {
	cause := e.upgradeCauseOf(span)
	if cause.tag == "" {
		return cause
	}
	policy, ok := e.resolveAlertPolicy(tx)
	cause.heldForReview = ok && policy.UpgradeMode == repo.UpgradeModeReview &&
		risk.SeverityForScore(score) != risk.SeverityCritical
	return cause
}

// ReloadVersions is never called on the trace path.
func (e *Engine) ReloadVersions(ctx context.Context) error {
	stored, err := e.repo.ListSourceVersions(ctx)
	if err != nil {
		return err
	}
	e.versions.replace(stored)
	return nil
}

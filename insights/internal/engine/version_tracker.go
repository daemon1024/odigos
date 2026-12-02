package engine

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// versionTracker knows the last versions each service ran, so Insights can tell
// which findings an upgrade caused.
type versionTracker struct {
	mu sync.RWMutex
	// Oldest first.
	bySource map[int64][]repo.SourceVersion
}

func newVersionTracker() *versionTracker {
	return &versionTracker{bySource: map[int64][]repo.SourceVersion{}}
}

// upgradeVersion returns tag while it is a recent upgrade of the source, with
// how a finding seen now relates to it, and "" for the source's first version,
// an older version or a rollback.
func (v *versionTracker) upgradeVersion(sourceID int64, tag string, now time.Time) (string, repo.ReleaseRelation) {
	v.mu.RLock()
	known, upgrade, relation := v.lookup(sourceID, tag, now)
	v.mu.RUnlock()
	if !known {
		v.mu.Lock()
		// Another trace may have added it since the read.
		if known, upgrade, relation = v.lookup(sourceID, tag, now); !known {
			versions := v.bySource[sourceID]
			v.bySource[sourceID] = keepNewestVersions(append(versions, repo.SourceVersion{SourceID: sourceID, Tag: tag, FirstSeen: now, LastSeen: now}))
			// A source's first tag is where its history starts, not an upgrade.
			upgrade = len(versions) > 0
		}
		v.mu.Unlock()
	}
	if !upgrade {
		return "", ""
	}
	return tag, relation
}

// Caller holds v.mu.
func (v *versionTracker) lookup(sourceID int64, tag string, now time.Time) (known, upgrade bool, relation repo.ReleaseRelation) {
	versions := v.bySource[sourceID]
	i := slices.IndexFunc(versions, func(sv repo.SourceVersion) bool { return sv.Tag == tag })
	if i < 0 {
		return false, false, ""
	}
	relation, recent := repo.ReleaseRelationAt(now.Sub(versions[i].FirstSeen))
	return true, i > 0 && recent, relation
}

// replace loads the versions every replica stored, so all replicas agree when
// an upgrade's window started.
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

// keepNewestVersions keeps the last repo.MaxVersionsPerSource versions, like
// retention.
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

// imageTag is the tag of the image a span's container runs. Odigos agents report
// it as a string; the collector's k8sattributes processor only as a one-element
// array under the plural key.
func imageTag(resource map[string]string) string {
	if tag := resource[semconv.ContainerImageTag]; tag != "" {
		return tag
	}
	return resource[semconv.ContainerImageTags]
}

// upgradeCause is the upgrade that caused a finding, and whether the policy
// holds the finding for review or learns it.
type upgradeCause struct {
	sourceID int64
	tag      string
	// relation is set once the upgrade's window is over: the finding only refers
	// to it and is never held, learned or shown inside it.
	relation      repo.ReleaseRelation
	heldForReview bool
	learned       bool
	inRelease     bool
}

// upgradeCauseOf returns the upgrade the span's code runs, if it is recent.
func (e *Engine) upgradeCauseOf(span *Span) upgradeCause {
	if span == nil {
		return upgradeCause{}
	}
	tag := imageTag(span.ResourceAttrs)
	if tag == "" {
		return upgradeCause{}
	}
	sourceID := repo.HashSourceID(span.SourceIdentity)
	upgrade, relation := e.versions.upgradeVersion(sourceID, tag, e.clock())
	if upgrade == "" {
		return upgradeCause{}
	}
	return upgradeCause{sourceID: sourceID, tag: tag, relation: relation}
}

// findingCause applies the policy's upgrade mode to a finding of a release:
// review holds it, auto-learn learns it. An attack is never held or learned: it
// alerts from inside its release.
func (e *Engine) findingCause(span *Span, tx repo.Transaction, attack bool) upgradeCause {
	cause := e.upgradeCauseOf(span)
	if cause.tag == "" || cause.relation != "" {
		return cause
	}
	policy, ok := e.resolveAlertPolicy(tx)
	if !ok {
		return cause
	}
	switch mode := repo.NormalizeUpgradeMode(policy.UpgradeMode); {
	case mode == repo.UpgradeModeAlwaysAnomaly:
	case attack:
		cause.inRelease = true
	case mode == repo.UpgradeModeReview:
		cause.heldForReview = true
	case mode == repo.UpgradeModeAutoLearn:
		cause.learned = true
	}
	return cause
}

// widenBaselines learns an upgrade's new behaviour into the baselines, so it
// stops alerting. Caller holds entry.mu.
func (e *Engine) widenBaselines(entry *transactionEntry, t *Trace, classes []repo.DeviationClass) {
	for _, class := range classes {
		cs, sc := entry.classes[class], e.scorerForClass(class)
		if cs == nil || sc == nil {
			continue
		}
		widened, err := sc.Merge(t, cs.value.Data)
		if err != nil {
			e.warn(fmt.Sprintf("widen %s", class), err)
			continue
		}
		cs.setData(widened)
		if cs.additive {
			e.mergeDelta(cs, sc, t)
		}
		cs.dirty = true
	}
	e.store.markDirty(entry.transactionID)
}

// ReloadVersions refreshes the known versions. Not on the trace path.
func (e *Engine) ReloadVersions(ctx context.Context) error {
	stored, err := e.repo.ListSourceVersions(ctx)
	if err != nil {
		return err
	}
	e.versions.replace(stored)
	return nil
}

// egressAttack reports whether a new egress destination ("host:port") is itself
// a sign of an attack, as the egress anomaly grades it: a cloud metadata
// address or a suspicious port. A release never learns such a destination.
func (e *Engine) egressAttack(tx repo.Transaction, destination string) bool {
	host, port := destination, 0
	if h, p, err := net.SplitHostPort(destination); err == nil {
		host = h
		port, _ = strconv.Atoi(p)
	}
	policy, _ := e.resolveAlertPolicy(tx)
	cfg := enrichConfig{lists: policy.EnricherLists}
	peers := []peer{{Host: host, Port: port}}
	return len(metadataHits(peers, cfg)) > 0 || len(dangerousPortHits(peers, cfg)) > 0
}

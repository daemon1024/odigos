package repo

import "time"

// MaxVersionsPerSource is how many of a source's newest versions are kept.
const MaxVersionsPerSource = 3

// UpgradeWindow is how long after a source starts running a new version the
// changes it causes are credited to that version.
const UpgradeWindow = 24 * time.Hour

// After UpgradeWindow a version's new findings are ordinary ones that only
// refer to it: as possibly related until UpgradePossibleWindow, then as context
// until UpgradeContextWindow.
const (
	UpgradePossibleWindow = 48 * time.Hour
	UpgradeContextWindow  = 96 * time.Hour
)

// ReleaseRelation is how a finding relates to the version it names. Empty for
// the version's own change, found inside UpgradeWindow.
type ReleaseRelation string

const (
	ReleasePossiblyRelated ReleaseRelation = "possible"
	ReleaseContext         ReleaseRelation = "context"
)

// ReleaseRelationAt is the relation of a finding first seen age after its
// version; ok is false once the version is too old to refer to.
func ReleaseRelationAt(age time.Duration) (relation ReleaseRelation, ok bool) {
	switch {
	case age < UpgradeWindow:
		return "", true
	case age < UpgradePossibleWindow:
		return ReleasePossiblyRelated, true
	case age < UpgradeContextWindow:
		return ReleaseContext, true
	default:
		return "", false
	}
}

// UpgradeFindingOpenFor is how long an upgrade finding stays open after its
// window ends, unless it holds findings for review.
const UpgradeFindingOpenFor = 7 * 24 * time.Hour

// SourceVersion is a container.image.tag a source has run.
type SourceVersion struct {
	SourceID  int64
	Tag       string
	FirstSeen time.Time
	LastSeen  time.Time
}

// Upgrade is a version a source moved to, with the findings it caused.
type Upgrade struct {
	SourceVersion
	Namespace     string
	Service       string
	ContainerName string
	// Empty for the oldest kept version.
	PreviousTag  string
	Changes      int
	MaxScore     int
	LastChangeAt time.Time
	// How many of the changes are held for review and still undecided.
	Held int
	// How many changes still need a decision: open, and held or alerted.
	Pending        int
	ReviewDecision UpgradeReviewDecision
	ReviewedAt     time.Time
}

// UpgradeReviewDecision is empty while the upgrade is undecided.
type UpgradeReviewDecision string

const (
	UpgradeAccepted UpgradeReviewDecision = "accepted"
	UpgradeRejected UpgradeReviewDecision = "rejected"
)

type ServiceVersion struct {
	SourceVersion
	// Tells apart the versions of a service that runs in several containers.
	ContainerName string
}

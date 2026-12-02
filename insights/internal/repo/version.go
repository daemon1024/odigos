package repo

import "time"

// MaxVersionsPerSource is how many of a source's newest versions are kept.
const MaxVersionsPerSource = 3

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
	PreviousTag    string
	Changes        int
	MaxScore       int
	LastChangeAt   time.Time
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

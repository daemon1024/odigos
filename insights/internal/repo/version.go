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

type ServiceVersion struct {
	SourceVersion
	// Tells apart the versions of a service that runs in several containers.
	ContainerName string
}

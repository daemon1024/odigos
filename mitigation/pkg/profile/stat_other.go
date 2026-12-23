//go:build !linux

package profile

import "io/fs"

// changeTime is not read off Linux: the agent runs on Linux, and tests
// elsewhere do without it.
func changeTime(fs.FileInfo) int64 { return 0 }

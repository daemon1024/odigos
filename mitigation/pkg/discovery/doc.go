// Package discovery finds the processes a node's agent must protect (K2).
//
// It tracks every process whose executable matches a Mitigation's
// classifiers, and reports when one starts matching and when it stops.
// Process events come from runtime-detector; they are hints only. The truth
// is always read from /proc, so a duplicate or out-of-order event changes
// nothing, and a periodic scan of /proc catches what the events missed: a
// lost perf sample, an execveat (runtime-detector only hooks execve), or a
// gap while the agent was down.
//
// A process image is one process running one executable. It is identified
// by the PID, the start time (which tells a reused PID apart) and the
// executable's device and inode (which tell an exec into another binary
// apart). When any of the three changes, the old image is Gone and the new
// one, if it matches, is Matched.
//
// binaryPath is compared with the executable's path as the process sees it:
// /proc/<pid>/exe with the process's root, /proc/<pid>/root, taken off. For
// a container that is the path inside the container; for a chrooted process
// it is the path inside the chroot.
package discovery

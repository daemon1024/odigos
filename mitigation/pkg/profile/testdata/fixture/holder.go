package main

// holder is a struct reached through a pointer, so a rule can write one of
// its fields in memory (the agent's WASP tests).
type holder struct {
	name string
	n    int64
}

// touch reads a field behind a pointer.
//
//go:noinline
func touch(h *holder) int64 { return h.n }

var keep = touch(&holder{n: 1})

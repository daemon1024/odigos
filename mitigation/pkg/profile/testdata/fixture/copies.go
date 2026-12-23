package main

import "errors"

// What a rule names but no single symbol holds, and names deep in memory (the
// tests of Request).

var errRefused = errors.New("refused")

//go:noinline
func limit[T any](xs []T, max int) int { return min(len(xs), max) }

//go:noinline
func handler(base int) func(int) int {
	return func(n int) int { // the closure TestDescribeRequest names by its line, 15
		return base + n + limit([]int{n}, 1) + limit([]string{"a"}, 1)
	}
}

type outer struct{ a *middle }
type middle struct{ b *inner }
type inner struct{ c *last }
type last struct{ v int64 }

//go:noinline
func deep(o *outer) error {
	if o.a.b.c.v == int64(handler(1)(1)) {
		return errRefused
	}
	return nil
}

var keepDeep = deep(&outer{&middle{&inner{&last{1}}}})

// smallFrame has a frame and no stack check: on arm64 WASP loses what a rule sets
// or skips at its entry.
//
//go:noinline
func smallFrame(n int) int {
	var a [4]int
	a[n&3] = n
	return a[(n+1)&3]
}

var keepSmallFrame = smallFrame(1)

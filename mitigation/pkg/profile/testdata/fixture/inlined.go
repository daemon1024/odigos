package main

import "os"

// Functions Go copies into their callers (the tests of Unseen).

// partly has code of its own, for the call through a variable.
func partly(n int) int { return len(os.Args) % (n | 1) }

var viaVar = partly

// folded is inlined too, but leaves no instruction in its caller.
func folded(n int) int { return n + 2 }

var foldedVar = folded

// everywhere is only ever called directly.
func everywhere(n int) int { return cap(os.Args) / (n | 1) }

// pick is inlined, for ints into the pick[int] that pickInt points to.
func pick[T any](xs []T) T { return xs[len(xs)/2] }

var pickInt = pick[int]

// counter is inlined, so callsInlined has a copy of its closure.
func counter(base int) func(int) int {
	return func(n int) int { return base + n } // the closure TestUnseen names by its line, 27
}

var counterVar = counter

type value struct{ n int }

func (v value) get() int { return v.n + 7 }

type getter interface{ get() int }

//go:noinline
func throughInterface(g getter) int { return g.get() }

//go:noinline
func callsInlined(n int) int {
	s := pick(os.Args)
	return partly(n) + folded(1) + everywhere(n) + len(s) + apply(counter(n))
}

//go:noinline
func apply(f func(int) int) int { return f(1) }

var keepInlined = viaVar(1) + foldedVar(1) + pickInt([]int{1}) + apply(counterVar(1)) + throughInterface(&value{1}) + callsInlined(len(os.Args))

// separate is the target of make separate: functions that two Mitigations with
// the same rule ids change, some of them on the same call. For each line on
// standard input it calls every function 100 times and prints
//
//	call FUNC N RESULT       N calls returned RESULT
//
// for each distinct result, then "done".
package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

var errRefused = errors.New("refused")

var sink int

// note keeps its callers from being leaves, so they start with Go's stack
// check, which WASP needs.
//
//go:noinline
func note(n int) { sink += n }

// First is changed by one Mitigation only, and Second by the other.
//
//go:noinline
func First(n int) int { note(n); return n }

//go:noinline
func Second(n int) int { note(n); return n }

// Both has a different parameter set by each Mitigation.
//
//go:noinline
func Both(a, b int) string { note(a + b); return fmt.Sprintf("%d,%d", a, b) }

// Same has the same parameter set by each, to another value.
//
//go:noinline
func Same(a int) int { note(a); return a }

// Meet is skipped by one and has its parameters set by the other.
//
//go:noinline
func Meet(a, b int) error { note(a + b); return nil }

// Twice is skipped by both, with an error and with nil.
//
//go:noinline
func Twice(a int) error { note(a); return nil }

// Const is skipped by both, with different numbers.
//
//go:noinline
func Const(a int) int { note(a); return a }

type holder struct{ a, b int }

// Fields has a different field in memory set by each.
//
//go:noinline
func Fields(h *holder) string { note(1); return fmt.Sprintf("%d,%d", h.a, h.b) }

func errText(err error) (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = fmt.Sprintf("BROKEN: %v", r)
		}
	}()
	switch err {
	case nil:
		return "nil"
	case errRefused:
		return "refused(same)"
	}
	return fmt.Sprintf("%q", err.Error())
}

func main() {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		got := map[string]int{}
		var order []string
		count := func(fn string, result any) {
			k := fmt.Sprintf("%s\t%v", fn, result)
			if got[k] == 0 {
				order = append(order, k)
			}
			got[k]++
		}
		for range 100 {
			count("First", First(666))
			count("Second", Second(666))
			count("Both", Both(666, 666))
			count("Same", Same(666))
			count("Meet", errText(Meet(666, 1)))
			count("Twice", errText(Twice(666)))
			count("Const", Const(666))
			count("Fields", Fields(&holder{a: 666, b: 666}))
		}
		slices.Sort(order)
		for _, k := range order {
			fn, result, _ := strings.Cut(k, "\t")
			fmt.Printf("call %s %d %s\n", fn, got[k], result)
		}
		fmt.Println("done")
	}
}

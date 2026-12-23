// fixture is a small Go program the profile tests build for each
// architecture, as a binary a Mitigation could target.
package main

import "os"

// target is the function the tests look up.
//
//go:noinline
func target(n int) int { return n*2 + 1 }

func main() { os.Exit(target(len(os.Args)) - 3) }

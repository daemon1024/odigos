//go:build linux

// testproc stands in for a process in the discovery test (K2). Copies of it
// at different paths play the binary a Mitigation targets and one it does not.
//
//	testproc sleep                                run until killed
//	testproc exec DELAY PATH [ARGS...]             wait, then execve PATH
//	testproc execveat DELAY PATH [ARGS...]         wait, then execveat PATH
//	testproc execveat-thread DELAY PATH [ARGS...]  the same, from a thread other than the main one
//
// runtime-detector hooks execve only, so an execveat reaches the agent
// through its periodic scan of /proc alone.
//
// Which thread execs matters. Go runs a goroutine on any thread, so main is
// pinned to the main thread here, and execveat-thread uses another one on
// purpose. When a thread other than the main one execs, the kernel ends the
// main thread first, and runtime-detector reports that as the whole process
// exiting, although the process lives on in the new executable.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Keep the main goroutine on the process's main thread, so that "exec" and
// "execveat" exec from it.
func init() { runtime.LockOSThread() }

func main() {
	if len(os.Args) < 2 {
		fail("usage: testproc sleep | exec|execveat|execveat-thread DELAY PATH [ARGS...]")
	}
	switch mode := os.Args[1]; mode {
	case "sleep":
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
		<-stop
	case "exec", "execveat", "execveat-thread":
		if len(os.Args) < 4 {
			fail("usage: testproc %s DELAY PATH [ARGS...]", mode)
		}
		delay, err := time.ParseDuration(os.Args[2])
		if err != nil {
			fail("bad delay: %v", err)
		}
		time.Sleep(delay)
		path, argv := os.Args[3], os.Args[3:]
		switch mode {
		case "exec":
			err = syscall.Exec(path, argv, os.Environ())
		case "execveat":
			err = execveat(path, argv, os.Environ())
		case "execveat-thread":
			// The main thread belongs to main, so this goroutine, locked to a
			// thread of its own, cannot be on it.
			done := make(chan error)
			go func() {
				runtime.LockOSThread()
				done <- execveat(path, argv, os.Environ())
			}()
			err = <-done
		}
		fail("%s %s: %v", mode, path, err)
	default:
		fail("unknown mode %q", mode)
	}
}

// execveat runs path with execveat(2). path is absolute, so the directory
// descriptor is not used. Not inlined: the profile check (K3) looks it up.
//
//go:noinline
func execveat(path string, argv, envv []string) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	a, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return err
	}
	e, err := syscall.SlicePtrFromStrings(envv)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(unix.SYS_EXECVEAT, 0, uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&e[0])), 0, 0)
	return errno
}

//go:noinline
func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "testproc: "+format+"\n", args...)
	os.Exit(1)
}

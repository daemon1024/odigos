package discovery

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// FileID identifies a file on the node: its device and inode.
type FileID struct {
	Dev uint64
	Ino uint64
}

// Image is one process running one executable.
type Image struct {
	// PID in the PID namespace of the /proc the agent reads.
	PID int
	// StartTime is when the process started, in clock ticks since boot
	// (field 22 of /proc/<pid>/stat). An exec keeps it; a new process that
	// reuses the PID does not.
	StartTime uint64
	// ExePath is the executable's path as the process sees it.
	ExePath string
	// ExeDeleted is true when the executable was deleted or replaced on disk
	// after the process started. The process still runs the old file.
	ExeDeleted bool
	// Exe is the executable the process runs.
	Exe FileID
}

// ErrGone means the PID runs no program: the process exited, is a zombie,
// or is a kernel thread.
var ErrGone = errors.New("process is gone")

// ReadImage reads what pid runs now from the proc filesystem mounted at
// procRoot. It returns ErrGone when the PID runs no program.
func ReadImage(procRoot string, pid int) (Image, error) {
	return procFS{root: procRoot}.image(pid)
}

// procFS reads processes from a proc filesystem mounted at root.
type procFS struct{ root string }

func (p procFS) path(pid int, name string) string {
	return filepath.Join(p.root, strconv.Itoa(pid), name)
}

// pids lists the processes in the proc filesystem, in ascending order.
func (p procFS) pids() ([]int, error) {
	entries, err := os.ReadDir(p.root)
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	return pids, nil
}

// image reads what pid runs now. It reads the start time before and after
// the other files, so that a PID reused in between is never mixed with the
// process that had it before.
func (p procFS) image(pid int) (Image, error) {
	for range 3 {
		start, err := p.startTime(pid)
		if err != nil {
			return Image{}, err
		}
		img, err := p.readImage(pid)
		if err != nil {
			return Image{}, err
		}
		again, err := p.startTime(pid)
		if err != nil {
			return Image{}, err
		}
		if again == start {
			img.PID, img.StartTime = pid, start
			return img, nil
		}
	}
	return Image{}, fmt.Errorf("pid %d: start time keeps changing", pid)
}

func (p procFS) startTime(pid int) (uint64, error) {
	data, err := os.ReadFile(p.path(pid, "stat"))
	if err != nil {
		return 0, notRunning(err)
	}
	return parseStat(data)
}

// parseStat returns the start time from the contents of /proc/<pid>/stat,
// or ErrGone for a zombie. The command name, field 2, may hold spaces and
// parentheses, so fields are counted from the last ')'.
func parseStat(data []byte) (uint64, error) {
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, fmt.Errorf("malformed stat: %q", s)
	}
	fields := strings.Fields(s[i+1:])
	// fields[0] is field 3, the state; the start time is field 22.
	if len(fields) < 20 {
		return 0, fmt.Errorf("malformed stat: %d fields after the command", len(fields))
	}
	switch fields[0] {
	case "Z", "X", "x":
		return 0, ErrGone
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("malformed stat start time: %w", err)
	}
	return start, nil
}

const deletedSuffix = " (deleted)"

func (p procFS) readImage(pid int) (Image, error) {
	exe, err := os.Readlink(p.path(pid, "exe"))
	if err != nil {
		return Image{}, notRunning(err)
	}
	var img Image
	if strings.HasSuffix(exe, deletedSuffix) {
		exe, img.ExeDeleted = strings.TrimSuffix(exe, deletedSuffix), true
	}
	// The kernel prints exe relative to the reader's root where it can. A
	// container's executable comes out as its path inside the container
	// already, and its root as "/". A chrooted process's executable comes
	// out with the chroot in front: take it off.
	root, err := os.Readlink(p.path(pid, "root"))
	switch {
	case err == nil:
		if root != "/" && strings.HasPrefix(exe, root+"/") {
			exe = exe[len(root):]
		}
	case errors.Is(notRunning(err), ErrGone):
		return Image{}, ErrGone
	}
	img.ExePath = exe

	fi, err := os.Stat(p.path(pid, "exe"))
	if err != nil {
		return Image{}, notRunning(err)
	}
	img.Exe = fileID(fi)
	return img, nil
}

func notRunning(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return ErrGone
	}
	return err
}

func fileID(fi fs.FileInfo) FileID {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FileID{}
	}
	return FileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
}

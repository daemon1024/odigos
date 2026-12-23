package profile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
	"github.com/odigos-io/odigos/mitigation/pkg/discovery"
)

var (
	// ErrProcessChanged means the process is no longer the image that was
	// matched: it exited, exec'd, or its PID now belongs to another process.
	ErrProcessChanged = errors.New("process changed")
	// ErrBinaryChanged means the process runs an executable with another
	// digest than the one a build was made for: the build is stale for it.
	ErrBinaryChanged = errors.New("binary changed")
)

// Profiler reads the executables of processes, each file once.
type Profiler struct {
	procRoot string

	mu    sync.Mutex
	byKey map[fileKey]*Binary
	reads int
}

// fileKey identifies a file's contents without reading them. A running
// executable cannot be written in place (the kernel refuses with ETXTBSY);
// any other change moves the size, the modification time or the change
// time, and the change time cannot be set back.
type fileKey struct {
	dev, ino     uint64
	size         int64
	mtime, ctime int64
}

func keyOf(fi fs.FileInfo) fileKey {
	k := fileKey{size: fi.Size(), mtime: fi.ModTime().UnixNano(), ctime: changeTime(fi)}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		k.dev, k.ino = uint64(st.Dev), uint64(st.Ino)
	}
	return k
}

// NewProfiler reads processes from the proc filesystem at procRoot.
func NewProfiler(procRoot string) *Profiler {
	if procRoot == "" {
		procRoot = "/proc"
	}
	return &Profiler{procRoot: procRoot, byKey: map[fileKey]*Binary{}}
}

// Reads is how many executables the profiler has read in full.
func (p *Profiler) Reads() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

// Profile returns the facts about the executable img runs, reading it
// through /proc/<pid>/exe the first time. That link opens the very file the
// process runs, even when it was deleted or replaced on disk since.
func (p *Profiler) Profile(img discovery.Image) (*Binary, error) {
	f, err := os.Open(filepath.Join(p.procRoot, strconv.Itoa(img.PID), "exe"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return nil, fmt.Errorf("%w: pid %d exited", ErrProcessChanged, img.PID)
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	key := keyOf(fi)
	if (discovery.FileID{Dev: key.dev, Ino: key.ino}) != img.Exe {
		return nil, fmt.Errorf("%w: pid %d runs another executable now", ErrProcessChanged, img.PID)
	}

	p.mu.Lock()
	b, ok := p.byKey[key]
	p.mu.Unlock()
	if ok {
		return b, nil
	}
	b, err = Read(f)
	if err != nil {
		return nil, fmt.Errorf("pid %d: %w", img.PID, err)
	}
	b.key = key
	p.mu.Lock()
	p.byKey[key] = b
	p.reads++
	p.mu.Unlock()
	return b, nil
}

// Verify checks, just before attaching, that pid still is the image img and
// still runs an executable with the digest a build was made for. It returns
// ErrProcessChanged or ErrBinaryChanged when it does not: a binary replaced
// on disk gives new processes another digest, and the old build is stale
// for them.
func (p *Profiler) Verify(img discovery.Image, want v1alpha1.Digest) error {
	now, err := discovery.ReadImage(p.procRoot, img.PID)
	switch {
	case errors.Is(err, discovery.ErrGone):
		return fmt.Errorf("%w: pid %d exited", ErrProcessChanged, img.PID)
	case err != nil:
		return err
	case now.StartTime != img.StartTime:
		return fmt.Errorf("%w: pid %d belongs to another process now", ErrProcessChanged, img.PID)
	case now.Exe != img.Exe:
		return fmt.Errorf("%w: pid %d runs another executable now", ErrProcessChanged, img.PID)
	}
	b, err := p.Profile(now)
	if err != nil {
		return err
	}
	if b.Digest != want {
		return fmt.Errorf("%w: pid %d runs %s, the build is for %s", ErrBinaryChanged, img.PID, b.Digest, want)
	}
	return nil
}

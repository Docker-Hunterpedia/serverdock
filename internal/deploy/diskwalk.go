package deploy

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Disk use walks and statfs (plan 0019 D8). The walks sum ALLOCATED blocks (st_blocks x
// 512, what du reports), never follow a link, never leave the root's file system, and
// are bounded by an entry count and a deadline. They read paths fixed in code.

const (
	// walkMaxEntries bounds one walk.
	walkMaxEntries = 200000
	// walkMaxTime bounds one walk.
	walkMaxTime = 10 * time.Second
	// walkCheckEvery is how many entries pass between clock reads.
	walkCheckEvery = 256
)

// WalkResult is what a walk found.
type WalkResult struct {
	Bytes      int64 // allocated bytes counted; "at least" when Capped
	Sub        int64 // of which under the named top-level entry
	Capped     bool  // a cap (entries or time) stopped the walk: Bytes is a lower bound
	TimedOut   bool  // the time cap was the one: the answer is not a stable one
	SkippedDev int   // entries on another file system, not counted
}

// walkEntry is one lstat result.
type walkEntry struct {
	mode   fs.FileMode
	dev    uint64
	blocks int64 // st_blocks (512-byte units)
}

// walker walks with injected file system calls, so a test can fake st_dev (a real mount
// needs root).
type walker struct {
	lstat func(path string) (walkEntry, error)
	// readDir lists at most limit names of a directory.
	readDir func(path string, limit int) ([]string, error)
	now     func() time.Time
}

type walkDir struct{ path, top string }

// walk sums the allocated bytes under root. An unreadable root or directory (EACCES) or a
// missing root is an error: the caller says "not readable", never 0. An entry that
// vanishes during the walk is skipped. sub names a top-level entry to tally separately.
func (w walker) walk(root string, maxEntries int, deadline time.Time, sub string) (WalkResult, error) {
	var res WalkResult
	re, err := w.lstat(root)
	if err != nil {
		return res, err
	}
	res.Bytes = re.blocks * 512
	if !re.mode.IsDir() {
		return res, nil
	}
	stack := []walkDir{{path: root}}
	entries := 0
	for len(stack) > 0 {
		d := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		names, err := w.readDir(d.path, maxEntries-entries+1)
		if err != nil {
			return res, err
		}
		for _, name := range names {
			entries++
			if entries > maxEntries {
				res.Capped = true
				return res, nil
			}
			if entries%walkCheckEvery == 0 && w.now().After(deadline) {
				res.Capped, res.TimedOut = true, true
				return res, nil
			}
			p := filepath.Join(d.path, name)
			e, err := w.lstat(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue // gone since the listing
			}
			if err != nil {
				return res, err
			}
			if e.dev != re.dev {
				res.SkippedDev++ // another file system (a mount): not this disk's data
				continue
			}
			top := d.top
			if d.path == root {
				top = name
			}
			b := e.blocks * 512
			res.Bytes += b
			if sub != "" && top == sub {
				res.Sub += b
			}
			if e.mode.IsDir() {
				stack = append(stack, walkDir{path: p, top: top})
			}
		}
	}
	return res, nil
}

// osWalker is the walker over the real file system.
func osWalker() walker {
	return walker{
		lstat: func(p string) (walkEntry, error) {
			fi, err := os.Lstat(p)
			if err != nil {
				return walkEntry{}, err
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok {
				return walkEntry{}, errors.New("no file system details")
			}
			return walkEntry{mode: fi.Mode(), dev: uint64(st.Dev), blocks: int64(st.Blocks)}, nil //nolint:unconvert,gosec // field types differ per OS
		},
		readDir: func(p string, limit int) ([]string, error) {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			names, err := f.Readdirnames(limit)
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			return names, nil
		},
		now: time.Now,
	}
}

// FsInfo is a statfs, in the units the kernel reports.
type FsInfo struct {
	Frsize, Blocks, Bfree, Bavail uint64
	Fsid                          [2]int32
}

// DiskProbe reads the file system. OSDiskProbe is the real one.
type DiskProbe interface {
	Statfs(path string) (FsInfo, error)
	// Walk sums the allocated bytes under root (the root is resolved first), see walker.walk.
	Walk(root string, maxEntries int, deadline time.Time, sub string) (WalkResult, error)
}

// OSDiskProbe is DiskProbe over the real file system.
type OSDiskProbe struct{}

// Statfs implements DiskProbe.
func (OSDiskProbe) Statfs(path string) (FsInfo, error) { return statfsInfo(path) }

// Walk implements DiskProbe.
func (OSDiskProbe) Walk(root string, maxEntries int, deadline time.Time, sub string) (WalkResult, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return WalkResult{}, err
	}
	return osWalker().walk(real, maxEntries, deadline, sub)
}

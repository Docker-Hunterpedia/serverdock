package agentupgrade

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"
)

// Hooks are test seams. Step is called after each of the swap's steps with its number (1 to 5);
// a non-nil error stops the swap there, as a kill would (the rollback's steps are 11 and 12).
type Hooks struct {
	Step func(n int) error
	Now  func() time.Time
	// Link makes the hard link of .prev; a test makes it fail to take the copy path.
	Link func(oldname, newname string) error
	// SyncDir fsyncs a directory; a test makes it fail.
	SyncDir func(dir string) error
}

func (h Hooks) syncDir(dir string) error {
	if h.SyncDir != nil {
		return h.SyncDir(dir)
	}
	return syncDir(dir)
}

func (h Hooks) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h Hooks) step(n int) error {
	if h.Step != nil {
		return h.Step(n)
	}
	return nil
}

// Swap installs the program at l.New() as the current one (ADR 0018, plan 0032 D5). Order:
//  1. the new program is written (the caller did) and fsynced;
//  2. upgrade.json is written, atomically, before anything is swapped;
//  3. .prev is made with link() of the running program (copy and fsync when link fails), never a rename;
//  4. proxy-state.json is copied to proxy-state.prev.json (fsync);
//  5. .new is renamed onto the program and the directory is fsynced.
//
// A kill between any two steps leaves a program that starts and a file that is consistent.
func Swap(l Layout, from, to, floor string, h Hooks) error {
	if err := l.Check(); err != nil {
		return err
	}
	if err := syncFile(l.New()); err != nil {
		return fmt.Errorf("the new program is not there: %w", err)
	}
	if err := h.step(1); err != nil {
		return err
	}
	now := h.now()
	if err := WriteState(l, State{From: from, To: to, Floor: floor, Phase: PhaseTrial, StartedAt: stamp(now), At: stamp(now)}); err != nil {
		return abortSwap(l, from, to, floor, h, fmt.Errorf("writing upgrade.json: %w", err))
	}
	if err := h.step(2); err != nil {
		return err
	}
	// From here to the rename a real error (not a kill) undoes what was done: the old program keeps
	// running, and a stale trial would otherwise refuse every later upgrade.
	if err := makePrev(l, h); err != nil {
		return abortSwap(l, from, to, floor, h, fmt.Errorf("keeping the old program: %w", err))
	}
	if err := h.step(3); err != nil {
		return err
	}
	if err := copyProxyState(l); err != nil {
		return abortSwap(l, from, to, floor, h, fmt.Errorf("keeping the proxy state: %w", err))
	}
	if err := h.step(4); err != nil {
		return err
	}
	if err := os.Rename(l.New(), l.Binary); err != nil {
		return abortSwap(l, from, to, floor, h, fmt.Errorf("putting the new program in place: %w", err))
	}
	if err := h.syncDir(parent(l.Binary)); err != nil {
		// The new program IS the program now: reporting a failure would tell the operator "the old
		// program is unchanged" and no restart would follow. The rename is done; say so and go on.
		slog.Warn("upgrade: the directory could not be synced after the swap; continuing with the restart", "err", err)
	}
	return h.step(5)
}

func parent(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			if i == 0 {
				return "/"
			}
			return p[:i]
		}
	}
	return "."
}

func makePrev(l Layout, h Hooks) error {
	if err := os.Remove(l.Prev()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	link := h.Link
	if link == nil {
		link = os.Link
	}
	if err := link(l.Binary, l.Prev()); err == nil {
		return syncDir(parent(l.Prev()))
	}
	// A file system without hard links: a copy, then a rename of the copy.
	tmp := l.Prev() + ".tmp"
	_ = os.Remove(tmp)
	if err := copyFile(l.Binary, tmp, 0o755); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, l.Prev()); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(parent(l.Prev()))
}

func copyProxyState(l Layout) error {
	src, dst := l.Data+"/"+ProxyStateFile, l.Data+"/"+ProxyStatePrev
	if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(dst) // a stale copy would bring back a file the old program never wrote
		return nil
	}
	tmp := dst + ".tmp"
	_ = os.Remove(tmp)
	if err := copyFile(src, tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(l.Data)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

package hostfw

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// Sys is the server as root sees it. A test gives a directory, a fake Run and its own user.
type Sys struct {
	// Root is put in front of every path ("" on a real server).
	Root string
	// Run runs a program with fixed arguments, never a shell. An error: it could not run
	// or ended with another status than 0; the output is returned all the same.
	Run func(ctx context.Context, argv ...string) ([]byte, error)
	// Has says a program is installed.
	Has func(name string) bool
	// RootUID and GID own the state files (root and the service's group).
	RootUID, GID int
}

// P is a path of the server.
func (s *Sys) P(abs string) string { return filepath.Join(s.Root, abs) }

func (s *Sys) has(name string) bool { return s.Has != nil && s.Has(name) }

// read reads a file of at most maxFile bytes of /proc or /sys, or one root wrote.
func (s *Sys) read(abs string, limit int64) ([]byte, error) {
	f, err := os.Open(s.P(abs))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

// rootOwned says the file at abs (links are followed) is a regular file of root's that
// nobody else can write. For /proc/<pid>/exe that is the running program itself, also when
// its file was replaced by an update.
func (s *Sys) rootOwned(abs string) bool {
	st, err := os.Stat(s.P(abs))
	if err != nil || !st.Mode().IsRegular() || st.Mode()&fs.FileMode(0o022) != 0 {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == s.RootUID
}

func readNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out, nil
}

func itoa(n int) string { return strconv.Itoa(n) }

// Stat says whether there is a file at abs.
func (s *Sys) Stat(abs string) (bool, error) {
	_, err := os.Lstat(s.P(abs))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

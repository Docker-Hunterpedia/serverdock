// Package hostbase is what the root helper of a connected server needs of internal/checks
// (plan 0062): text of other programs, the file system, the rule for a folder and a few
// names. It is its own package so that serverdock-host does not link the checks.
package hostbase

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// ErrTooLarge is returned by FS.ReadFile when a file is bigger than the limit.
var ErrTooLarge = errors.New("file is larger than its limit")

// FileInfo is what a check needs to know about a file.
type FileInfo struct {
	Mode fs.FileMode // type and permission bits, as os.FileMode
	UID  uint32
	GID  uint32
	Dev  uint64 // st_dev
	Size int64
	Ino  uint64 // st_ino
	// ModTimeNS is the modification time in nanoseconds since the epoch.
	ModTimeNS int64
	// CtimeNS is the inode change time in nanoseconds (st_ctim): a package that replaces a file moves it.
	CtimeNS int64
}

// IsDir reports whether the entry is a directory (not a link to one).
func (f FileInfo) IsDir() bool { return f.Mode.IsDir() }

// IsRegular reports whether the entry is a regular file (not a link).
func (f FileInfo) IsRegular() bool { return f.Mode.IsRegular() }

// FS is the file system as the checks see it.
type FS interface {
	// ReadFile reads a regular file of at most limit bytes (links are followed, as the
	// system's own files such as /etc/os-release are links). A larger file is ErrTooLarge.
	ReadFile(name string, limit int) ([]byte, error)
	// ReadFileNoFollow is ReadFile for a path the service user can write (inside DATA):
	// a link in the last position is refused.
	ReadFileNoFollow(name string, limit int) ([]byte, error)
	// ReadTailNoFollow returns the last max bytes of a regular file (a link in the last
	// position is refused); a shorter file is returned whole.
	ReadTailNoFollow(name string, max int) ([]byte, error)
	// HashFile returns the lower-case hex SHA-256 of a regular file (a link is refused),
	// reading at most limit bytes; a larger file is ErrTooLarge.
	HashFile(name string, limit int64) (string, error)
	// Lstat does not follow a link in the last position.
	Lstat(name string) (FileInfo, error)
	// ReadDir returns the entry names, sorted, at most 100,000.
	ReadDir(name string) ([]string, error)
	Readlink(name string) (string, error)
	EvalSymlinks(name string) (string, error)
	// FreeSpace is the space an unprivileged writer may use (statfs f_bavail times
	// f_bsize) and the file system's st_dev.
	FreeSpace(name string) (free uint64, dev uint64, err error)
	// DiskSize is the size of the file system holding name (statfs f_blocks times
	// f_bsize) and the space an unprivileged writer may use (as FreeSpace).
	DiskSize(name string) (total uint64, free uint64, err error)
}

const maxDirEntries = 100000

// OSFS is the real file system, optionally under a root directory (tests use a
// temporary directory; production uses "").
type OSFS struct{ Root string }

func (o OSFS) path(name string) string {
	if o.Root == "" {
		return name
	}
	return filepath.Join(o.Root, name)
}

func (o OSFS) read(name string, limit int, follow bool) ([]byte, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if !follow {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(o.path(name), flags, 0)
	if err != nil {
		return nil, unwrapPathError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, ErrTooLarge
	}
	return b, nil
}

func unwrapPathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// ReadFile implements FS.
func (o OSFS) ReadFile(name string, limit int) ([]byte, error) { return o.read(name, limit, true) }

// ReadFileNoFollow implements FS.
func (o OSFS) ReadFileNoFollow(name string, limit int) ([]byte, error) {
	return o.read(name, limit, false)
}

// ReadTailNoFollow implements FS.
func (o OSFS) ReadTailNoFollow(name string, max int) ([]byte, error) {
	f, err := os.OpenFile(o.path(name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, unwrapPathError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if max < 0 {
		max = 0
	}
	if st.Size() > int64(max) {
		if _, err := f.Seek(st.Size()-int64(max), io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, int64(max)))
}

// HashFile implements FS.
func (o OSFS) HashFile(name string, limit int64) (string, error) {
	f, err := os.OpenFile(o.path(name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", unwrapPathError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", ErrTooLarge
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Lstat implements FS.
func (o OSFS) Lstat(name string) (FileInfo, error) {
	st, err := os.Lstat(o.path(name))
	if err != nil {
		return FileInfo{}, unwrapPathError(err)
	}
	fi := FileInfo{Mode: st.Mode(), Size: st.Size(), ModTimeNS: st.ModTime().UnixNano()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		fi.UID, fi.GID, fi.Dev = sys.Uid, sys.Gid, uint64(sys.Dev) //nolint:unconvert // field types differ per OS
		fi.CtimeNS = ctimeNS(sys)
		fi.Ino = uint64(sys.Ino) //nolint:unconvert // field types differ per OS
	}
	return fi, nil
}

// ReadDir implements FS.
func (o OSFS) ReadDir(name string) ([]string, error) {
	ents, err := os.ReadDir(o.path(name))
	if err != nil {
		return nil, unwrapPathError(err)
	}
	if len(ents) > maxDirEntries {
		ents = ents[:maxDirEntries]
	}
	out := make([]string, len(ents))
	for i, e := range ents {
		out[i] = e.Name()
	}
	return out, nil
}

// ReadDirPrefix reads a directory in chunks of 64 entries and keeps only the names that
// start with prefix, so a big directory is never held whole (at most maxDirEntries are looked at).
func (o OSFS) ReadDirPrefix(name, prefix string) ([]string, error) {
	f, err := os.Open(o.path(name))
	if err != nil {
		return nil, unwrapPathError(err)
	}
	defer f.Close()
	var out []string
	for seen := 0; seen < maxDirEntries; {
		ents, err := f.ReadDir(64)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), prefix) {
				out = append(out, e.Name())
			}
		}
		seen += len(ents)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, unwrapPathError(err)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Readlink implements FS.
func (o OSFS) Readlink(name string) (string, error) {
	s, err := os.Readlink(o.path(name))
	return s, unwrapPathError(err)
}

// EvalSymlinks implements FS.
func (o OSFS) EvalSymlinks(name string) (string, error) {
	s, err := filepath.EvalSymlinks(o.path(name))
	if err != nil {
		return "", unwrapPathError(err)
	}
	if o.Root != "" {
		root, rerr := filepath.EvalSymlinks(o.Root)
		if rerr != nil {
			return "", rerr
		}
		s = "/" + strings.TrimPrefix(strings.TrimPrefix(s, root), "/")
	}
	return s, nil
}

// FreeSpace implements FS.
func (o OSFS) FreeSpace(name string) (uint64, uint64, error) {
	p := o.path(name)
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(p, &sfs); err != nil {
		return 0, 0, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return 0, 0, unwrapPathError(err)
	}
	var dev uint64
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		dev = uint64(sys.Dev) //nolint:unconvert // field types differ per OS
	}
	return uint64(sfs.Bavail) * uint64(sfs.Bsize), dev, nil //nolint:unconvert // field types differ per OS
}

// DiskSize implements FS.
func (o OSFS) DiskSize(name string) (uint64, uint64, error) {
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(o.path(name), &sfs); err != nil {
		return 0, 0, err
	}
	// The block counts are in units of the fragment size (f_frsize), not f_bsize: on a file
	// system where they differ, f_bsize would misread the size (plan 0019 R7d, so the Overview and
	// Housekeeping agree).
	bs := fragmentSize(&sfs)
	return uint64(sfs.Blocks) * bs, uint64(sfs.Bavail) * bs, nil //nolint:unconvert,gosec // field types differ per OS
}

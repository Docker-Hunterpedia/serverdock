package targets

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// A folder on this server. The folder holds a marker with the target's random id: without
// it every operation answers "could not tell", so a disk that is not mounted is never
// written to (the backup would fill the system disk), and no copy on it counts as gone.

const (
	markerName = ".serverdock-target"
	// spaceEvery is how often a running upload looks at the free space again.
	spaceEvery = 64 << 20
	// maxStuck is how many reads that were given up on may still hang: a hung disk must
	// not collect goroutines without end.
	maxStuck = 4
)

// stuck counts them.
var stuck atomic.Int32

var errHung = errors.New("the disk of the backup folder does not answer")

// bounded waits for fn up to limit or until ctx ends. A read of a hung disk cannot be
// interrupted: it is left behind, and drop releases what it returns after all.
func bounded[T any](ctx context.Context, limit time.Duration, fn func() (T, error), drop func(T)) (T, error) {
	var zero T
	if stuck.Load() >= maxStuck {
		return zero, errHung
	}
	type result struct {
		v   T
		err error
	}
	done, gaveUp := make(chan result), make(chan struct{})
	go func() {
		v, err := fn()
		select {
		case done <- result{v, err}:
		case <-gaveUp:
			stuck.Add(-1)
			if err == nil && drop != nil {
				drop(v)
			}
		}
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	err := errHung
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		err = ctx.Err()
	case <-t.C:
	}
	stuck.Add(1)
	close(gaveUp)
	return zero, err
}

// localReader reads a copy with the bound, into a buffer of its own: a read that is left
// behind must not write into the caller's.
type localReader struct {
	l    *Local
	ctx  context.Context
	f    *os.File
	buf  []byte
	dead error
}

func (r *localReader) Read(p []byte) (int, error) {
	if r.dead != nil {
		return 0, r.dead
	}
	if r.buf == nil {
		r.buf = make([]byte, 128<<10)
	}
	buf := r.buf[:min(len(p), len(r.buf))]
	type got struct {
		n   int
		err error
	}
	g, err := bounded(r.ctx, r.l.stall, func() (got, error) {
		n, err := r.l.read(r.f, buf)
		return got{n, err}, nil
	}, nil)
	if err != nil {
		r.dead, r.buf = err, nil
		return 0, err
	}
	return copy(p, buf[:g.n]), g.err
}

func (r *localReader) Close() error {
	if r.dead != nil {
		go r.f.Close() //nolint:errcheck // it may hang with the disk
		return nil
	}
	return r.f.Close()
}

// ErrNoMarker is a folder that is not the one the target was made in.
var ErrNoMarker = errors.New("the folder is there but the marker is not. Is the disk mounted?")

var markerRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Local is a target in a folder.
type Local struct {
	dir, marker string
	check       func(string) error
	free        func(*os.File) (uint64, error) // tests replace it
	read        func(*os.File, []byte) (int, error)
	stall       time.Duration
}

// NewLocal returns the target in dir. check judges the folder before each use.
func NewLocal(dir, marker string, check func(string) error) *Local {
	return &Local{dir: dir, marker: marker, check: check, free: freeBytes, read: (*os.File).Read, stall: stall}
}

func freeBytes(f *os.File) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil //nolint:unconvert // the type differs by platform
}

// FreeBytes is the space free for ServerDock in dir.
func FreeBytes(dir string) (uint64, error) {
	f, err := os.Open(dir)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return freeBytes(f)
}

// Mark makes dir a target's folder and returns the marker in it: the one already there (a
// removed target's folder used again), else a new one. It is called when a target is saved,
// never by a backup.
func Mark(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", errors.New("the folder cannot be made (under systemd it also needs ReadWritePaths=)")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", errors.New("the folder cannot be opened")
	}
	defer root.Close()
	if m, err := readMarker(root); err == nil {
		return m, nil
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	m := hex.EncodeToString(b[:])
	f, err := root.OpenFile(markerName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, werr := f.WriteString(m + "\n")
		err = errors.Join(werr, f.Sync(), f.Close())
	}
	if err != nil {
		return "", errors.New("the folder cannot be written to (under systemd it also needs ReadWritePaths=)")
	}
	return m, syncDir(root, ".")
}

func readMarker(root *os.Root) (string, error) {
	if st, err := root.Lstat(markerName); err != nil || !st.Mode().IsRegular() {
		return "", ErrNoMarker
	}
	f, err := root.Open(markerName)
	if err != nil {
		return "", ErrNoMarker
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64))
	m := strings.TrimSpace(string(b))
	if err != nil || !markerRe.MatchString(m) {
		return "", ErrNoMarker
	}
	return m, nil
}

// open opens the folder and proves it is the target's. Its errors are never fs.ErrNotExist:
// a missing folder says nothing about the copies.
func (l *Local) open() (*os.Root, error) {
	if err := l.check(l.dir); err != nil {
		return nil, fmt.Errorf("the backup folder is refused: %w", err)
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return nil, errors.New("the backup folder cannot be opened. Is the disk mounted?")
	}
	if m, err := readMarker(root); err != nil || m != l.marker {
		_ = root.Close()
		return nil, ErrNoMarker
	}
	return root, nil
}

// noLinks refuses a key with a link on its way: ServerDock makes none, and os.Root follows
// those that stay inside.
func noLinks(root *os.Root, key string) error {
	for i := 0; i <= len(key); i++ {
		if i == len(key) || key[i] == '/' {
			st, err := root.Lstat(key[:i])
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || st.Mode()&fs.ModeSymlink != 0 {
				return errors.New("there is a link or an unreadable folder on the way to the copy")
			}
		}
	}
	return nil
}

// at opens the folder for one key.
func (l *Local) at(key string) (*os.Root, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	root, err := l.open()
	if err != nil {
		return nil, err
	}
	if err := noLinks(root, key); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func (l *Local) room(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return errors.New("the backup folder cannot be read")
	}
	defer f.Close()
	free, err := l.free(f)
	if err != nil {
		return errors.New("the free space of the backup folder cannot be read")
	}
	if free < policy.MinFreeBytes {
		return fmt.Errorf("the disk of the backup folder is full: less than %d MB are free", policy.MinFreeBytes>>20)
	}
	return nil
}

func syncDir(root *os.Root, dir string) error {
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

type localUpload struct {
	l     *Local
	ctx   context.Context
	root  *os.Root
	f     *os.File
	key   string
	since int64 // bytes since the free space was looked at
	err   error
	done  bool
}

// NewUpload writes key to "<key>.partial"; Close renames it.
func (l *Local) NewUpload(ctx context.Context, key string) (stream.ObjectWriter, error) {
	root, err := l.at(key)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (stream.ObjectWriter, error) {
		_ = root.Close()
		return nil, err
	}
	if err := l.room(root); err != nil {
		return fail(err)
	}
	if err := root.MkdirAll(path.Dir(key), 0o700); err != nil {
		return fail(errors.New("the folder for the copy cannot be made"))
	}
	if _, err := root.Lstat(key); !errors.Is(err, fs.ErrNotExist) {
		return fail(errors.New("a copy of that name is already there"))
	}
	_ = root.Remove(key + ".partial") // an earlier attempt at this very copy
	f, err := root.OpenFile(key+".partial", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail(errors.New("the copy cannot be written (under systemd the folder also needs ReadWritePaths=)"))
	}
	return &localUpload{l: l, ctx: ctx, root: root, f: f, key: key}, nil
}

func (u *localUpload) Write(p []byte) (int, error) {
	if u.err != nil {
		return 0, u.err
	}
	if u.err = u.ctx.Err(); u.err != nil {
		return 0, u.err
	}
	if u.since += int64(len(p)); u.since >= spaceEvery {
		u.since = 0
		if u.err = u.l.room(u.root); u.err != nil {
			return 0, u.err
		}
	}
	n, err := u.f.Write(p)
	if err != nil {
		u.err = errors.New("the copy could not be written: is the disk full?")
		return n, u.err
	}
	return n, nil
}

func (u *localUpload) Close() error {
	if u.done {
		return errors.New("the upload is over")
	}
	if u.err != nil {
		return u.err
	}
	// The disk may have gone while the copy was written.
	if m, err := readMarker(u.root); err != nil || m != u.l.marker {
		u.err = ErrNoMarker
		return u.err
	}
	err := errors.Join(u.f.Sync(), u.f.Close())
	if err == nil {
		err = u.root.Rename(u.key+".partial", u.key)
	}
	if err == nil {
		err = syncDir(u.root, path.Dir(u.key))
	}
	if err != nil {
		u.err = errors.New("the copy could not be saved")
		return u.err
	}
	u.done = true
	return u.root.Close()
}

func (u *localUpload) Abort() {
	if u.done {
		return
	}
	u.done = true
	_ = u.f.Close()
	_ = u.root.Remove(u.key + ".partial")
	_ = u.root.Close()
}

// regular returns what is at key when it is a file ServerDock can have written.
func regular(root *os.Root, key string) (fs.FileInfo, error) {
	st, err := root.Lstat(key)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("what is there is not a file")
	}
	return st, nil
}

// GetObject opens a copy.
func (l *Local) GetObject(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	type opened struct {
		f    *os.File
		size int64
	}
	o, err := bounded(ctx, l.stall, func() (opened, error) {
		f, size, err := l.openCopy(key)
		return opened{f, size}, err
	}, func(o opened) { _ = o.f.Close() })
	if err != nil {
		return nil, 0, err
	}
	return &localReader{l: l, ctx: ctx, f: o.f}, o.size, nil
}

func (l *Local) openCopy(key string) (*os.File, int64, error) {
	root, err := l.at(key)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	st, err := regular(root, key)
	if err != nil {
		return nil, 0, fmt.Errorf("the copy cannot be read: %w", err)
	}
	f, err := root.OpenFile(key, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("the copy cannot be read: %w", err)
	}
	return f, st.Size(), nil
}

// HeadObject says whether a copy is there.
func (l *Local) HeadObject(ctx context.Context, key string) (bool, error) {
	return bounded(ctx, l.stall, func() (bool, error) { return l.head(key) }, nil)
}

func (l *Local) head(key string) (bool, error) {
	root, err := l.at(key)
	if err != nil {
		return false, err
	}
	defer root.Close()
	switch _, err := regular(root, key); {
	case err == nil:
		return true, nil
	case !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	// Not found counts only if the disk is still the one that was looked at.
	if m, err := readMarker(root); err != nil || m != l.marker {
		return false, ErrNoMarker
	}
	return false, nil
}

func (l *Local) remove(key, name string) (bool, error) {
	root, err := l.at(key)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if _, err := regular(root, name); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := root.Remove(name); err != nil {
		return false, errors.New("the copy could not be deleted")
	}
	return true, nil
}

// DeleteObject removes a copy.
func (l *Local) DeleteObject(_ context.Context, key string) error {
	_, err := l.remove(key, key)
	return err
}

// AbortIncomplete removes what an upload of key left.
func (l *Local) AbortIncomplete(_ context.Context, key string) (int, error) {
	removed, err := l.remove(key, key+".partial")
	if removed {
		return 1, err
	}
	return 0, err
}

// Close does nothing: each operation closes what it opens.
func (l *Local) Close() {}

var _ stream.Target = (*Local)(nil)

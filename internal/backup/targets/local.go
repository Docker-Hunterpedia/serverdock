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
	"sync"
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
	// maxStuck is how many calls that were given up on may still hang: a hung disk must
	// not collect goroutines without end.
	maxStuck = 4
)

// Every call on a local target's disk goes through onDisk: a call on a hung disk cannot be
// interrupted, and it would hold the job and the database's lock for ever.

// Calls of jobs and looks from a page are counted apart: a slow or abandoned look says
// little about the disk and must not fail a backup.
type hangs struct {
	at    map[string]int // folder: calls given up on that have not returned
	total int
}

var (
	stuckMu   sync.Mutex
	jobHangs  = hangs{at: map[string]int{}}
	lookHangs = hangs{at: map[string]int{}}
	lookLimit = stall // bounds a call outside an upload or a read
	// DiskCall is told each kind of call before it is made; tests block or slow one.
	DiskCall = func(kind string) {}
	errHung  = errors.New("the disk of the backup folder does not answer")
)

type class int

const (
	starting class = iota // a job's call that starts something: refused while one hangs
	running               // of an upload or a read under way: only its own bound ends it
	looking               // a page's look or a change of settings
)

func countStuck(dir string, c class, by int) {
	stuckMu.Lock()
	defer stuckMu.Unlock()
	h := &jobHangs
	if c == looking {
		h = &lookHangs
	}
	h.total += by
	if h.at[dir] += by; h.at[dir] == 0 {
		delete(h.at, dir)
	}
}

func refused(dir string, c class) bool {
	stuckMu.Lock()
	defer stuckMu.Unlock()
	job := jobHangs.at[dir] > 0 || jobHangs.total >= maxStuck
	switch c {
	case running:
		return false
	case looking:
		return job || lookHangs.at[dir] > 0 || lookHangs.total >= maxStuck
	}
	return job
}

// onDisk runs fn, which works in dir, and waits for it up to limit or until ctx ends. A call
// that is given up on is left behind: fn can see that through gaveUp, and late gets what it
// returns after all. While one hangs, nothing more of its class is started in that folder.
func onDisk[T any](ctx context.Context, dir string, c class, limit time.Duration, fn func(gaveUp *atomic.Bool) (T, error), late func(T, error)) (T, error) {
	var zero T
	if refused(dir, c) {
		return zero, errHung
	}
	type result struct {
		v   T
		err error
	}
	done, left := make(chan result), make(chan struct{})
	gaveUp := new(atomic.Bool)
	go func() {
		v, err := fn(gaveUp)
		select {
		case done <- result{v, err}:
		case <-left:
			if late != nil {
				late(v, err)
			}
			countStuck(dir, c, -1)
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
	gaveUp.Store(true)
	countStuck(dir, c, 1)
	close(left)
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
	g, err := onDisk(r.ctx, r.l.dir, running, r.l.stall, func(*atomic.Bool) (got, error) {
		DiskCall("read")
		n, err := r.f.Read(buf)
		return got{n, err}, nil
	}, nil)
	if err != nil {
		r.dead, r.buf = err, nil
		return 0, err
	}
	return copy(p, buf[:g.n]), g.err
}

// Close releases the file without waiting: a close can hang with the disk too.
func (r *localReader) Close() error {
	_, err := onDisk(context.WithoutCancel(r.ctx), r.l.dir, running, r.l.stall, func(*atomic.Bool) (struct{}, error) {
		DiskCall("close")
		return struct{}{}, r.f.Close()
	}, nil)
	if errors.Is(err, errHung) {
		go r.f.Close() //nolint:errcheck // refused or given up: still release the file
		return nil
	}
	return err
}

// ErrNoMarker is a folder that is not the one the target was made in.
var ErrNoMarker = errors.New("the folder is there but the marker is not. Is the disk mounted?")

var markerRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{32}$`)
})

// Local is a target in a folder.
type Local struct {
	dir, marker string
	check       func(string) error
	free        func(*os.File) (uint64, error) // tests replace it
	stall       time.Duration                  // no progress for this long: given up
	finish      time.Duration                  // for the fsync and rename of a whole copy
}

// NewLocal returns the target in dir. check judges the folder before each use.
func NewLocal(dir, marker string, check func(string) error) *Local {
	return &Local{dir: dir, marker: marker, check: check, free: freeBytes, stall: stall, finish: finishLimit}
}

func freeBytes(f *os.File) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil //nolint:unconvert // the type differs by platform
}

// FreeBytes is the space free for ServerDock in dir.
func FreeBytes(ctx context.Context, dir string) (uint64, error) {
	return onDisk(ctx, dir, starting, lookLimit, func(*atomic.Bool) (uint64, error) {
		DiskCall("statfs")
		f, err := os.Open(dir)
		if err != nil {
			return 0, err
		}
		defer f.Close() //nolint:errcheck // read only
		return freeBytes(f)
	}, nil)
}

// Look says of a saved target's folder whether it is on another disk than data, and what
// check finds wrong with it. A page waits for it, so its bound is short.
func Look(ctx context.Context, dir, data string, check func(string) error) (otherDisk bool, err error) {
	return onDisk(ctx, dir, looking, min(lookLimit, 5*time.Second), func(*atomic.Bool) (bool, error) {
		DiskCall("look")
		var x, y syscall.Stat_t
		other := syscall.Stat(dir, &x) == nil && syscall.Stat(data, &y) == nil && x.Dev != y.Dev
		return other, check(dir)
	}, nil)
}

// Mark makes dir a target's folder and returns the marker in it: the one already there (a
// removed target's folder used again), else a new one. It is called when a target is saved,
// never by a backup.
func Mark(ctx context.Context, dir string) (string, error) {
	return onDisk(ctx, dir, looking, lookLimit, func(*atomic.Bool) (string, error) { return mark(dir) }, nil)
}

func mark(dir string) (string, error) {
	DiskCall("mark")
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
	if err != nil || !markerRe().MatchString(m) {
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
	info  fs.FileInfo // of the file this upload made
	key   string
	buf   []byte // its own: a write that is left behind must not read the caller's
	since int64  // bytes since the free space was looked at
	err   error
	done  bool // over: the files are released, or are a left-behind call's to release
}

// NewUpload writes key to "<key>.partial"; Close renames it.
func (l *Local) NewUpload(ctx context.Context, key string) (stream.ObjectWriter, error) {
	u, err := onDisk(ctx, l.dir, starting, l.stall, func(gaveUp *atomic.Bool) (*localUpload, error) {
		return l.create(ctx, key, gaveUp)
	}, func(u *localUpload, err error) {
		if err == nil {
			u.discard()
		}
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (l *Local) create(ctx context.Context, key string, gaveUp *atomic.Bool) (*localUpload, error) {
	DiskCall("create")
	root, err := l.at(key)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*localUpload, error) {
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
	if gaveUp.Load() {
		return fail(errHung) // nothing is removed or made for an upload nobody waits for
	}
	_ = root.Remove(key + ".partial") // an earlier attempt at this very copy
	f, err := root.OpenFile(key+".partial", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail(errors.New("the copy cannot be written (under systemd the folder also needs ReadWritePaths=)"))
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fail(errors.New("the copy cannot be written"))
	}
	return &localUpload{l: l, ctx: ctx, root: root, f: f, info: info, key: key}, nil
}

// remove drops a name only while it is this upload's own file: one another attempt has put
// there since is left alone.
func (u *localUpload) remove(name string) {
	if st, err := u.root.Lstat(name); err == nil && os.SameFile(st, u.info) {
		_ = u.root.Remove(name)
	}
}

// discard removes what an upload that failed made, under either name.
func (u *localUpload) discard() {
	u.remove(u.key + ".partial")
	u.remove(u.key)
	_ = u.f.Close()
	_ = u.root.Close()
}

// step runs one call of the upload. When it is given up on, the upload is over, and what it
// made is removed once the call returns.
func (u *localUpload) step(limit time.Duration, fn func(gaveUp *atomic.Bool) error) error {
	_, err := onDisk(u.ctx, u.l.dir, running, limit, func(gaveUp *atomic.Bool) (struct{}, error) {
		return struct{}{}, fn(gaveUp)
	}, func(struct{}, error) { u.discard() })
	if errors.Is(err, errHung) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// The call is left behind: discard is its own, when it returns.
		u.done = true
	}
	return err
}

func (u *localUpload) Write(p []byte) (int, error) {
	total := len(p)
	for u.err == nil && len(p) > 0 {
		if u.err = u.ctx.Err(); u.err != nil {
			break
		}
		if u.buf == nil {
			u.buf = make([]byte, 128<<10)
		}
		n := copy(u.buf, p)
		p = p[n:]
		look := false
		if u.since += int64(n); u.since >= spaceEvery {
			u.since, look = 0, true
		}
		chunk := u.buf[:n]
		u.err = u.step(u.l.stall, func(*atomic.Bool) error {
			if look {
				DiskCall("space")
				if err := u.l.room(u.root); err != nil {
					return err
				}
			}
			DiskCall("write")
			if _, err := u.f.Write(chunk); err != nil {
				return errors.New("the copy could not be written: is the disk full?")
			}
			return nil
		})
	}
	if u.err != nil {
		return 0, u.err
	}
	return total, nil
}

func (u *localUpload) Close() error {
	if u.err != nil {
		return u.err
	}
	if u.done {
		return errors.New("the upload is over")
	}
	u.err = u.step(u.l.finish, func(gaveUp *atomic.Bool) error {
		// The disk may have gone while the copy was written.
		if m, err := readMarker(u.root); err != nil || m != u.l.marker {
			return ErrNoMarker
		}
		saved := errors.New("the copy could not be saved")
		DiskCall("sync")
		if err := errors.Join(u.f.Sync(), u.f.Close()); err != nil {
			return saved
		}
		if gaveUp.Load() {
			return errHung // the copy was reported as failed: it must not appear
		}
		DiskCall("rename")
		if err := u.root.Rename(u.key+".partial", u.key); err != nil {
			return saved
		}
		DiskCall("dirsync")
		if err := syncDir(u.root, path.Dir(u.key)); err != nil {
			return saved
		}
		return nil
	})
	if u.err != nil {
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
	_, _ = onDisk(context.WithoutCancel(u.ctx), u.l.dir, running, u.l.stall, func(*atomic.Bool) (struct{}, error) {
		DiskCall("abort")
		u.remove(u.key + ".partial")
		_ = u.f.Close()
		return struct{}{}, u.root.Close()
	}, nil)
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
	o, err := onDisk(ctx, l.dir, starting, l.stall, func(*atomic.Bool) (opened, error) {
		DiskCall("open")
		f, size, err := l.openCopy(key)
		return opened{f, size}, err
	}, func(o opened, err error) {
		if err == nil {
			_ = o.f.Close()
		}
	})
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
	return onDisk(ctx, l.dir, starting, l.stall, func(*atomic.Bool) (bool, error) {
		DiskCall("stat")
		return l.head(key)
	}, nil)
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
func (l *Local) DeleteObject(ctx context.Context, key string) error {
	_, err := l.removing(ctx, key, key)
	return err
}

// AbortIncomplete removes what an upload of key left.
func (l *Local) AbortIncomplete(ctx context.Context, key string) (int, error) {
	removed, err := l.removing(ctx, key, key+".partial")
	if removed {
		return 1, err
	}
	return 0, err
}

func (l *Local) removing(ctx context.Context, key, name string) (bool, error) {
	return onDisk(ctx, l.dir, starting, l.stall, func(*atomic.Bool) (bool, error) {
		DiskCall("remove")
		return l.remove(key, name)
	}, nil)
}

// Close does nothing: each operation closes what it opens.
func (l *Local) Close() {}

var _ stream.Target = (*Local)(nil)

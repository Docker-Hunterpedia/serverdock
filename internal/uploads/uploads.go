// Package uploads holds what "serverdock up" sends until a build has taken it (plan 0044,
// section C "On the server"): an id for one credential and one app, the archive checked and
// written again as a plain tar in DATA/uploads, and the sweep of what nothing needs.
//
// Nothing here is unpacked, and nothing runs while nobody uploads: no timer, no goroutine.
package uploads

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/uparchive"
)

// The limits of the plan.
const (
	// TTL is how long an id waits for its archive, and then for its build to be queued.
	TTL = 10 * time.Minute
	// MaxLive is how many uploads there are at once, one for each app.
	MaxLive = 2
	// Stall and Total bound a transfer: so long without a byte, and in all.
	Stall = 60 * time.Second
	Total = 30 * time.Minute

	ext = ".tar"
)

// Errors. ErrNotFound covers an id that does not exist, ran out, or is another's.
var (
	ErrNotFound = errors.New("no such upload")
	ErrBusy     = errors.New("two uploads are already running, or one for this app: try again when they end (an unused one ends after ten minutes)")
	ErrState    = errors.New("this upload is already being received or was received")
	ErrNotDone  = errors.New("the upload has not arrived, or its checksum is not the one given")
	ErrNoSpace  = errors.New("not enough free disk space for this upload")
	ErrDir      = errors.New("the upload could not be written")
)

// Refused is why an archive is not taken. Its text names a path at most, quoted.
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }

func refuse(format string, a ...any) error { return &Refused{fmt.Sprintf(format, a...)} }

// Owner is the credential an upload belongs to: a token, or a person's session.
type Owner struct {
	Kind, ID, Session string
	// OneApp marks a token that may only upload to one app: those never hold every slot.
	OneApp bool
}

// OwnerOf is the credential an actor acts with.
func OwnerOf(a actions.Actor) Owner {
	_, one := a.UploadOnly()
	return Owner{Kind: string(a.Kind()), ID: a.ID(), Session: a.SessionID(), OneApp: one}
}

// Config is what New needs.
type Config struct {
	Dir  string                           // DATA/uploads
	Free func(dir string) (uint64, error) // bytes an unprivileged writer may use
	// InUse are the ids that queued and running builds name.
	InUse func(ctx context.Context) (map[string]bool, error)
	Now   func() time.Time
	Log   *slog.Logger
	Sync  func(*os.File) error // nil: (*os.File).Sync
}

type entry struct {
	owner           Owner
	service         int64
	bytes, unpacked int64
	expires         time.Time
	arriving        bool
	claimed         bool
	sha             string // set once it arrived
	size            int64  // of the file as written, once it arrived
}

// Store is the uploads of this server.
type Store struct {
	cfg  Config
	mu   sync.Mutex
	live map[string]*entry
}

// New returns a Store. It touches no file until it is used.
func New(cfg Config) *Store {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Store{cfg: cfg, live: map[string]*entry{}}
}

// Path is where the plain tar of a received upload is.
func (s *Store) Path(id string) (string, error) {
	if !validID(id) {
		return "", ErrNotFound
	}
	return filepath.Join(s.cfg.Dir, id+ext), nil
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && strings.ToLower(id) == id
}

// LowestFree is free, but never more than what is left on the disk of other, where the
// files are unpacked for the build (Docker's data root). A disk that cannot be read is not
// counted.
func LowestFree(free func(string) (uint64, error), other func(context.Context) (string, error)) func(string) (uint64, error) {
	return func(dir string) (uint64, error) {
		n, err := free(dir)
		if err != nil {
			return 0, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if root, err := other(ctx); err == nil && root != "" {
			if m, err := free(root); err == nil {
				n = min(n, m)
			}
		}
		return n, nil
	}
}

// Sweep removes every file that no queued or running build and no live id names.
func (s *Store) Sweep(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sweep(ctx)
}

// expire forgets the ids that ran out; one that is arriving or being queued stays.
func (s *Store) expire() {
	now := s.cfg.Now()
	for id, e := range s.live {
		if !e.arriving && !e.claimed && !now.Before(e.expires) {
			delete(s.live, id)
		}
	}
}

// sweep holds s.mu: an id is forgotten only after its build is in the database, so none
// falls between the two looks.
func (s *Store) sweep(ctx context.Context) error {
	s.expire()
	files, err := os.ReadDir(s.cfg.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	used, err := s.cfg.InUse(ctx)
	if err != nil {
		return err // keep everything rather than guess
	}
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ext)
		if ok && (used[id] || s.live[id] != nil) {
			continue
		}
		if err := os.Remove(filepath.Join(s.cfg.Dir, f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.cfg.Log.Warn("an unfinished upload could not be removed", "err", err.Error())
		}
	}
	return nil
}

// Begin gives owner an id for an archive of bytes packed bytes and unpacked bytes of files.
// The free space must hold twice the unpacked size of every upload there is, this one
// included, and leave policy.MinFreeBytes.
func (s *Store) Begin(ctx context.Context, owner Owner, service, bytes, unpacked int64) (string, time.Time, error) {
	if owner.ID == "" || service <= 0 || bytes <= 0 || bytes > uparchive.MaxPacked || unpacked < 0 || unpacked > uparchive.MaxUnpacked {
		return "", time.Time{}, refuse("an upload is at most %d MB packed and %d MB unpacked", uparchive.MaxPacked>>20, uparchive.MaxUnpacked>>20)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sweep(ctx); err != nil {
		s.cfg.Log.Warn("the old uploads could not be swept", "err", err.Error())
	}
	// The same credential's earlier id for this app, never sent, gives way: a command that
	// was stopped does not lock its own app out.
	var replaced string
	need := uint64(policy.MinFreeBytes) + 2*uint64(unpacked)
	n, oneApp := 0, 0
	for id, e := range s.live {
		if e.service == service {
			if e.owner != owner || e.arriving || e.claimed {
				return "", time.Time{}, ErrBusy
			}
			replaced = id
			continue
		}
		n++
		if e.owner.OneApp {
			oneApp++
		}
		need += 2 * uint64(e.unpacked)
	}
	// One slot stays for people and admin tokens, whatever one-app tokens ask.
	if n >= MaxLive || owner.OneApp && oneApp >= MaxLive-1 {
		return "", time.Time{}, ErrBusy
	}
	if err := os.MkdirAll(s.cfg.Dir, 0o700); err != nil {
		s.cfg.Log.Error("the upload folder could not be made", "err", err.Error())
		return "", time.Time{}, ErrDir
	}
	if free, err := s.cfg.Free(s.cfg.Dir); err != nil || free < need {
		return "", time.Time{}, ErrNoSpace
	}
	if replaced != "" {
		delete(s.live, replaced)
		if p, err := s.Path(replaced); err == nil {
			_ = os.Remove(p)
		}
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", time.Time{}, err
	}
	id := hex.EncodeToString(b[:])
	e := &entry{owner: owner, service: service, bytes: bytes, unpacked: unpacked, expires: s.cfg.Now().Add(TTL)}
	s.live[id] = e
	return id, e.expires, nil
}

// get is the live id of owner; s.mu is held.
func (s *Store) get(owner Owner, id string) (*entry, error) {
	s.expire()
	e := s.live[id]
	if e == nil || e.owner != owner {
		return nil, ErrNotFound
	}
	return e, nil
}

// Check says whether owner may send the archive of id now. The route asks it before it
// reads a byte of the body.
func (s *Store) Check(owner Owner, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.get(owner, id)
	if err != nil {
		return err
	}
	if e.arriving || e.claimed || e.sha != "" {
		return ErrState
	}
	return nil
}

// Receive reads the gzip tar of id, checks every entry as it streams and writes it again as
// a plain tar. It returns the SHA-256 of what was sent. A failed upload is gone, id and
// file.
func (s *Store) Receive(ctx context.Context, owner Owner, id string, body io.Reader) (string, error) {
	s.mu.Lock()
	e, err := s.get(owner, id)
	if err == nil && (e.arriving || e.claimed || e.sha != "") {
		err = ErrState
	}
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	e.arriving = true
	s.mu.Unlock()

	name, err := s.Path(id)
	var sha string
	var size int64
	done := false
	// Deferred, so that a panic in the reader does not keep the app's slot taken.
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		e.arriving = false
		if !done {
			delete(s.live, id)
			_ = os.Remove(name)
			return
		}
		e.sha, e.size, e.expires = sha, size, s.cfg.Now().Add(TTL)
	}()
	if err == nil {
		sha, size, err = s.write(ctx, name, body, e.bytes, e.unpacked)
	}
	if err != nil {
		return "", err
	}
	done = true
	return sha, nil
}

func (s *Store) write(ctx context.Context, name string, body io.Reader, bytes, unpacked int64) (string, int64, error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		s.cfg.Log.Error("the upload's file could not be made", "err", err.Error())
		return "", 0, ErrDir
	}
	defer f.Close()
	sha, err := rewrite(ctx, &spaced{w: f, free: func() error {
		if free, err := s.cfg.Free(s.cfg.Dir); err != nil || free < policy.MinFreeBytes {
			return ErrNoSpace
		}
		return nil
	}}, body, limits{packed: bytes, unpacked: unpacked, entries: uparchive.MaxEntries})
	if err != nil {
		return "", 0, err
	}
	// On the disk before it is accepted: a build queued in the database must not find, after
	// a power cut, a shorter archive, which may read as a whole one with files missing.
	sync := s.cfg.Sync
	if sync == nil {
		sync = (*os.File).Sync
	}
	if err := sync(f); err != nil {
		return "", 0, diskErr(err)
	}
	st, err := f.Stat()
	if err != nil {
		return "", 0, ErrDir
	}
	if err := f.Close(); err != nil {
		return "", 0, diskErr(err)
	}
	return sha, st.Size(), nil
}

// diskErr is what a write that failed says: a full disk is not a broken folder.
func diskErr(err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		return ErrNoSpace
	}
	return ErrDir
}

// CheckEvery is how much is written between two looks at the free space.
const CheckEvery = 64 << 20

type spaced struct {
	w    io.Writer
	n    int64
	free func() error
}

func (w *spaced) Write(p []byte) (int, error) {
	if w.n += int64(len(p)); w.n >= CheckEvery {
		w.n = 0
		if err := w.free(); err != nil {
			return 0, err
		}
	}
	n, err := w.w.Write(p)
	if err != nil {
		err = diskErr(err)
	}
	return n, err
}

// Source opens the files of an upload that a queued build names (deploy.UploadSources).
// What was checked is what arrived; the file was written once, readable by ServerDock
// alone, and the id is the build row's own.
func (s *Store) Source(_ context.Context, _ int64, id, _ string, size int64) (build.Source, error) {
	name, err := s.Path(id)
	if err != nil {
		return nil, err
	}
	if st, err := os.Lstat(name); err != nil || !st.Mode().IsRegular() || st.Size() != size {
		return nil, ErrNotFound
	}
	return build.TarFile(name), nil
}

// Claim takes a received upload for the build that is about to be queued: it must be
// owner's, for this app, and have the checksum given. done(true) after the build is in the
// database, done(false) when it was not queued. bytes is the size of the file as written,
// which Source holds the file to.
func (s *Store) Claim(owner Owner, id string, service int64, sha string) (bytes int64, done func(queued bool), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.get(owner, id)
	if err != nil {
		return 0, nil, err
	}
	if e.service != service {
		return 0, nil, ErrNotFound
	}
	if e.arriving || e.claimed || e.sha == "" || e.sha != sha {
		return 0, nil, ErrNotDone
	}
	e.claimed = true
	return e.size, func(queued bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		e.claimed = false
		if queued {
			delete(s.live, id)
		}
	}, nil
}

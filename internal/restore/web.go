package restore

// The restore from the dashboard (plan 0054 D1, D3 to D5): a practice run held in memory, the
// uploaded file, and the job that prepares the new state and asks to be started again. The
// passphrase is kept in memory only, never stored, logged or audited.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The sources of a backup. They are fixed words: a journal's source is never a name that a
// person typed.
const (
	SourceStorage = "storage"
	SourceServer  = "server"
	SourceUpload  = "upload"
	SourceKept    = "kept"
)

// Limits (plan 0054 D3, D4).
const (
	MaxUpload   = 512 << 20
	maxKDFKiB   = 64 * 1024
	tryKept     = 30 * time.Minute
	tryTimeout  = 30 * time.Minute
	quiesceWait = 10 * time.Minute
	failWindow  = 15 * time.Minute
	failLimit   = 5
	alertWait   = 10 * time.Second
	// inKept is how long a fetched or uploaded file stays.
	inKept = time.Hour
	// spare is what a fetch or an upload leaves free, over four times the file.
	spare = 64 << 20
)

// Copy is one backup that can be restored.
type Copy struct {
	Name string    `json:"name"`
	Size int64     `json:"size"`
	At   time.Time `json:"at"`
	// Elsewhere marks a copy in a storage that is no longer the chosen one.
	Elsewhere bool `json:"elsewhere,omitempty"`
}

// Storage is the copies in the S3 target.
type Storage struct {
	Label  string
	Copies []Copy
	// SHA256 of a copy by name, as recorded when it was uploaded.
	SHA256 map[string]string
	// Fetch writes a copy to w.
	Fetch func(ctx context.Context, name string, w io.Writer) error
}

// Jobs is what the restore job needs of the job store.
type Jobs interface {
	OtherRunning(ctx context.Context, bootID string, except int64) ([]jobs.RunningJob, error)
	SettleRunning(ctx context.Context, id int64, state, errText string) (bool, error)
}

// Scheduler is what it needs of the scheduler.
type Scheduler interface {
	Pause()
	Resume()
	BootID() string
}

// Gate closes and opens writes.
type Gate interface {
	Open()
	Close()
}

// Config wires Web.
type Config struct {
	Data        string
	DB          *store.Store
	Log         *slog.Logger
	Now         func() time.Time
	KnownSchema int
	FreeSpace   func(string) (uint64, error)
	// Supervised says that something starts ServerDock again after it stops.
	Supervised bool
	// Base ends the practice runs when the server stops.
	Base context.Context
	// Name is what a person types to confirm: the panel's domain or the server's name.
	Name func(ctx context.Context) string
	// Storage is nil or returns nil when no target takes state archives.
	Storage func(ctx context.Context) (*Storage, error)
	// UseCode checks a one-time code of the session's person and uses it up.
	UseCode func(ctx context.Context, session, code string) error
	// Alert tells the channels of the state that is replaced; it returns when it was sent.
	Alert   func(ctx context.Context, job int64, title, detail string)
	Enqueue func(ctx context.Context, payload json.RawMessage) (int64, error)
	Jobs    Jobs
	Sched   Scheduler
	Gate    Gate
	Audit   audit.Appender
	// Exit asks the server to stop cleanly; the service manager starts it again.
	Exit func()
	// StillAllowed says whether session is still a signed-in administrator's.
	StillAllowed func(ctx context.Context, session string) error
	// SystemUpdate says that an update of the operating system has not ended, whether or not
	// its job has.
	SystemUpdate func() (bool, error)
	// FirewallWaits says that a change of the server's firewall waits for Keep (plan 0050).
	// A restart here would leave nobody to press it, and the restored state not know of it.
	FirewallWaits func() bool
	// SSHWaits says the same of a change of SSH sign-in (plan 0060).
	SSHWaits func() bool
	// Placeable is statebackup.Placeable; a test sets it.
	Placeable func(data string) error
	// InKept is how long a fetched or uploaded file stays; an hour when 0.
	InKept time.Duration
	// Outside lists the apps that run outside the restored state.
	Outside    func(ctx context.Context) ([]deploy.OutsideApp, []string, error)
	Wait, Poll time.Duration
}

// Web is the restore as the dashboard uses it.
type Web struct {
	cfg Config

	// kdf lets one passphrase of a restore be checked at a time (64 MiB each).
	kdf sync.Mutex

	mu      sync.Mutex
	try     *try
	upload  *upload
	pending *pending
	step    string
	fails   []time.Time
	timers  map[string]*time.Timer
}

type upload struct {
	id, session string
	size        int64
	done        bool
}

type try struct {
	TryView
	session, path, sha string
	at                 time.Time
}

type pending struct {
	job        int64
	session    string
	passphrase string
	by         string
	try        TryView
	path, sha  string
}

// NewWeb makes a Web. It starts nothing.
func NewWeb(cfg Config) *Web {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Wait == 0 {
		cfg.Wait = quiesceWait
	}
	if cfg.Placeable == nil {
		cfg.Placeable = statebackup.Placeable
	}
	if cfg.InKept == 0 {
		cfg.InKept = inKept
	}
	if cfg.Poll == 0 {
		cfg.Poll = time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.FreeSpace == nil {
		cfg.FreeSpace = store.FreeSpace
	}
	if cfg.Base == nil {
		cfg.Base = context.Background()
	}
	return &Web{cfg: cfg, timers: map[string]*time.Timer{}}
}

func randomID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (w *Web) inDir() string { return filepath.Join(statebackup.RestoreDir(w.cfg.Data), "in") }

// keep gives a fetched or uploaded file another hour. A one-time timer, only while there is
// a file; every start deletes them all. The caller holds mu.
func (w *Web) keep(path string) {
	if t := w.timers[path]; t != nil {
		t.Reset(w.cfg.InKept)
		return
	}
	w.timers[path] = time.AfterFunc(w.cfg.InKept, func() { w.expire(path) })
}

// expire deletes a file whose hour is over, unless a restore that is about to start uses it.
func (w *Web) expire(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.aboutToStart(w.cfg.Base) && w.pending.path == path {
		w.timers[path].Reset(w.cfg.InKept)
		return
	}
	w.discard(path)
}

// discard deletes a fetched or uploaded file. Only what is in DATA/restore/in: the backups on
// this server are never deleted here. The caller holds mu.
func (w *Web) discard(path string) {
	if path == "" || filepath.Dir(path) != w.inDir() {
		return
	}
	if t := w.timers[path]; t != nil {
		t.Stop()
		delete(w.timers, path)
	}
	_ = os.Remove(path)
}

// file is the path a try reads, when it is one that is deleted again.
func (w *Web) file(t *try) string {
	switch t.Source {
	case SourceStorage:
		return filepath.Join(w.inDir(), "storage-"+t.ID)
	case SourceUpload:
		return filepath.Join(w.inDir(), t.Name)
	}
	return ""
}

func (w *Web) room(size int64) bool {
	free, err := w.cfg.FreeSpace(w.cfg.Data)
	return err == nil && free >= uint64(size)*4+spare
}

// aboutToStart says whether a restore job is queued or running. One that was cancelled is
// forgotten, with its passphrase. The caller holds mu.
func (w *Web) aboutToStart(ctx context.Context) bool {
	if w.pending == nil {
		return false
	}
	var st string
	err := w.cfg.DB.R.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, w.pending.job).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) || st == jobs.StateSucceeded || st == jobs.StateFailed || st == jobs.StateCancelled {
		w.pending = nil
	}
	return w.pending != nil
}

// ---- sources ----

// Sources lists where a backup can come from.
type Sources struct {
	StorageLabel string `json:"storage_label,omitempty" doc:"where the storage copies are; absent when there is no storage target"`
	StorageError string `json:"storage_error,omitempty"`
	Storage      []Copy `json:"storage"`
	Server       []Copy `json:"server"`
	ServerDir    string `json:"server_dir"`
}

// Sources lists the copies in storage and on this server, newest first.
func (w *Web) Sources(ctx context.Context) (Sources, error) {
	out := Sources{Storage: []Copy{}, Server: []Copy{}, ServerDir: filepath.Join(w.cfg.Data, statebackup.StateDir)}
	list, err := statebackup.List(w.cfg.Data)
	if err != nil {
		return out, err
	}
	for _, a := range list {
		out.Server = append(out.Server, Copy{Name: a.Name, Size: a.Size, At: a.Created})
	}
	if w.cfg.Storage != nil {
		s, err := w.cfg.Storage(ctx)
		switch {
		case err != nil:
			out.StorageError = "The storage could not be opened."
		case s != nil:
			out.StorageLabel, out.Storage = s.Label, append(out.Storage, s.Copies...)
		}
	}
	return out, nil
}

// ---- upload ----

// UploadBegin reserves the id a file is sent to. One upload at a time: a new one replaces it.
func (w *Web) UploadBegin(session string, size int64) (string, error) {
	if size < 1 || size > MaxUpload {
		return "", actions.InvalidInput("a backup file has at most 512 MiB")
	}
	if !w.room(size) {
		return "", actions.Conflict("there is not enough free space to upload and restore this file")
	}
	id, err := randomID()
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.aboutToStart(w.cfg.Base) {
		return "", actions.Conflict("a restore is about to start")
	}
	if w.upload != nil {
		w.discard(filepath.Join(w.inDir(), w.upload.id))
	}
	w.upload = &upload{id: id, session: session, size: size}
	return id, nil
}

// ErrNoUpload is an id that was not given to this session.
var ErrNoUpload = errors.New("no upload is expected with this id")

// Check says whether session may send the file of id.
func (w *Web) Check(session, id string) (size int64, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.upload == nil || w.upload.id != id || w.upload.session != session || w.upload.done {
		return 0, ErrNoUpload
	}
	return w.upload.size, nil
}

// Receive stores the file. A file that is not the announced size is dropped.
func (w *Web) Receive(session, id string, body io.Reader) error {
	size, err := w.Check(session, id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(w.inDir(), 0o700); err != nil {
		return err
	}
	p := filepath.Join(w.inDir(), id)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(body, size+1))
	err = errors.Join(err, f.Close())
	if err == nil && n != size {
		err = actions.InvalidInput("the file did not arrive whole")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil && (w.upload == nil || w.upload.id != id) {
		err = ErrNoUpload
	}
	if err != nil {
		_ = os.Remove(p)
		return err
	}
	w.upload.done = true
	w.keep(p)
	return nil
}

// ---- try ----

// TryView is a practice run as its page sees it.
type TryView struct {
	ID         string      `json:"id"`
	Source     string      `json:"source"`
	Name       string      `json:"name"`
	State      string      `json:"state" doc:"running, ok or failed"`
	Step       string      `json:"step,omitempty" doc:"fetch, check or compare"`
	Error      string      `json:"error,omitempty"`
	Created    *time.Time  `json:"created,omitempty" doc:"when the backup was made"`
	Version    string      `json:"version,omitempty" doc:"the ServerDock that made it"`
	Comparison *Comparison `json:"comparison,omitempty"`
}

// TryIn asks for a practice run.
type TryIn struct {
	Source     string `json:"source" doc:"storage, server, upload or kept (the state from before the last restore)"`
	Name       string `json:"name" doc:"the backup's name, the upload's id, or the kept state's name"`
	Passphrase string `json:"passphrase,omitempty" sd:"secret" doc:"the backup passphrase; a kept state needs none"`
}

// Validate implements actions.Validator.
func (in TryIn) Validate() error {
	switch in.Source {
	case SourceStorage, SourceServer, SourceUpload:
		if len(in.Passphrase) < 1 || len(in.Passphrase) > 1024 {
			return errors.New("give the backup passphrase")
		}
	case SourceKept:
		if in.Passphrase != "" {
			return errors.New("a kept state needs no passphrase")
		}
	default:
		return errors.New("source must be storage, server, upload or kept")
	}
	if in.Name == "" || len(in.Name) > 128 || in.Name != filepath.Base(in.Name) || in.Name == "." || in.Name == ".." {
		return errors.New("name the backup")
	}
	return nil
}

// recentFails counts wrong passphrases; the caller holds mu.
func (w *Web) recentFails() int {
	since := w.cfg.Now().Add(-failWindow)
	w.fails = slices.DeleteFunc(w.fails, func(t time.Time) bool { return t.Before(since) })
	return len(w.fails)
}

func (w *Web) wrongPassphrase() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fails = append(w.fails, w.cfg.Now())
}

var errTooManyFails = actions.Conflict("too many wrong passphrases; wait 15 minutes")

// Try starts a practice run for session. It changes nothing.
func (w *Web) Try(session string, in TryIn) (string, error) {
	if err := w.sourceExists(in); err != nil {
		return "", err
	}
	id, err := randomID()
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case in.Passphrase != "" && w.recentFails() >= failLimit:
		return "", errTooManyFails
	case w.aboutToStart(w.cfg.Base):
		return "", actions.Conflict("a restore is about to start")
	case w.try != nil && w.try.State == "running":
		return "", actions.Conflict("a practice run is already going")
	}
	t := &try{TryView: TryView{ID: id, Source: in.Source, Name: in.Name, State: "running", Step: "check"}, session: session, at: w.cfg.Now()}
	// The file of the run before goes with it; the one tried again gets another hour.
	if w.try != nil && w.file(w.try) != w.file(t) {
		w.discard(w.file(w.try))
	}
	if in.Source == SourceUpload {
		w.keep(w.file(t))
	}
	w.try = t
	go w.run(t, in.Passphrase)
	return id, nil
}

// sourceExists refuses a name that is not one of the listed ones, before anything runs.
func (w *Web) sourceExists(in TryIn) error {
	gone := actions.NotFound("that backup is not there")
	switch in.Source {
	case SourceServer:
		list, err := statebackup.List(w.cfg.Data)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(list, func(a statebackup.ArchiveInfo) bool { return a.Name == in.Name }) {
			return gone
		}
	case SourceUpload:
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.upload == nil || w.upload.id != in.Name || !w.upload.done {
			return gone
		}
		if _, err := os.Stat(filepath.Join(w.inDir(), in.Name)); err != nil {
			return actions.NotFound("that file is not on the server any more; upload it again")
		}
	case SourceKept:
		name, err := w.backTarget()
		if err != nil || name != in.Name {
			return errors.Join(gone, err)
		}
	}
	return nil // a storage copy is looked up when it is fetched
}

// backTarget is the kept state that "go back" offers, "" when there is none.
func (w *Web) backTarget() (string, error) {
	j, err := statebackup.ReadJournal(w.cfg.Data)
	if err != nil || j == nil || !j.Finished() {
		return "", err
	}
	name := j.BackTarget()
	if name == "" {
		return "", nil
	}
	if _, err := statebackup.CheckKept(w.cfg.Data, name); err != nil {
		return "", nil // expired
	}
	return name, nil
}

// update changes the run that is current, if it is still t.
func (w *Web) update(t *try, f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

func (w *Web) run(t *try, passphrase string) {
	ctx, cancel := context.WithTimeout(w.cfg.Base, tryTimeout)
	defer cancel()
	w.kdf.Lock() // one key derivation at a time, also against the confirmation
	path, sha, facts, cmp, err := w.examine(ctx, t, passphrase)
	debug.FreeOSMemory() // the key derivation's 64 MiB
	w.kdf.Unlock()
	if errors.Is(err, statebackup.ErrWrongPassphrase) {
		w.wrongPassphrase()
	}
	w.update(t, func() {
		t.Step, t.at = "", w.cfg.Now()
		if err != nil {
			t.State, t.Error = "failed", reason(err)
			// A copy from storage can be fetched again; an upload stays for another try.
			if t.Source == SourceStorage {
				w.discard(w.file(t))
			}
			w.cfg.Log.Info("restore: a practice run failed", "source", t.Source, "err", err.Error())
			return
		}
		t.State, t.path, t.sha, t.Comparison, t.Version = "ok", path, sha, cmp, facts.Version
		if !facts.Created.IsZero() {
			t.Created = &facts.Created
		}
	})
}

// userError is a reason that is said to the person as it is.
type userError struct{ msg string }

func (e *userError) Error() string { return e.msg }

func refuse(format string, a ...any) error { return &userError{fmt.Sprintf(format, a...)} }

// reason is what the page says of a failed run: known words, never a path or Docker's text.
func reason(err error) string {
	var u *userError
	var parts *store.SchemaError
	var mount *statebackup.MountError
	switch {
	case errors.As(err, &u):
		return u.msg
	case errors.As(err, &parts):
		return "This backup's database is not what ServerDock makes (" + strings.TrimPrefix(parts.Error(), "store: the database is not as ServerDock makes it: ") + "). It is not restored."
	case errors.Is(err, errTooLong):
		return "This backup holds a name longer than any server has. It is not restored."
	case errors.Is(err, statebackup.ErrWrongPassphrase):
		return "The passphrase is wrong for this backup."
	case errors.Is(err, statebackup.ErrCorrupt), errors.Is(err, statebackup.ErrNotAuthentic):
		return "The file is damaged or was changed."
	case errors.Is(err, statebackup.ErrNewerSchema):
		return "A newer ServerDock made this backup. Update first."
	case errors.Is(err, statebackup.ErrNoSpace), errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT),
		err != nil && strings.Contains(err.Error(), "database or disk is full"):
		return "There is not enough free space."
	case errors.As(err, &mount):
		return "DATA/" + mount.Name + " is on its own disk or mount, so a restore cannot put files in place."
	}
	return "The backup could not be read. The server's log says why."
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fetch puts the chosen archive in reach and returns its path.
func (w *Web) fetch(ctx context.Context, t *try) (string, error) {
	switch t.Source {
	case SourceServer:
		return filepath.Join(w.cfg.Data, statebackup.StateDir, t.Name), nil
	case SourceUpload:
		return filepath.Join(w.inDir(), t.Name), nil
	}
	w.update(t, func() { t.Step = "fetch" })
	var s *Storage
	if w.cfg.Storage != nil {
		var err error
		if s, err = w.cfg.Storage(ctx); err != nil {
			return "", refuse("The storage could not be opened.")
		}
	}
	if s == nil {
		return "", refuse("No storage target is set.")
	}
	i := slices.IndexFunc(s.Copies, func(c Copy) bool { return c.Name == t.Name && !c.Elsewhere })
	if i < 0 {
		return "", refuse("That copy is not in the storage any more.")
	}
	if size := s.Copies[i].Size; size < 1 || size > MaxUpload {
		return "", refuse("That copy is larger than the 512 MiB a restore from the dashboard takes.")
	}
	if !w.room(s.Copies[i].Size) {
		return "", statebackup.ErrNoSpace
	}
	if err := os.MkdirAll(w.inDir(), 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(w.inDir(), "storage-"+t.ID)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	lw := &limitWriter{w: io.MultiWriter(f, h), left: s.Copies[i].Size}
	err = errors.Join(s.Fetch(ctx, t.Name, lw), f.Close())
	if err == nil && (lw.left != 0 || hex.EncodeToString(h.Sum(nil)) != s.SHA256[t.Name]) {
		err = refuse("The copy in storage is not the one that was uploaded.")
	}
	if err != nil {
		_ = os.Remove(p)
		var u *userError
		if errors.As(err, &u) {
			return "", err
		}
		return "", refuse("The copy could not be fetched from the storage.")
	}
	w.mu.Lock()
	w.keep(p)
	w.mu.Unlock()
	return p, nil
}

type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > l.left {
		return 0, errors.New("more than the recorded size")
	}
	n, err := l.w.Write(b)
	l.left -= int64(n)
	return n, err
}

// examine runs the practice run of t.
func (w *Web) examine(ctx context.Context, t *try, passphrase string) (path, sha string, facts statebackup.Facts, cmp *Comparison, err error) {
	cfg := statebackup.RehearseConfig{Data: w.cfg.Data, Passphrase: passphrase, KnownSchema: w.cfg.KnownSchema, FreeSpace: w.cfg.FreeSpace}
	cfg.Inspect = func(ctx context.Context, copyDir, scratch string) error {
		w.update(t, func() { t.Step = "compare" })
		back, err := store.OpenReadOnly(scratch, store.ReadOnlyOptions{Immutable: true})
		if err != nil {
			return err
		}
		defer func() { _ = back.Close() }()
		id, have, err := secretbox.SQLMeta{R: back.DB}.KeyID(ctx)
		if err != nil {
			return err
		}
		rec, err := secretbox.Recover(copyDir, id, have, false)
		if err != nil || rec.Row != 1 {
			return refuse("The key files in this backup do not fit its database. Restore it on the server's console.")
		}
		c, err := Compare(ctx, w.cfg.DB.R, back.DB)
		cmp = &c
		return err
	}
	// Told now, not after the job has waited for the others.
	if err = w.cfg.Placeable(w.cfg.Data); err != nil {
		return
	}
	var rep statebackup.Report
	if t.Source == SourceKept {
		rep, err = statebackup.RehearseKept(ctx, cfg, t.Name)
	} else {
		if path, err = w.fetch(ctx, t); err != nil {
			return
		}
		if err = checkKDF(path); err != nil {
			return
		}
		if sha, err = fileSHA(path); err != nil {
			return
		}
		cfg.Archive = path
		rep, err = statebackup.Rehearse(ctx, cfg)
	}
	facts = rep.Facts
	switch {
	case err != nil:
	case !rep.Restorable:
		err = statebackup.ErrNewerSchema
	case !rep.OK() || cmp == nil:
		w.cfg.Log.Warn("restore: the practice run found a problem", "integrity", rep.Integrity, "audit_ok", rep.AuditOK, "prepare", rep.PrepareError, "migrate", rep.MigrateError)
		err = refuse("The backup was read, but it cannot be restored: its database failed a check.")
	default:
		for _, s := range rep.Revoked {
			cmp.Revoked = append(cmp.Revoked, s.Name)
		}
		for _, s := range rep.Unchecked {
			cmp.Unchecked = append(cmp.Unchecked, s.Name)
		}
	}
	return
}

func checkKDF(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h, _, err := statebackup.ReadHeader(f)
	if err != nil {
		return refuse("This is not a ServerDock backup file.")
	}
	if h.KDF.MemoryKiB > maxKDFKiB {
		return refuse("This backup needs more memory to open than the running server may use. Restore it on the server's console.")
	}
	return nil
}

// ---- restore ----

// RestoreIn asks for the restore of a backup that was tried, or to go back.
type RestoreIn struct {
	Try        string `json:"try" doc:"the id of the practice run"`
	Name       string `json:"name" doc:"the panel's domain, or the server's name, typed to confirm"`
	Code       string `json:"code" sd:"secret" doc:"a one-time code from the authenticator, used up by this restore"`
	Passphrase string `json:"passphrase,omitempty" sd:"secret"`
	OpenApps   bool   `json:"open_apps,omitempty" doc:"accepts that the apps the practice run named are open to more people"`
}

// Validate implements actions.Validator.
func (in RestoreIn) Validate() error {
	switch {
	case len(in.Try) != 32:
		return errors.New("try the backup first")
	case len(in.Name) > 253:
		return errors.New("type the name")
	case len(in.Code) != 6 || !digits(in.Code):
		return errors.New("code is the 6 digits of the authenticator")
	case len(in.Passphrase) > 1024:
		return errors.New("the passphrase is too long")
	}
	return nil
}

func digits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ConsoleRestore is what to run where the dashboard cannot restore.
const ConsoleRestore = "sudo -u serverdock serverdock state restore FILE"

// Restore queues the job that restores what session tried, or goes back (back true).
func (w *Web) Restore(ctx context.Context, session, by string, in RestoreIn, back bool) (int64, error) {
	if !w.cfg.Supervised {
		return 0, actions.Conflict("nothing would start ServerDock again, so restore on the server's console: stop it, then run %s", ConsoleRestore)
	}
	w.mu.Lock()
	t := w.try
	ok := t != nil && t.ID == in.Try && t.session == session && t.State == "ok" && w.cfg.Now().Sub(t.at) < tryKept && (t.Source == SourceKept) == back
	var view TryView
	var path, sha string
	if ok {
		view, path, sha = t.TryView, t.path, t.sha
	}
	busy := w.aboutToStart(ctx)
	w.mu.Unlock()
	switch {
	case !ok:
		return 0, actions.Conflict("try the backup first; a practice run counts for 30 minutes")
	case busy:
		return 0, actions.Conflict("a restore is about to start")
	case in.Name != w.cfg.Name(ctx):
		return 0, actions.InvalidInput("the typed name is not %s", w.cfg.Name(ctx))
	case len(view.Comparison.Opens) > 0 && !in.OpenApps:
		return 0, actions.Conflict("some apps would be open to more people; tick that you accept it")
	}
	if err := w.blocked(ctx); err != nil {
		return 0, actions.Conflict("%s", err.Error())
	}
	if !back {
		if err := w.passphraseFits(path, in.Passphrase); err != nil {
			return 0, err
		}
	} else if name, err := w.backTarget(); err != nil || name != view.Name {
		return 0, actions.Conflict("that earlier state is not there any more")
	}
	if err := w.cfg.UseCode(ctx, session, in.Code); err != nil {
		return 0, err
	}
	payload, err := json.Marshal(map[string]string{"try": view.ID})
	if err != nil {
		return 0, err
	}
	// Held across the insert: the job finds what belongs to it.
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.aboutToStart(ctx) {
		return 0, actions.Conflict("a restore is about to start")
	}
	if w.try != t {
		return 0, actions.Conflict("another practice run has started since; try the backup again")
	}
	job, err := w.cfg.Enqueue(ctx, payload)
	if err != nil {
		var host *jobs.HostBusyError
		if errors.As(err, &host) {
			return 0, actions.Conflict("an update, a server job or a restore is queued or running (%s); try again when it has finished", host.Kind)
		}
		return 0, err
	}
	w.pending = &pending{job: job, session: session, passphrase: in.Passphrase, by: by, try: view, path: path, sha: sha}
	w.step = "queued"
	return job, nil
}

// passphraseFits checks the passphrase of a restore, under the same limit as the tries.
func (w *Web) passphraseFits(path, passphrase string) error {
	w.kdf.Lock()
	defer w.kdf.Unlock()
	w.mu.Lock()
	fails := w.recentFails()
	w.mu.Unlock()
	if fails >= failLimit {
		return errTooManyFails
	}
	err := checkPassphrase(path, passphrase)
	debug.FreeOSMemory()
	switch {
	case errors.Is(err, statebackup.ErrWrongPassphrase):
		w.wrongPassphrase()
		return actions.InvalidInput("the passphrase is wrong for this backup")
	case err != nil:
		return actions.Conflict("the backup file cannot be read any more; try it again")
	}
	return nil
}

func checkPassphrase(path, passphrase string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h, _, err := statebackup.ReadHeader(f)
	if err != nil {
		return err
	}
	_, err = statebackup.Unlock(passphrase, statebackup.PublicKey{Format: 1, KDF: h.KDF, Pub: h.StaticPub})
	return err
}

func (w *Web) setStep(s string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.step = s
}

// Run is the job state_restore. On success it does not return until the server stops.
func (w *Web) Run(ctx context.Context, j jobs.Job) error {
	w.mu.Lock()
	p := w.pending
	w.mu.Unlock()
	if p == nil || p.job != j.ID {
		return errors.New("ServerDock restarted before the restore began; try the backup again. Nothing was changed")
	}
	exited := false
	defer func() {
		if !exited {
			w.mu.Lock()
			w.pending = nil
			w.mu.Unlock()
		}
	}()
	err := w.restore(ctx, j.ID, p)
	if err != nil {
		w.cfg.Log.Warn("restore: nothing was changed", "err", err.Error())
		return fmt.Errorf("%s Nothing was changed", reason(err))
	}
	exited = true
	w.setStep("restart")
	w.cfg.Log.Info("restore: the restored state is prepared; restarting to put it in place")
	w.cfg.Exit()
	// Stay running until the shutdown cancels this job: the job is settled at the next start.
	<-ctx.Done()
	return ctx.Err()
}

var sourceWords = map[string]string{SourceStorage: "a copy in storage", SourceServer: "a backup on this server", SourceUpload: "an uploaded file", SourceKept: "the state from before the last restore"}

func (w *Web) restore(ctx context.Context, job int64, p *pending) (err error) {
	w.setStep("check")
	kept := p.try.Source == SourceKept
	if !kept {
		sha, err := fileSHA(p.path)
		if err != nil || sha != p.sha {
			return refuse("The file is not the one that was tried.")
		}
	}
	made := "an unknown time"
	if p.try.Created != nil {
		made = p.try.Created.UTC().Format("2006-01-02 15:04 UTC")
	}
	if w.cfg.Alert != nil {
		actx, cancel := context.WithTimeout(ctx, alertWait)
		w.cfg.Alert(actx, job, "ServerDock is being restored", fmt.Sprintf("%s restores %s. Backup made: %s.", w.person(actx, p.by), sourceWords[p.try.Source], made))
		cancel()
	}

	if !kept {
		fi, err := os.Stat(p.path)
		if err != nil || !w.room(fi.Size()) {
			return statebackup.ErrNoSpace
		}
	}
	// In the database that is replaced: who asked, for which backup.
	if err := w.note(ctx, "user", p.by, ActionStarted, map[string]any{"source": p.try.Source, "backup_time": p.try.Created}); err != nil {
		return err
	}

	w.setStep("wait")
	w.cfg.Sched.Pause()
	prepared, closed := false, false
	defer func() {
		if !prepared {
			_ = os.RemoveAll(statebackup.NewDir(w.cfg.Data))
			if closed {
				w.cfg.Gate.Open()
			}
			w.cfg.Sched.Resume()
		}
	}()
	if err := w.quiesce(ctx, job); err != nil {
		return err
	}
	// Asked again: nothing starts from here on, and what started since the confirmation counts.
	if err := w.blocked(ctx); err != nil {
		return refuse("%s.", capital(err.Error()))
	}
	// Who asked may have been removed, or signed out, since: the alert is there to be acted on.
	// A server that did not say how to ask restores nothing.
	if w.cfg.StillAllowed == nil {
		return refuse("Whether who asked for it still may cannot be checked.")
	}
	if err := w.cfg.StillAllowed(ctx, p.session); err != nil {
		w.cfg.Log.Warn("restore: who asked for it may not any more", "err", err.Error())
		return refuse("Who asked for it is not signed in as an administrator any more.")
	}
	w.cfg.Gate.Close()
	closed = true

	w.setStep("prepare")
	cfg := statebackup.RestoreConfig{Data: w.cfg.Data, Archive: p.path, Passphrase: p.passphrase, KnownSchema: w.cfg.KnownSchema, Now: w.cfg.Now,
		FreeSpace: w.cfg.FreeSpace, LiveIsHealthy: true, By: p.by}
	var staged statebackup.Restored
	kind := statebackup.KindRestore
	if kept {
		kind = statebackup.KindBack
		staged, err = statebackup.StageKept(ctx, cfg, p.try.Name)
	} else {
		staged, err = statebackup.Stage(ctx, cfg)
	}
	debug.FreeOSMemory()
	if err != nil {
		return err
	}
	// Computed again, with writes closed: an app that was not shown stops the restore.
	back, err := store.OpenReadOnly(statebackup.NewDir(w.cfg.Data), store.ReadOnlyOptions{Immutable: true})
	if err != nil {
		return err
	}
	now, err := Compare(ctx, w.cfg.DB.R, back.DB)
	_ = back.Close()
	if err != nil {
		return err
	}
	for _, o := range now.Opens {
		if !slices.Contains(p.try.Comparison.Opens, o) {
			return refuse("What opens to more people changed since the practice run. Try the backup again.")
		}
	}
	journal, err := statebackup.NewJournal(w.cfg.Data, kind, w.cfg.Now())
	if err != nil {
		return err
	}
	journal.Source, journal.BackupTime, journal.BackupVersion, journal.By, journal.Job = p.try.Source, staged.Facts.Created, staged.Facts.Version, p.by, job
	if err := statebackup.SyncPrepared(w.cfg.Data); err != nil {
		return err
	}
	if err := statebackup.WriteJournal(w.cfg.Data, journal); err != nil {
		// A journal that is on the disk anyway counts: the next start acts on it.
		if cur, rerr := statebackup.ReadJournal(w.cfg.Data); rerr != nil || cur == nil || cur.ID != journal.ID {
			return err
		}
	}
	prepared = true
	return nil
}

// person is the user's name for the alert; the id when it cannot be read.
func (w *Web) person(ctx context.Context, id string) string {
	var name string
	if err := w.cfg.DB.R.QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, id).Scan(&name); err != nil {
		return "Administrator " + id
	}
	return name
}

// quiesce waits until no other job runs.
func (w *Web) quiesce(ctx context.Context, self int64) error {
	deadline := w.cfg.Now().Add(w.cfg.Wait)
	for {
		others, err := w.cfg.Jobs.OtherRunning(ctx, w.cfg.Sched.BootID(), self)
		if err == nil && len(others) == 0 {
			return nil
		}
		if !w.cfg.Now().Before(deadline) {
			if len(others) > 0 {
				return refuse("A job was still running after 10 minutes (%s job %d).", others[0].Kind, others[0].ID)
			}
			return refuse("The running jobs could not be read.")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(w.cfg.Poll):
		}
	}
}

// ---- after the start ----

// metaReturned is the journal whose automatic return is already in the audit log.
const metaReturned = "restore_returned_noted"

// The audit rows the restore writes itself: before it starts, and after it was taken back.
const (
	ActionStarted  = "state.restore_started"
	ActionReturned = "state.restore_returned"
)

// note writes an audit pair for a fact.
func (w *Web) note(ctx context.Context, kind, id, action string, args map[string]any) error {
	if w.cfg.Audit == nil {
		return nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	e := audit.Entry{ActorKind: kind, ActorID: id, Action: action, Target: "state", Risk: "mutate", Phase: audit.PhaseIntent, ArgsJSON: string(raw), Result: audit.ResultPending}
	intent, err := w.cfg.Audit.Append(ctx, e)
	if err != nil {
		return err
	}
	e.Phase, e.IntentID, e.Result, e.ArgsJSON = audit.PhaseOutcome, intent, audit.ResultOK, ""
	_, err = w.cfg.Audit.Append(ctx, e)
	return err
}

// Settle looks after what a restore left: its job, which the restart interrupted, and the
// audit row of a return.
func (w *Web) Settle(ctx context.Context) error {
	if err := os.RemoveAll(w.inDir()); err != nil {
		w.cfg.Log.Warn("restore: fetched and uploaded files could not be deleted", "err", err.Error())
	}
	j, err := statebackup.ReadJournal(w.cfg.Data)
	if err != nil {
		return err
	}
	rows, err := w.cfg.DB.R.QueryContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND state = 'running' AND (boot_id IS NULL OR boot_id <> ?)`, jobs.KindStateRestore, w.cfg.Sched.BootID())
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := w.cfg.Jobs.SettleRunning(ctx, id, jobs.StateFailed, interrupted(j, id)); err != nil {
			return err
		}
	}
	if j == nil || j.Phase != statebackup.PhaseReturned || w.cfg.Audit == nil {
		return nil
	}
	var noted string
	_ = w.cfg.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaReturned).Scan(&noted)
	if noted == j.ID {
		return nil
	}
	if err := w.note(ctx, "system", "system", ActionReturned, map[string]any{"backup_time": j.BackupTime, "source": j.Source, "asked_by": j.By, "reason": j.Error}); err != nil {
		return err
	}
	_, err = w.cfg.DB.W.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaReturned, j.ID)
	return err
}

// interrupted is what a restore job of an earlier process says. The journal is of the last
// restore that got as far as writing one, so its reason counts for that restore's job only.
func interrupted(j *statebackup.Journal, job int64) string {
	switch {
	case j != nil && job == j.Job && j.Phase == statebackup.PhaseReturned:
		return "the restore did not finish: " + j.Error + ". ServerDock is as it was before"
	// Settle runs before the trial is called passed, so a going back is often still on trial.
	case j != nil && job < j.Job && j.Kind == statebackup.KindBack && (j.Phase == statebackup.PhaseDone || j.Phase == statebackup.PhaseTrial):
		// The state that was put back holds the job of the restore that had replaced it.
		return "ended by a restart"
	}
	return "interrupted by restart; nothing was changed"
}

// ---- status ----

// JobView is where the restore job of this process stands.
type JobView struct {
	ID    int64  `json:"id"`
	Step  string `json:"step,omitempty" doc:"queued, check, wait, prepare or restart"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// LastView is the last restore or go-back.
type LastView struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind" doc:"restore or back"`
	Phase      string     `json:"phase"`
	Source     string     `json:"source"`
	BackupTime *time.Time `json:"backup_time,omitempty"`
	Ended      *time.Time `json:"ended,omitempty"`
	Error      string     `json:"error,omitempty"`
	Job        int64      `json:"job,omitempty" doc:"the job that did it; absent after a restore on the console"`
}

// BackView is what "go back" would return to.
type BackView struct {
	Name  string    `json:"name"`
	Until time.Time `json:"until" doc:"when it is deleted"`
}

// Status is what the restore page asks.
type Status struct {
	Supervised bool      `json:"supervised" doc:"false: restore on the console, nothing would start ServerDock again"`
	Name       string    `json:"name" doc:"what to type to confirm"`
	Try        *TryView  `json:"try,omitempty"`
	Job        *JobView  `json:"job,omitempty"`
	Last       *LastView `json:"last,omitempty"`
	Back       *BackView `json:"back,omitempty"`
	Outside    []Outside `json:"outside"`
	// Unasked are the servers that could not be asked for apps outside.
	Unasked []string `json:"unasked_servers"`
}

// Outside is an app that runs although the restored state does not have it so.
type Outside struct {
	Service int64  `json:"service"`
	Name    string `json:"name"`
	Server  string `json:"server,omitempty"`
	Known   bool   `json:"known" doc:"true: deploy it again; false: it can be removed"`
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Status answers for session; outside also asks Docker, here and on connected servers.
func (w *Web) Status(ctx context.Context, session string, outside bool) (Status, error) {
	out := Status{Supervised: w.cfg.Supervised, Name: w.cfg.Name(ctx), Outside: []Outside{}, Unasked: []string{}}
	w.mu.Lock()
	w.aboutToStart(ctx) // forgets a cancelled restore, with its passphrase
	if t := w.try; t != nil && t.session == session && (t.State == "running" || w.cfg.Now().Sub(t.at) < tryKept) {
		v := t.TryView
		out.Try = &v
	}
	step := w.step
	w.mu.Unlock()
	var job JobView
	var errText string
	err := w.cfg.DB.R.QueryRowContext(ctx, `SELECT id, state, ifnull(error, '') FROM jobs WHERE kind = ? ORDER BY id DESC LIMIT 1`, jobs.KindStateRestore).Scan(&job.ID, &job.State, &errText)
	if err == nil {
		job.Error = errText
		if job.State == jobs.StateQueued || job.State == jobs.StateRunning {
			job.Step = step
		}
		out.Job = &job
	}
	j, err := statebackup.ReadJournal(w.cfg.Data)
	if err != nil {
		return out, err
	}
	if j != nil {
		out.Last = &LastView{ID: j.ID, Kind: j.Kind, Phase: j.Phase, Source: j.Source, BackupTime: when(j.BackupTime), Ended: when(j.Ended), Error: j.Error, Job: j.Job}
		if name, err := w.backTarget(); err == nil && name != "" {
			if at, ok := keptAt(w.cfg.Data, name); ok {
				out.Back = &BackView{Name: name, Until: at.Add(KeptFor)}
			}
		}
	}
	if outside && w.cfg.Outside != nil {
		apps, unasked, err := w.cfg.Outside(ctx)
		if err != nil {
			return out, err
		}
		for _, a := range apps {
			out.Outside = append(out.Outside, Outside{Service: a.Service, Name: a.Name, Server: a.Server, Known: a.Known})
		}
		out.Unasked = append(out.Unasked, unasked...)
	}
	return out, nil
}

// keptAt is when the dashboard made the kept folder.
func keptAt(data, name string) (time.Time, bool) {
	dir, err := statebackup.CheckKept(data, name)
	if err != nil {
		return time.Time{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, markFile))
	if err != nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339+"\n", string(raw))
	return at, err == nil
}

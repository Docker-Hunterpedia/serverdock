// Package loads takes the file of "Load data" (plan 0057, D1): one upload or load at a time,
// onto the disk in DATA/loads, checked once completely before anything is changed, and deleted
// by the rules of D1. Nothing runs while nobody uploads: one single-shot timer is armed only
// while a file waits to be used.
package loads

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
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The limits of the plan.
const (
	MaxBytes = 20 << 30
	// Stall and Total bound a transfer: so long without a byte, and in all.
	Stall = 60 * time.Second
	Total = 6 * time.Hour
	// TTL is how long a received file waits to be used.
	TTL = time.Hour
	// keep is how many loads of one app are kept in the database.
	keep = 20
	// checkEvery is how much is written between two looks at the free space.
	checkEvery = 64 << 20
)

// The states of a load.
const (
	Waiting    = "waiting" // begun, no byte yet
	Arriving   = "arriving"
	Ready      = "ready"
	Running    = "running" // a job has it, or waits to have it
	Done       = "done"
	Incomplete = "incomplete"
	Failed     = "failed"
)

// The kinds.
const (
	Database = "database"
	Volume   = "volume"
)

const timeLayout = "2006-01-02T15:04:05.000Z"

// Errors. ErrNotFound covers an id that does not exist, ran out, or is another's.
var (
	ErrNotFound = errors.New("no such upload")
	ErrBusy     = errors.New("another file is being uploaded or loaded on this server: wait for it, or cancel it")
	ErrState    = errors.New("this upload is already being received or was received")
	ErrNoSpace  = errors.New("not enough free disk space for this file (1 GB must stay free)")
	ErrDir      = errors.New("the upload could not be written")
)

// Refused is why a file is not taken. Its text never quotes what is in the file.
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }

// Refuse makes a Refused.
func Refuse(format string, a ...any) error { return &Refused{fmt.Sprintf(format, a...)} }

// Owner is the person and the session an upload belongs to.
type Owner struct{ User, Session string }

// Load is one row.
type Load struct {
	ID         string
	Service    int64
	Kind       string
	Volume     string
	Name       string
	Bytes      int64
	SHA256     string
	Format     string
	Findings   json.RawMessage
	WasEmpty   bool
	CodeAsked  bool
	Stage      string
	Stopped    json.RawMessage
	Outside    json.RawMessage
	Result     json.RawMessage
	State      string
	Error      string
	Job        int64
	PreBackup  int64
	CreatedBy  string
	Session    string
	CreatedAt  string
	FinishedAt string
	Charset    string
}

// Config is what New needs.
type Config struct {
	DB   *store.Store
	Dir  string                           // DATA/loads
	Free func(dir string) (uint64, error) // bytes an unprivileged writer may use
	// Analyze is the first reading of a received file (D2, D5). A *Refused error refuses it.
	// format and findings are stored.
	Analyze func(ctx context.Context, l Load, path string) (format string, findings any, err error)
	Log     *slog.Logger
	Now     func() time.Time
	TTL     time.Duration // 0: TTL
	// Docker is the free space of Docker's data folder, and whether that is on the upload
	// folder's own disk; nil or an error: only the upload folder is looked at here, and the
	// load's own check refuses what does not fit.
	Docker func(ctx context.Context) (free uint64, sameDisk bool, err error)
	// Wait is how long an upload's answer waits for the first reading; 0: 30 seconds.
	Wait time.Duration
}

// Store is the loads of this server.
type Store struct {
	cfg Config

	mu     sync.Mutex
	timer  *time.Timer
	cancel map[string]context.CancelFunc // the receives that run
	// claiming are the files given to a job whose number is not written yet.
	claiming map[string]bool
}

// New returns a Store. It touches no file until it is used.
func New(cfg Config) *Store {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.TTL <= 0 {
		cfg.TTL = TTL
	}
	return &Store{cfg: cfg, cancel: map[string]context.CancelFunc{}, claiming: map[string]bool{}}
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && strings.ToLower(id) == id
}

// Path is where the file of a load is.
func (s *Store) Path(id string) (string, error) {
	if !validID(id) {
		return "", ErrNotFound
	}
	return filepath.Join(s.cfg.Dir, id), nil
}

// CleanName is a file's name as it may be shown: the last element, printable, at most 120
// characters.
func CleanName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	if name == "" {
		return "file"
	}
	return name
}

const cols = `id, service_id, kind, volume, name, bytes, sha256, format, COALESCE(findings_json, ''), was_empty, code_asked, stage,
	COALESCE(stopped_json, ''), COALESCE(outside_json, ''), COALESCE(result_json, ''), state, COALESCE(error, ''), COALESCE(job_id, 0),
	COALESCE(pre_backup_id, 0), created_by, session_id, created_at, COALESCE(finished_at, ''), charset`

func scan(r interface{ Scan(...any) error }) (Load, error) {
	var l Load
	var findings, stopped, outside, result string
	err := r.Scan(&l.ID, &l.Service, &l.Kind, &l.Volume, &l.Name, &l.Bytes, &l.SHA256, &l.Format, &findings, &l.WasEmpty, &l.CodeAsked, &l.Stage,
		&stopped, &outside, &result, &l.State, &l.Error, &l.Job, &l.PreBackup, &l.CreatedBy, &l.Session, &l.CreatedAt, &l.FinishedAt, &l.Charset)
	l.Findings, l.Stopped, l.Outside, l.Result = json.RawMessage(findings), json.RawMessage(stopped), json.RawMessage(outside), json.RawMessage(result)
	return l, err
}

// Get reads one load.
func (s *Store) Get(ctx context.Context, id string) (Load, error) {
	l, err := scan(s.cfg.DB.R.QueryRowContext(ctx, `SELECT `+cols+` FROM loads WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// Last is the newest load of an app (of a volume when kind is Volume).
func (s *Store) Last(ctx context.Context, service int64, kind, volume string) (Load, error) {
	l, err := scan(s.cfg.DB.R.QueryRowContext(ctx, `SELECT `+cols+` FROM loads WHERE service_id = ? AND kind = ? AND volume = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, service, kind, volume))
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// Owned is Get for the person and session the id belongs to.
func (s *Store) Owned(ctx context.Context, o Owner, id string) (Load, error) {
	l, err := s.Get(ctx, id)
	if err != nil {
		return l, err
	}
	if o.User == "" || o.Session == "" || l.CreatedBy != o.User || l.Session != o.Session {
		return Load{}, ErrNotFound
	}
	return l, nil
}

func (s *Store) now() string { return s.cfg.Now().UTC().Format(timeLayout) }

// noSpace is a refusal for lack of room that says what is needed and what is free.
type noSpace string

func (e noSpace) Error() string        { return string(e) }
func (e noSpace) Is(target error) bool { return target == ErrNoSpace }

func mb(n uint64) uint64 { return (n + 1<<20 - 1) >> 20 }

// room refuses, before a byte is written, a file that does not fit: the upload on the disk of
// the upload folder, and on Docker's disk the least its load needs. The size of the unpacked
// data is not known before the file is here; a dump needs at least three times its size
// (backup.loadRoom), an archive at least its size. On one disk the two are added up.
func (s *Store) room(ctx context.Context, service int64, kind string, size uint64) error {
	free, err := s.cfg.Free(s.cfg.Dir)
	if err != nil {
		return noSpace("the free disk space cannot be read")
	}
	upload, least, keep := size, size, uint64(policy.MinFreeBytes)
	if kind == Database {
		least = 3 * size
	}
	var docker uint64
	same, known := false, false
	// The disk of another server is looked at there.
	var remote bool
	if err := s.cfg.DB.R.QueryRowContext(ctx, `SELECT p.server_name IS NOT NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&remote); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if s.cfg.Docker != nil && !remote {
		var derr error
		docker, same, derr = s.cfg.Docker(ctx)
		known = derr == nil
	}
	if known && same {
		if need := upload + least + keep; free < need {
			return noSpace(fmt.Sprintf("not enough free disk space: %d MB are needed (%d MB for the upload, at least %d MB to load it, as its size when unpacked is not known yet, and %d MB that stay free) and %d MB are free; the upload folder and Docker's data are on one disk",
				mb(need), mb(upload), mb(least), mb(keep), mb(free)))
		}
		return nil
	}
	if need := upload + keep; free < need {
		return noSpace(fmt.Sprintf("not enough free disk space for the upload: its folder needs %d MB free (%d MB for the file and %d MB that stay free) and %d MB are", mb(need), mb(upload), mb(keep), mb(free)))
	}
	if need := least + keep; known && docker < need {
		return noSpace(fmt.Sprintf("not enough free disk space to load this file: Docker's disk needs at least %d MB free (its size when unpacked is not known yet; %d MB that stay free are included) and %d MB are", mb(need), mb(keep), mb(docker)))
	}
	return nil
}

// Begin gives owner an id for a file of bytes bytes.
func (s *Store) Begin(ctx context.Context, o Owner, service int64, kind, volume, name string, bytes int64) (string, error) {
	if o.User == "" || o.Session == "" || service <= 0 || (kind != Database && kind != Volume) {
		return "", ErrNotFound
	}
	if bytes <= 0 || bytes > MaxBytes {
		return "", Refuse("a file of 1 byte to %d GB can be loaded", MaxBytes>>30)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.cfg.Dir, 0o700); err != nil {
		s.cfg.Log.Error("the loads folder could not be made", "err", err.Error())
		return "", ErrDir
	}
	if err := s.room(ctx, service, kind, uint64(bytes)); err != nil {
		return "", err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	err := s.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var live int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM loads WHERE state IN ('waiting', 'arriving', 'ready', 'running')`).Scan(&live); err != nil {
			return err
		}
		if live > 0 {
			return ErrBusy
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO loads(id, service_id, kind, volume, name, bytes, state, created_by, session_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, 'waiting', ?, ?, ?)`, id, service, kind, volume, CleanName(name), bytes, o.User, o.Session, s.now()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM loads WHERE service_id = ?1 AND state IN ('done', 'failed') AND id NOT IN
			(SELECT id FROM loads WHERE service_id = ?1 ORDER BY created_at DESC, rowid DESC LIMIT ?2)`, service, keep)
		return err
	})
	if err != nil {
		return "", err
	}
	s.arm(id)
	return id, nil
}

// arm starts the one timer that deletes a file nobody used. The caller holds s.mu.
func (s *Store) arm(id string) {
	s.disarm()
	s.timer = time.AfterFunc(s.cfg.TTL, func() {
		s.drop(context.Background(), id, "the file was not used within an hour, so it was deleted", Waiting, Ready)
	})
}

func (s *Store) disarm() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

// Armed reports whether the timer is set (tests: the idle cost is 0).
func (s *Store) Armed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timer != nil
}

// drop ends a load that is in one of the states and deletes its file.
func (s *Store) drop(ctx context.Context, id, why string, states ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropLocked(ctx, id, why, states...)
}

func (s *Store) dropLocked(ctx context.Context, id, why string, states ...string) bool {
	q := `UPDATE loads SET state = 'failed', error = ?, finished_at = ? WHERE id = ? AND state IN (?` + strings.Repeat(", ?", len(states)-1) + `)`
	args := []any{why, s.now(), id}
	for _, st := range states {
		args = append(args, st)
	}
	res, err := s.cfg.DB.W.ExecContext(ctx, q, args...)
	if err != nil {
		s.cfg.Log.Error("an upload could not be ended", "err", err.Error())
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// No row at all: its app was deleted, and the file must not outlive it.
		var there bool
		if err := s.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM loads WHERE id = ?)`, id).Scan(&there); err != nil || there {
			return false
		}
		// The one timer may be the next file's by now: it is left alone.
		if c := s.cancel[id]; c != nil {
			c()
		}
		s.remove(id)
		return true
	}
	if c := s.cancel[id]; c != nil {
		c()
	}
	s.remove(id)
	s.disarm()
	return true
}

// orphans deletes the files that no row names: the app of each was deleted.
func (s *Store) orphans(ctx context.Context) error {
	files, err := os.ReadDir(s.cfg.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		if !validID(f.Name()) {
			continue
		}
		var there bool
		if err := s.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM loads WHERE id = ?)`, f.Name()).Scan(&there); err != nil {
			return err
		}
		if !there {
			if c := s.cancel[f.Name()]; c != nil {
				c()
			}
			s.remove(f.Name())
		}
	}
	return nil
}

func (s *Store) remove(id string) {
	p, err := s.Path(id)
	if err != nil {
		return
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.cfg.Log.Warn("the file of a load could not be deleted", "err", err.Error())
	}
}

// settle ends the loads whose job is over without the end being written: cancelled while it
// waited, refused before it ran, or gone from the list of jobs. Their files are deleted. One
// that had begun to change something is settled by the backup runner (D6), which needs no
// file. The caller holds s.mu.
func (s *Store) settle(ctx context.Context) error {
	if err := s.orphans(ctx); err != nil {
		return err
	}
	rows, err := s.cfg.DB.R.QueryContext(ctx, `SELECT id, stage FROM loads l WHERE state = 'running'
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = l.job_id AND j.state IN ('queued', 'running'))`)
	if err != nil {
		return err
	}
	ended := map[string]string{}
	for rows.Next() {
		var id, stage string
		if err := rows.Scan(&id, &stage); err != nil {
			rows.Close()
			return err
		}
		if !s.claiming[id] {
			ended[id] = stage
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for id, stage := range ended {
		if stage == "" {
			if _, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE loads SET state = 'failed', error = 'it was cancelled before anything was changed', finished_at = ?
				WHERE id = ? AND state = 'running' AND stage = ''`, s.now(), id); err != nil {
				return err
			}
		}
		s.remove(id)
	}
	return nil
}

// Sweep ends the loads whose job is over and deletes their files. The scheduler calls it
// when a load's job ended, and the housekeeping once a day.
func (s *Store) Sweep(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settle(ctx)
}

// JobEnded is Sweep beside the caller, which must not be blocked.
func (s *Store) JobEnded() {
	go func() {
		if err := s.Sweep(context.Background()); err != nil {
			s.cfg.Log.Warn("an ended load could not be cleared away", "err", err.Error())
		}
	}()
}

// Queued writes the job a claimed file was given to.
func (s *Store) Queued(ctx context.Context, id string, job int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.claiming, id)
	if _, err := s.cfg.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE loads SET job_id = ? WHERE id = ?`, job, id); err != nil {
		return err
	}
	// The job may be over already.
	return s.settle(context.WithoutCancel(ctx))
}

// Cancel ends a load nobody started, and deletes its file.
func (s *Store) Cancel(ctx context.Context, o Owner, id string) error {
	l, err := s.Owned(ctx, o, id)
	if err != nil {
		return err
	}
	if !s.drop(ctx, l.ID, "cancelled", Waiting, Arriving, Ready) {
		return ErrState
	}
	return nil
}

// Revoked ends the uploads of the sessions that were revoked. It does not block: the work
// runs beside the request that revoked them.
func (s *Store) Revoked(r auth.Revoked) {
	go s.revoked(context.Background(), r)
}

func (s *Store) revoked(ctx context.Context, r auth.Revoked) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.cfg.DB.R.QueryContext(ctx, `SELECT id, created_by, session_id FROM loads WHERE state IN ('waiting', 'arriving', 'ready')`)
	if err != nil {
		s.cfg.Log.Warn("the uploads of an ended session could not be read", "err", err.Error())
		return
	}
	var ids []string
	for rows.Next() {
		var id, user, session string
		if rows.Scan(&id, &user, &session) != nil {
			continue
		}
		if (r.Session != "" && session == r.Session) || (r.User != 0 && user == strconv.FormatInt(r.User, 10) && session != r.Except) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		s.dropLocked(ctx, id, "the session that uploaded the file ended", Waiting, Arriving, Ready)
	}
}

// Boot ends what a restart cut off and empties the folder. Only the file of a load whose job
// has yet to run stays.
func (s *Store) Boot(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE loads SET state = 'failed', error = 'ServerDock was restarted: the upload is gone and nothing was changed', finished_at = ?
		WHERE state IN ('waiting', 'arriving', 'ready')`, s.now()); err != nil {
		return err
	}
	// A load that began to change something is settled by its own job (D6); one whose job
	// will not run again ends here.
	if _, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE loads SET state = 'failed', error = 'ServerDock was restarted before anything was changed', finished_at = ?
		WHERE state = 'running' AND stage = '' AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = loads.job_id AND j.state IN ('queued', 'running'))`, s.now()); err != nil {
		return err
	}
	files, err := os.ReadDir(s.cfg.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		var keepIt bool
		if err := s.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM loads l JOIN jobs j ON j.id = l.job_id WHERE l.id = ? AND l.state = 'running' AND j.state = 'queued')`, f.Name()).Scan(&keepIt); err != nil {
			return err
		}
		if keepIt {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.cfg.Dir, f.Name())); err != nil {
			s.cfg.Log.Warn("an old file could not be deleted", "err", err.Error())
		}
	}
	return nil
}

// Claim gives a received file to the job that queue makes, in one transaction. queue returns
// the job's id; its error leaves the file as it was.
func (s *Store) Claim(ctx context.Context, o Owner, id string, wasEmpty, codeAsked bool) error {
	l, err := s.Owned(ctx, o, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE loads SET state = 'running', was_empty = ?, code_asked = ? WHERE id = ? AND state = 'ready'`, wasEmpty, codeAsked, l.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrState
	}
	s.claiming[id] = true
	s.disarm()
	return nil
}

// Unclaim gives a claimed file back when its job could not be queued.
func (s *Store) Unclaim(ctx context.Context, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.claiming, id)
	res, err := s.cfg.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE loads SET state = 'ready' WHERE id = ? AND state = 'running' AND job_id IS NULL`, id)
	if err != nil {
		s.cfg.Log.Error("an upload could not be given back", "err", err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.arm(id)
	}
}

// Finish ends a claimed load, well or not, and deletes its file.
func (s *Store) Finish(ctx context.Context, id, state, message string, result any) error {
	var res any
	if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		res = string(b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var msg any
	if message != "" {
		msg = message
	}
	_, err := s.cfg.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE loads SET state = ?, error = ?, result_json = ?, finished_at = ? WHERE id = ?`,
		state, msg, res, s.now(), id)
	s.remove(id)
	return err
}

// Check says whether owner may send the file of id now. It reads nothing.
func (s *Store) Check(ctx context.Context, o Owner, id string) error {
	l, err := s.Owned(ctx, o, id)
	if err != nil {
		return err
	}
	if l.State != Waiting {
		return ErrState
	}
	return nil
}

// Received is what an upload answers.
type Received struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// Receive writes the file as it arrives and then reads it once completely. Anything refused
// deletes it. The first reading of a large file takes longer than a proxy keeps a silent
// request: the answer does not wait for it then, and loads.get says how it ended (the state
// stays "arriving" until it did).
func (s *Store) Receive(ctx context.Context, o Owner, id string, body io.Reader) (Received, error) {
	var out Received
	l, err := s.Owned(ctx, o, id)
	if err != nil {
		return out, err
	}
	// Ended by a cancel, a revoked session or the request while the file arrives; once it
	// has arrived, the request's end stops nothing.
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	arrived := context.AfterFunc(ctx, cancel)
	s.mu.Lock()
	res, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE loads SET state = 'arriving' WHERE id = ? AND state = 'waiting'`, id)
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			err = ErrState
		}
	}
	if err != nil {
		s.mu.Unlock()
		cancel()
		return out, err
	}
	s.disarm()
	s.cancel[id] = cancel
	s.mu.Unlock()

	handed := false
	// Deferred, so that a panic in a reading does not keep the one slot taken.
	end := func(ready bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.cancel, id)
		if !ready {
			s.dropLocked(context.WithoutCancel(ctx), id, "the upload did not arrive completely: nothing was changed", Arriving)
		}
		cancel()
	}
	defer func() {
		if !handed {
			end(false)
		}
	}()
	path, err := s.Path(id)
	if err != nil {
		return out, err
	}
	sha, err := s.write(work, path, body, l.Bytes)
	if err != nil {
		return out, err
	}
	if !arrived() {
		return out, context.Cause(ctx)
	}
	l.SHA256 = sha
	out = Received{SHA256: sha, Bytes: l.Bytes}
	read := make(chan error, 1)
	handed = true
	go func() {
		ready := false
		var err error
		defer func() {
			if p := recover(); p != nil {
				s.cfg.Log.Error("the first reading of an upload panicked", "panic", p)
				err = errors.New("the file could not be read")
			}
			// Before the answer: whoever hears of a refusal finds the file and the slot gone.
			end(ready)
			read <- err
		}()
		err = s.read(work, l, path)
		ready = err == nil
	}()
	wait := s.cfg.Wait
	if wait <= 0 {
		wait = 30 * time.Second
	}
	select {
	case err = <-read:
		if err != nil {
			return Received{}, err
		}
	case <-time.After(wait):
	}
	return out, nil
}

// read is the first reading of a file that arrived, which makes it ready or refuses it.
func (s *Store) read(ctx context.Context, l Load, path string) error {
	var format string
	var findings any
	var err error
	if s.cfg.Analyze != nil {
		format, findings, err = s.cfg.Analyze(ctx, l, path)
	}
	if err != nil {
		var refused *Refused
		if errors.As(err, &refused) {
			s.drop(context.WithoutCancel(ctx), l.ID, refused.Msg, Arriving)
		}
		return err
	}
	raw, err := json.Marshal(findings)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The id is looked at again: it may have been cancelled, or its session ended.
	res, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE loads SET state = 'ready', sha256 = ?, format = ?, findings_json = ? WHERE id = ? AND state = 'arriving'`,
		l.SHA256, format, string(raw), l.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.arm(l.ID)
	return nil
}

// write puts body into a new file of exactly want bytes and returns its SHA-256.
func (s *Store) write(ctx context.Context, path string, body io.Reader, want int64) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		s.cfg.Log.Error("the upload's file could not be made", "err", err.Error())
		return "", ErrDir
	}
	defer f.Close()
	sum := sha256.New()
	buf := make([]byte, 256<<10)
	var n, since int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		k, rerr := body.Read(buf)
		if k > 0 {
			if n += int64(k); n > want {
				return "", Refuse("more arrived than the file's size said")
			}
			if since += int64(k); since >= checkEvery {
				since = 0
				if free, err := s.cfg.Free(s.cfg.Dir); err != nil || free < policy.MinFreeBytes {
					return "", ErrNoSpace
				}
			}
			sum.Write(buf[:k])
			if _, err := f.Write(buf[:k]); err != nil {
				if errors.Is(err, syscall.ENOSPC) {
					return "", ErrNoSpace
				}
				return "", ErrDir
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return "", Refuse("the upload stopped at %d%%. Nothing was changed.", n*100/want)
		}
	}
	if n != want {
		return "", Refuse("the upload stopped at %d%%. Nothing was changed.", n*100/want)
	}
	if err := f.Close(); err != nil {
		return "", ErrDir
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

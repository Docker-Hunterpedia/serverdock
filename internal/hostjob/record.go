package hostjob

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// The record (D3): root writes "running" before a job changes anything, and the end state
// after it. The service only reads it, and never says "done" from anything else.

// The record's two files, in hostbase.HostJobsDir.
const (
	RecordFile = "last.json"
	SetupFile  = "setup.json"

	recordFormat = 1
	maxEntries   = 20
	maxFile      = 64 << 10
)

// Entry is one job in the record.
type Entry struct {
	ID     string `json:"id"`
	Job    string `json:"job"`
	BootID string `json:"boot_id"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Hash stands for the job and its values (RequestHash).
	Hash string `json:"hash,omitempty"`
	// Found are the parts a repair found different, written before it changes them.
	Found      []string  `json:"found,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// Record is last.json: the newest entry is the last one.
type Record struct {
	Format int     `json:"format"`
	Jobs   []Entry `json:"jobs"`
}

// The outcome of turning the helpers on from the panel (D13).
const (
	SetupOn     = "on"
	SetupFailed = "failed"

	SetupConsoleOff = "console_off"
	SetupForeign    = "foreign_unit"
	SetupSelfUpdate = "self_update"
	SetupError      = "error"
)

// Setup is setup.json.
type Setup struct {
	Format int       `json:"format"`
	At     time.Time `json:"at"`
	State  string    `json:"state"`
	Reason string    `json:"reason,omitempty"`
}

// wordRe is a reason or a part, also one that only a later version knows. Neither is shown as
// it is: each has a fixed text here, or none.
var wordRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9_-]{0,64}$`) })

func (r *Record) valid() error {
	if r.Format != recordFormat || len(r.Jobs) > maxEntries {
		return errors.New("not a record of this format")
	}
	for _, e := range r.Jobs {
		switch e.State {
		case StateRunning, StateSucceeded, StateFailed, StateInterrupted, StateUnknown:
		default:
			return errors.New("an entry with another state")
		}
		if !ValidID(e.ID) || !wordRe().MatchString(e.Reason) || e.Detail != "" && !ValidDetail(e.Detail) || e.StartedAt.IsZero() {
			return errors.New("an entry is not complete")
		}
		if len(e.Found) > 50 || slices.ContainsFunc(e.Found, func(id string) bool { return id == "" || !wordRe().MatchString(id) }) {
			return errors.New("an entry names no part of the install")
		}
	}
	return nil
}

func (s *Setup) valid() error {
	if s.Format != recordFormat || s.State != SetupOn && s.State != SetupFailed || s.At.IsZero() {
		return errors.New("not an outcome of this format")
	}
	return nil
}

// Find returns the entry of a request id, and whether it is the newest one.
func (r *Record) Find(id string) (e Entry, newest, ok bool) {
	for i, x := range r.Jobs {
		if x.ID == id {
			return x, i == len(r.Jobs)-1, true
		}
	}
	return Entry{}, false, false
}

// Writer is root's writer of the record. UID and GID are root and the service's group (a
// test passes its own).
type Writer struct {
	Dir      string
	UID, GID int
}

// prepare creates the directory when it is missing, with owner and mode set explicitly. A
// directory of root's below root's parent with another group or mode is put right (a run
// killed between the two steps, a reinstall with another group id); anything else is refused.
func (w Writer) prepare() error {
	parent := filepath.Dir(w.Dir)
	if err := os.MkdirAll(filepath.Dir(parent), 0o755); err != nil {
		return err
	}
	// The parent has to be searchable by the service, whatever the umask was.
	if err := os.Mkdir(parent, 0o755); err == nil {
		if err := os.Chmod(parent, 0o755); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := os.Lstat(w.Dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(w.Dir, 0o700); err != nil {
			return err
		}
		if err := os.Lchown(w.Dir, w.UID, w.GID); err != nil {
			return err
		}
		return os.Chmod(w.Dir, 0o750)
	case err != nil:
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if ok && st.IsDir() && int(sys.Uid) == w.UID && int(sys.Gid) == w.GID && st.Mode().Perm() == 0o750 {
		return nil
	}
	pst, perr := os.Lstat(parent)
	if perr != nil {
		return perr
	}
	psys, pok := pst.Sys().(*syscall.Stat_t)
	if !ok || !st.IsDir() || int(sys.Uid) != w.UID || !pok || !pst.IsDir() || int(psys.Uid) != w.UID || pst.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not a directory of root's below %s; it was not changed", w.Dir, parent)
	}
	if err := os.Lchown(w.Dir, w.UID, w.GID); err != nil {
		return err
	}
	return os.Chmod(w.Dir, 0o750)
}

// write replaces a file atomically: a temporary file, owner and mode before any byte, fsync,
// rename, fsync of the directory.
func (w Writer) write(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := w.prepare(); err != nil {
		return err
	}
	tmp := filepath.Join(w.Dir, fmt.Sprintf(".%s.%d.tmp", name, os.Getpid()))
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	err = f.Chown(w.UID, w.GID)
	if err == nil {
		err = f.Chmod(0o640)
	}
	if err == nil {
		_, err = f.Write(append(b, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(w.Dir, name)); err != nil {
		return err
	}
	d, err := os.Open(w.Dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// load reads root's own record; a missing or damaged one starts again.
func (w Writer) load() *Record {
	r, err := ReadRecord(hostbase.OSFS{}, w.Dir, uint32(w.UID), uint32(w.GID))
	if err != nil {
		return &Record{Format: recordFormat}
	}
	return r
}

// Begin adds a running entry. The caller holds the helper's alive lock, so an older entry
// that still says running has no helper any more: interrupted by a restart of the server,
// and unknown when the server has not restarted since.
func (w Writer) Begin(e Entry) error {
	r := w.load()
	for i := range r.Jobs {
		if r.Jobs[i].State == StateRunning {
			state := StateUnknown
			if r.Jobs[i].BootID != "" && e.BootID != "" && r.Jobs[i].BootID != e.BootID {
				state = StateInterrupted
			}
			r.Jobs[i].State, r.Jobs[i].FinishedAt = state, e.StartedAt
		}
	}
	e.State = StateRunning
	r.Jobs = append(r.Jobs, e)
	if len(r.Jobs) > maxEntries {
		r.Jobs = r.Jobs[len(r.Jobs)-maxEntries:]
	}
	if err := w.write(RecordFile, r); err != nil {
		return err
	}
	w.pruneResults(r)
	return nil
}

// End writes a job's end state.
func (w Writer) End(id, state, reason string, at time.Time, detail ...string) error {
	r := w.load()
	for i := range r.Jobs {
		if r.Jobs[i].ID == id {
			r.Jobs[i].State, r.Jobs[i].Reason, r.Jobs[i].FinishedAt = state, reason, at
			if len(detail) > 0 && ValidDetail(detail[0]) {
				r.Jobs[i].Detail = detail[0]
			}
			return w.write(RecordFile, r)
		}
	}
	return errors.New("the job is not in the record")
}

// Found records what a repair is about to put right, so that it is known also when the job
// does not end.
func (w Writer) Found(id string, found []string) error {
	r := w.load()
	for i := range r.Jobs {
		if r.Jobs[i].ID == id {
			r.Jobs[i].Found = found
			return w.write(RecordFile, r)
		}
	}
	return errors.New("the job is not in the record")
}

// Has says the record already holds a job with this id.
func (w Writer) Has(id string) bool {
	_, _, ok := w.load().Find(id)
	return ok
}

// WriteSetup records the outcome of turning the helpers on.
func (w Writer) WriteSetup(s Setup) error {
	s.Format = recordFormat
	return w.write(SetupFile, s)
}

// read reads one of root's files: the directory and the file are real entries of uid and
// gid with modes 0750 and 0640, and the content is one JSON value. A field that a
// later version adds is passed over: after going back to this version the rest still counts.
func read(fsys hostbase.FS, dir, name string, uid, gid uint32, v any) error {
	return readLimited(fsys, dir, name, uid, gid, maxFile, v)
}

// readLimited is read with another largest size.
func readLimited(fsys hostbase.FS, dir, name string, uid, gid uint32, limit int, v any) error {
	for path, mode := range map[string]os.FileMode{dir: 0o750, dir + "/" + name: 0o640} {
		st, err := fsys.Lstat(path)
		if err != nil {
			return err
		}
		if (mode == 0o750) != st.IsDir() || mode == 0o640 && !st.IsRegular() || st.UID != uid || st.GID != gid || st.Mode.Perm() != mode {
			return errors.New("the record of the server's jobs is not what root writes")
		}
	}
	b, err := fsys.ReadFileNoFollow(dir+"/"+name, limit)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if len(bytes.TrimSpace(b[dec.InputOffset():])) != 0 {
		return errors.New("more than one value in the file")
	}
	return nil
}

// ReadRecord reads last.json.
func ReadRecord(fsys hostbase.FS, dir string, uid, gid uint32) (*Record, error) {
	var r Record
	if err := read(fsys, dir, RecordFile, uid, gid, &r); err != nil {
		return nil, err
	}
	return &r, r.valid()
}

// ReadSetup reads setup.json.
func ReadSetup(fsys hostbase.FS, dir string, uid, gid uint32) (*Setup, error) {
	var s Setup
	if err := read(fsys, dir, SetupFile, uid, gid, &s); err != nil {
		return nil, err
	}
	return &s, s.valid()
}

// Decide is the table of D3: what the service may say about the job with this id. alive says
// a helper holds its lock; bootID is this boot's. A record that is missing, foreign or cut
// (rec nil) says nothing: unknown.
func Decide(rec *Record, id, bootID string, alive bool) (string, Entry) {
	if rec == nil {
		return StateUnknown, Entry{}
	}
	e, newest, ok := rec.Find(id)
	switch {
	case !ok:
		return StateUnknown, e
	case e.State != StateRunning:
		return e.State, e
	case bootID != "" && e.BootID != "" && e.BootID != bootID:
		return StateInterrupted, e
	case alive && newest && bootID != "" && e.BootID == bootID:
		return StateRunning, e
	}
	return StateUnknown, e
}

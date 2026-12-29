package statebackup

// The journal of a restore (plan 0054 D2): DATA/restore/journal.json says what is being put
// where, so that a stop at any point is finished or undone by the next start. No secret is in it.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// JournalFormat is the version of the journal's shape. A newer one is never read.
const JournalFormat = 1

// The kinds of a journal.
const (
	KindRestore = "restore"
	KindBack    = "back"
)

// The phases, in order. Done and returned are the ends.
const (
	PhaseStaged    = "staged"
	PhasePlacing   = "placing"
	PhaseTrial     = "trial"
	PhaseReturning = "returning"
	PhaseDone      = "done"
	PhaseReturned  = "returned"
)

// The items that are placed. The database's -wal is only ever on the old side.
const (
	ItemKeys = "keys"
	ItemPKI  = "pki"
	ItemDB   = store.FileName
	ItemWAL  = store.FileName + "-wal"
)

const keptPrefix = "pre-restore-"

// ErrJournal is a journal that cannot be read or is of a newer format. It is never taken for
// "no journal".
var ErrJournal = errors.New("statebackup: the restore journal in DATA/restore cannot be read")

// Journal is the record of one restore or go-back.
type Journal struct {
	Format   int    `json:"format"`
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Phase    string `json:"phase"`
	Attempts int    `json:"attempts,omitempty"`
	// What was restored and who asked, for the screen and the audit log.
	Source        string    `json:"source,omitempty"`
	BackupTime    time.Time `json:"backup_time,omitzero"`
	BackupVersion string    `json:"backup_version,omitempty"`
	By            string    `json:"by,omitempty"`
	// Job is the dashboard's job that wrote this journal; 0 for the console.
	Job int64 `json:"job,omitempty"`
	// Kept is the folder of DATA/backups that takes the replaced state. PrevKept and PrevAt are
	// the folder of the restore before this one, until this one is done.
	Kept     string    `json:"kept"`
	PrevKept string    `json:"prev_kept,omitempty"`
	PrevAt   time.Time `json:"prev_kept_at,omitzero"`
	// What each side has, by item: placing and returning go by these, not by what they find.
	Old     []string  `json:"old"`
	New     []string  `json:"new"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	Error   string    `json:"error,omitempty"`
}

// Finished says that nothing is left to do with it.
func (j *Journal) Finished() bool { return j.Phase == PhaseDone || j.Phase == PhaseReturned }

func (j *Journal) valid() bool {
	phases := []string{PhaseStaged, PhasePlacing, PhaseTrial, PhaseReturning, PhaseDone, PhaseReturned}
	if j.Format != JournalFormat || j.ID == "" || (j.Kind != KindRestore && j.Kind != KindBack) || !slices.Contains(phases, j.Phase) {
		return false
	}
	for _, name := range []string{j.Kept, j.PrevKept} {
		if name != "" && !keptName(name) {
			return false
		}
	}
	for _, it := range slices.Concat(j.Old, j.New) {
		if it != ItemKeys && it != ItemPKI && it != ItemDB && it != ItemWAL {
			return false
		}
	}
	return j.Kept != ""
}

// RestoreDir is DATA/restore.
func RestoreDir(data string) string { return filepath.Join(data, "restore") }

// NewDir holds the prepared state until it is placed.
func NewDir(data string) string { return filepath.Join(RestoreDir(data), "new") }

func journalPath(data string) string { return filepath.Join(RestoreDir(data), "journal.json") }

// ReadJournal reads the journal; nil when there is none.
func ReadJournal(data string) (*Journal, error) {
	f, err := os.Open(journalPath(data))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrJournal, err)
	}
	defer func() { _ = f.Close() }()
	var j Journal
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil || json.Unmarshal(b, &j) != nil || !j.valid() {
		return nil, ErrJournal
	}
	return &j, nil
}

// reserveSize is what is set aside before a restore starts, so that the journal can still be
// written when the disk fills up in the middle of it.
const reserveSize = 1 << 20

// ReserveFile is that file, in DATA/restore.
const ReserveFile = "reserve"

// JournalFault, set by tests only, stands in for the disk refusing a write of the journal.
var JournalFault func(data string, j *Journal) error

// WriteJournal writes it atomically and syncs the folder. A full disk is answered with the
// reserve: it is deleted and the write is tried once more.
func WriteJournal(data string, j *Journal) error {
	if j.Phase == PhaseStaged || j.Phase == PhasePlacing {
		if err := makeReserve(data); err != nil {
			return fmt.Errorf("statebackup: there is no room to restore safely: %w", err)
		}
	}
	err := writeJournal(data, j)
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		if os.Remove(filepath.Join(RestoreDir(data), ReserveFile)) == nil {
			err = writeJournal(data, j)
		}
	}
	return err
}

// makeReserve writes the reserve, once. Its bytes are written, not only its length.
func makeReserve(data string) error {
	p := filepath.Join(RestoreDir(data), ReserveFile)
	if fi, err := os.Lstat(p); err == nil && fi.Size() == reserveSize {
		return nil
	}
	if err := os.MkdirAll(RestoreDir(data), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(bytes.Repeat([]byte{'r'}, reserveSize))
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(p)
	}
	return err
}

func writeJournal(data string, j *Journal) error {
	if JournalFault != nil {
		if err := JournalFault(data, j); err != nil {
			return err
		}
	}
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	dir := RestoreDir(data)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".journal-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), journalPath(data)); err != nil {
		return err
	}
	if err := store.SyncDir(dir); err != nil {
		return err
	}
	return store.SyncDir(data)
}

// NewJournal makes the journal of a new restore or go-back: the items of the live state and of
// DATA/restore/new, and a kept folder that does not exist yet. The phase is staged; nothing
// is written.
func NewJournal(data, kind string, now time.Time) (*Journal, error) {
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	j := &Journal{Format: JournalFormat, ID: hex.EncodeToString(id), Kind: kind, Phase: PhaseStaged, Started: now.UTC()}
	for t := now.UTC(); ; t = t.Add(time.Millisecond) {
		j.Kept = keptPrefix + t.Format(nameTime)
		if _, err := os.Lstat(filepath.Join(data, "backups", j.Kept)); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return nil, err
		}
	}
	// The folder of the restore before stays the one to go back to should this one return.
	if before, err := ReadJournal(data); err == nil && before != nil {
		if prev := before.BackTarget(); prev != "" {
			j.PrevKept, j.PrevAt = prev, before.Ended
		}
	}
	var err error
	if j.Old, err = items(data, ItemKeys, ItemPKI, ItemDB, ItemWAL); err != nil {
		return nil, err
	}
	if j.New, err = items(NewDir(data), ItemKeys, ItemPKI, ItemDB); err != nil {
		return nil, err
	}
	if !slices.Contains(j.New, ItemDB) {
		return nil, errors.New("statebackup: the prepared state has no database")
	}
	return j, nil
}

func items(dir string, names ...string) ([]string, error) {
	var out []string
	for _, n := range names {
		there, err := exists(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		if there {
			out = append(out, n)
		}
	}
	return out, nil
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func keptName(name string) bool {
	stamp, ok := strings.CutPrefix(name, keptPrefix)
	if !ok {
		return false
	}
	t, err := time.Parse(nameTime, stamp)
	return err == nil && t.Format(nameTime) == stamp
}

// CheckKept is the path of a kept folder of that name: exactly pre-restore-<time>, a real
// directory in DATA/backups and no link.
func CheckKept(data, name string) (string, error) {
	if !keptName(name) {
		return "", errors.New("statebackup: not the name of a kept state")
	}
	p := filepath.Join(data, "backups", name)
	fi, err := os.Lstat(p)
	if err != nil {
		return "", fmt.Errorf("statebackup: the kept state %s: %w", name, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("statebackup: the kept state %s is not a folder", name)
	}
	return p, nil
}

// BackTarget is the kept folder that "go back" offers after this journal: the one this restore
// filled, or, when it returned by itself, the one of the restore before.
func (j *Journal) BackTarget() string {
	switch {
	case j.Phase == PhaseReturned:
		return j.PrevKept
	case j.Phase == PhaseDone && j.Kind == KindRestore:
		return j.Kept
	}
	return ""
}

// SetAsideJournal renames a journal that cannot be read, so that the console can go on. It is
// kept for a person to look at.
func SetAsideJournal(data string) error {
	p := journalPath(data)
	if err := os.Rename(p, p+".unreadable"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

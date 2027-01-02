package statebackup

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Extraction limits: what an archive may hold.
const (
	maxEntries   = 4096
	maxFactsSize = 64 << 10
	maxSmallFile = 4 << 20 // a key or certificate file
)

// Extract decrypts the archive read from r with the passphrase into dest (created
// 0700, must not exist) and returns its facts. Only the facts, serverdock.db,
// keys/<name>, keys/retired/<name> and pki/<path> are accepted, as regular files (0600) and directories
// (0700); links, absolute paths and ".." are refused. maxTotal bounds the bytes
// written. The whole archive is read once first: every chunk must authenticate, the
// stream must end with its final chunk, and the tag must match the MAC key derived
// from the passphrase (an archive forged with the public key alone is refused, M1).
// Only then is it read again and written to dest. On any error the caller removes
// dest.
func Extract(r io.ReadSeeker, passphrase, dest string, maxTotal int64) (Facts, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	check, _, hb, err := openArchive(br, passphrase)
	if err != nil {
		return Facts{}, err
	}
	if _, err := io.Copy(io.Discard, check); err != nil {
		return Facts{}, wrapRead(err)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return Facts{}, err
	}
	br.Reset(r)
	if _, again, err := ReadHeader(br); err != nil || string(again) != string(hb) {
		return Facts{}, ErrCorrupt // the file changed between the two reads
	}
	plain := &decReader{r: br, s: check.s, mac: newMAC(check.macKey, hb)}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return Facts{}, err
	}
	tr := tar.NewReader(plain)
	var facts Facts
	haveFacts, haveDB := false, false
	var total int64
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, ErrCorrupt) || errors.Is(err, ErrNotAuthentic) {
				return Facts{}, wrapRead(err)
			}
			return Facts{}, fmt.Errorf("statebackup: the archive's contents are not readable: %w", err)
		}
		if n >= maxEntries {
			return Facts{}, errors.New("statebackup: the archive holds too many files")
		}
		name, limit, err := allowedEntry(hdr)
		if err != nil {
			return Facts{}, err
		}
		if hdr.Typeflag == tar.TypeDir {
			continue // directories are made as files need them
		}
		if hdr.Size < 0 || (limit > 0 && hdr.Size > limit) {
			return Facts{}, fmt.Errorf("statebackup: %s in the archive is too large", name)
		}
		total += hdr.Size
		if total > maxTotal {
			return Facts{}, fmt.Errorf("%w to extract the archive", ErrNoSpace)
		}
		if name == factsName {
			b, err := io.ReadAll(io.LimitReader(tr, maxFactsSize+1))
			if err != nil {
				return Facts{}, wrapRead(err)
			}
			if err := json.Unmarshal(b, &facts); err != nil || facts.Format != 1 {
				return Facts{}, errors.New("statebackup: the archive's facts are not readable")
			}
			haveFacts = true
			continue
		}
		if err := writeEntry(dest, name, tr, hdr.Size); err != nil {
			return Facts{}, err
		}
		if name == dbName {
			haveDB = true
		}
	}
	// The tar end marker can come before the last chunk: read to the end, so the final
	// chunk is authenticated and nothing follows it.
	if _, err := io.Copy(io.Discard, plain); err != nil {
		return Facts{}, wrapRead(err)
	}
	if !haveFacts || !haveDB {
		return Facts{}, errors.New("statebackup: the archive does not hold a database and its facts")
	}
	return facts, nil
}

func wrapRead(err error) error {
	if errors.Is(err, ErrCorrupt) {
		return ErrCorrupt
	}
	if errors.Is(err, ErrNotAuthentic) {
		return ErrNotAuthentic
	}
	return fmt.Errorf("statebackup: reading the archive: %w", err)
}

// allowedEntry checks an entry's name and kind and returns its clean name and size
// limit (0 = only the total limit).
func allowedEntry(h *tar.Header) (string, int64, error) {
	n := h.Name
	bad := func() (string, int64, error) {
		return "", 0, fmt.Errorf("statebackup: the archive holds an entry that is not allowed (%q)", safeName(n))
	}
	if n == "" || strings.HasPrefix(n, "/") || strings.Contains(n, "\\") || strings.ContainsRune(n, 0) {
		return bad()
	}
	clean := path.Clean(strings.TrimSuffix(n, "/"))
	if clean != strings.TrimSuffix(n, "/") || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return bad()
	}
	switch h.Typeflag {
	case tar.TypeReg:
	case tar.TypeDir:
		if clean == "keys" || clean == "keys/retired" || clean == "pki" || strings.HasPrefix(clean, "pki/") {
			return clean, 0, nil
		}
		return bad()
	default:
		return bad()
	}
	switch {
	case clean == factsName:
		return clean, maxFactsSize, nil
	case clean == dbName:
		return clean, 0, nil
	case strings.HasPrefix(clean, "keys/") && !strings.Contains(strings.TrimPrefix(clean, "keys/"), "/"):
		return clean, maxSmallFile, nil
	case strings.HasPrefix(clean, "keys/retired/") && !strings.Contains(strings.TrimPrefix(clean, "keys/retired/"), "/"):
		// The retired master keys (plan 0033 D7): a restored database or an old S3 backup may need them.
		return clean, maxSmallFile, nil
	case strings.HasPrefix(clean, "pki/") && len(clean) > len("pki/"):
		return clean, maxSmallFile, nil
	}
	return bad()
}

func safeName(s string) string {
	if len(s) > 80 {
		s = s[:80]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// writeEntry writes one regular file under dest, making parent directories 0700. It
// never follows a link: every component is created here, inside a fresh dest.
func writeEntry(dest, name string, r io.Reader, size int64) error {
	p := filepath.Join(dest, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, size); err != nil {
		f.Close()
		return wrapRead(err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// tmpDir makes DATA/tmp (0700; wiped at every server start) and a fresh directory in it.
func tmpDir(data, prefix string) (string, error) {
	base := filepath.Join(data, "tmp")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, prefix)
}

// spaceFor checks there is room to extract an archive of size bytes into DATA and
// returns how many bytes extraction may write: the archive's plaintext is about its
// size, and a rehearsal copies the database once more.
func spaceFor(data string, size int64, free func(string) (uint64, error)) (int64, error) {
	if free == nil {
		free = store.FreeSpace
	}
	avail, err := free(data)
	if err != nil {
		return 0, fmt.Errorf("statebackup: checking free space: %w", err)
	}
	need := uint64(size)*5/2 + 64<<20
	if avail < need {
		return 0, fmt.Errorf("%w (%d MiB free, %d MiB needed)", ErrNoSpace, avail>>20, need>>20)
	}
	return int64(avail - 64<<20), nil
}

// Report is what a rehearsal found.
type Report struct {
	Facts        Facts  `json:"facts"`
	Integrity    string `json:"integrity"` // "ok" or SQLite's first message
	AuditOK      bool   `json:"audit_ok"`
	AuditBroken  int64  `json:"audit_broken_id,omitempty"`
	AuditRows    int64  `json:"audit_rows"`
	HeadMatches  bool   `json:"head_matches"`
	Restorable   bool   `json:"restorable"` // the schema is one this binary knows
	MigratedTo   int    `json:"migrated_to,omitempty"`
	MigrateError string `json:"migrate_error,omitempty"`
	PrepareError string `json:"prepare_error,omitempty"` // what a restore does to the database first
	// The servers a restore would revoke, or could not check, as Restored has them.
	ServersChecked     bool            `json:"servers_checked"`
	Revoked, Unchecked []RevokedServer `json:"-"`
}

// OK reports whether the rehearsal found nothing wrong.
func (r Report) OK() bool {
	return r.Integrity == "ok" && r.AuditOK && r.HeadMatches && r.Restorable && r.PrepareError == "" && r.MigrateError == ""
}

// RehearseConfig is what Rehearse needs.
type RehearseConfig struct {
	Data        string
	Archive     string
	Passphrase  string
	KnownSchema int
	FreeSpace   func(string) (uint64, error)
	// Inspect, when set, gets the extracted copy and the prepared and migrated scratch copy
	// of its database, both removed afterwards.
	Inspect func(ctx context.Context, copyDir, scratchDir string) error
}

// Rehearse extracts an archive into DATA/tmp (after a space check), opens the copy
// read-only and immutable, runs PRAGMA integrity_check and the audit chain check,
// compares the audit head with the archive's facts, prepares and migrates a scratch
// copy, and
// removes everything it wrote. The live data directory is never touched.
func Rehearse(ctx context.Context, cfg RehearseConfig) (Report, error) {
	f, err := os.Open(cfg.Archive)
	if err != nil {
		return Report{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Report{}, err
	}
	maxTotal, err := spaceFor(cfg.Data, st.Size(), cfg.FreeSpace)
	if err != nil {
		return Report{}, err
	}
	work, err := tmpDir(cfg.Data, "rehearse-")
	if err != nil {
		return Report{}, err
	}
	defer os.RemoveAll(work)
	copyDir := filepath.Join(work, "copy")
	facts, err := Extract(f, cfg.Passphrase, copyDir, maxTotal)
	if err != nil {
		return Report{}, err
	}
	return examine(ctx, cfg, work, facts)
}

// RehearseKept does the same for a state that a restore replaced; it needs no passphrase.
func RehearseKept(ctx context.Context, cfg RehearseConfig, name string) (Report, error) {
	kept, err := CheckKept(cfg.Data, name)
	if err != nil {
		return Report{}, err
	}
	// The kept state is written twice, on the disk the apps use too.
	if err := spaceForKept(cfg.Data, kept, cfg.FreeSpace); err != nil {
		return Report{}, err
	}
	work, err := tmpDir(cfg.Data, "rehearse-")
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	copyDir := filepath.Join(work, "copy")
	if err := os.Mkdir(copyDir, 0o700); err != nil {
		return Report{}, err
	}
	for _, item := range []string{ItemKeys, ItemPKI, ItemDB, ItemWAL} {
		if err := copyTree(filepath.Join(kept, item), filepath.Join(copyDir, item)); err != nil {
			return Report{}, fmt.Errorf("statebackup: copying the kept %s: %w", item, err)
		}
	}
	if err := MergeWAL(ctx, copyDir); err != nil {
		return Report{}, err
	}
	at, _ := time.Parse(nameTime, strings.TrimPrefix(name, keptPrefix))
	// The schema is the copy's own: one from a newer ServerDock is said to be that.
	facts, err := keptFacts(ctx, copyDir, at)
	if errors.Is(err, store.ErrNewer) {
		return Report{Facts: Facts{Created: at}}, nil // not restorable
	}
	if err != nil {
		return Report{}, fmt.Errorf("statebackup: the kept database: %w", err)
	}
	facts.kept = true
	return examine(ctx, cfg, work, facts)
}

// examine checks, prepares and migrates what is in work/copy.
func examine(ctx context.Context, cfg RehearseConfig, work string, facts Facts) (Report, error) {
	copyDir := filepath.Join(work, "copy")
	rep := Report{Facts: facts, Restorable: facts.Schema <= cfg.KnownSchema}
	if !rep.Restorable {
		return rep, nil
	}
	ro, err := store.OpenReadOnly(copyDir, store.ReadOnlyOptions{Immutable: true})
	if err != nil {
		return rep, fmt.Errorf("statebackup: the archived database could not be opened: %w", err)
	}
	if err := ro.DB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&rep.Integrity); err != nil {
		ro.Close()
		return rep, err
	}
	if err := store.CheckSchema(ctx, ro.DB); err != nil {
		ro.Close()
		return rep, err
	}
	vr, err := audit.Verify(ctx, ro.DB)
	ro.Close()
	if err != nil {
		return rep, err
	}
	rep.AuditOK, rep.AuditBroken, rep.AuditRows = vr.OK, vr.BrokenID, vr.Rows
	head := audit.Head{Hash: vr.Head, Count: vr.Rows}
	rep.HeadMatches = facts.kept || head.HashHex() == facts.AuditHead && vr.Rows == facts.AuditRows
	// Prepare and migrate a scratch copy, as a restore followed by a start would.
	scratch := filepath.Join(work, "scratch")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return rep, err
	}
	if err := copyFile(filepath.Join(copyDir, dbName), filepath.Join(scratch, dbName)); err != nil {
		return rep, err
	}
	current, checked, rerr := currentCerts(ctx, cfg.Data, copyDir)
	if rerr != nil {
		return rep, fmt.Errorf("which server certificates are current could not be read: %w", rerr)
	}
	rep.ServersChecked = checked
	now := time.Now()
	if _, _, err := prepareRestored(ctx, filepath.Join(scratch, dbName), now, facts.Created, func(tx *sql.Tx) error {
		named, err := checkServers(ctx, tx, current, checked, now)
		if checked {
			rep.Revoked = named
		} else {
			rep.Unchecked = named
		}
		return err
	}, nil); err != nil {
		rep.PrepareError = err.Error()
		return rep, nil
	}
	// The copy is thrown away: no third one before it is migrated.
	s, err := store.OpenWith(ctx, scratch, store.Options{SkipPreMigrateBackup: true, FreeSpace: cfg.FreeSpace})
	if err != nil {
		rep.MigrateError = err.Error()
		return rep, nil
	}
	rep.MigratedTo = store.KnownSchema()
	_ = s.Close()
	if cfg.Inspect != nil {
		if err := cfg.Inspect(ctx, copyDir, scratch); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	// Synced here: syncTree syncs folders only, and a kept state is copied with this.
	return errors.Join(out.Sync(), out.Close())
}

// checkSchema refuses the database in dir when it has parts that ServerDock did not make.
func checkSchema(ctx context.Context, dir string) error {
	ro, err := store.OpenReadOnly(dir, store.ReadOnlyOptions{Immutable: true})
	if err != nil {
		return fmt.Errorf("statebackup: the database could not be opened: %w", err)
	}
	defer func() { _ = ro.Close() }()
	return store.CheckSchema(ctx, ro.DB)
}

// ErrNewerSchema is returned by Restore for an archive whose schema is newer than
// this binary knows.
var ErrNewerSchema = errors.New("statebackup: the archive's database is newer than this ServerDock; restore it with the version that made it (or a newer one)")

// RestoreConfig is what Restore needs. The caller holds the data-directory lock
// (store.Lock) and has no database open.
type RestoreConfig struct {
	Data        string
	Archive     string
	Passphrase  string
	KnownSchema int
	Now         func() time.Time
	FreeSpace   func(string) (uint64, error)
	// By is the person who asked, for the audit row; "" is the console.
	By string
	// LiveIsHealthy is set by the running server: a failed read of the live database then
	// stops the restore. The console, which also restores over a broken one, leaves it off.
	LiveIsHealthy bool
	// atStep, set by a test, is called at each point of the restore where it can stop.
	atStep func(step string) error
}

// The points at which a test stops a restore.
const (
	stepPrepared       = "prepared"
	stepKeysMoved      = "keys_moved"
	stepKeysPlaced     = "keys_placed"
	stepBeforeDatabase = "before_database"
	stepDone           = "done"
)

func (c RestoreConfig) step(name string) error {
	if c.atStep == nil {
		return nil
	}
	return c.atStep(name)
}

// Restored is the result of Restore.
type Restored struct {
	Facts Facts
	// Kept is where the replaced database, keys and certificates were moved
	// (DATA/backups/pre-restore-<utc>), "" when there was nothing to keep.
	Kept string
	// Ended counts what the restore took away from the archive's database.
	Ended Ended
	// ServersChecked says that the replaced database told which server certificates are
	// current; Revoked names the servers of the archive that were revoked for that, and
	// Unchecked the enrolled ones when it did not.
	ServersChecked     bool
	Revoked, Unchecked []RevokedServer
	// Retired are the replaced master keys that were kept, AuditID the audit row.
	Retired     []string
	RetireError string
	AuditID     int64

	// What RaiseNewIDs needs: the times of the first pass and the counters it set.
	now, created time.Time
	raised       map[string]int64
}

// Ended counts what a restore ended.
type Ended struct {
	Sessions    int64 `json:"sessions_ended"`
	Invitations int64 `json:"invitations_deleted"`
	Tokens      int64 `json:"tokens_revoked"`
	Jobs        int64 `json:"jobs_cancelled"`
	Enrolments  int64 `json:"enrolments_cleared"`
	// Plan 0047: phones that get no more messages until they are set up again, and terminals
	// the copy had open.
	PushDevices int64 `json:"push_devices_deleted,omitempty"`
	Terminals   int64 `json:"terminals_ended,omitempty"`
	// CloudflareHold: the archive has a Cloudflare zone or a tunnel, and ServerDock changes
	// nothing at Cloudflare until an administrator confirms this machine (plan 0041).
	CloudflareHold bool `json:"cloudflare_hold,omitempty"`
	// Maintenance is how many apps from templates were put into maintenance.
	Maintenance int64 `json:"template_apps_in_maintenance,omitempty"`
	// Unclaimed is how many apps from templates count as not claimed again.
	Unclaimed int64 `json:"template_apps_unclaimed,omitempty"`
	// Previews is how many open previews are removed.
	Previews int64 `json:"previews_removed,omitempty"`
}

// RaiseNewIDs raises the counters of the tables that the migrations after the
// restore made or rebuilt. The database is the restored one, migrated.
func (r Restored) RaiseNewIDs(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := raiseIDs(ctx, tx, r.now, r.created, r.raised, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// Restore puts an archive's database, keys and certificates in place: Stage, then Place under
// the journal, so that a stop at any point is finished by the next start or undone by the next
// restore. It moves what it replaces to DATA/backups/pre-restore-<utc>/. Nothing is destroyed.
func Restore(ctx context.Context, cfg RestoreConfig) (Restored, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	// A restore that was left unfinished is returned first: its kept folder holds the original
	// state, which must be the live one again before anything else is done.
	if err := Abandon(cfg.Data, cfg.Now()); err != nil {
		return Restored{}, fmt.Errorf("statebackup: the unfinished restore could not be undone: %w", err)
	}
	out, err := Stage(ctx, cfg)
	if err != nil {
		_ = os.RemoveAll(NewDir(cfg.Data))
		return out, err
	}
	return apply(ctx, cfg, out, KindRestore)
}

// apply places a staged state under a journal, at once, as the console does.
func apply(_ context.Context, cfg RestoreConfig, out Restored, kind string) (Restored, error) {
	if err := cfg.step(stepPrepared); err != nil {
		return out, err
	}
	journal, err := NewJournal(cfg.Data, kind, out.now)
	if err != nil {
		return out, err
	}
	journal.Source, journal.BackupTime, journal.BackupVersion = SourceConsole, out.Facts.Created, out.Facts.Version
	journal.Phase = PhasePlacing
	if err := syncTree(NewDir(cfg.Data)); err != nil {
		return out, err
	}
	if err := WriteJournal(cfg.Data, journal); err != nil {
		return out, err
	}
	kept := filepath.Join(cfg.Data, "backups", journal.Kept)
	err = Place(cfg.Data, journal, func(point string) error {
		if point == stepKeysMoved || point == stepKeysPlaced || point == stepBeforeDatabase || point == stepDone {
			return cfg.step(point)
		}
		return nil
	})
	if len(journal.Old) > 0 {
		if there, _ := exists(kept); there {
			out.Kept = kept
		}
	}
	if err != nil {
		return out, err
	}
	journal.Phase, journal.Ended = PhaseDone, cfg.Now().UTC()
	if err := WriteJournal(cfg.Data, journal); err != nil {
		return out, err
	}
	if len(journal.Old) == 0 {
		_ = os.Remove(kept) // empty
	}
	_ = os.RemoveAll(NewDir(cfg.Data))
	return out, nil
}

// Abandon returns the state that an unfinished journal was replacing and ends it. Without one
// it does nothing. The caller holds the data-directory lock and has no database open.
func Abandon(data string, now time.Time) error {
	j, err := ReadJournal(data)
	if err != nil || j == nil || j.Finished() {
		return err
	}
	j.Phase = PhaseReturning
	if err := WriteJournal(data, j); err != nil {
		return err
	}
	if err := Return(data, j, nil); err != nil {
		return err
	}
	j.Phase, j.Ended = PhaseReturned, now.UTC()
	if err := WriteJournal(data, j); err != nil {
		return err
	}
	return os.RemoveAll(NewDir(data))
}

// Stage prepares the state of an archive in DATA/restore/new: decrypted, checked, and its
// database made safe to serve. Nothing that is live is changed. On an error the caller removes
// DATA/restore/new.
func Stage(ctx context.Context, cfg RestoreConfig) (Restored, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	f, err := os.Open(cfg.Archive)
	if err != nil {
		return Restored{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Restored{}, err
	}
	maxTotal, err := spaceFor(cfg.Data, st.Size(), cfg.FreeSpace)
	if err != nil {
		return Restored{}, err
	}
	if err := sameFileSystem(cfg.Data); err != nil {
		return Restored{}, err
	}
	src := NewDir(cfg.Data)
	if err := os.RemoveAll(src); err != nil {
		return Restored{}, err
	}
	if err := os.MkdirAll(RestoreDir(cfg.Data), 0o700); err != nil {
		return Restored{}, err
	}
	facts, err := Extract(f, cfg.Passphrase, src, maxTotal)
	if err != nil {
		return Restored{}, err
	}
	if facts.Schema > cfg.KnownSchema {
		return Restored{Facts: facts}, fmt.Errorf("%w (archive schema %d, this ServerDock knows %d)", ErrNewerSchema, facts.Schema, cfg.KnownSchema)
	}
	ro, err := store.OpenReadOnly(src, store.ReadOnlyOptions{Immutable: true})
	if err != nil {
		return Restored{Facts: facts}, fmt.Errorf("statebackup: the archived database could not be opened: %w", err)
	}
	var qc string
	qerr := ro.DB.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&qc)
	ro.Close()
	if qerr != nil || qc != "ok" {
		return Restored{Facts: facts}, fmt.Errorf("statebackup: the archived database failed its integrity check (%s %v)", qc, qerr)
	}
	out, err := prepareStaged(ctx, cfg, src, facts.Created, facts)
	out.Facts = facts
	if err != nil {
		return out, fmt.Errorf("statebackup: preparing the archived database: %w; nothing was changed", err)
	}
	return out, nil
}

// prepareStaged finishes the state in src, a private copy, so that putting it in place is all
// that is left (plan 0054 D1 step 3): the database is made safe to serve beside the live state
// in cfg.Data and migrated, the id counters are raised, the replaced master keys are kept as
// retired ones, and the restore is written into its audit log. created is when the state in
// src was made, facts what is recorded about it.
func prepareStaged(ctx context.Context, cfg RestoreConfig, src string, created time.Time, facts Facts) (Restored, error) {
	now := cfg.Now()
	current, checked, rerr := currentCerts(ctx, cfg.Data, src)
	if rerr != nil && cfg.LiveIsHealthy {
		// In the running server the live database is open and healthy: a read that failed
		// must not let a revoked server's old certificate back in.
		return Restored{}, fmt.Errorf("which server certificates are current could not be read: %w", rerr)
	}
	floor, ferr := liveCounters(ctx, cfg.Data)
	if ferr != nil && cfg.LiveIsHealthy {
		return Restored{}, fmt.Errorf("the id counters of the current database could not be read: %w", ferr)
	}
	var revoked, unchecked []RevokedServer
	db := filepath.Join(src, dbName)
	// Before anything writes to it: a trigger of the file would run with the first change.
	if err := checkSchema(ctx, src); err != nil {
		return Restored{}, err
	}
	ended, raised, err := prepareRestored(ctx, db, now, created, func(tx *sql.Tx) (err error) {
		named, err := checkServers(ctx, tx, current, checked, now)
		if checked {
			revoked = named
		} else {
			unchecked = named
		}
		return err
	}, floor)
	if err != nil {
		return Restored{}, err
	}
	out := Restored{now: now, created: created, raised: raised, Facts: facts, Ended: ended, ServersChecked: checked, Revoked: revoked, Unchecked: unchecked}

	st, err := store.OpenWith(ctx, src, store.Options{SkipPreMigrateBackup: true, FreeSpace: cfg.FreeSpace})
	if err != nil {
		return out, fmt.Errorf("bringing the database to this version: %w", err)
	}
	defer func() { _ = st.Close() }()
	if err := out.RaiseNewIDs(ctx, st.W); err != nil {
		return out, fmt.Errorf("raising the id counters of new tables: %w", err)
	}
	// Plan 0033 D8: what was sealed with the replaced key stays readable.
	if there, err := exists(filepath.Join(cfg.Data, ItemKeys)); err == nil && there {
		if out.Retired, err = secretbox.RetireReplacedKeys(src, filepath.Join(cfg.Data, ItemKeys)); err != nil {
			// The console also restores over a broken install; the server over a healthy one.
			if cfg.LiveIsHealthy {
				return out, fmt.Errorf("keeping the current master key: %w", err)
			}
			out.RetireError = err.Error()
		}
	}
	if out.AuditID, err = recordRestore(ctx, st, cfg, out); err != nil {
		return out, fmt.Errorf("writing the audit row: %w", err)
	}
	if err := st.Close(); err != nil {
		return out, err
	}
	if err := MergeWAL(ctx, src); err != nil {
		return out, err
	}
	return out, nil
}

// restoreRecord is what the audit row of a restore says.
type restoreRecord struct {
	Archive   string    `json:"archive"`
	Created   time.Time `json:"created"`
	Version   string    `json:"version"`
	Schema    int       `json:"schema"`
	AuditHead string    `json:"audit_head"`
	AuditRows int64     `json:"audit_rows"`
	// The head and length of the log that was replaced, when it could be read.
	ReplacedHead string `json:"replaced_audit_head,omitempty"`
	ReplacedRows int64  `json:"replaced_audit_rows,omitempty"`
	Ended        Ended  `json:"ended"`
	// Why servers are revoked afterwards, or why none was.
	ServersChecked bool     `json:"server_certs_checked"`
	ServersRevoked []string `json:"servers_revoked,omitempty"`
	// Who asked for it from the dashboard, by the replaced database: the restored one may
	// give the same id to somebody else.
	By string `json:"by,omitempty"`
}

// ActionRecorded is the audit row's action.
const ActionRecorded = "state.restore_recorded"

// recordRestore writes the restore into the restored database's audit log, before it is put
// in place: a restore that is in place is a restore that is recorded.
func recordRestore(ctx context.Context, st *store.Store, cfg RestoreConfig, r Restored) (int64, error) {
	name := filepath.Base(cfg.Archive)
	rec := restoreRecord{Archive: name, Created: r.Facts.Created, Version: r.Facts.Version, Schema: r.Facts.Schema,
		AuditHead: r.Facts.AuditHead, AuditRows: r.Facts.AuditRows, Ended: r.Ended, ServersChecked: r.ServersChecked}
	for _, s := range r.Revoked {
		rec.ServersRevoked = append(rec.ServersRevoked, s.Name)
	}
	same := false
	if ro, err := store.OpenReadOnly(cfg.Data, store.ReadOnlyOptions{}); err == nil {
		if head, err := audit.ReadHead(ctx, ro.DB); err == nil {
			rec.ReplacedHead, rec.ReplacedRows = head.HashHex(), head.Count
		}
		if cfg.By != "" {
			const q = `SELECT username, created_at FROM users WHERE id = ?`
			var name, made, thenName, thenMade string
			if err := ro.DB.QueryRowContext(ctx, q, cfg.By).Scan(&name, &made); err == nil {
				rec.By = name
				same = st.R.QueryRowContext(ctx, q, cfg.By).Scan(&thenName, &thenMade) == nil && thenName == name && thenMade == made
			}
		}
		_ = ro.Close()
	}
	args, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}
	log, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		return 0, err
	}
	kind, actor := "system", "system"
	if same {
		kind, actor = "user", cfg.By
	}
	e := audit.Entry{ActorKind: kind, ActorID: actor, Action: ActionRecorded, Target: "state archive " + name,
		Risk: "mutate", Phase: audit.PhaseIntent, ArgsJSON: string(args), Result: audit.ResultPending}
	id, err := log.Append(ctx, e)
	if err != nil {
		return 0, err
	}
	e.Phase, e.IntentID, e.Result, e.ArgsJSON = audit.PhaseOutcome, id, audit.ResultOK, ""
	_, err = log.Append(ctx, e)
	return id, err
}

// SyncPrepared syncs the folders of the prepared state, before the journal says it is there.
func SyncPrepared(data string) error { return syncTree(NewDir(data)) }

// syncTree syncs every folder under dir, and dir. It syncs no file: whatever writes a file into
// a prepared state (writeEntry, copyFile, SQLite) must have synced it itself.
func syncTree(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return store.SyncDir(p)
	})
}

// restoreCancelReason is what a job cancelled by a restore says about itself.
const restoreCancelReason = "cancelled by a state restore"

const loadCancelReason = "This load was under way when the state backup was made. ServerDock was restored from it and does not take the load up again: nothing of the database or volume was changed for it now."

// prepareRestored changes the database file at path, a private copy, before it goes
// into service (plan 0039 F). The archive's schema may be older than this binary's,
// so what it does not have is skipped. The copy is closed with no -wal left, because
// store.RestoreSnapshot moves only the main file.
func prepareRestored(ctx context.Context, path string, now, created time.Time, more func(*sql.Tx) error, floor map[string]int64) (ended Ended, raised map[string]int64, err error) {
	// journal_mode(DELETE): everything ends up in the one file. secure_delete as the
	// store does: the deleted session and token rows must not stay readable.
	q := url.Values{"_pragma": {"journal_mode(DELETE)", "synchronous(FULL)", "foreign_keys(1)", "secure_delete(ON)"}}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String())
	if err != nil {
		return ended, nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ended, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if raised, err = raiseIDs(ctx, tx, now, created, nil, floor); err != nil {
		return ended, nil, fmt.Errorf("raising the id counters: %w", err)
	}
	// Containers that the archive's database had noted as stopped by a deploy are not today's.
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key LIKE 'restore_stopped:%'`); err != nil {
		return ended, nil, err
	}
	if err := markOutside(ctx, tx, raised); err != nil {
		return ended, nil, fmt.Errorf("marking what was made before the restore: %w", err)
	}
	if ended, err = endOldAccess(ctx, tx, now); err != nil {
		return ended, nil, fmt.Errorf("ending old sessions, tokens and jobs: %w", err)
	}
	if err := more(tx); err != nil {
		return ended, nil, fmt.Errorf("revoking servers with old certificates: %w", err)
	}
	if ended.Previews, err = removePreviews(ctx, tx, now); err != nil {
		return ended, nil, fmt.Errorf("ending the previews: %w", err)
	}
	held, err := holdCloudflare(ctx, tx, now)
	if err != nil {
		return ended, nil, fmt.Errorf("holding the Cloudflare changes: %w", err)
	}
	ended.CloudflareHold = held
	if err := KeepVolumesTx(ctx, tx, now); err != nil {
		return ended, nil, fmt.Errorf("keeping the volumes: %w", err)
	}
	if err := endPushProofs(ctx, tx); err != nil {
		return ended, nil, fmt.Errorf("ending the proofs of missed pushes: %w", err)
	}
	if err := markRestored(ctx, tx, now); err != nil {
		return ended, nil, fmt.Errorf("marking the copy as restored: %w", err)
	}
	if err := holdRestoredPorts(ctx, tx, now); err != nil {
		return ended, nil, fmt.Errorf("holding the public ports: %w", err)
	}
	if ended.Maintenance, ended.Unclaimed, err = holdTemplateApps(ctx, tx); err != nil {
		return ended, nil, fmt.Errorf("closing the apps from templates: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ended, nil, err
	}
	if err := db.Close(); err != nil {
		return ended, nil, err
	}
	if _, err := os.Lstat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		return ended, nil, fmt.Errorf("a write-ahead log was left beside the copy (%v)", err)
	}
	return ended, raised, nil
}

func hasTable(ctx context.Context, tx *sql.Tx, table string) (there bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&there)
	return there, err
}

// removePreviews sets every open preview to be removed (plan 0045): they are made to be
// thrown away, and the archive does not say what their volumes hold by now. A push or
// Create preview makes one again. The removal takes only what carries its services' labels.
func removePreviews(ctx context.Context, tx *sql.Tx, now time.Time) (int64, error) {
	if ok, err := hasTable(ctx, tx, "previews"); err != nil || !ok {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE previews SET state = 'removing', reason_code = 'restored', reason = NULL, updated_at = ?
		WHERE state NOT IN ('closed', 'removing') OR state = 'removing' AND reason_code = 'reopened'`, now.UTC().Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// holdTemplateApps makes every claimed first account of an app from a template unclaimed
// again, and puts into maintenance those that stand in public with no site login (plan 0044,
// E). The archive has no volumes: on a new machine such an app starts empty, and its first
// account is open to whoever comes first. It says how many services went into maintenance
// and how many projects are unclaimed.
func holdTemplateApps(ctx context.Context, tx *sql.Tx) (closed, unclaimed int64, err error) {
	if ok, err := hasTable(ctx, tx, "compose_stacks"); err != nil || !ok {
		return 0, 0, err
	}
	// An app already in maintenance counts: its maintenance can be ended any time.
	res, err := tx.ExecContext(ctx, `UPDATE services SET maintenance = 1, maintenance_message = 'Closed after a restore of the server, until its administrator has checked it.'
		WHERE project_id IN (SELECT project_id FROM compose_stacks WHERE source = 'template' AND account = 'claimed')
		AND (public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains d WHERE d.service_id = services.id))
		AND NOT EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = services.id)`)
	if err != nil {
		return 0, 0, err
	}
	if closed, err = res.RowsAffected(); err != nil {
		return 0, 0, err
	}
	if res, err = tx.ExecContext(ctx, `UPDATE compose_stacks SET account = 'unclaimed' WHERE source = 'template' AND account = 'claimed'`); err != nil {
		return 0, 0, err
	}
	unclaimed, err = res.RowsAffected()
	return closed, unclaimed, err
}

// endPushProofs makes a restored state catch up no missed push by itself (plan 0066 E1):
// what it proved and had seen is from another time.
func endPushProofs(ctx context.Context, tx *sql.Tx) error {
	var there bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('git_sources') WHERE name = 'push_proven_at')`).Scan(&there); err != nil || !there {
		return err // an archive from before it
	}
	_, err := tx.ExecContext(ctx, `UPDATE git_sources SET push_proven_at = NULL, seen_sha = NULL`)
	return err
}

// VolumesRestoredKey is the meta row that says when a state archive was last put back.
// ServerDock removes no spare volume from before it by itself (plan 0042). Nothing deletes it.
const VolumesRestoredKey = "volumes_restored_at"

// KeepVolumesTx changes the copy so that no volume is removed because of old records (plan
// 0042). They are from another time than Docker's volumes: one they call filling, ready or
// failed may since have become the one the app runs on. Each such row becomes found, so that a
// person decides.
func KeepVolumesTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if ok, err := hasTable(ctx, tx, "meta"); err != nil || !ok {
		return err
	}
	at := jobs.FormatTime(now)
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, VolumesRestoredKey, at); err != nil {
		return err
	}
	if ok, err := hasTable(ctx, tx, "spare_volumes"); err != nil || !ok {
		return err // an archive from before spare volumes
	}
	// One that was being filled, or whose filling failed, may hold half the data: marked.
	_, err := tx.ExecContext(ctx, `UPDATE spare_volumes SET error = CASE WHEN state IN ('filling', 'failed') OR error = ? THEN ? END,
		state = 'found', reason = 'found', job_id = NULL, since = ? WHERE state IN ('filling', 'ready', 'failed')`, store.VolumeWasFilling, store.VolumeWasFilling, at)
	return err
}

// RestoredAtKey is the meta row that a state restore writes into the copy (plan 0046). The next
// start holds every app with a live version and ends the open moves, then removes the row, in
// one transaction (deploy.HoldRestored), so a stop in between loses nothing.
const RestoredAtKey = "restored_at"

func markRestored(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if ok, err := hasTable(ctx, tx, "meta"); err != nil || !ok {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, RestoredAtKey, jobs.FormatTime(now))
	return err
}

// holdCloudflare sets the hold of plan 0041 in the copy, before it is put in place: a restore
// that stops at any point leaves either the old database or a held one. A copy passes every
// ownership check of the live install, so it must not change that install's records. An
// archive with no zone and no tunnel has nothing to change and gets no hold (a hold it carried
// is dropped). used says whether the hold is set, for the console and the audit row.
func holdCloudflare(ctx context.Context, tx *sql.Tx, now time.Time) (used bool, err error) {
	if ok, err := hasTable(ctx, tx, "meta"); err != nil || !ok {
		return false, err
	}
	for _, table := range []string{"dns_zones", "tunnels"} {
		ok, err := hasTable(ctx, tx, table)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			return false, err
		}
		used = used || n > 0
	}
	if !used {
		return false, domainstore.EndHoldTx(ctx, tx)
	}
	return true, domainstore.SetHoldTx(ctx, tx, now)
}

// raiseIDs raises every AUTOINCREMENT counter and returns what it set. Docker names
// and labels carry these ids, and the archive brings its old counters back: without
// this a new app could get the id of one made after the archive, and start on its
// volume. The time in seconds is above what any install has counted to, and needs
// nothing from the database being replaced, which may be lost. A table named in done
// gets that value again (a later migration may have dropped its counter). floor holds the
// counters of the database being replaced, when it could be read: each table goes past its own.
func raiseIDs(ctx context.Context, tx *sql.Tx, now, created time.Time, done, floor map[string]int64) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND instr(upper(sql), 'AUTOINCREMENT') > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		tables = append(tables, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	raised := map[string]int64{}
	for _, n := range tables {
		to, ok := done[n]
		if !ok {
			// A table that never had a row has no counter yet.
			var seq int64
			if err := tx.QueryRowContext(ctx, `SELECT ifnull((SELECT seq FROM sqlite_sequence WHERE name = ?), 0)`, n).Scan(&seq); err != nil {
				return nil, err
			}
			if to, err = nextID(max(seq, floor[n]), now.Unix(), created.Unix()); err != nil {
				return nil, err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = max(seq, ?) WHERE name = ?`, to, n)
		if err != nil {
			return nil, err
		}
		if set, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if set == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)`, n, to); err != nil {
				return nil, err
			}
		}
		raised[n] = to
	}
	return raised, nil
}

// idGap bounds the random step of nextID. Ids stay far below the 18 digits the
// names and labels allow, after any number of restores.
const idGap = 1 << 31

// nextID is where a counter goes on. Normally that is the time. A counter or an
// archive that is ahead of the clock (a fast clock made it) would give the same value
// on every restore, so it goes on from there by a random step. Ids could repeat only if
// the clock at a second restore of the same archive is set back to within seconds of the
// first one's.
func nextID(seq, now, created int64) (int64, error) {
	high := max(seq, created)
	if high < now {
		return now, nil
	}
	gap, err := rand.Int(rand.Reader, big.NewInt(idGap))
	if err != nil {
		return 0, err
	}
	return high + 1 + gap.Int64(), nil
}

// alertRestoredAdoptions records the alert of every adoption the restore left to a person; the
// server sends it at its next start. An archive from before the alerts has no table for it.
func alertRestoredAdoptions(ctx context.Context, tx *sql.Tx, now time.Time) error {
	var there bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'alerts')`).Scan(&there); err != nil || !there {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM adoptions WHERE state = 'attention' AND reason_code = 'restored'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, id := range ids {
		if err := jobs.RecordAttentionTx(ctx, tx, id, now); err != nil {
			return err
		}
	}
	return nil
}

// endOldAccess takes away what the archive would bring back to life: it can hold
// somebody who was removed, or a token that was revoked, after it was made. Queued
// jobs would run in such a person's name, or repeat work that is long done; their
// deploys and builds end with them, as a cancel in the queue does. An unused server
// enrolment token would work again.
func endOldAccess(ctx context.Context, tx *sql.Tx, now time.Time) (ended Ended, err error) {
	ts := jobs.FormatTime(now)
	const queued = ` AND job_id IN (SELECT id FROM jobs WHERE state = 'queued')`
	// In this order: deploys and builds are found through their still queued jobs.
	for _, s := range []struct {
		table, query string
		args         []any
		count        *int64
	}{
		{"sessions", `DELETE FROM sessions`, nil, &ended.Sessions},
		{"auth_pending", `DELETE FROM auth_pending`, nil, nil},
		// Plan 0047: two installations must not push to the same phones, and a terminal of the
		// copy is not one of this server.
		{"push_subscriptions", `DELETE FROM push_subscriptions`, nil, &ended.PushDevices},
		{"push_keys", `DELETE FROM push_keys`, nil, nil},
		{"terminal_sessions", `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = 'signed_out', may_still_run = (kind = 'container' AND state = 'open')
			WHERE state <> 'ended'`, []any{now.Unix()}, &ended.Terminals},
		{"member_invites", `DELETE FROM member_invites`, nil, &ended.Invitations},
		// Plan 0055: a reset code of the archive opens nothing here.
		{"login_resets", `DELETE FROM login_resets`, nil, nil},
		{"api_tokens", `UPDATE api_tokens SET revoked_at = ? WHERE revoked_at IS NULL`, []any{now.Unix()}, &ended.Tokens},
		{"servers", `UPDATE servers SET enroll_hash = NULL, enroll_expires_at = NULL WHERE enroll_hash IS NOT NULL`, nil, &ended.Enrolments},
		{"deploys", `UPDATE deploys SET status = 'cancelled', reason_code = 'cancelled', reason = ?, finished_at = ?
			WHERE status IN ('queued', 'running')` + queued, []any{restoreCancelReason, ts}, nil},
		{"builds", `UPDATE builds SET status = 'cancelled', reason_code = 'cancelled', reason = ?, finished_at = ?
			WHERE status IN ('queued', 'running')` + queued, []any{restoreCancelReason, ts}, nil},
		{"jobs", `UPDATE jobs SET state = 'cancelled', cancel_requested = 1, cancel_reason = ?, finished_at = ?, error = ?
			WHERE state = 'queued'`, []any{restoreCancelReason, ts, restoreCancelReason}, &ended.Jobs},
		// An old archive never restarts an old app by itself (plan 0044): what was under way
		// waits for a person.
		{"adoptions", `UPDATE adoptions SET state = 'attention', step_job_id = NULL, reason_code = 'restored', reason = ?, finished_at = ?
			WHERE state IN ` + jobs.WorkingAdoptionSQL, []any{restoreCancelReason, ts}, nil},
		// Plan 0057: a load that was under way when the archive was made ended long ago. Settling
		// it now would empty a database, or a Redis, on the archive's word.
		{"loads", `UPDATE loads SET state = 'failed', error = ?, finished_at = ? WHERE state IN ('waiting', 'arriving', 'ready', 'running')`,
			[]any{loadCancelReason, ts}, nil},
		// What happened after the archive is not in it: no volume is removed on its word.
		{"adoptions", `UPDATE adoptions SET reason_code = 'restored' WHERE state = 'attention'`, nil, nil},
	} {
		var there bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, s.table).Scan(&there); err != nil {
			return ended, err
		}
		if !there {
			continue
		}
		res, err := tx.ExecContext(ctx, s.query, s.args...)
		if err != nil {
			return ended, fmt.Errorf("%s: %w", s.table, err)
		}
		if s.count != nil {
			if *s.count, err = res.RowsAffected(); err != nil {
				return ended, err
			}
		}
		if s.table == "adoptions" {
			if err := alertRestoredAdoptions(ctx, tx, now); err != nil {
				return ended, fmt.Errorf("adoptions: %w", err)
			}
		}
	}
	// Plan 0067: the copy tells no channel how the other installation's deploys ended. An
	// archive from before has no such column.
	var told bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('deploys') WHERE name = 'start_told')`).Scan(&told); err != nil {
		return ended, err
	}
	if told {
		if _, err := tx.ExecContext(ctx, `UPDATE deploys SET start_told = NULL WHERE start_told IS NOT NULL`); err != nil {
			return ended, fmt.Errorf("deploys: %w", err)
		}
	}
	return ended, nil
}

// MountError says that a folder placing renames into or out of is its own file system.
type MountError struct{ Name string }

func (e *MountError) Error() string {
	return fmt.Sprintf("statebackup: DATA/%s is on another file system than DATA, so a restore cannot put files in place; nothing was changed", e.Name)
}

// Placeable says whether a restore of data could put its files in place.
func Placeable(data string) error { return sameFileSystem(data) }

// sameFileSystem refuses before anything is prepared when a folder that placing renames into
// or out of is its own file system: every such rename would fail after the restart.
func sameFileSystem(data string) error {
	dev := func(p string) (uint64, bool, error) {
		fi, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		sys, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, false, nil
		}
		return uint64(sys.Dev), true, nil //nolint:unconvert // the field's type differs per OS
	}
	root, _, err := dev(data)
	if err != nil {
		return err
	}
	for _, n := range []string{"backups", ItemKeys, ItemPKI, "restore"} {
		d, there, err := dev(filepath.Join(data, n))
		if err != nil {
			return err
		}
		if there && d != root {
			return &MountError{Name: n}
		}
	}
	return nil
}

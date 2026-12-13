package statebackup

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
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
}

// OK reports whether the rehearsal found nothing wrong.
func (r Report) OK() bool {
	return r.Integrity == "ok" && r.AuditOK && r.HeadMatches && r.Restorable && r.MigrateError == ""
}

// RehearseConfig is what Rehearse needs.
type RehearseConfig struct {
	Data        string
	Archive     string
	Passphrase  string
	KnownSchema int
	FreeSpace   func(string) (uint64, error)
}

// Rehearse extracts an archive into DATA/tmp (after a space check), opens the copy
// read-only and immutable, runs PRAGMA integrity_check and the audit chain check,
// compares the audit head with the archive's facts, migrates a scratch copy, and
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
	vr, err := audit.Verify(ctx, ro.DB)
	ro.Close()
	if err != nil {
		return rep, err
	}
	rep.AuditOK, rep.AuditBroken, rep.AuditRows = vr.OK, vr.BrokenID, vr.Rows
	head := audit.Head{Hash: vr.Head, Count: vr.Rows}
	rep.HeadMatches = head.HashHex() == facts.AuditHead && vr.Rows == facts.AuditRows
	// Migrate a scratch copy, as a restore followed by a start would.
	scratch := filepath.Join(work, "scratch")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return rep, err
	}
	if err := copyFile(filepath.Join(copyDir, dbName), filepath.Join(scratch, dbName)); err != nil {
		return rep, err
	}
	s, err := store.OpenWith(ctx, scratch, store.Options{FreeSpace: cfg.FreeSpace})
	if err != nil {
		rep.MigrateError = err.Error()
		return rep, nil
	}
	rep.MigratedTo = store.KnownSchema()
	_ = s.Close()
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
	return out.Close()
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
}

// Restored is the result of Restore.
type Restored struct {
	Facts Facts
	// Kept is where the replaced database, keys and certificates were moved
	// (DATA/backups/pre-restore-<utc>), "" when there was nothing to keep.
	Kept string
}

// Restore puts an archive's database, keys and certificates in place. It extracts
// and checks first (authentic, schema known, database readable), moves what it
// replaces to DATA/backups/pre-restore-<utc>/, then renames the archive's keys/ and
// pki/ into place and the database last, in the snapshot restore order. Nothing is
// destroyed.
func Restore(ctx context.Context, cfg RestoreConfig) (Restored, error) {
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
	work, err := tmpDir(cfg.Data, "restore-")
	if err != nil {
		return Restored{}, err
	}
	defer os.RemoveAll(work)
	src := filepath.Join(work, "copy")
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
	// Keep what is replaced.
	kept := filepath.Join(cfg.Data, "backups", "pre-restore-"+cfg.Now().UTC().Format(nameTime))
	moved := false
	for _, n := range []string{store.FileName, store.FileName + "-wal", store.FileName + "-shm", "keys", "pki"} {
		p := filepath.Join(cfg.Data, n)
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return Restored{Facts: facts}, err
		}
		if !moved {
			if err := os.MkdirAll(kept, 0o700); err != nil {
				return Restored{Facts: facts}, err
			}
			moved = true
		}
		if err := os.Rename(p, filepath.Join(kept, n)); err != nil {
			return Restored{Facts: facts}, fmt.Errorf("statebackup: moving the current %s aside: %w", n, err)
		}
	}
	for _, n := range []string{"keys", "pki"} {
		p := filepath.Join(src, n)
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.Rename(p, filepath.Join(cfg.Data, n)); err != nil {
			return Restored{Facts: facts}, fmt.Errorf("statebackup: putting the archive's %s in place: %w", n, err)
		}
	}
	if err := store.RestoreSnapshot(cfg.Data, filepath.Join(src, dbName)); err != nil {
		return Restored{Facts: facts}, err
	}
	out := Restored{Facts: facts}
	if moved {
		out.Kept = kept
		_ = store.SyncDir(filepath.Dir(kept))
	}
	return out, nil
}

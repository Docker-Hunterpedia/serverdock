package statebackup

import (
	"archive/tar"
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Archive names and places (plan 0002 M7b: local only until M6).
const (
	// StateDir is where archives are kept, relative to DATA.
	StateDir = "backups/state"
	// Ext is an archive's file extension.
	Ext = ".sdstate"
	// Keep is how many archives the daily task keeps.
	Keep = 7

	factsName = "state-archive.json"
	dbName    = "serverdock.db"
	nameTime  = "20060102T150405.000Z"
)

// Facts describe what an archive holds. They are inside the encrypted stream, which
// anyone with the public key could write; they are authentic only once the archive's
// tag has been checked with the MAC key (Extract checks it before it writes anything).
type Facts struct {
	Format    int       `json:"format"` // 1
	Version   string    `json:"version"`
	Schema    int       `json:"schema"`
	AuditHead string    `json:"audit_head"` // hex; "" for an empty log
	AuditRows int64     `json:"audit_rows"`
	Created   time.Time `json:"created"`
	// kept marks a state a restore replaced: it has no facts of its own to compare with.
	kept bool
}

// CreateConfig is what Create needs from the server.
type CreateConfig struct {
	Data     string    // DATA
	Pub      PublicKey // the kept public key
	MACKey   []byte    // the archive MAC key (NewKey), opened from its sealed copy
	Version  string    // this binary's version
	Snapshot func(ctx context.Context, path string) error
	Now      func() time.Time
	// FreeSpace overrides the free-space probe (tests).
	FreeSpace func(dir string) (uint64, error)
	// Keep overrides Keep (tests); 0 means Keep.
	Keep int

	// afterWrite runs on the finished file before it is verified (tests: damage it).
	afterWrite func(path string)
	// beforeRename runs on the .tmp file before the rename (tests: a kill there).
	beforeRename func(path string) error
}

// Created is the result of Create.
type Created struct {
	Name   string
	Size   int64
	Facts  Facts
	Pruned []string
}

// ArchiveInfo is one archive on disk.
type ArchiveInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
}

// ErrNoSpace is returned when the file system holding DATA has too little room.
var ErrNoSpace = errors.New("statebackup: not enough free disk space for a state archive")

// Create writes a new archive: a snapshot of the database, then the encrypted tar of
// the facts, the snapshot, DATA/keys and DATA/pki, written as .tmp, fsynced, renamed,
// then verified by reading every chunk back with the per-archive key still in memory.
// Only then are archives beyond the newest Keep deleted. A failed verification
// deletes the new archive and nothing else.
func Create(ctx context.Context, cfg CreateConfig) (Created, error) {
	if err := cfg.Pub.Check(); err != nil {
		return Created{}, err
	}
	if len(cfg.MACKey) != macSize {
		return Created{}, errors.New("statebackup: the archive MAC key is missing; set the backup passphrase again")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.FreeSpace == nil {
		cfg.FreeSpace = store.FreeSpace
	}
	keep := cfg.Keep
	if keep <= 0 {
		keep = Keep
	}
	dir := filepath.Join(cfg.Data, StateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Created{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return Created{}, err
	}
	// A snapshot plus an archive of about the same size, plus margin.
	need := store.SnapshotSpace(cfg.Data)
	free, err := cfg.FreeSpace(dir)
	if err != nil {
		return Created{}, fmt.Errorf("statebackup: checking free space: %w", err)
	}
	if free < need {
		return Created{}, fmt.Errorf("%w (%d MiB free, %d MiB needed)", ErrNoSpace, free>>20, need>>20)
	}
	now := cfg.Now().UTC()
	stamp := now.Format(nameTime)
	// Both the snapshot and the archive end in .tmp until finished: a crash leaves only
	// .tmp files, which the next start wipes (store.wipeLeftovers).
	snap := filepath.Join(dir, stamp+".snapshot.tmp")
	defer os.Remove(snap)
	if err := cfg.Snapshot(ctx, snap); err != nil {
		return Created{}, err
	}
	facts, err := readFacts(ctx, snap)
	if err != nil {
		return Created{}, err
	}
	facts.Version, facts.Created = cfg.Version, now

	name := "state-" + stamp + Ext
	final := filepath.Join(dir, name)
	tmp := final + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return Created{}, err
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	ephPub, shared, err := newEphemeral(cfg.Pub.Pub)
	if err != nil {
		return Created{}, err
	}
	h := Header{Format: headerFormat, KDF: cfg.Pub.KDF, StaticPub: cfg.Pub.Pub, EphPub: ephPub, Chunk: chunkSize, Created: now}
	hb, err := encodeHeader(h)
	if err != nil {
		return Created{}, err
	}
	s, err := newSealer(shared, ephPub, cfg.Pub.Pub, hb)
	clear(shared)
	if err != nil {
		return Created{}, err
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	if _, err := bw.Write(hb); err != nil {
		return Created{}, err
	}
	enc := &encWriter{w: bw, s: s, mac: newMAC(cfg.MACKey, hb)}
	if err := writeTar(enc, cfg.Data, snap, facts); err != nil {
		return Created{}, err
	}
	if err := enc.Close(); err != nil {
		return Created{}, err
	}
	if err := bw.Flush(); err != nil {
		return Created{}, err
	}
	if err := f.Sync(); err != nil {
		return Created{}, err
	}
	if cfg.beforeRename != nil {
		if err := cfg.beforeRename(tmp); err != nil {
			return Created{}, err
		}
	}
	if err := f.Close(); err != nil {
		return Created{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return Created{}, err
	}
	ok = true
	if err := store.SyncDir(dir); err != nil {
		return Created{}, err
	}
	if cfg.afterWrite != nil {
		cfg.afterWrite(final)
	}
	if err := verifyFile(final, hb, s, cfg.MACKey); err != nil {
		_ = os.Remove(final)
		_ = store.SyncDir(dir)
		return Created{}, fmt.Errorf("statebackup: the new archive failed its read-back check and was deleted; older archives were kept: %w", err)
	}
	st, err := os.Stat(final)
	if err != nil {
		return Created{}, err
	}
	pruned, err := prune(dir, keep)
	out := Created{Name: name, Size: st.Size(), Facts: facts, Pruned: pruned}
	if err != nil {
		return out, fmt.Errorf("statebackup: the archive was written and verified, but older ones could not be removed: %w", err)
	}
	return out, nil
}

// readFacts reads the schema and the audit head from the snapshot.
func readFacts(ctx context.Context, path string) (Facts, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_pragma=query_only(1)&_pragma=trusted_schema(0)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return Facts{}, err
	}
	defer db.Close()
	var f Facts
	f.Format = 1
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&f.Schema); err != nil {
		return Facts{}, fmt.Errorf("statebackup: reading the snapshot's schema: %w", err)
	}
	h, err := audit.ReadHead(ctx, db)
	if err != nil {
		return Facts{}, fmt.Errorf("statebackup: reading the snapshot's audit head: %w", err)
	}
	f.AuditHead, f.AuditRows = h.HashHex(), h.Count
	return f, nil
}

// writeTar writes the facts, the snapshot as serverdock.db, and the regular files of
// DATA/keys and DATA/pki. Links and other kinds are skipped; bin/, .prev, deploy logs
// and backups are never included.
func writeTar(w io.Writer, data, snap string, facts Facts) error {
	tw := tar.NewWriter(w)
	fj, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: factsName, Mode: 0o600, Size: int64(len(fj)), Typeflag: tar.TypeReg, ModTime: facts.Created, Format: tar.FormatPAX}); err != nil {
		return err
	}
	if _, err := tw.Write(fj); err != nil {
		return err
	}
	if err := addFile(tw, snap, dbName); err != nil {
		return err
	}
	for _, sub := range []string{"keys", "pki"} {
		root := filepath.Join(data, sub)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, os.ErrNotExist) && p == root {
					return filepath.SkipDir
				}
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(data, p)
			if err != nil {
				return err
			}
			return addFile(tw, p, filepath.ToSlash(rel))
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return tw.Close()
}

func addFile(tw *tar.Writer, path, name string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return nil
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: st.Size(), Typeflag: tar.TypeReg, ModTime: st.ModTime(), Format: tar.FormatPAX}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, st.Size())
	return err
}

// verifyFile re-reads the written file: the header must be the one written, every
// chunk must authenticate with the in-memory key, through the final one, the tar
// stream must parse to its end and the tag must match.
func verifyFile(path string, hb []byte, s *sealer, macKey []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64<<10)
	_, got, err := ReadHeader(br)
	if err != nil {
		return err
	}
	if string(got) != string(hb) {
		return errors.New("the header read back is not the one written")
	}
	dec := &decReader{r: br, s: s, mac: newMAC(macKey, hb)}
	tr := tar.NewReader(dec)
	for {
		_, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return err
		}
	}
	_, err = io.Copy(io.Discard, dec)
	return err
}

// List returns the finished archives in DATA/backups/state, newest first. A .tmp file
// is never listed.
func List(data string) ([]ArchiveInfo, error) {
	dir := filepath.Join(data, StateDir)
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ArchiveInfo
	for _, e := range ents {
		n := e.Name()
		t, ok := parseName(n)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, ArchiveInfo{Name: n, Size: info.Size(), Created: t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

func parseName(n string) (time.Time, bool) {
	if !strings.HasPrefix(n, "state-") || !strings.HasSuffix(n, Ext) {
		return time.Time{}, false
	}
	t, err := time.Parse(nameTime, strings.TrimSuffix(strings.TrimPrefix(n, "state-"), Ext))
	return t, err == nil
}

// prune deletes archives beyond the newest keep (names sort by time).
func prune(dir string, keep int) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if _, ok := parseName(e.Name()); ok && e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var pruned []string
	for len(names) > keep {
		if err := os.Remove(filepath.Join(dir, names[0])); err != nil && !errors.Is(err, os.ErrNotExist) {
			return pruned, err
		}
		pruned = append(pruned, names[0])
		names = names[1:]
	}
	if len(pruned) > 0 {
		return pruned, store.SyncDir(dir)
	}
	return pruned, nil
}

package secretbox

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Re-keying the master key (ADR 0033, plan 0033 D7). The functions here never log or return key bytes.

// ErrNothingToResume is returned by a --resume on a database that uses the current key.
var ErrNothingToResume = errors.New("secretbox: nothing to resume: the database already uses the current master key")

// ErrFinishedEarlier is returned when the command found a committed re-key whose last rename had
// not run, and finished it. It is the outcome the operator wanted, not a failure: the result holds
// the ids, and nothing else was changed.
var ErrFinishedEarlier = errors.New("an earlier re-key had committed and has now been finished: the database uses the new master key. Nothing else was changed; run the command again only to re-key once more")

// RekeyConfig is the input of Rekey.
type RekeyConfig struct {
	DataDir string
	// DB is the writer of the database (the caller holds the data-directory lock and no server runs).
	DB *sql.DB
	// Snapshot writes the pre-re-key copy (VACUUM INTO) to a path.
	Snapshot func(ctx context.Context, path string) error
	// Resume re-seals a database from before a re-key with the current key (Recover row 5).
	Resume bool
	// Optional.
	Now       func() time.Time
	Rand      io.Reader                        // key bytes; default crypto/rand
	FreeBytes func(dir string) (uint64, error) // default: statfs
	Hook      func(point string) error         // tests: an error stops the run there, as a crash would
	Progress  func(format string, args ...any) // honest, secret-free progress lines
}

// RekeyResult says what happened. It holds ids and counts, never keys.
type RekeyResult struct {
	OldID, NewID string
	Rows         int
	ByClass      map[string]int
	Snapshot     string
	Resumed      bool
}

// RekeyRefusal is a refusal that changed nothing.
type RekeyRefusal struct{ Msg string }

func (e *RekeyRefusal) Error() string { return e.Msg }

func refuse(format string, a ...any) error { return &RekeyRefusal{Msg: fmt.Sprintf(format, a...)} }

type sealedRow struct {
	col   Column
	rowid int64
	aad   string
}

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func tableExists(ctx context.Context, q querier, name string) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name=?`, name)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	ok := rows.Next()
	return ok, rows.Err()
}

// readSealed returns where every sealed value of every registered column is, not the values: they are
// read one row at a time (value), so that a re-key holds only one in memory (plan 0033 D10).
func readSealed(ctx context.Context, q querier) ([]sealedRow, error) {
	var out []sealedRow
	for _, c := range SealedValues() {
		if !safeIdent(c.Table) || !safeIdent(c.Column) {
			return nil, fmt.Errorf("secretbox: bad column name %q.%q", c.Table, c.Column)
		}
		ok, err := tableExists(ctx, q, c.Table)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		sel := `SELECT rowid`
		for _, k := range c.Key {
			sel += `, CAST((` + k + `) AS TEXT)`
		}
		sel += ` FROM "` + c.Table + `" WHERE "` + c.Column + `" IS NOT NULL`
		if c.Where != "" {
			sel += ` AND (` + c.Where + `)`
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, sel)
			if err != nil {
				return fmt.Errorf("secretbox: reading %s.%s: %w", c.Table, c.Column, err)
			}
			defer rows.Close()
			for rows.Next() {
				var r sealedRow
				r.col = c
				keys := make([]sql.NullString, len(c.Key))
				dest := []any{&r.rowid}
				for i := range keys {
					dest = append(dest, &keys[i])
				}
				if err := rows.Scan(dest...); err != nil {
					return fmt.Errorf("secretbox: reading %s.%s: %w", c.Table, c.Column, err)
				}
				parts := make([]string, len(keys))
				for i, k := range keys {
					parts[i] = k.String
				}
				r.aad = c.AAD(parts)
				out = append(out, r)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// errEncoding is a stored value that is no base64: a damaged value, unlike a read that failed.
var errEncoding = errors.New("not valid base64")

// value reads the row's sealed value, decoded.
func (r sealedRow) value(ctx context.Context, q querier) ([]byte, error) {
	// The names passed safeIdent in readSealed.
	rows, err := q.QueryContext(ctx, `SELECT "`+r.col.Column+`" FROM "`+r.col.Table+`" WHERE rowid = ?`, r.rowid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, errors.Join(sql.ErrNoRows, rows.Err())
	}
	var v []byte
	if err := rows.Scan(&v); err != nil {
		return nil, err
	}
	if !r.col.Base64 {
		return v, rows.Err()
	}
	out, err := base64.StdEncoding.DecodeString(string(v))
	if err != nil {
		return nil, errEncoding
	}
	return out, rows.Err()
}

// checkAll opens every value with open, one at a time. It returns the failures per column and the
// total size of the values; err is a read that failed, which says nothing about the values.
func checkAll(ctx context.Context, q querier, rows []sealedRow, open func(aad string, ct []byte) ([]byte, error)) (bad map[string]int, size int64, err error) {
	bad = map[string]int{}
	for _, r := range rows {
		ct, err := r.value(ctx, q)
		if err != nil && !errors.Is(err, errEncoding) {
			return nil, 0, fmt.Errorf("secretbox: a value of %s.%s could not be read: %w", r.col.Table, r.col.Column, err)
		}
		if err == nil {
			size += int64(len(ct))
			var pt []byte
			pt, err = open(r.aad, ct)
			clear(pt)
		}
		if err != nil {
			bad[r.col.Table+"."+r.col.Column]++
		}
	}
	return bad, size, nil
}

func listBad(bad map[string]int) string {
	var names []string
	for k, n := range bad {
		names = append(names, fmt.Sprintf("%s (%d)", k, n))
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func statfsFree(dir string) (uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, err
	}
	return s.Bavail * uint64(s.Bsize), nil
}

func fileSize(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.Size()
	}
	return 0
}

// Rekey re-seals every registered value with a new master key (or, with Resume, with the current
// key from the retired key the database names), in one synchronous=FULL transaction, and then
// renames the new key into place. The caller writes the audit row from the result.
func Rekey(ctx context.Context, cfg RekeyConfig) (RekeyResult, error) {
	var res RekeyResult
	say := cfg.Progress
	if say == nil {
		say = func(string, ...any) {}
	}
	hook := func(p string) error {
		if cfg.Hook != nil {
			return cfg.Hook(p)
		}
		return nil
	}
	now := time.Now
	if cfg.Now != nil {
		now = cfg.Now
	}
	meta := SQLMeta{R: cfg.DB, W: cfg.DB}
	recorded, have, err := meta.KeyID(ctx)
	if err != nil {
		return res, err
	}
	rec, err := Recover(cfg.DataDir, recorded, have, true)
	if err != nil {
		return res, err
	}
	cur, err := func() (*Box, error) {
		st, err := os.Lstat(KeyPath(cfg.DataDir))
		if err != nil {
			return nil, fmt.Errorf("secretbox: %w", err)
		}
		return readKey(KeyPath(cfg.DataDir), st)
	}()
	if err != nil {
		return res, err
	}
	var from func(aad string, ct []byte) ([]byte, error)
	var to *Box
	switch {
	case cfg.Resume && rec.Row == 1:
		return res, ErrNothingToResume
	case cfg.Resume && rec.Row == 5:
		op, err := NewRekeyOpener(cfg.DataDir, rec.Retired)
		if err != nil {
			return res, err
		}
		from, to = op.Open, cur
		res.OldID, res.NewID, res.Resumed = op.KeyID(), cur.KeyID(), true
	case cfg.Resume:
		return res, refuse("--resume needs a database sealed with a retired key; the key files are in another state (row %d). See docs/install.md#master-key-recovery", rec.Row)
	case rec.Row == 3:
		res.OldID, res.NewID = rec.OldID, rec.NewID
		return res, ErrFinishedEarlier
	case rec.Row != 1:
		if rec.Note != "" {
			return res, refuse("the master key files were not in their normal state: %s. Run the command again", rec.Note)
		}
		return res, refuse("the master key files do not match this database; see docs/install.md#master-key-recovery")
	default:
		from = cur.Open
		res.OldID = cur.KeyID()
	}

	// 2. Check: every registered value opens with the key it should.
	rows, err := readSealed(ctx, cfg.DB)
	if err != nil {
		return res, err
	}
	bad, sealedBytes, err := checkAll(ctx, cfg.DB, rows, from)
	if err != nil {
		return res, err
	}
	if len(bad) > 0 {
		return res, refuse("values that do not open with key %s: %s. Nothing was changed", res.OldID, listBad(bad))
	}
	res.ByClass = map[string]int{}
	for _, r := range rows {
		res.ByClass[r.col.Table+"."+r.col.Column]++
	}
	res.Rows = len(rows)
	if err := hook("after-check"); err != nil {
		return res, err
	}

	// 3. Free space: the snapshot plus the write-ahead log of rewriting every row, plus 10 %.
	dbPath := filepath.Join(cfg.DataDir, "serverdock.db")
	dbSize := fileSize(dbPath) + fileSize(dbPath+"-wal")
	walEst := sealedBytes + int64(res.Rows)*4096
	if walEst < dbSize {
		walEst = dbSize
	}
	need := uint64(dbSize+walEst) * 11 / 10
	free := cfg.FreeBytes
	if free == nil {
		free = statfsFree
	}
	have2, err := free(cfg.DataDir)
	if err != nil {
		return res, fmt.Errorf("secretbox: free space: %w", err)
	}
	if have2 < need {
		msg := fmt.Sprintf("not enough free space: %d bytes are needed (the snapshot %d plus the write-ahead log %d, plus 10%%) and %d are free", need, dbSize, walEst, have2)
		if left, _ := filepath.Glob(filepath.Join(cfg.DataDir, "backups", "pre-rekey-*.db")); len(left) > 0 {
			msg += ". Copies left by earlier re-key runs take space; move or delete the ones you no longer need: " + strings.Join(left, ", ")
		}
		return res, refuse("%s", msg)
	}

	// 4. Snapshot.
	bdir := filepath.Join(cfg.DataDir, "backups")
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		return res, err
	}
	res.Snapshot = filepath.Join(bdir, "pre-rekey-"+now().UTC().Format("20060102T150405Z")+".db")
	if err := cfg.Snapshot(ctx, res.Snapshot); err != nil {
		return res, fmt.Errorf("secretbox: the pre-re-key snapshot: %w", err)
	}
	say("snapshot written to %s", res.Snapshot)
	if err := hook("after-snapshot"); err != nil {
		return res, err
	}

	if !cfg.Resume {
		// 5. New key, never one whose id collides with the current or a retired key.
		rnd := cfg.Rand
		if rnd == nil {
			rnd = rand.Reader
		}
		retired, err := ListRetired(cfg.DataDir)
		if err != nil {
			return res, err
		}
		var key []byte
		for i := 0; ; i++ {
			if i > 16 {
				return res, errors.New("secretbox: no unused key id after 16 tries")
			}
			key = make([]byte, keyLen)
			if _, err := io.ReadFull(rnd, key); err != nil {
				return res, fmt.Errorf("secretbox: %w", err)
			}
			b, err := New(key)
			if err != nil {
				return res, err
			}
			if b.KeyID() != res.OldID && !slices.Contains(retired, b.KeyID()) {
				to = b
				break
			}
			clear(key)
		}
		res.NewID = to.KeyID()
		nextPath := KeyPath(cfg.DataDir) + nextSuffix
		err = writeKeyFile(nextPath, key)
		clear(key)
		if err != nil {
			return res, fmt.Errorf("secretbox: writing the new key: %w", err)
		}
		if err := hook("after-next"); err != nil {
			return res, err
		}
		// 6. Retire the old key.
		rp, err := RetiredPath(cfg.DataDir, res.OldID)
		if err != nil {
			return res, err
		}
		if _, err := os.Lstat(rp); err == nil {
			if same, cerr := sameFile(rp, KeyPath(cfg.DataDir)); cerr != nil || !same {
				_ = os.Remove(nextPath)
				return res, refuse("%s exists with other content; it was kept and nothing was changed", rp)
			}
		} else if err := copyKey(KeyPath(cfg.DataDir), rp); err != nil {
			return res, fmt.Errorf("secretbox: retiring the old key: %w", err)
		}
		if err := hook("after-retire"); err != nil {
			return res, err
		}
	}

	// 7. One synchronous=FULL write transaction.
	if err := resealTx(ctx, cfg.DB, len(rows), from, to, hook); err != nil {
		var ac *afterCommitError
		if !errors.As(err, &ac) {
			return res, err
		}
		return res, committed(res, cfg.Resume, ac.err)
	}
	say("%d sealed values re-sealed", res.Rows)
	// From here the database is sealed with the new key: a failure must say so, and where the key is.
	if err := hook("after-commit"); err != nil {
		return res, committed(res, cfg.Resume, err)
	}
	if err := syncFile(dbPath); err != nil {
		return res, committed(res, cfg.Resume, err)
	}
	if err := syncDir(cfg.DataDir); err != nil {
		return res, committed(res, cfg.Resume, err)
	}
	if err := hook("after-checkpoint"); err != nil {
		return res, committed(res, cfg.Resume, err)
	}

	// 8. The new key takes the name.
	if !cfg.Resume {
		if err := os.Rename(KeyPath(cfg.DataDir)+nextSuffix, KeyPath(cfg.DataDir)); err != nil {
			return res, committed(res, cfg.Resume, err)
		}
		if err := syncDir(filepath.Dir(KeyPath(cfg.DataDir))); err != nil {
			return res, committed(res, cfg.Resume, err)
		}
	}
	return res, nil
}

// afterCommitError marks a failure of resealTx that came after its COMMIT.
type afterCommitError struct{ err error }

func (e *afterCommitError) Error() string { return e.err.Error() }
func (e *afterCommitError) Unwrap() error { return e.err }

// committed words a failure after the re-seal's COMMIT: the database is already sealed with the new
// key, so the operator must not remove the file that holds it.
func committed(res RekeyResult, resume bool, err error) error {
	if resume {
		return fmt.Errorf("the database is re-sealed with the current key %s, but a step after the commit failed: %w. Start the server, or run this command again, and it is checked", res.NewID, err)
	}
	return fmt.Errorf("the database is re-sealed with key %s; keys/master.key.next holds it, do not delete it; the next start, or running this command again, finishes the re-key (a step after the commit failed: %w)", res.NewID, err)
}

func syncFile(p string) error {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func resealTx(ctx context.Context, db *sql.DB, checked int, from func(string, []byte) ([]byte, error), to *Box, hook func(string) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var prev int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&prev); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return err
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA synchronous=%d", prev))
	}()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()
	// A trigger that forbids changing a row is dropped for this transaction only, and created again
	// from its stored definition before the commit.
	var recreate []string
	for _, c := range SealedValues() {
		if c.Guard == "" {
			continue
		}
		var sqlText sql.NullString
		if err := conn.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, c.Guard).Scan(&sqlText); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !sqlText.Valid || slices.Contains(recreate, sqlText.String) {
			continue
		}
		if _, err := conn.ExecContext(ctx, `DROP TRIGGER "`+c.Guard+`"`); err != nil {
			return err
		}
		recreate = append(recreate, sqlText.String)
	}
	// Read again inside the transaction: nothing else writes (the lock), but the check is cheap.
	fresh, err := readSealed(ctx, conn)
	if err != nil {
		return err
	}
	if len(fresh) != checked {
		return fmt.Errorf("secretbox: the number of sealed values changed during the re-key (%d, then %d)", checked, len(fresh))
	}
	for _, r := range fresh {
		ct, err := r.value(ctx, conn)
		if err != nil {
			return fmt.Errorf("secretbox: a value of %s.%s could not be read: %w", r.col.Table, r.col.Column, err)
		}
		pt, err := from(r.aad, ct)
		if err != nil {
			return fmt.Errorf("secretbox: a value of %s.%s did not open: %w", r.col.Table, r.col.Column, err)
		}
		sealed, err := to.Seal(r.aad, pt)
		clear(pt)
		if err != nil {
			return err
		}
		var arg any = sealed
		if r.col.Base64 {
			arg = encodeB64(sealed)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE "`+r.col.Table+`" SET "`+r.col.Column+`" = ? WHERE rowid = ?`, arg, r.rowid); err != nil {
			return fmt.Errorf("secretbox: updating %s.%s: %w", r.col.Table, r.col.Column, err)
		}
	}
	for _, s := range recreate {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("secretbox: restoring a trigger: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, KeyIDMetaKey, to.KeyID()); err != nil {
		return err
	}
	if err := hook("before-commit"); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	if err := hook("committed"); err != nil {
		return &afterCommitError{err}
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return &afterCommitError{fmt.Errorf("secretbox: checkpoint: %w", err)}
	}
	return nil
}

func encodeB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

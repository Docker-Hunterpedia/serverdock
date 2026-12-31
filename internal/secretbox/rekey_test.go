package secretbox

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type rk struct {
	t    *testing.T
	dir  string
	st   *store.Store
	box  *Box
	want map[string]string // "table.column#rowid" -> plaintext
}

// newRK makes a data directory with the real schema, a master key, and one sealed value in every
// registered column (written through the column's own AAD).
func newRK(t *testing.T) *rk {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenIn(t, dir)
	box, _, err := LoadOrCreate(context.Background(), dir, SQLMeta{R: st.R, W: st.W}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &rk{t: t, dir: dir, st: st, box: box, want: map[string]string{}}
	r.fill()
	return r
}

func (r *rk) fill() {
	ctx := context.Background()
	if _, err := r.st.W.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		r.t.Fatal(err)
	}
	for i, c := range SealedValues() {
		if c.Table == "domain_certificates" {
			// The legacy table: a row belongs to an app domain that uses an upload (its trigger).
			if _, err := r.st.W.Exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (1, 'legacy.example.com', 'app', 1, 'upload', '2026-01-01T00:00:00Z')`); err != nil {
				r.t.Fatal(err)
			}
			if _, err := r.st.W.Exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
				VALUES (1, 'c', x'00', 'sha', 'i', '[]', '2026-01-01T00:00:00Z', '2027-01-01T00:00:00Z', 0, 'system', 'system', '2026-01-01T00:00:00Z')`); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		if c.Table == "meta" {
			if _, err := r.st.W.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('state_backup_mac', 'x')`); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		cols, vals, ph := []string{}, []any{}, []string{}
		rows, err := r.st.W.Query(`SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?)`, c.Table)
		if err != nil {
			r.t.Fatal(err)
		}
		for rows.Next() {
			var name, typ string
			var notnull, pk int
			var dflt sql.NullString
			if err := rows.Scan(&name, &typ, &notnull, &dflt, &pk); err != nil {
				r.t.Fatal(err)
			}
			if name == "id" && c.Table == "github_app" {
				cols, vals, ph = append(cols, `"id"`), append(vals, 1), append(ph, "?")
				continue
			}
			// Plan 0045: the two sealed columns of one row, and a column each CHECK ties to them.
			paired := c.Table == "preview_settings" && (name == "env" || name == "hook_secret" || name == "hook_public_id") ||
				c.Table == "previews" && name == "read_sha"
			if name == "id" || dflt.Valid || notnull == 0 && name != c.Column && name != "username" && !paired {
				continue
			}
			var v any
			switch strings.ToUpper(typ) {
			case "INTEGER":
				v = 1
			case "BLOB":
				v = []byte{0}
			default:
				v = fmt.Sprintf("%s-%d", name, i)
			}
			if name == "kind" && c.Table == "notify_channels" {
				v = "webhook"
			}
			if name == "sha256" && c.Table == "service_config_files" { // CHECK: 64 characters (plan 0044)
				v = fmt.Sprintf("%064d", i)
			}
			if name == "source" && c.Table == "compose_stacks" {
				v = "file"
			}
			if name == "provider" { // CHECKed words and lengths (plan 0045)
				v = "gitea"
			}
			if name == "state" && c.Table == "previews" {
				v = "creating"
			}
			if name == "head_sha" || name == "read_sha" {
				v = strings.Repeat("a", 40)
			}
			if name == "hook_public_id" || name == "public_id" && c.Table == "image_hooks" {
				v = strings.Repeat("p", 24)
			}
			if name == "zones_json" { // CHECK: a JSON list (plan 0046)
				v = "[]"
			}
			if name == "state" && c.Table == "internal_ca" { // CHECK: active holds the key
				v = "active"
			}
			// Plan 0047: CHECKed words and lengths.
			if name == "account" && c.Table == "database_readers" {
				v = "serverdock_reader"
			}
			if name == "public_key" && c.Table == "push_keys" {
				v = make([]byte, 65)
			}
			if name == "endpoint_hash" {
				v = make([]byte, 32)
			}
			if name == "public_id" && c.Table == "push_subscriptions" {
				v = strings.Repeat("s", 24)
			}
			if name == "provider" && c.Table == "push_subscriptions" {
				v = "google"
			}
			if name == "state" && c.Table == "movein_groups" { // CHECKed words (plan 0056)
				v = "found"
			}
			if c.Table == "movein" { // CHECKed words (plan 0056)
				switch name {
				case "kind":
					v = "docker"
				case "state":
					v = "open"
				case "cleanup":
					v = "unknown"
				}
			}
			if name == "settings_json" { // CHECK: json (plan 0042)
				v = "{}"
			}
			if name == "state" && c.Table == "dns_zones" { // CHECKed words (plan 0041)
				v = "ok"
			}
			if name == "state" && c.Table == "tunnels" {
				v = "on"
			}
			if name == "zone_id" && c.Table == "cf_analytics" { // CHECK: 32 characters (plan 0040)
				v = fmt.Sprintf("%032d", i)
			}
			if name == "scope" && c.Table == "shared_env_versions" { // CHECKed words (plan 0051)
				v = "project"
			}
			if name == "names_json" { // CHECK: json
				v = "[]"
			}
			if name == "id" { // github_app: CHECK (id = 1)
				v = 1
			}
			if strings.ToUpper(typ) != "INTEGER" && (strings.HasSuffix(name, "_at") || name == "not_before" || name == "not_after") {
				v = "2026-01-01T00:00:00Z"
			}
			cols = append(cols, `"`+name+`"`)
			vals = append(vals, v)
			ph = append(ph, "?")
		}
		rows.Close()
		q := `INSERT OR REPLACE INTO "` + c.Table + `" (` + strings.Join(cols, ",") + `) VALUES (` + strings.Join(ph, ",") + `)`
		if len(cols) == 0 {
			q = `INSERT OR REPLACE INTO "` + c.Table + `" DEFAULT VALUES`
		}
		if _, err := r.st.W.Exec(q, vals...); err != nil {
			r.t.Fatalf("a dummy row for %s: %v", c.Table, err)
		}
	}
	// Seal every value through the registered AAD.
	all, err := readSealedAny(ctx, r.st.W)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, s := range all {
		pt := fmt.Sprintf("secret-of-%s.%s-%d", s.col.Table, s.col.Column, s.rowid)
		ct, err := r.box.Seal(s.aad, []byte(pt))
		if err != nil {
			r.t.Fatal(err)
		}
		var arg any = ct
		if s.col.Base64 {
			arg = encodeB64(ct)
		}
		if _, err := r.st.W.Exec(`UPDATE "`+s.col.Table+`" SET "`+s.col.Column+`" = ? WHERE rowid = ?`, arg, s.rowid); err != nil {
			// the tables of versions are immutable
			var trigger string
			if !strings.Contains(err.Error(), "immutable") || r.st.W.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`, s.col.Guard).Scan(&trigger) != nil {
				r.t.Fatal(err)
			}
			r.st.W.Exec(`DROP TRIGGER ` + s.col.Guard)
			if _, err := r.st.W.Exec(`UPDATE "`+s.col.Table+`" SET "`+s.col.Column+`" = ? WHERE rowid = ?`, arg, s.rowid); err != nil {
				r.t.Fatal(err)
			}
			if _, err := r.st.W.Exec(trigger); err != nil {
				r.t.Fatal(err)
			}
		}
		r.want[fmt.Sprintf("%s.%s#%d", s.col.Table, s.col.Column, s.rowid)] = pt
	}
}

// readSealedAny reads the rows of every registered column, whatever the column holds now.
func readSealedAny(ctx context.Context, db *sql.DB) ([]sealedRow, error) { return readSealed(ctx, db) }

func (r *rk) cfg() RekeyConfig {
	return RekeyConfig{DataDir: r.dir, DB: r.st.W, Snapshot: r.st.Snapshot, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
}

// assertOpensWith checks that every registered value opens with box and holds the plaintext it had.
func (r *rk) assertOpensWith(open func(string, []byte) ([]byte, error)) {
	r.t.Helper()
	all, err := readSealed(context.Background(), r.st.W)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(all) != len(r.want) {
		r.t.Fatalf("%d sealed values, want %d", len(all), len(r.want))
	}
	for _, s := range all {
		ct, err := s.value(context.Background(), r.st.W)
		if err != nil {
			r.t.Fatal(err)
		}
		pt, err := open(s.aad, ct)
		if err != nil {
			r.t.Fatalf("%s.%s does not open: %v", s.col.Table, s.col.Column, err)
		}
		if w := r.want[fmt.Sprintf("%s.%s#%d", s.col.Table, s.col.Column, s.rowid)]; string(pt) != w {
			r.t.Errorf("%s.%s holds %q, want %q", s.col.Table, s.col.Column, pt, w)
		}
	}
}

func (r *rk) metaID() string {
	var v string
	if err := r.st.W.QueryRow(`SELECT value FROM meta WHERE key = ?`, KeyIDMetaKey).Scan(&v); err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rk) masterID() string {
	b, err := os.ReadFile(KeyPath(r.dir))
	if err != nil {
		r.t.Fatal(err)
	}
	box, _ := New(b)
	return box.KeyID()
}

func TestRekeyResealsEveryColumn(t *testing.T) {
	r := newRK(t)
	old := r.box
	if len(r.want) < len(SealedValues())-1 {
		t.Fatalf("only %d of %d registered columns were filled", len(r.want), len(SealedValues()))
	}
	res, err := Rekey(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows != len(r.want) || res.OldID != old.KeyID() || res.NewID == res.OldID {
		t.Errorf("result %+v", res)
	}
	st, _ := os.Lstat(KeyPath(r.dir))
	nb, err := readKey(KeyPath(r.dir), st)
	if err != nil {
		t.Fatal(err)
	}
	r.assertOpensWith(nb.Open) // the new key only
	if r.metaID() != nb.KeyID() || r.metaID() != res.NewID {
		t.Errorf("meta %s, key %s", r.metaID(), nb.KeyID())
	}
	if _, err := os.Stat(KeyPath(r.dir) + nextSuffix); err == nil {
		t.Error("master.key.next is left")
	}
	if ids, _ := ListRetired(r.dir); len(ids) != 1 || ids[0] != old.KeyID() {
		t.Errorf("retired %v", ids)
	}
	if _, err := os.Stat(res.Snapshot); err != nil {
		t.Errorf("snapshot: %v", err)
	}
	// The immutable-env trigger is back.
	if _, err := r.st.W.Exec(`UPDATE service_env_versions SET names_json = 'x'`); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("the env versions trigger was not restored: %v", err)
	}
	// Nothing opens with the old key any more.
	all, _ := readSealed(context.Background(), r.st.W)
	for _, s := range all {
		ct, _ := s.value(context.Background(), r.st.W)
		if _, err := old.Open(s.aad, ct); err == nil {
			t.Fatalf("%s.%s still opens with the old key", s.col.Table, s.col.Column)
		}
	}
}

// A read that fails (a full or failing disk) must not look like a damaged secret.
func TestAFailedReadIsNoDamagedValue(t *testing.T) {
	r := newRK(t)
	rows, err := readSealed(context.Background(), r.st.W)
	if err != nil || len(rows) == 0 {
		t.Fatal(len(rows), err)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if bad, _, err := checkAll(gone, r.st.W, rows, r.box.Open); len(bad) != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("bad %v, err %v", bad, err)
	}
	// Text that is no base64 is a damaged value.
	for _, row := range rows {
		if !row.col.Base64 {
			continue
		}
		if _, err := r.st.W.Exec(`UPDATE "`+row.col.Table+`" SET "`+row.col.Column+`" = '!' WHERE rowid = ?`, row.rowid); err != nil {
			t.Fatal(err)
		}
		if bad, _, err := checkAll(context.Background(), r.st.W, rows, r.box.Open); err != nil || bad[row.col.Table+"."+row.col.Column] != 1 {
			t.Errorf("bad %v, err %v", bad, err)
		}
		return
	}
	t.Fatal("no base64 column was filled")
}

func TestRekeyRefusesWhenAValueDoesNotOpen(t *testing.T) {
	r := newRK(t)
	if _, err := r.st.W.Exec(`UPDATE registries SET secret = X'0102'`); err != nil {
		t.Fatal(err)
	}
	_, err := Rekey(context.Background(), r.cfg())
	var ref *RekeyRefusal
	if !errors.As(err, &ref) || !strings.Contains(err.Error(), "registries.secret (1)") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(KeyPath(r.dir) + nextSuffix); err == nil {
		t.Error("a key was written before the check passed")
	}
}

func TestRekeyFreeSpaceIncludesWAL(t *testing.T) {
	r := newRK(t)
	cfg := r.cfg()
	db := fileSize(filepath.Join(r.dir, "serverdock.db"))
	// Room for the snapshot alone (database size plus 10 %) is not enough: the log is counted too.
	cfg.FreeBytes = func(string) (uint64, error) { return uint64(db) * 11 / 10, nil }
	// A copy an earlier run left takes space: the refusal names it.
	left := filepath.Join(r.dir, "backups", "pre-rekey-20200101T000000Z.db")
	if err := os.MkdirAll(filepath.Dir(left), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(left, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Rekey(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "not enough free space") || !strings.Contains(err.Error(), "write-ahead log") || !strings.Contains(err.Error(), left) {
		t.Fatalf("%v", err)
	}
	if ids, _ := ListRetired(r.dir); len(ids) != 0 {
		t.Error("refused, but a key was retired")
	}
}

type fixedReader struct{ chunks [][]byte }

func (f *fixedReader) Read(p []byte) (int, error) {
	if len(f.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, f.chunks[0])
	f.chunks = f.chunks[1:]
	return n, nil
}

func TestKeyIdCollisionRegenerates(t *testing.T) {
	r := newRK(t)
	cur, _ := os.ReadFile(KeyPath(r.dir))
	cfg := r.cfg()
	// The first "new" key is the current one (same id); the second is fresh.
	cfg.Rand = &fixedReader{chunks: [][]byte{cur, bytes.Repeat([]byte{7}, 32)}}
	res, err := Rekey(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.NewID == res.OldID {
		t.Fatal("the new key has the current key's id")
	}
}

func TestRekeyKillPoints(t *testing.T) {
	for _, point := range []string{"after-check", "after-snapshot", "after-next", "after-retire", "before-commit", "committed", "after-commit", "after-checkpoint"} {
		t.Run(point, func(t *testing.T) {
			r := newRK(t)
			old := r.box
			cfg := r.cfg()
			boom := errors.New("crash")
			cfg.Hook = func(p string) error {
				if p == point {
					return boom
				}
				return nil
			}
			if _, err := Rekey(context.Background(), cfg); !errors.Is(err, boom) {
				t.Fatal(err)
			}
			// The next start: Recover, then LoadOrCreate must succeed, and the data open with
			// whichever key the database names.
			meta := SQLMeta{R: r.st.W, W: r.st.W}
			id, have, _ := meta.KeyID(context.Background())
			rec, err := Recover(r.dir, id, have, true)
			if err != nil {
				t.Fatal(err)
			}
			box, _, err := LoadOrCreate(context.Background(), r.dir, meta, nil)
			if err != nil {
				t.Fatalf("after a crash at %s (row %d): %v", point, rec.Row, err)
			}
			r.assertOpensWith(box.Open)
			wasCommitted := point == "committed" || point == "after-commit" || point == "after-checkpoint"
			if wasCommitted == (box.KeyID() == old.KeyID()) {
				t.Errorf("at %s the database names key %s (old %s)", point, box.KeyID(), old.KeyID())
			}
			if _, err := os.Stat(KeyPath(r.dir) + nextSuffix); err == nil {
				t.Error("master.key.next is left after Recover")
			}
		})
	}
}

// A restored database from before a re-key names a retired key: row 5, then --resume.
func TestRestoredOldDatabaseNeedsResume(t *testing.T) {
	r := newRK(t)
	res, err := Rekey(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	// Put the pre-re-key snapshot back as the database (what ADR 0018's rollback does).
	r.st.Close()
	if err := os.Rename(res.Snapshot, filepath.Join(r.dir, "serverdock.db")); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(r.dir, "serverdock.db-wal"))
	os.Remove(filepath.Join(r.dir, "serverdock.db-shm"))
	st, err := store.Open(context.Background(), r.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r.st = st
	meta := SQLMeta{R: st.R, W: st.W}
	id, have, _ := meta.KeyID(context.Background())
	rec, err := Recover(r.dir, id, have, true)
	if err != nil || rec.Row != 5 || rec.Retired != res.OldID {
		t.Fatalf("%+v %v", rec, err)
	}
	if _, _, err := LoadOrCreate(context.Background(), r.dir, meta, nil); err == nil {
		t.Fatal("the current key was accepted for a database sealed with a retired key")
	}
	// A plain re-key is refused in that state.
	if _, err := Rekey(context.Background(), r.cfg()); err == nil || !strings.Contains(err.Error(), "do not match") && !strings.Contains(err.Error(), "normal state") {
		t.Fatalf("a re-key ran on a database from before a re-key: %v", err)
	}
	cfg := r.cfg()
	cfg.Resume = true
	out, err := Rekey(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Resumed || out.OldID != res.OldID || out.NewID != res.NewID {
		t.Errorf("%+v", out)
	}
	cur, _ := os.ReadFile(KeyPath(r.dir))
	nb, _ := New(cur)
	r.assertOpensWith(nb.Open)
	// Again: nothing to resume.
	if _, err := Rekey(context.Background(), cfg); !errors.Is(err, ErrNothingToResume) {
		t.Errorf("%v", err)
	}
}

func TestResumeChecksWithMetaNamedKey(t *testing.T) {
	r := newRK(t)
	res, err := Rekey(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	r.st.Close()
	os.Rename(res.Snapshot, filepath.Join(r.dir, "serverdock.db"))
	os.Remove(filepath.Join(r.dir, "serverdock.db-wal"))
	os.Remove(filepath.Join(r.dir, "serverdock.db-shm"))
	// A second retired key is in the ring, but meta names the first: the check uses meta's key only.
	other := bytes.Repeat([]byte{9}, 32)
	ob, _ := New(other)
	writeRetired(t, r.dir, ob, other)
	st, err := store.Open(context.Background(), r.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r.st = st
	// One value sealed with the other retired key: the check must name it.
	ct, _ := ob.Seal("registries/x/secret", []byte("p"))
	if _, err := st.W.Exec(`UPDATE registries SET secret = ?, host = 'x'`, ct); err != nil {
		t.Fatal(err)
	}
	cfg := r.cfg()
	cfg.Resume = true
	if _, err := Rekey(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "registries.secret") {
		t.Fatalf("%v", err)
	}
}

func TestResumeCrashThenRerun(t *testing.T) {
	for _, point := range []string{"before-commit", "after-commit"} {
		t.Run(point, func(t *testing.T) {
			r := newRK(t)
			res, err := Rekey(context.Background(), r.cfg())
			if err != nil {
				t.Fatal(err)
			}
			r.st.Close()
			os.Rename(res.Snapshot, filepath.Join(r.dir, "serverdock.db"))
			os.Remove(filepath.Join(r.dir, "serverdock.db-wal"))
			os.Remove(filepath.Join(r.dir, "serverdock.db-shm"))
			st, _ := store.Open(context.Background(), r.dir)
			defer st.Close()
			r.st = st
			cfg := r.cfg()
			cfg.Resume = true
			cfg.Hook = func(p string) error {
				if p == point {
					return errors.New("crash")
				}
				return nil
			}
			if _, err := Rekey(context.Background(), cfg); err == nil {
				t.Fatal("no crash")
			}
			cfg.Hook = nil
			_, err = Rekey(context.Background(), cfg)
			if point == "after-commit" {
				if !errors.Is(err, ErrNothingToResume) {
					t.Fatalf("after the commit: %v", err)
				}
			} else if err != nil {
				t.Fatalf("before the commit the rerun starts again: %v", err)
			}
			cur, _ := os.ReadFile(KeyPath(r.dir))
			nb, _ := New(cur)
			r.assertOpensWith(nb.Open)
		})
	}
}

// A power loss after the commit: the database file as it was on disk before the checkpoint
// (main file plus log) opens to the new key, and Recover finishes the rename.
func TestRekeyPowerLossAfterCommit(t *testing.T) {
	// "committed" is between COMMIT and the checkpoint: the log still holds the whole transaction.
	for _, point := range []string{"committed", "after-commit"} {
		t.Run(point, func(t *testing.T) { powerLossAt(t, point) })
	}
}

func powerLossAt(t *testing.T, point string) {
	r := newRK(t)
	cfg := r.cfg()
	copyDir := t.TempDir()
	cfg.Hook = func(p string) error {
		if p != point {
			return nil
		}
		// After the commit and the checkpoint the file is complete; copy it with the key files as
		// they are now (master.key.next not yet renamed).
		for _, f := range []string{"serverdock.db", "serverdock.db-wal"} {
			if b, err := os.ReadFile(filepath.Join(r.dir, f)); err == nil {
				os.WriteFile(filepath.Join(copyDir, f), b, 0o600)
			}
		}
		os.MkdirAll(filepath.Join(copyDir, "keys", "retired"), 0o700)
		for _, f := range []string{"master.key", "master.key.next"} {
			b, _ := os.ReadFile(filepath.Join(r.dir, "keys", f))
			os.WriteFile(filepath.Join(copyDir, "keys", f), b, 0o600)
		}
		ents, _ := os.ReadDir(RetiredDir(r.dir))
		for _, e := range ents {
			b, _ := os.ReadFile(filepath.Join(RetiredDir(r.dir), e.Name()))
			os.WriteFile(filepath.Join(copyDir, "keys", "retired", e.Name()), b, 0o600)
		}
		return nil
	}
	if _, err := Rekey(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), copyDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	meta := SQLMeta{R: st.R, W: st.W}
	id, have, _ := meta.KeyID(context.Background())
	rec, err := Recover(copyDir, id, have, true)
	if err != nil || rec.Row != 3 {
		t.Fatalf("%+v %v", rec, err)
	}
	box, _, err := LoadOrCreate(context.Background(), copyDir, meta, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.st = st
	r.assertOpensWith(box.Open)
}

func TestRecoverTable(t *testing.T) {
	mk := func(t *testing.T, master, next byte, retired ...byte) (string, map[byte]string) {
		dir := t.TempDir()
		ids := map[byte]string{}
		put := func(p string, b byte) {
			os.MkdirAll(filepath.Dir(p), 0o700)
			key := bytes.Repeat([]byte{b}, 32)
			if err := os.WriteFile(p, key, 0o600); err != nil {
				t.Fatal(err)
			}
			bx, _ := New(key)
			ids[b] = bx.KeyID()
		}
		if master != 0 {
			put(KeyPath(dir), master)
		}
		if next != 0 {
			put(KeyPath(dir)+nextSuffix, next)
		}
		for _, b := range retired {
			bx, _ := New(bytes.Repeat([]byte{b}, 32))
			put(filepath.Join(RetiredDir(dir), bx.KeyID()+".key"), b)
		}
		return dir, ids
	}
	// Row 1.
	dir, ids := mk(t, 1, 0)
	if rec, err := Recover(dir, ids[1], true, true); err != nil || rec.Row != 1 {
		t.Errorf("row 1: %+v %v", rec, err)
	}
	// Row 2: next exists, meta names master. A byte-equal retired copy goes; a different file stays.
	dir, ids = mk(t, 1, 2, 1)
	if rec, err := Recover(dir, ids[1], true, true); err != nil || rec.Row != 2 {
		t.Errorf("row 2: %+v %v", rec, err)
	}
	if _, err := os.Stat(filepath.Join(RetiredDir(dir), ids[1]+".key")); err == nil {
		t.Error("row 2 kept the byte-equal retired copy")
	}
	if _, err := os.Stat(KeyPath(dir) + nextSuffix); err == nil {
		t.Error("row 2 kept .next")
	}
	dir, ids = mk(t, 1, 2)
	os.MkdirAll(RetiredDir(dir), 0o700)
	os.WriteFile(filepath.Join(RetiredDir(dir), ids[1]+".key"), bytes.Repeat([]byte{5}, 32), 0o600)
	Recover(dir, ids[1], true, true)
	if _, err := os.Stat(filepath.Join(RetiredDir(dir), ids[1]+".key")); err != nil {
		t.Error("row 2 deleted a retired file with other bytes")
	}
	// Row 3: the meta names .next.
	dir, ids = mk(t, 1, 2)
	if rec, err := Recover(dir, ids[2], true, true); err != nil || rec.Row != 3 {
		t.Errorf("row 3: %+v %v", rec, err)
	}
	if b, _ := os.ReadFile(KeyPath(dir)); !bytes.Equal(b, bytes.Repeat([]byte{2}, 32)) {
		t.Error("row 3 did not roll forward")
	}
	if _, err := os.Stat(filepath.Join(RetiredDir(dir), ids[1]+".key")); err != nil {
		t.Error("row 3 did not keep the old key")
	}
	// Row 4: meta is neither.
	dir, _ = mk(t, 1, 2)
	if _, err := Recover(dir, "00000000", true, true); !errors.Is(err, ErrKeyFilesMismatch) {
		t.Errorf("row 4: %v", err)
	}
	if _, err := os.Stat(KeyPath(dir) + nextSuffix); err != nil {
		t.Error("row 4 deleted a key file")
	}
	// Row 5: meta names a retired key.
	dir, ids = mk(t, 1, 0, 3)
	if rec, err := Recover(dir, ids[3], true, true); err != nil || rec.Row != 5 || rec.Retired != ids[3] {
		t.Errorf("row 5: %+v %v", rec, err)
	}
	// Row 6: neither.
	dir, _ = mk(t, 1, 0)
	if rec, err := Recover(dir, "00000000", true, true); err != nil || rec.Row != 6 {
		t.Errorf("row 6: %+v %v", rec, err)
	}
	// An unreadable master.key does not hide a committed re-key (row 3): it is replaced.
	dir, ids = mk(t, 1, 2)
	os.WriteFile(KeyPath(dir), []byte("short"), 0o600)
	if rec, err := Recover(dir, ids[2], true, true); err != nil || rec.Row != 3 {
		t.Errorf("row 3 with an unreadable master.key: %+v %v", rec, err)
	}
	if b, _ := os.ReadFile(KeyPath(dir)); !bytes.Equal(b, bytes.Repeat([]byte{2}, 32)) {
		t.Error("the unreadable master.key was not replaced by the committed one")
	}
	// ... but without a committed .next it is still row 6 (LoadOrCreate says why).
	dir, ids = mk(t, 1, 0)
	os.WriteFile(KeyPath(dir), []byte("short"), 0o600)
	if rec, err := Recover(dir, ids[1], true, true); err != nil || rec.Row != 6 {
		t.Errorf("unreadable master.key: %+v %v", rec, err)
	}
	// Half-written key copies are removed (apply only).
	dir, _ = mk(t, 1, 0)
	tmpNext, tmpRet := KeyPath(dir)+nextSuffix+".tmp123", filepath.Join(RetiredDir(dir), "ab.key.tmp9")
	os.MkdirAll(RetiredDir(dir), 0o700)
	os.WriteFile(tmpNext, []byte("x"), 0o600)
	os.WriteFile(tmpRet, []byte("x"), 0o600)
	Recover(dir, "00000000", true, false)
	if _, err := os.Stat(tmpNext); err != nil {
		t.Error("a read-only Recover removed a file")
	}
	Recover(dir, "00000000", true, true)
	for _, p := range []string{tmpNext, tmpRet} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left", p)
		}
	}
	// Read-only: nothing is changed.
	dir, ids = mk(t, 1, 2)
	Recover(dir, ids[1], true, false)
	if _, err := os.Stat(KeyPath(dir) + nextSuffix); err != nil {
		t.Error("a read-only Recover changed the files")
	}
}

// Meta = id(master.key) wins even when .next also exists and a retired file has the same id.
func TestRecoverChecksCurrentKeyFirst(t *testing.T) {
	dir := t.TempDir()
	k1, k2 := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	os.MkdirAll(RetiredDir(dir), 0o700)
	os.WriteFile(KeyPath(dir), k1, 0o600)
	os.WriteFile(KeyPath(dir)+nextSuffix, k2, 0o600)
	b1, _ := New(k1)
	os.WriteFile(filepath.Join(RetiredDir(dir), b1.KeyID()+".key"), k1, 0o600)
	rec, err := Recover(dir, b1.KeyID(), true, true)
	if err != nil || rec.Row != 2 {
		t.Fatalf("%+v %v", rec, err)
	}
}

func TestRecoverRollbackDeletesByteEqualRetiredCopy(t *testing.T) {
	TestRecoverTable(t) // the row 2 cases are asserted there; this name is the plan's
}

func TestRekeyNeverLogsKeyBytes(t *testing.T) {
	r := newRK(t)
	var log strings.Builder
	cfg := r.cfg()
	cfg.Progress = func(f string, a ...any) { fmt.Fprintf(&log, f+"\n", a...) }
	key, _ := os.ReadFile(KeyPath(r.dir))
	res, err := Rekey(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	newKey, _ := os.ReadFile(KeyPath(r.dir))
	out := log.String() + fmt.Sprintf("%+v", res)
	for _, k := range [][]byte{key, newKey} {
		if strings.Contains(out, string(k)) || strings.Contains(out, fmt.Sprintf("%x", k)) {
			t.Fatal("key bytes in the output")
		}
	}
	for _, f := range []string{"keys/master.key", "keys/retired/" + res.OldID + ".key"} {
		if fi, err := os.Stat(filepath.Join(r.dir, f)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, fi, err)
		}
	}
}

// A failure after the COMMIT says the database is already re-sealed and where the new key is; a
// re-run after a roll-forward says the earlier re-key has now finished.
func TestRekeyFailureAfterCommitNamesTheKeyFile(t *testing.T) {
	for _, point := range []string{"committed", "after-commit", "after-checkpoint"} {
		t.Run(point, func(t *testing.T) {
			r := newRK(t)
			cfg := r.cfg()
			boom := errors.New("disk trouble")
			cfg.Hook = func(p string) error {
				if p == point {
					return boom
				}
				return nil
			}
			res, err := Rekey(context.Background(), cfg)
			if !errors.Is(err, boom) {
				t.Fatal(err)
			}
			for _, want := range []string{"is re-sealed with key " + res.NewID, "keys/master.key.next holds it", "do not delete it", "finishes the re-key"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error lacks %q: %v", want, err)
				}
			}
			if _, serr := os.Stat(KeyPath(r.dir) + nextSuffix); serr != nil {
				t.Errorf("master.key.next is gone: %v", serr)
			}
			// Running it again finishes the earlier re-key and says so.
			cfg2 := r.cfg()
			res2, err := Rekey(context.Background(), cfg2)
			if !errors.Is(err, ErrFinishedEarlier) || !strings.Contains(err.Error(), "has now been finished") || res2.NewID != res.NewID || res2.OldID == "" {
				t.Fatalf("rerun: %v (%+v, first %+v)", err, res2, res)
			}
			if _, serr := os.Stat(KeyPath(r.dir) + nextSuffix); serr == nil {
				t.Error("master.key.next is left after the rerun")
			}
		})
	}
}

// RetireReplacedKeys copies a replaced key once, skips the current key and a retired file that is
// already there, and never overwrites one.
func TestRetireReplacedKeys(t *testing.T) {
	data, kept := t.TempDir(), t.TempDir()
	cur, old := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	os.MkdirAll(filepath.Join(data, "keys"), 0o700)
	os.WriteFile(KeyPath(data), cur, 0o600)
	os.WriteFile(filepath.Join(kept, "master.key"), old, 0o600)
	os.MkdirAll(filepath.Join(kept, "retired"), 0o700)
	curBox, _ := New(cur)
	os.WriteFile(filepath.Join(kept, "retired", curBox.KeyID()+".key"), cur, 0o600) // the current key: skipped
	ids, err := RetireReplacedKeys(data, kept)
	oldBox, _ := New(old)
	if err != nil || len(ids) != 1 || ids[0] != oldBox.KeyID() {
		t.Fatalf("%v %v", ids, err)
	}
	p, _ := RetiredPath(data, oldBox.KeyID())
	if b, _ := os.ReadFile(p); !bytes.Equal(b, old) {
		t.Fatal("the copied bytes differ")
	}
	if ids, err := RetireReplacedKeys(data, kept); err != nil || len(ids) != 0 {
		t.Fatalf("a second run copied again: %v %v", ids, err)
	}
}

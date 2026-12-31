package statebackup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

const pass = "a long enough passphrase 42"

func testKey(t *testing.T) PublicKey {
	t.Helper()
	k, _, err := newKeyWith(pass, nil, minMemoryKiB, 1)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// macKeyOf derives the archive MAC key for k from the test passphrase.
func macKeyOf(t *testing.T, k PublicKey) []byte {
	t.Helper()
	m, err := MACKey(pass, k.KDF)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// liveData makes a data directory with a database (one meta row), a master key file
// and a certificate file, and returns the open store.
func liveData(t *testing.T) (string, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenIn(t, dir)
	if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('marker', 'live')`); err != nil {
		t.Fatal(err)
	}
	// The tunnel's credentials (plan 0041) are in no archive; the hub writes them again.
	for p, b := range map[string]string{"keys/master.key": "MASTER", "pki/panel/cert.pem": "CERT", "run/tunnel/credentials.json": "TUNNEL"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, st
}

func create(t *testing.T, dir string, st *store.Store, k PublicKey, at time.Time, mod func(*CreateConfig)) (Created, error) {
	t.Helper()
	cfg := CreateConfig{Data: dir, Pub: k, MACKey: macKeyOf(t, k), Version: "0.2.0", Snapshot: st.Snapshot, Now: func() time.Time { return at }}
	if mod != nil {
		mod(&cfg)
	}
	return Create(context.Background(), cfg)
}

func noLimit(string) (uint64, error) { return 1 << 40, nil }

// An archive written without the passphrase restores with it, not with a wrong one,
// and the rehearsal leaves the live data untouched.
func TestArchiveRoundTripRehearseAndRestore(t *testing.T) {
	dir, st := liveData(t)
	k := testKey(t)
	c, err := create(t, dir, st, k, time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Facts.Schema != store.KnownSchema() || c.Facts.Version != "0.2.0" {
		t.Errorf("facts %+v", c.Facts)
	}
	arch := filepath.Join(dir, StateDir, c.Name)
	if fi, err := os.Stat(arch); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode %v %v", fi, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, StateDir)); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", fi.Mode())
	}
	// The plaintext never appears in the file.
	raw, _ := os.ReadFile(arch)
	if bytes.Contains(raw, []byte("MASTER")) || bytes.Contains(raw, []byte("SQLite format")) {
		t.Fatal("plaintext in the archive")
	}
	before, _ := os.ReadFile(filepath.Join(dir, store.FileName))
	rep, err := Rehearse(context.Background(), RehearseConfig{Data: dir, Archive: arch, Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("rehearsal %+v", rep)
	}
	after, _ := os.ReadFile(filepath.Join(dir, store.FileName))
	if !bytes.Equal(before, after) {
		t.Error("the rehearsal changed the live database")
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(ents) != 0 {
		t.Errorf("rehearsal left %v", ents)
	}
	if _, err := Rehearse(context.Background(), RehearseConfig{Data: dir, Archive: arch, Passphrase: "the wrong passphrase!!", KnownSchema: store.KnownSchema(), FreeSpace: noLimit}); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}

	// Restore into a fresh data directory (a disaster recovery).
	fresh := t.TempDir()
	unlock, err := store.Lock(fresh)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Restore(context.Background(), RestoreConfig{Data: fresh, Archive: arch, Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit})
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if res.Kept != "" {
		t.Errorf("kept %q on a fresh directory", res.Kept)
	}
	if b, _ := os.ReadFile(filepath.Join(fresh, "keys/master.key")); string(b) != "MASTER" {
		t.Errorf("master key %q", b)
	}
	if _, err := os.Stat(filepath.Join(fresh, "run")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the archive holds the tunnel's directory: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(fresh, "pki/panel/cert.pem")); string(b) != "CERT" {
		t.Errorf("cert %q", b)
	}
	s2, err := store.Open(context.Background(), fresh)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var v string
	if err := s2.R.QueryRow(`SELECT value FROM meta WHERE key = 'marker'`).Scan(&v); err != nil || v != "live" {
		t.Fatalf("restored marker %q %v", v, err)
	}
}

// Restoring over an existing install keeps what it replaced, and refuses an archive
// whose schema is newer than the binary.
func TestRestoreKeepsTheReplacedFilesAndRefusesANewerSchema(t *testing.T) {
	dir, st := liveData(t)
	k := testKey(t)
	c, err := create(t, dir, st, k, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(dir, StateDir, c.Name)
	target := t.TempDir()
	s3, err := store.Open(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	s3.Close()
	os.MkdirAll(filepath.Join(target, "keys"), 0o700)
	os.WriteFile(filepath.Join(target, "keys/master.key"), []byte("OLD"), 0o600)

	if _, err := Restore(context.Background(), RestoreConfig{Data: target, Archive: arch, Passphrase: pass, KnownSchema: c.Facts.Schema - 1, FreeSpace: noLimit}); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("newer schema: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "keys/master.key")); string(b) != "OLD" {
		t.Fatal("a refused restore changed the data")
	}
	res, err := Restore(context.Background(), RestoreConfig{Data: target, Archive: arch, Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(res.Kept, "keys/master.key")); string(b) != "OLD" {
		t.Errorf("the old key was not kept in %s", res.Kept)
	}
	if _, err := os.Stat(filepath.Join(res.Kept, store.FileName)); err != nil {
		t.Errorf("the old database was not kept: %v", err)
	}
}

// The header is read before it is authenticated: its argon2id parameters are capped
// before anything is allocated or derived.
func TestHeaderOverTheArgonCapsIsRefusedBeforeDeriving(t *testing.T) {
	k := testKey(t)
	pub, _ := ecdh.X25519().GenerateKey(rand.Reader)
	for name, kdf := range map[string]KDF{
		"memory":  {Alg: "argon2id", MemoryKiB: MaxMemoryKiB + 1, Time: 1, Threads: 1, Salt: k.KDF.Salt},
		"time":    {Alg: "argon2id", MemoryKiB: minMemoryKiB, Time: MaxTime + 1, Threads: 1, Salt: k.KDF.Salt},
		"threads": {Alg: "argon2id", MemoryKiB: minMemoryKiB, Time: 1, Threads: MaxThreads + 1, Salt: k.KDF.Salt},
		"salt":    {Alg: "argon2id", MemoryKiB: minMemoryKiB, Time: 1, Threads: 1, Salt: []byte("short")},
		"alg":     {Alg: "scrypt", MemoryKiB: minMemoryKiB, Time: 1, Threads: 1, Salt: k.KDF.Salt},
	} {
		hb, err := encodeHeader(Header{Format: 1, KDF: kdf, StaticPub: k.Pub, EphPub: pub.PublicKey().Bytes(), Chunk: chunkSize})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if _, _, err := Decrypt(bytes.NewReader(hb), pass); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if time.Since(start) > time.Second {
			t.Errorf("%s: took %v (derived before checking?)", name, time.Since(start))
		}
	}
	// A header length over the cap is refused without reading it.
	var b bytes.Buffer
	b.WriteString(magic)
	binary.Write(&b, binary.BigEndian, uint32(1<<30))
	if _, _, err := ReadHeader(&b); err == nil {
		t.Error("a 1 GiB header length was accepted")
	}
}

// Every way of changing the file is caught: a flipped byte, a cut, an appended chunk,
// an edited header.
func TestTamperedArchivesAreRefused(t *testing.T) {
	dir, st := liveData(t)
	k := testKey(t)
	c, err := create(t, dir, st, k, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(filepath.Join(dir, StateDir, c.Name))
	_, hb, _ := ReadHeader(bytes.NewReader(orig))
	cases := map[string][]byte{
		"flipped":   flip(orig, len(orig)-20),
		"cut":       orig[:len(orig)-30],
		"cut chunk": orig[:len(hb)+4+chunkSize/2],
		"appended":  append(append([]byte{}, orig...), 0, 0, 0, 20, 1, 2, 3),
		"header":    bytes.Replace(orig, []byte(`"chunk":65536`), []byte(`"chunk":65536 `), 1),
	}
	for name, b := range cases {
		dest := filepath.Join(t.TempDir(), "x")
		_, err := Extract(bytes.NewReader(b), pass, dest, 1<<40)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The untouched file still extracts.
	if _, err := Extract(bytes.NewReader(orig), pass, filepath.Join(t.TempDir(), "x"), 1<<40); err != nil {
		t.Fatal(err)
	}
}

func flip(b []byte, i int) []byte {
	c := append([]byte{}, b...)
	c[i] ^= 0x40
	return c
}

// sealPlain makes an authentic archive around any plaintext (to test extraction rules).
func sealPlain(t *testing.T, k PublicKey, plain []byte) []byte {
	t.Helper()
	ephPub, shared, err := newEphemeral(k.Pub)
	if err != nil {
		t.Fatal(err)
	}
	hb, _ := encodeHeader(Header{Format: 1, KDF: k.KDF, StaticPub: k.Pub, EphPub: ephPub, Chunk: chunkSize, Created: time.Now()})
	s, _ := newSealer(shared, ephPub, k.Pub, hb)
	var out bytes.Buffer
	out.Write(hb)
	e := &encWriter{w: &out, s: s, mac: newMAC(macKeyOf(t, k), hb)}
	e.Write(plain)
	e.Close()
	return out.Bytes()
}

func tarOf(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, h := range entries {
		h := h
		body := strings.Repeat("x", int(h.Size))
		if h.Name == factsName {
			fj, _ := json.Marshal(Facts{Format: 1, Schema: 1})
			body, h.Size = string(fj), int64(len(fj))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	return b.Bytes()
}

// Extraction accepts only the facts, the database, keys/<name> and pki/<path>, as
// plain files; links, "..", absolute paths and other names are refused.
func TestExtractionRefusesEntriesOutsideTheList(t *testing.T) {
	k := testKey(t)
	ok := []tar.Header{{Name: factsName, Typeflag: tar.TypeReg, Mode: 0o600}, {Name: dbName, Typeflag: tar.TypeReg, Size: 3, Mode: 0o600}}
	if _, err := Extract(bytes.NewReader(sealPlain(t, k, tarOf(t, ok...))), pass, filepath.Join(t.TempDir(), "x"), 1<<30); err != nil {
		t.Fatalf("a good archive: %v", err)
	}
	for _, bad := range []tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg, Size: 1},
		{Name: "/etc/passwd", Typeflag: tar.TypeReg, Size: 1},
		{Name: "keys/../../x", Typeflag: tar.TypeReg, Size: 1},
		{Name: "keys/sub/x", Typeflag: tar.TypeReg, Size: 1},
		{Name: "bin/serverdock", Typeflag: tar.TypeReg, Size: 1},
		{Name: "pki/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/shadow"},
		{Name: "keys/hard", Typeflag: tar.TypeLink, Linkname: "serverdock.db"},
		{Name: "keys/big", Typeflag: tar.TypeReg, Size: maxSmallFile + 1},
	} {
		entries := append(append([]tar.Header{}, ok...), bad)
		dest := filepath.Join(t.TempDir(), "x")
		if _, err := Extract(bytes.NewReader(sealPlain(t, k, tarOf(t, entries...))), pass, dest, 1<<30); err == nil {
			t.Errorf("%s accepted", bad.Name)
		}
	}
	// An archive without a database is refused.
	if _, err := Extract(bytes.NewReader(sealPlain(t, k, tarOf(t, ok[0]))), pass, filepath.Join(t.TempDir(), "x"), 1<<30); err == nil {
		t.Error("an archive without a database was accepted")
	}
}

// The newest 7 are kept; a kill while writing the 8th leaves the 7 intact and the
// .tmp is not counted; an archive that fails verification deletes nothing else.
func TestRetentionKeepsSevenAndOnlyPrunesAfterAVerifiedArchive(t *testing.T) {
	dir, st := liveData(t)
	k := testKey(t)
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	for i := range 7 {
		if _, err := create(t, dir, st, k, t0.Add(time.Duration(i)*24*time.Hour), nil); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []ArchiveInfo { l, _ := List(dir); return l }
	if n := len(list()); n != 7 {
		t.Fatalf("%d archives", n)
	}
	oldest := list()[6].Name
	// A kill before the rename of the 8th: the .tmp is left, the 7 are intact.
	_, err := create(t, dir, st, k, t0.Add(7*24*time.Hour), func(c *CreateConfig) {
		c.beforeRename = func(string) error { return errors.New("killed") }
	})
	if err == nil {
		t.Fatal("the simulated kill did not fail")
	}
	if l := list(); len(l) != 7 || l[6].Name != oldest {
		t.Fatalf("after the kill: %v", l)
	}
	// A failed verification deletes only the new archive.
	_, err = create(t, dir, st, k, t0.Add(8*24*time.Hour), func(c *CreateConfig) {
		c.afterWrite = func(p string) {
			b, _ := os.ReadFile(p)
			os.WriteFile(p, flip(b, len(b)-5), 0o600)
		}
	})
	if err == nil {
		t.Fatal("a damaged archive passed verification")
	}
	if l := list(); len(l) != 7 || l[6].Name != oldest {
		t.Fatalf("after a failed verification: %v", l)
	}
	// A good 8th prunes the oldest.
	c, err := create(t, dir, st, k, t0.Add(9*24*time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Pruned) != 1 || c.Pruned[0] != oldest {
		t.Errorf("pruned %v", c.Pruned)
	}
	if l := list(); len(l) != 7 || l[0].Name != c.Name {
		t.Fatalf("after the 8th: %v", l)
	}
}

// Too little free space refuses before the snapshot is taken.
func TestCreateRefusesWithoutFreeSpace(t *testing.T) {
	dir, st := liveData(t)
	snapped := false
	_, err := create(t, dir, st, testKey(t), time.Now(), func(c *CreateConfig) {
		c.FreeSpace = func(string) (uint64, error) { return 1 << 20, nil }
		c.Snapshot = func(context.Context, string) error { snapped = true; return nil }
	})
	if !errors.Is(err, ErrNoSpace) || snapped {
		t.Fatalf("err %v, snapshot taken %v", err, snapped)
	}
}

// A passphrase below the minimum is refused; a weak one warns; a good one does not.
func TestPassphraseRules(t *testing.T) {
	if _, err := CheckPassphrase("short pass"); !errors.Is(err, ErrPassphraseTooShort) {
		t.Errorf("short: %v", err)
	}
	if _, err := CheckPassphrase(strings.Repeat("x", MaxPassphraseLen+1)); !errors.Is(err, ErrPassphraseTooLong) {
		t.Errorf("long: %v", err)
	}
	for _, weak := range []string{"password1234", "123456789012", "aaaaaaaaaaaa", "correcthorsebatterystaple"} {
		if w, err := CheckPassphrase(weak); err != nil || len(w) == 0 {
			t.Errorf("%q: warnings %v err %v", weak, w, err)
		}
	}
	if w, err := CheckPassphrase("plum Kettle 7 river-orbit"); err != nil || len(w) != 0 {
		t.Errorf("good: %v %v", w, err)
	}
	if _, _, err := NewKey("too short", nil); err == nil {
		t.Error("NewKey took a short passphrase")
	}
}

// The default parameters are inside the caps the restore side accepts.
func TestDefaultParametersAreInsideTheCaps(t *testing.T) {
	k := KDF{Alg: "argon2id", MemoryKiB: DefaultMemoryKiB, Time: DefaultTime, Threads: DefaultThreads, Salt: make([]byte, saltLen)}
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
}

// An archive forged with the public key alone (the AEAD is valid, but the forger has
// no MAC key) is refused before anything is written; a changed or missing tag too (M1).
func TestArchiveForgedWithThePublicKeyIsRefused(t *testing.T) {
	k := testKey(t)
	good := []tar.Header{{Name: factsName, Typeflag: tar.TypeReg, Mode: 0o600}, {Name: dbName, Typeflag: tar.TypeReg, Size: 3, Mode: 0o600}}
	plain := tarOf(t, good...)
	// The forger: everything a real archive has, from the public key, with a MAC key
	// of its own choosing.
	ephPub, shared, err := newEphemeral(k.Pub)
	if err != nil {
		t.Fatal(err)
	}
	hb, _ := encodeHeader(Header{Format: 1, KDF: k.KDF, StaticPub: k.Pub, EphPub: ephPub, Chunk: chunkSize, Created: time.Now()})
	s, _ := newSealer(shared, ephPub, k.Pub, hb)
	var forged bytes.Buffer
	forged.Write(hb)
	e := &encWriter{w: &forged, s: s, mac: newMAC(bytes.Repeat([]byte{7}, macSize), hb)}
	e.Write(plain)
	e.Close()
	dest := filepath.Join(t.TempDir(), "x")
	if _, err := Extract(bytes.NewReader(forged.Bytes()), pass, dest, 1<<30); !errors.Is(err, ErrNotAuthentic) {
		t.Fatalf("a forged archive: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("Extract wrote something before checking the tag")
	}
	real := sealPlain(t, k, plain)
	if _, err := Extract(bytes.NewReader(real), pass, filepath.Join(t.TempDir(), "ok"), 1<<30); err != nil {
		t.Fatalf("the real archive: %v", err)
	}
	flipped := append([]byte(nil), real...)
	flipped[len(flipped)-1] ^= 1
	if _, err := Extract(bytes.NewReader(flipped), pass, filepath.Join(t.TempDir(), "f"), 1<<30); !errors.Is(err, ErrNotAuthentic) {
		t.Fatalf("a changed tag: %v", err)
	}
	if _, err := Extract(bytes.NewReader(real[:len(real)-macSize]), pass, filepath.Join(t.TempDir(), "c"), 1<<30); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("no tag: %v", err)
	}
}

// A state archive carries keys/retired/ and a restore brings it back (plan 0033 D7): an old S3
// backup or a database from before a re-key cannot be opened without the retired key.
func TestStateArchiveCarriesRetiredKeys(t *testing.T) {
	dir, st := liveData(t)
	ret := filepath.Join(dir, "keys", "retired")
	if err := os.MkdirAll(ret, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ret, "0a0b0c0d.key"), []byte("RETIRED"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := testKey(t)
	c, err := create(t, dir, st, k, time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh := t.TempDir()
	unlock, err := store.Lock(fresh)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Restore(context.Background(), RestoreConfig{Data: fresh, Archive: filepath.Join(dir, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit})
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(fresh, "keys", "retired", "0a0b0c0d.key"))
	if err != nil || string(b) != "RETIRED" {
		t.Fatalf("the retired key was not restored: %q %v", b, err)
	}
	if fi, _ := os.Stat(filepath.Join(fresh, "keys", "retired")); fi == nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("retired/ mode %v", fi)
	}
}

// addApp makes a project with one service that has a named volume, and returns the
// service's id: the number in the Docker name of its volume (sd-<install>-s<id>-<name>).
func addApp(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	const at = "2026-12-01T00:00:00.000Z"
	id := insertID(t, db, `INSERT INTO projects(name, created_at) VALUES (?, ?)`, name, at)
	svc := insertID(t, db, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, 'web', 'nginx', 'running', 60, 3, 'stop_first', 10, 10, ?, ?)`, id, at, at)
	insertID(t, db, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', ?)`, svc, at)
	return svc
}

func insertID(t *testing.T, db *sql.DB, q string, args ...any) int64 {
	t.Helper()
	res, err := db.Exec(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// restoreInto restores arch over dir, whose database must be closed.
func restoreInto(t *testing.T, dir, arch string, at time.Time) {
	t.Helper()
	unlock, err := store.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := Restore(context.Background(), RestoreConfig{Data: dir, Archive: arch, Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit, Now: func() time.Time { return at }}); err != nil {
		t.Fatal(err)
	}
}

func reopen(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// An app made after the archive leaves its volume behind when the archive is
// restored; the next new app must not get that app's id, or it would start on its data.
func TestRestoreNeverGivesAnOldIDToANewApp(t *testing.T) {
	dir, st := liveData(t)
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	lost := addApp(t, st.W, "after-the-archive")
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Now())
	if next := addApp(t, reopen(t, dir).W, "after-the-restore"); next <= lost {
		t.Fatalf("the new service got id %d; the lost one had %d", next, lost)
	}
}

// The same archive restored twice: what was given out after the first restore is never given
// out after the second, because the counter is the time of the restore.
func TestRestoreTwiceNeverRepeatsAnID(t *testing.T) {
	dir, st := liveData(t)
	addApp(t, st.W, "in-the-archive")
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	arch := filepath.Join(dir, StateDir, c.Name)
	first := time.Now().Add(time.Hour)
	var given []int64
	for _, at := range []time.Time{first, first.Add(time.Minute)} {
		restoreInto(t, dir, arch, at)
		db := reopen(t, dir)
		for _, name := range []string{"a", "b", "c"} {
			id := addApp(t, db.W, name+at.Format("150405"))
			if want := at.Unix() + int64(len(given)%3) + 1; id != want {
				t.Fatalf("service id %d, want %d", id, want)
			}
			given = append(given, id)
		}
		_ = db.Close()
	}
	if given[3] <= given[2] {
		t.Fatalf("ids given out: %v", given)
	}
}

// The AUTOINCREMENT counter of every table the archive has goes up to the restore's
// time or above, with rows in the table or none, and higher again on a later restore.
func TestRestoreRaisesEveryIDCounter(t *testing.T) {
	dir, st := liveData(t)
	addApp(t, st.W, "in-the-archive")
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	arch := filepath.Join(dir, StateDir, c.Name)
	at := time.Now().Add(time.Hour)
	for _, at := range []time.Time{at, at.Add(time.Hour)} {
		restoreInto(t, dir, arch, at)
		db := reopen(t, dir)
		var tables, raised int
		if err := db.R.QueryRow(`SELECT count(*), count(s.seq) FILTER (WHERE s.seq >= ?) FROM sqlite_master m LEFT JOIN sqlite_sequence s ON s.name = m.name
			WHERE m.type = 'table' AND instr(upper(m.sql), 'AUTOINCREMENT') > 0`, at.Unix()).Scan(&tables, &raised); err != nil || tables == 0 || raised != tables {
			t.Fatalf("%d of %d counters raised: %v", raised, tables, err)
		}
		// projects and services had a row; deploys and task_runs were empty.
		svc := addApp(t, db.W, "new-"+at.Format("150405"))
		ids := map[string]int64{"service": svc,
			"deploy": insertDeploy(t, db.W, svc, nil, "queued"),
			"run":    insertID(t, db.W, `INSERT INTO task_runs(service_id, kind, state, started_at, finished_at, command_json) VALUES (?, 'run', 'succeeded', 1, 2, '["ls"]')`, svc)}
		var project int64
		if err := db.R.QueryRow(`SELECT project_id FROM services WHERE id = ?`, svc).Scan(&project); err != nil {
			t.Fatal(err)
		}
		ids["project"] = project
		for what, id := range ids {
			if id <= at.Unix() {
				t.Errorf("%s id %d is not above the restore's time %d", what, id, at.Unix())
			}
		}
		db.Close()
	}
}

// A clock that is behind the archive does not give lower ids than the archive's time.
func TestRestoreRaisesIDsToTheArchiveTimeWhenTheClockIsBehind(t *testing.T) {
	dir, st := liveData(t)
	made := time.Now()
	c, err := create(t, dir, st, testKey(t), made, nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Unix(1000, 0))
	if id := addApp(t, reopen(t, dir).W, "app"); id <= made.Unix() {
		t.Errorf("id %d is not above the archive's time %d", id, made.Unix())
	}
}

func insertDeploy(t *testing.T, db *sql.DB, service int64, job any, status string) int64 {
	t.Helper()
	return insertID(t, db, `INSERT INTO deploys(service_id, number, job_id, kind, status, snapshot_json, actor_kind, actor_id, created_at)
		VALUES (?, (SELECT count(*) + 1 FROM deploys WHERE service_id = ?), ?, 'deploy', ?, '{}', 'user', '1', '2026-12-01T00:00:00.000Z')`, service, service, job, status)
}

// addAccess signs a person in, gives them a token and queues a job with its deploy.
func addAccess(t *testing.T, db *sql.DB) {
	t.Helper()
	const at = "2026-12-01T00:00:00.000Z"
	user := insertID(t, db, `INSERT INTO users(username, password_hash, totp_confirmed_at, scope, created_at) VALUES ('alice', 'x', 1, 'admin', 1)`)
	insertID(t, db, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (x'01', 's1', ?, 1, 1, 9999999999, 9999999999, 0, 'ip', 'ua')`, user)
	insertID(t, db, `INSERT INTO auth_pending(id_hash, user_id, expires_at, tries_left, ip_key, created_at) VALUES (x'02', ?, 9999999999, 3, 'ip', 1)`, user)
	insertID(t, db, `INSERT INTO api_tokens(user_id, name, prefix, hash, scope, created_at, expires_at) VALUES (?, 'ci', 'sd_', x'03', 'write', 1, 9999999999)`, user)
	svc := addApp(t, db, "queued")
	for _, state := range []string{"queued", "succeeded"} {
		job := insertID(t, db, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES ('deploy', 'service:1', ?, 'user', '1', '{}', ?, '{}', ?, 60, ?)`, state, at, at, at)
		status := "queued"
		if state == "succeeded" {
			status = state
		}
		insertDeploy(t, db, svc, job, status)
	}
}

// count runs a SELECT count(*).
func count(t *testing.T, db *sql.DB, q string) (n int) {
	t.Helper()
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The archive's sessions, pending sign-ins, invitations, tokens and queued jobs do
// not come back to life; people and finished work stay.
func TestRestoreEndsOldAccess(t *testing.T) {
	dir, st := liveData(t)
	addAccess(t, st.W)
	if _, err := st.W.Exec(`INSERT INTO member_invites(username, token_hash, expires_at, invited_by, created_at) VALUES ('carol', x'04', 9999999999, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	// A build that waits for its queued job.
	insertID(t, st.W, `INSERT INTO builds(service_id, number, job_id, status, trigger, ref, actor_kind, actor_id, created_at)
		VALUES (1, 1, (SELECT id FROM jobs WHERE state = 'queued'), 'queued', 'user', 'main', 'user', '1', '2026-12-01T00:00:00.000Z')`)
	for _, state := range []string{"starting", "adopted", "attention"} {
		insertID(t, st.W, `INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('p', 'shop', 'd', '{}', ?, 'x')`, state)
	}
	// Plan 0047: a phone, the panel's push key, and an open and an ended terminal.
	insertID(t, st.W, `INSERT INTO push_keys(id, public_key, private_enc, created_at) VALUES (1, zeroblob(65), x'00', 1)`)
	insertID(t, st.W, `INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
		VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', 1, 's', zeroblob(32), x'00', 'google', 'https://panel.example.com', 'phone', 1)`)
	insertID(t, st.W, `INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, state, created_at, opened_at) VALUES ('tttttttttttttttttttttttt', 'container', 1, 's', 'shop/web', 'open', 1, 1)`)
	insertID(t, st.W, `INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, state, created_at, ended_at, end_reason) VALUES ('uuuuuuuuuuuuuuuuuuuuuuuu', 'host', 1, 's', 'root', 'ended', 1, 2, 'closed')`)
	// Plan 0067: a channel was told that these deploys started.
	if _, err := st.W.Exec(`UPDATE deploys SET start_told = '[1]'`); err != nil {
		t.Fatal(err)
	}
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Now())
	if _, err := os.Stat(filepath.Join(dir, store.FileName+"-wal")); !os.IsNotExist(err) {
		t.Errorf("a -wal beside the restored database: %v", err)
	}
	db := reopen(t, dir).R
	for q, want := range map[string]int{
		`SELECT count(*) FROM sessions`:                            0,
		`SELECT count(*) FROM auth_pending`:                        0,
		`SELECT count(*) FROM member_invites`:                      0,
		`SELECT count(*) FROM adoptions WHERE state = 'attention'`: 2,
		// Both are marked: no volume of theirs is removed on the restored record's word.
		`SELECT count(*) FROM adoptions WHERE reason_code = 'restored'`: 2,
		// The console cannot send it: it waits, unsent, for the server's next start.
		`SELECT count(*) FROM alerts WHERE kind = 'adoption_attention' AND send_state IS NULL`:         2,
		`SELECT count(*) FROM adoptions WHERE state = 'adopted'`:                                       1,
		`SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL`:                                     0,
		`SELECT count(*) FROM api_tokens`:                                                              1,
		`SELECT count(*) FROM jobs WHERE state = 'queued'`:                                             0,
		`SELECT count(*) FROM jobs WHERE state = 'cancelled'`:                                          1,
		`SELECT count(*) FROM jobs WHERE state = 'succeeded'`:                                          1,
		`SELECT count(*) FROM deploys WHERE status = 'cancelled'`:                                      1,
		`SELECT count(*) FROM builds WHERE status = 'cancelled'`:                                       1,
		`SELECT count(*) FROM deploys WHERE status = 'succeeded'`:                                      1,
		`SELECT count(*) FROM deploys WHERE start_told IS NOT NULL`:                                    0,
		`SELECT count(*) FROM users WHERE password_hash IS NOT NULL`:                                   1,
		`SELECT count(*) FROM push_keys`:                                                               0,
		`SELECT count(*) FROM push_subscriptions`:                                                      0,
		`SELECT count(*) FROM terminal_sessions WHERE end_reason = 'signed_out' AND may_still_run = 1`: 1,
		`SELECT count(*) FROM terminal_sessions WHERE end_reason = 'closed' AND may_still_run = 0`:     1,
	} {
		if n := count(t, db, q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// People and ids (plan 0039): somebody removed before the archive stays removed. A removal, a
// revocation and an invitation made after the archive cannot be in it: the removed person's
// account is back (the command says so and names everyone), but nothing they held works.
func TestRestoreBringsNoRemovedPersonTokenOrInvitationBack(t *testing.T) {
	dir, st := liveData(t)
	addAccess(t, st.W) // alice, with a session and a token
	insertID(t, st.W, `INSERT INTO users(username, removed_name, removed_at, scope, created_at) VALUES ('removed:2', 'gone', 5, 'write', 1)`)
	bob := insertID(t, st.W, `INSERT INTO users(username, password_hash, totp_confirmed_at, scope, created_at) VALUES ('bob', 'x', 1, 'write', 1)`)
	insertID(t, st.W, `INSERT INTO api_tokens(user_id, name, prefix, hash, scope, created_at, expires_at) VALUES (?, 'bobs', 'sd_', x'05', 'write', 1, 9999999999)`, bob)
	insertID(t, st.W, `INSERT INTO member_invites(username, token_hash, expires_at, invited_by, created_at) VALUES ('carol', x'04', 9999999999, 1, 1)`)
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DELETE FROM member_invites`,
		`UPDATE api_tokens SET revoked_at = 7`,
		`UPDATE users SET removed_at = 7, removed_name = 'bob', username = 'removed:3', password_hash = NULL, totp_confirmed_at = NULL WHERE username = 'bob'`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Now())
	db := reopen(t, dir).R
	for q, want := range map[string]int{
		`SELECT count(*) FROM users WHERE removed_name = 'gone' AND removed_at = 5 AND password_hash IS NULL`: 1,
		`SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL`:                                            0,
		`SELECT count(*) FROM sessions`:                                                                       0,
		`SELECT count(*) FROM member_invites`:                                                                 0,
		`SELECT count(*) FROM users WHERE username = 'bob' AND removed_at IS NULL`:                            1, // undone, as printed
	} {
		if n := count(t, db, q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// An archive from an older ServerDock lacks tables; what it has is still prepared,
// and it migrates afterwards. (Job ids are not asserted: before schema 7 a later
// migration rebuilds jobs and drops its counter.)
func TestRestoreOfAnOlderSchema(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenWith(context.Background(), dir, store.Options{Migrations: store.BuiltinMigrations()[:6]})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	addAccess(t, st.W)
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Facts.Schema != 6 {
		t.Fatalf("schema %d", c.Facts.Schema)
	}
	lost := addApp(t, st.W, "after-the-archive")
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Now())
	db := reopen(t, dir)
	if n := count(t, db.R, `SELECT (SELECT count(*) FROM sessions) + (SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL) + (SELECT count(*) FROM jobs WHERE state = 'queued')`); n != 0 {
		t.Errorf("%d sessions, tokens or queued jobs left", n)
	}
	if next := addApp(t, db.W, "after-the-restore"); next <= lost {
		t.Errorf("service id %d, the lost one had %d", next, lost)
	}
}

// A failure while preparing the copy stops the restore before any file is moved.
func TestRestoreThatCannotPrepareTheCopyChangesNothing(t *testing.T) {
	dir, st := liveData(t)
	addAccess(t, st.W)
	if _, err := st.W.Exec(`CREATE TRIGGER stop BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'stop here'); END`); err != nil {
		t.Fatal(err)
	}
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	before, _ := os.ReadFile(filepath.Join(dir, store.FileName))
	_, err = Restore(context.Background(), RestoreConfig{Data: dir, Archive: filepath.Join(dir, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit})
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, store.FileName)); !bytes.Equal(before, after) {
		t.Error("the live database changed")
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "backups")); len(ents) != 1 { // state/ only
		t.Errorf("something was moved aside: %v", ents)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "keys/master.key")); string(b) != "MASTER" {
		t.Errorf("master key %q", b)
	}
}

// An archive whose counters are ahead of the clock (it was made where the clock ran
// fast) is restored twice: the second restore must not repeat the first one's ids.
func TestRestoreTwiceWithCountersAheadOfTheClock(t *testing.T) {
	dir, st := liveData(t)
	addApp(t, st.W, "in-the-archive")
	ahead := time.Now().Add(1000 * time.Hour).Unix()
	if _, err := st.W.Exec(`UPDATE sqlite_sequence SET seq = ?`, ahead); err != nil {
		t.Fatal(err)
	}
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	arch := filepath.Join(dir, StateDir, c.Name)
	restoreInto(t, dir, arch, time.Now())
	db := reopen(t, dir)
	lost := addApp(t, db.W, "after-the-first-restore")
	db.Close()
	restoreInto(t, dir, arch, time.Now().Add(time.Minute))
	if next := addApp(t, reopen(t, dir).W, "after-the-second"); next == lost || next <= ahead {
		t.Fatalf("service id %d, the lost one had %d and the archive's counter was %d", next, lost, ahead)
	}
}

// A restore made with the clock a year ahead leaves counters ahead of the corrected
// clock; an ordinary archive of that state must still give new ids.
func TestRestoreAfterARestoreWithTheClockAYearAhead(t *testing.T) {
	dir, st := liveData(t)
	k := testKey(t)
	first, err := create(t, dir, st, k, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, first.Name), time.Now().AddDate(1, 0, 0))
	db := reopen(t, dir)
	addApp(t, db.W, "before-the-second-archive")
	c, err := create(t, dir, db, k, time.Now().Add(time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	lost := addApp(t, db.W, "after-the-second-archive")
	db.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Now())
	if next := addApp(t, reopen(t, dir).W, "after-the-restore"); next <= lost {
		t.Fatalf("service id %d, the lost one had %d", next, lost)
	}
}

// A process killed after the keys were put in place, before the database was, leaves
// the old database where it was: never a directory that looks like a fresh install.
func TestRestoreKilledBeforeTheDatabaseKeepsTheOldOne(t *testing.T) {
	dir, st := liveData(t)
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	before, _ := os.ReadFile(filepath.Join(dir, store.FileName))
	_, err = Restore(context.Background(), RestoreConfig{Data: dir, Archive: filepath.Join(dir, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit,
		atStep: func(step string) error {
			if step == stepBeforeDatabase {
				return errors.New("killed")
			}
			return nil
		}})
	if err == nil {
		t.Fatal("the simulated kill did not fail")
	}
	if after, err := os.ReadFile(filepath.Join(dir, store.FileName)); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the old database is not in place: %v", err)
	}
}

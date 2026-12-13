package statebackup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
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
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('marker', 'live')`); err != nil {
		t.Fatal(err)
	}
	for p, b := range map[string]string{"keys/master.key": "MASTER", "pki/panel/cert.pem": "CERT"} {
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

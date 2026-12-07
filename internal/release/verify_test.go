package release

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

func keyset(t *testing.T, current, next *releasetest.Key) *KeySet {
	t.Helper()
	cur, nxt := []byte(PlaceholderMarker), []byte(PlaceholderMarker)
	if current != nil {
		cur = current.PublicPEM
	}
	if next != nil {
		nxt = next.PublicPEM
	}
	ks, err := NewKeySet(cur, nxt)
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

func TestVerifyAcceptsCurrentAndNextKey(t *testing.T) {
	a, b := releasetest.NewKey(t), releasetest.NewKey(t)
	ks := keyset(t, &a, &b)
	if len(ks.Keys) != 2 || ks.Keys[0].Slot != "current" || ks.Keys[1].Slot != "next" || ks.Keys[0].ID == ks.Keys[1].ID {
		t.Fatalf("%+v", ks.Keys)
	}
	m := []byte(goodManifest())
	for slot, k := range map[string]releasetest.Key{"current": a, "next": b} {
		id, err := Verify(m, k.Sign(t, m), ks)
		if err != nil {
			t.Fatalf("%s key: %v", slot, err)
		}
		want := ks.Keys[0].ID
		if slot == "next" {
			want = ks.Keys[1].ID
		}
		if id != want || len(id) != 16 {
			t.Errorf("%s key: id %q, want %q", slot, id, want)
		}
	}
	// Check parses only after the signature is good.
	if mf, id, err := Check(m, a.Sign(t, m), ks); err != nil || mf.Version != "0.1.0" || id != ks.Keys[0].ID {
		t.Fatalf("Check: %v %v", mf, err)
	}
	// Only the next slot filled: it still verifies (rotation in progress).
	if _, err := Verify(m, b.Sign(t, m), keyset(t, nil, &b)); err != nil {
		t.Errorf("next alone: %v", err)
	}
	// The same key twice is refused, and a non-P-256 key too.
	if _, err := NewKeySet(a.PublicPEM, a.PublicPEM); err == nil {
		t.Error("the same key in both slots was accepted")
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&p384.PublicKey)
	if _, err := NewKeySet(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), []byte(PlaceholderMarker)); err == nil {
		t.Error("a P-384 key was accepted")
	}
}

func TestVerifyRefusesUnknownKey(t *testing.T) {
	a, b, stranger := releasetest.NewKey(t), releasetest.NewKey(t), releasetest.NewKey(t)
	ks := keyset(t, &a, &b)
	m := []byte(goodManifest())
	if id, err := Verify(m, stranger.Sign(t, m), ks); err == nil || id != "" || !strings.Contains(err.Error(), "does not match any release key") {
		t.Fatalf("a signature from another key: %q %v", id, err)
	}
}

func TestVerifyRefusesTamperedAndOversized(t *testing.T) {
	a := releasetest.NewKey(t)
	ks := keyset(t, &a, nil)
	m := []byte(goodManifest())
	sig := a.Sign(t, m)

	flip := func(b []byte, i int) []byte { c := bytes.Clone(b); c[i] ^= 1; return c }
	cases := map[string]struct{ m, s []byte }{
		"manifest changed by one bit":   {flip(m, 40), sig},
		"manifest with a byte appended": {append(bytes.Clone(m), '\n'), sig},
		"manifest shortened":            {m[:len(m)-1], sig},
		"signature changed by one bit":  {m, flip(sig, len(sig)-3)},
		"signature header changed":      {m, flip(sig, 0)},
		"signature truncated":           {m, sig[:len(sig)-1]},
		"signature with trailing bytes": {m, append(bytes.Clone(sig), 0, 0, 0, 0, 0, 0, 0)},
		"signature of 81 bytes":         {m, append(bytes.Clone(sig), bytes.Repeat([]byte{0}, 81-len(sig))...)},
		"signature of 4096 zero bytes":  {m, append(bytes.Clone(sig), make([]byte, 4096)...)},
		"empty signature":               {m, nil},
		"random signature":              {m, bytes.Repeat([]byte{0x30}, 71)},
		"raw r||s":                      {m, make([]byte, 64)},
		"empty manifest":                {nil, sig},
		"manifest of 16 KiB + 1":        {bytes.Repeat([]byte("a"), MaxManifestSize+1), sig},
		"signature of another manifest": {[]byte("serverdock-release-manifest 1\n"), sig},
	}
	for name, c := range cases {
		if id, err := Verify(c.m, c.s, ks); err == nil || id != "" {
			t.Errorf("%s: verified as %q", name, id)
		}
	}
	// The bounds are checked before any key is tried: an oversized signature fails even with no keys.
	if _, err := Verify(m, make([]byte, 81), &KeySet{}); err == nil || errors.Is(err, ErrNoKeys) {
		t.Errorf("an oversized signature should be refused for its size first: %v", err)
	}
	// A manifest exactly at the limit with a good signature verifies (the limit is inclusive).
	big := bytes.Repeat([]byte("a"), MaxManifestSize)
	if _, err := Verify(big, a.Sign(t, big), ks); err != nil {
		t.Errorf("16 KiB exactly: %v", err)
	}
}

func FuzzVerify(f *testing.F) {
	k := releasetest.Key{}
	{
		priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		k.Priv = priv
	}
	// The fuzzer cannot sign: it only has to never panic and never accept without a key.
	ks := &KeySet{Keys: []Key{{Slot: "current", ID: "x", Pub: &k.Priv.PublicKey}}}
	f.Add([]byte(goodManifest()), []byte{0x30, 0x45, 0x02, 0x21})
	f.Add([]byte{}, []byte{})
	f.Add(bytes.Repeat([]byte("x"), 100), bytes.Repeat([]byte{0xff}, 100))
	f.Fuzz(func(t *testing.T, m, s []byte) {
		id, err := Verify(m, s, ks)
		if err == nil {
			t.Fatalf("a random signature verified as %q", id)
		}
		if _, err := Verify(m, s, nil); !errors.Is(err, ErrNoKeys) && len(s) <= MaxSignatureSize && len(s) > 0 && len(m) > 0 && len(m) <= MaxManifestSize {
			t.Fatalf("no keys must fail closed: %v", err)
		}
	})
}

func TestPlaceholderKeysFailClosed(t *testing.T) {
	cur, err := os.ReadFile("keys/current.pem")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := EmbeddedKeys()
	if err != nil {
		t.Fatalf("the committed key files do not parse: %v", err)
	}
	if strings.HasPrefix(strings.TrimSpace(string(cur)), PlaceholderMarker) {
		// Until the maintainer commits the real keys: nothing verifies, whatever the signature.
		if embedded.Usable() || len(embedded.Keys) != 0 || len(embedded.Placeholders) != 2 {
			t.Fatalf("placeholder keys must give an empty set: %+v", embedded)
		}
		some := releasetest.NewKey(t)
		m := []byte(goodManifest())
		if _, err := Verify(m, some.Sign(t, m), embedded); !errors.Is(err, ErrNoKeys) {
			t.Fatalf("a valid signature must still fail with ErrNoKeys, got %v", err)
		}
		if _, _, err := Check(m, some.Sign(t, m), embedded); !errors.Is(err, ErrNoKeys) {
			t.Fatalf("Check: %v", err)
		}
	} else if !embedded.Usable() || len(embedded.Placeholders) != 0 {
		t.Fatalf("real keys are committed but the set is not usable: %+v", embedded)
	}
	// A placeholder in one slot leaves the other slot working.
	a := releasetest.NewKey(t)
	m := []byte(goodManifest())
	half := keyset(t, &a, nil)
	if len(half.Placeholders) != 1 || half.Placeholders[0] != "next" {
		t.Fatalf("%+v", half)
	}
	if _, err := Verify(m, a.Sign(t, m), half); err != nil {
		t.Fatal(err)
	}
	// Damaged key text is an error, never a silently empty set.
	for _, bad := range []string{"", "garbage", "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n", string(a.PublicPEM) + string(a.PublicPEM), string(a.PublicPEM) + "trailing", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"} {
		if ks, err := NewKeySet([]byte(bad), []byte(PlaceholderMarker)); err == nil {
			t.Errorf("accepted damaged key text %q: %+v", bad, ks)
		}
	}
}

func TestReleaseBuildEmbedsOnlyProductionKeyIDs(t *testing.T) {
	// In a build without the releasetestkeys tag (every release build) the key set is the committed files and nothing else.
	embedded, err := EmbeddedKeys()
	if err != nil {
		t.Fatal(err)
	}
	prod, err := ProductionKeys()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(prod.IDs(), ",") != strings.Join(embedded.IDs(), ",") || len(prod.Placeholders) != len(embedded.Placeholders) {
		t.Fatalf("ProductionKeys %v differs from the committed keys %v", prod.IDs(), embedded.IDs())
	}
	// Independently of the package's own parser: the ids are those of the PEM files in keys/.
	var want []string
	for _, f := range []string{"current", "next"} {
		b, err := os.ReadFile(filepath.Join("keys", f+".pem"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(strings.TrimSpace(string(b)), PlaceholderMarker) {
			continue
		}
		pub, err := ParsePublicKey(b)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := KeyID(pub)
		want = append(want, id)
	}
	if strings.Join(prod.IDs(), ",") != strings.Join(want, ",") {
		t.Fatalf("key ids %v, committed files give %v", prod.IDs(), want)
	}
	// The override exists only in tagged files: the untagged package source names no test key variable.
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "keys_testkeys.go" {
			continue
		}
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), "SERVERDOCK_RELEASE_TEST_KEYS") {
			t.Errorf("%s mentions the test key variable outside the tagged file", f)
		}
	}
}

// ---- openssl interoperability (plan 0009 step 1, V10) ----

func opensslPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl is not installed")
	}
	return p
}

// opensslVerify runs the exact check the install script makes: exit status 0 and the output "Verified OK".
func opensslVerify(t *testing.T, ssl, pub, sig, manifest string) (ok bool, out string) {
	t.Helper()
	cmd := exec.Command(ssl, "dgst", "-sha256", "-verify", pub, "-signature", sig, manifest)
	b, err := cmd.CombinedOutput()
	out = strings.TrimSpace(string(b))
	return err == nil && out == "Verified OK", out
}

func TestOpenSSLSignatureVerifiesInGoAndBack(t *testing.T) {
	t.Run("a signature made by openssl in the spike verifies in Go", func(t *testing.T) {
		// testdata/v10 holds the public key, the manifest and the 71-byte DER signature the
		// spike made on a real host with `openssl dgst -sha256 -sign`; the private key was destroyed.
		pub, _ := os.ReadFile("testdata/v10/pub.pem")
		m, _ := os.ReadFile("testdata/v10/manifest.txt")
		sig, _ := os.ReadFile("testdata/v10/good.sig")
		ks, err := NewKeySet(pub, []byte(PlaceholderMarker))
		if err != nil {
			t.Fatal(err)
		}
		if id, err := Verify(m, sig, ks); err != nil || id != ks.Keys[0].ID {
			t.Fatalf("Verify: %q %v", id, err)
		}
		tampered := bytes.Replace(m, []byte("floor 0.0.0"), []byte("floor 0.0.1"), 1)
		if _, err := Verify(tampered, sig, ks); err == nil {
			t.Fatal("a changed manifest verified")
		}
		// And openssl agrees on the same files (skipped without openssl).
		if ssl, err := exec.LookPath("openssl"); err == nil {
			if ok, out := opensslVerify(t, ssl, "testdata/v10/pub.pem", "testdata/v10/good.sig", "testdata/v10/manifest.txt"); !ok {
				t.Errorf("openssl on the testdata: %q", out)
			}
		}
	})

	t.Run("a Go signature verifies in openssl", func(t *testing.T) {
		ssl := opensslPath(t)
		dir := t.TempDir()
		k := releasetest.NewKey(t)
		pub := filepath.Join(dir, "pub.pem")
		if err := os.WriteFile(pub, k.PublicPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		mpath, spath := filepath.Join(dir, "m.txt"), filepath.Join(dir, "m.sig")
		sizes := map[int]bool{}
		// A DER signature is 68 to 72 bytes: many runs cover the short encodings.
		for i := 0; i < 60; i++ {
			m := []byte(goodManifest() + strings.Repeat("x", i))
			sig := k.Sign(t, m)
			sizes[len(sig)] = true
			if len(sig) > MaxSignatureSize {
				t.Fatalf("a Go signature is %d bytes", len(sig))
			}
			os.WriteFile(mpath, m, 0o600)
			os.WriteFile(spath, sig, 0o600)
			if ok, out := opensslVerify(t, ssl, pub, spath, mpath); !ok {
				t.Fatalf("openssl refused a Go signature of %d bytes: %q", len(sig), out)
			}
		}
		if len(sizes) < 2 {
			t.Logf("only signature sizes %v were seen", sizes)
		}
		// A changed manifest fails in openssl too, with a non-zero exit and no "Verified OK".
		os.WriteFile(mpath, []byte(goodManifest()+"x"), 0o600)
		if ok, out := opensslVerify(t, ssl, pub, spath, mpath); ok || strings.Contains(out, "Verified OK") {
			t.Fatalf("openssl accepted a changed manifest: %q", out)
		}
	})

	t.Run("a key and signature made by openssl verify in Go", func(t *testing.T) {
		ssl := opensslPath(t)
		dir := t.TempDir()
		run := func(args ...string) {
			t.Helper()
			if out, err := exec.Command(ssl, args...).CombinedOutput(); err != nil {
				t.Fatalf("openssl %v: %v\n%s", args, err, out)
			}
		}
		priv, pub := filepath.Join(dir, "k.pem"), filepath.Join(dir, "pub.pem")
		run("ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", priv)
		run("ec", "-in", priv, "-pubout", "-out", pub)
		mpath, spath := filepath.Join(dir, "m.txt"), filepath.Join(dir, "m.sig")
		os.WriteFile(mpath, []byte(goodManifest()), 0o600)
		run("dgst", "-sha256", "-sign", priv, "-out", spath, mpath)
		pb, _ := os.ReadFile(pub)
		sig, _ := os.ReadFile(spath)
		ks, err := NewKeySet(pb, []byte(PlaceholderMarker))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Verify([]byte(goodManifest()), sig, ks); err != nil {
			t.Fatalf("Go refused an openssl signature: %v", err)
		}
		// Go and openssl give the same key id input: the SPKI of the openssl public key.
		if ok, out := opensslVerify(t, ssl, pub, spath, mpath); !ok {
			t.Fatalf("openssl: %q", out)
		}
	})
}

// A key file is one PEM block: text before it is refused as well as text after it
// (pem.Decode would skip the former).
func TestParsePublicKeyRefusesDataAroundTheBlock(t *testing.T) {
	good := releasetest.NewKey(t).PublicPEM
	if _, err := ParsePublicKey(good); err != nil {
		t.Fatalf("the plain block: %v", err)
	}
	if _, err := ParsePublicKey(append([]byte("\n  \n"), good...)); err != nil {
		t.Fatalf("white space before the block is fine: %v", err)
	}
	if _, err := ParsePublicKey(append([]byte("note: swapped by hand\n"), good...)); err == nil || !strings.Contains(err.Error(), "before") {
		t.Fatalf("text before the block: %v", err)
	}
	if _, err := ParsePublicKey(append(append([]byte{}, good...), []byte("trailing\n")...)); err == nil {
		t.Fatal("text after the block was accepted")
	}
}

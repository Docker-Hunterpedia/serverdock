//go:build releasetestkeys

package release

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// The file fallback of the test build (the install end-to-end job): with no variable, the key file at the
// default path is trusted; with neither, the committed keys stand. Run with -tags releasetestkeys.
func TestTestKeysFileFallback(t *testing.T) {
	t.Setenv(TestKeysEnv, "")
	old := defaultTestKeysFile
	t.Cleanup(func() { defaultTestKeysFile = old })

	defaultTestKeysFile = filepath.Join(t.TempDir(), "absent.pem")
	if _, ok := testKeyOverride(); ok {
		t.Fatal("no variable and no file must leave the committed keys in place")
	}

	k := releasetest.NewKey(t)
	defaultTestKeysFile = filepath.Join(t.TempDir(), "test-keys.pem")
	if err := os.WriteFile(defaultTestKeysFile, k.PublicPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	// The file is trusted only when root owns it. The test does not run as root, so its own file must give no keys ...
	if os.Geteuid() != 0 {
		if ks, ok := testKeyOverride(); !ok || len(ks.Keys) != 0 {
			t.Fatalf("a file that root does not own must give an empty set, got %v %+v", ok, ks)
		}
	}
	// ... and with this user as the required owner it is used.
	oldUID := requiredOwnerUID
	t.Cleanup(func() { requiredOwnerUID = oldUID })
	requiredOwnerUID = uint32(os.Geteuid())
	ks, ok := testKeyOverride()
	if !ok || len(ks.Keys) != 1 {
		t.Fatalf("the file at the default path was not used: %v %+v", ok, ks)
	}
	pub, _ := ParsePublicKey(k.PublicPEM)
	id, _ := KeyID(pub)
	if ks.Keys[0].ID != id {
		t.Fatalf("key id %s, want %s", ks.Keys[0].ID, id)
	}

	// The variable wins over the file, and an unreadable variable path means no keys at all.
	t.Setenv(TestKeysEnv, filepath.Join(t.TempDir(), "missing.pem"))
	if ks, ok := testKeyOverride(); !ok || len(ks.Keys) != 0 {
		t.Fatalf("an unreadable variable path must give an empty set, got %v %+v", ok, ks)
	}
}

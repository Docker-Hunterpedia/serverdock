package e2e

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// Not a test by itself: it installs OLD with the dashboard, offers another version with news, and waits
// while somebody watches the update in a browser (web/e2e/watch-update.mjs has the steps). It runs only
// with SERVERDOCK_E2E_HOLD=<the version to offer>, on a set made with `mkrelease --spa`.
func TestWatchedUpdate(t *testing.T) {
	to := os.Getenv("SERVERDOCK_E2E_HOLD")
	if to == "" {
		t.Skip("set SERVERDOCK_E2E_HOLD to the version to offer")
	}
	h := newHost(t)
	writeNews(t, h.set, to)
	h.fresh(relset.Old)
	p, acc := h.firstAdmin()
	h.setServerEnv(appFlags + " --release-base-url " + h.srv.URL())
	h.restartAndWait()
	h.srv.SetLatest(to)
	// As on a server that has run for a while: the install's own starts would otherwise count against
	// the unit's start limit (5 in 10 minutes), and a failed trial's way back needs 4.
	h.must(h.sudo("systemctl", "reset-failed", "serverdock"), "reset-failed")
	if err := p.reauth(); err != nil {
		t.Fatal(err)
	}
	if err := p.action("system.update_check", map[string]any{}, nil); err != nil {
		t.Fatalf("system.update_check: %v", err)
	}
	// The password and the seed of a server that is removed with its container: for the browser only.
	login, _ := json.Marshal(map[string]string{"user": acc.User, "password": acc.Pass, "secret": acc.Secret, "from": relset.Old, "to": to})
	if err := os.WriteFile(filepath.Join(h.logDir, "login.json"), login, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := filepath.Join(h.logDir, "stop")
	h.waitFor("the browser to be done", 20*time.Minute, time.Second, func() bool {
		_, err := os.Stat(stop)
		return err == nil
	})
}

// writeNews puts a signed news file beside the release, as `make release` does.
func writeNews(t *testing.T, set *relset.Set, version string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(set.Dir, relset.SigningKey))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("no signing key in the set")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	news, err := release.MarshalNews(version, []string{"A line about what is new in this version.", "A second line of news."})
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{release.NewsName: news, release.NewsSigName: relset.Sign(key.(*ecdsa.PrivateKey), news)} {
		if err := os.WriteFile(filepath.Join(set.ArtifactDir(version), name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

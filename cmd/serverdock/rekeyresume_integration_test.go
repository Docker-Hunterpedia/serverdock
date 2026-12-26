//go:build integration

package main

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// TestIntegrationRekeyResumeRealProgram (plan 0046 E5, which finishes plan 0033's integration tests):
// a database restored from before a re-key is refused by the server, `admin rekey-master --resume`
// re-seals it, also after it was killed on either side of its commit, and a deploy then reads the
// secret. Server and command are the built program. No server is enrolled.
func TestIntegrationRekeyResumeRealProgram(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		m10bSkipOrFail(t, "SD_TEST_APP_IMAGE is not set")
	}
	base := testbin.ShortDir(t)
	k := &killRig{t: t, data: filepath.Join(base, "data")}
	addrs, release := testbin.ReserveAddrs(t, 2)
	k.listen, k.https = addrs[0], addrs[1]
	k.releaseServer, k.releaseApp = release, func() {}
	_, port, _ := net.SplitHostPort(addrs[0])
	k.args = []string{"server", "--data", k.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", k.listen, "--https-listen", k.https,
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.239.1.0/24", "--project-pool", "10.240.1.0/24"}
	project := "rk" + port // container names are Docker-wide
	const secret = "sd-rekey-secret-7f3a9c2e51"
	pauseDir := filepath.Join(base, "pause")
	if err := os.MkdirAll(pauseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.cleanup)

	// Every output and every key that ever existed, for the scan at the end.
	var outputs []string
	keys := map[string]bool{}
	noteKeys := func() {
		files := []string{secretbox.KeyPath(k.data), secretbox.KeyPath(k.data) + ".next"}
		retired, _ := filepath.Glob(filepath.Join(secretbox.RetiredDir(k.data), "*.key"))
		for _, f := range append(files, retired...) {
			if b, err := os.ReadFile(f); err == nil && len(b) > 0 {
				keys[string(b)] = true
			}
		}
	}

	var admin *adminSession
	// serveAndDeploy starts the server, deploys and reads the secret from the new container, then stops.
	number := 0
	serveAndDeploy := func() {
		t.Helper()
		p := k.server()
		defer func() { outputs = append(outputs, p.Logs()) }()
		if err := p.WaitLog("control plane listening", 60*time.Second); err != nil {
			t.Fatalf("the server did not start: %v", err)
		}
		// Known at once, so that the clean-up removes the app network whatever fails next.
		if k.instance == "" && !k.scan(`SELECT value FROM meta WHERE key = 'install_id'`, nil, &k.instance) {
			t.Fatal("no install id")
		}
		if admin == nil {
			admin = newAdminSession(t, k.https, k.data)
			admin.must("services.create", map[string]any{"project": project, "name": "web", "image_ref": image, "container_port": 8080,
				"health": map[string]any{"kind": "tcp", "timeout_s": 30, "passes": 1}, "drain_s": 10, "stop_grace_s": 2})
			admin.must("services.env_set", map[string]any{"service": project + "/web", "base_version": 0,
				"vars": []map[string]any{{"name": "APP_SECRET", "value": secret, "secret": true}}})
			if !k.scan(`SELECT id FROM services WHERE name = 'web'`, nil, &k.svc) {
				t.Fatal("the service is not in the database")
			}
		}
		number++
		admin.must("services.deploy", map[string]any{"service": project + "/web"})
		k.waitFor(fmt.Sprintf("deploy %d", number), 120*time.Second, func() bool {
			st := k.deployStatus(number)
			if st == "failed" {
				code, reason := k.deployReason(number)
				t.Fatalf("deploy %d failed: %s: %s", number, code, reason)
			}
			return st == "succeeded"
		})
		env := k.docker("inspect", "-f", `{{range .Config.Env}}{{println .}}{{end}}`, k.containerOf(number))
		if !slices.Contains(strings.Split(env, "\n"), "APP_SECRET="+secret) {
			t.Fatalf("deploy %d did not give the app its secret", number)
		}
		noteKeys()
		if code := p.Stop(); code != 0 {
			t.Fatalf("the server stopped with %d:\n%s", code, p.Logs())
		}
	}
	rekey := func(extra ...string) testbin.Result {
		t.Helper()
		res := testbin.Run(t, testbin.Options{Args: append([]string{"admin", "rekey-master", "--data", k.data, "--yes"}, extra...)})
		outputs = append(outputs, res.Stdout, res.Stderr)
		noteKeys()
		return res
	}
	// rekeyAndRestore re-keys and then puts the database from before back, as a restore would.
	rekeyAndRestore := func() {
		t.Helper()
		earlier, _ := filepath.Glob(filepath.Join(k.data, "backups", "pre-rekey-*.db"))
		for _, f := range earlier {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		}
		if res := rekey(); res.Code != 0 {
			t.Fatalf("rekey-master exited %d: %s%s", res.Code, res.Stdout, res.Stderr)
		}
		snaps, _ := filepath.Glob(filepath.Join(k.data, "backups", "pre-rekey-*.db"))
		if len(snaps) != 1 {
			t.Fatalf("%d pre-re-key copies", len(snaps))
		}
		b, err := os.ReadFile(snaps[0])
		if err != nil {
			t.Fatal(err)
		}
		db := filepath.Join(k.data, "serverdock.db")
		for _, f := range []string{db + "-wal", db + "-shm"} {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(db, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(when string) {
		t.Helper()
		p := k.server()
		code, err := p.Wait(60 * time.Second)
		outputs = append(outputs, p.Logs())
		if err != nil || code != 78 || !strings.Contains(p.Logs(), "admin rekey-master --resume") {
			t.Fatalf("%s: the server ended with %d (%v), want 78 naming --resume:\n%s", when, code, err, p.Logs())
		}
	}
	// killResumeAt runs --resume up to the point and kills it there.
	killResumeAt := func(point string) {
		t.Helper()
		p := testbin.Start(t, testbin.Options{Args: []string{"admin", "rekey-master", "--data", k.data, "--yes", "--resume"},
			Env: []string{"SERVERDOCK_TESTHOOK_REKEY_PAUSE=" + point, "SERVERDOCK_TESTHOOK_DIR=" + pauseDir}})
		marker := filepath.Join(pauseDir, "paused-"+point)
		k.waitFor("the pause at "+point, 60*time.Second, func() bool {
			if _, err := os.Stat(marker); err == nil {
				return true
			}
			if strings.Contains(p.Logs(), "Audit row") {
				t.Fatalf("--resume finished without pausing at %s:\n%s", point, p.Logs())
			}
			return false
		})
		if err := p.Cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Wait(10 * time.Second); err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, p.Logs())
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}

	serveAndDeploy()

	rekeyAndRestore()
	refused("a database from before the re-key")

	killResumeAt("before-commit")
	refused("after a --resume killed before its commit")
	if res := rekey("--resume"); res.Code != 0 || !strings.Contains(res.Stdout, "Re-sealed") {
		t.Fatalf("--resume exited %d: %s%s", res.Code, res.Stdout, res.Stderr)
	}
	serveAndDeploy()

	rekeyAndRestore()
	killResumeAt("committed")
	if res := rekey("--resume"); res.Code != 0 || !strings.Contains(res.Stdout, "Nothing to resume") {
		t.Fatalf("--resume after a committed one exited %d: %s%s", res.Code, res.Stdout, res.Stderr)
	}
	serveAndDeploy()

	if len(keys) != 3 {
		t.Errorf("%d master keys seen, want 3", len(keys))
	}
	for i, out := range outputs {
		for key := range keys {
			for _, form := range []string{key, hex.EncodeToString([]byte(key)), base64.StdEncoding.EncodeToString([]byte(key)), base64.RawURLEncoding.EncodeToString([]byte(key))} {
				if strings.Contains(out, form) {
					t.Errorf("output %d holds key bytes", i)
				}
			}
		}
		if strings.Contains(out, secret) {
			t.Errorf("output %d holds the secret value", i)
		}
	}
}

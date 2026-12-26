//go:build integration

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// The SIGKILL cases of an upload (plan 0044, "A crash in the middle"): the real binary and
// the real Docker. Killed while the archive arrives, or after it arrived and before a build
// was asked for: nothing is queued and the file is gone. Killed after the build's row is
// written and before the upload was let go: the one build ends and its file goes with it.
func TestKillNineDuringAnUpload(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker CLI")
	}
	for _, at := range []string{"receive", "received", "queued"} {
		t.Run(at, func(t *testing.T) { killUpload(t, at) })
	}
}

func killUpload(t *testing.T, at string) {
	ctx := context.Background()
	base := testbin.ShortDir(t)
	k := &killRig{t: t, data: filepath.Join(base, "data"), sock: filepath.Join(base, "cp.sock")}
	srv, release := testbin.ReserveAddrs(t, 2)
	k.releaseServer, k.releaseApp = release, func() {}
	k.args = []string{"server", "--data", k.data, "--control-socket", k.sock, "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--app-subnet", "10.231.245.0/24", "--project-pool", "10.232.245.0/24"}
	t.Cleanup(k.cleanup)
	t.Cleanup(func() { // the builder of the third case has labels of its own
		if k.instance == "" {
			return
		}
		of := "label=serverdock.builder=" + k.instance
		for _, id := range strings.Fields(k.docker("ps", "-aq", "--filter", of)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		for _, kind := range []string{"network", "volume"} {
			for _, id := range strings.Fields(k.docker(kind, "ls", "-q", "--filter", of)) {
				_ = exec.Command("docker", kind, "rm", id).Run()
			}
		}
	})

	if err := os.MkdirAll(k.data, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, k.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users(id, username, scope, created_at, password_hash, password_changed_at, totp_confirmed_at) VALUES (1, 'admin', 'admin', 1, 'x', 1, 1)`,
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'killup', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'serverdock.invalid/pending:none', 'tcp', 30, 1, 'blue_green', 10, 2, 'x', 'x')`,
	} {
		if _, err := s.W.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	token, _, err := auth.NewStore(s, nil, nil, auth.Options{}).CreateToken(ctx, 1, "up", "admin", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'install_id'`).Scan(&k.instance); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// The panel as it is reached on the control socket.
	hc := &http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", k.sock)
	}}}
	send := func(method, path string, body io.Reader, n int64, out any) error {
		req, err := http.NewRequest(method, "http://localhost"+path, body)
		if err != nil {
			return err
		}
		req.ContentLength = n
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Forwarded-For", "127.0.0.1") // the control socket is the proxy's way in
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Header.Set("Content-Type", "application/gzip")
		}
		res, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Errorf("%s %s: %d %s", method, path, res.StatusCode, raw)
		}
		return json.Unmarshal(raw, out)
	}
	action := func(name, in string, out any) error {
		return send(http.MethodPost, "/api/v1/actions/"+name, strings.NewReader(in), int64(len(in)), out)
	}

	var pack bytes.Buffer
	gz := gzip.NewWriter(&pack)
	tw := tar.NewWriter(gz)
	// A Dockerfile that cannot build: the build of the third case ends at once.
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "Dockerfile", Mode: 0o644, Size: 4}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("FROM"))
	_ = tw.Close()
	_ = gz.Close()
	sum := sha256.Sum256(pack.Bytes())
	sha := hex.EncodeToString(sum[:])

	files := func() int {
		f, err := os.ReadDir(filepath.Join(k.data, "uploads"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return len(f)
	}
	pauseDir := filepath.Join(base, "pause")
	if err := os.MkdirAll(pauseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var env []string
	if at == "queued" {
		env = []string{"SERVERDOCK_TESTHOOK_PAUSE=upload_claim:before", "SERVERDOCK_TESTHOOK_DIR=" + pauseDir}
	}
	p := k.server(env...)
	k.waitFor("the panel", 60*time.Second, func() bool {
		c, err := net.Dial("unix", k.sock)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	var begun struct {
		Data struct{ Upload string }
	}
	if err := action("builds.upload_begin", `{"service":"killup/web","bytes":`+itoa(pack.Len())+`,"unpacked_bytes":4}`, &begun); err != nil {
		t.Fatal(err, p.Logs())
	}
	put := func(body io.Reader) error {
		var out any
		return send(http.MethodPut, "/api/v1/uploads/"+begun.Data.Upload, body, int64(pack.Len()), &out)
	}
	switch at {
	case "receive":
		r, w := io.Pipe()
		defer w.Close()
		go func() { _ = put(r) }()
		if _, err := w.Write(pack.Bytes()[:pack.Len()/2]); err != nil {
			t.Fatal(err)
		}
		k.waitFor("the file of the arriving upload", 30*time.Second, func() bool { return files() == 1 })
	case "received":
		if err := put(bytes.NewReader(pack.Bytes())); err != nil {
			t.Fatal(err)
		}
		if files() != 1 {
			t.Fatal("no file after the upload arrived")
		}
	case "queued":
		if err := put(bytes.NewReader(pack.Bytes())); err != nil {
			t.Fatal(err)
		}
		go func() {
			var out any
			_ = action("builds.start_upload", `{"service":"killup/web","upload":"`+begun.Data.Upload+`","sha256":"`+sha+`"}`, &out)
		}()
		k.waitFor("the pause before the upload is let go", 60*time.Second, func() bool {
			_, err := os.Stat(filepath.Join(pauseDir, "paused-upload_claim-before"))
			return err == nil
		})
	}
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}

	p = k.server()
	var builds, ended int
	count := func() {
		k.scan(`SELECT count(*), count(*) FILTER (WHERE status IN ('failed', 'cancelled', 'superseded', 'succeeded')) FROM builds`, nil, &builds, &ended)
	}
	want := 0
	if at == "queued" {
		want = 1
	}
	k.waitFor("the upload's file to go", 5*time.Minute, func() bool { count(); return files() == 0 && ended == want })
	if builds != want {
		t.Errorf("%d builds, want %d\n%s", builds, want, p.Logs())
	}
}

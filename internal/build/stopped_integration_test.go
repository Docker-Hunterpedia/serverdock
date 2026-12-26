//go:build integration && testhooks

package build

// A cancelled Git build against the real BuildKit: the repository is served from this
// machine on the builder network's gateway (testhook_git_on.go). CI runs it by name.
//
//	go test -tags integration,testhooks -run RealCancelledGitBuild ./internal/build

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// serveRepo serves a repository holding files on addr's host and returns its URL.
// after, if given, is called with the bare repository that is served.
func serveRepo(t *testing.T, host string, files map[string][]byte, after ...func(bare string)) string {
	t.Helper()
	var err error
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		file := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if to, ok := strings.CutPrefix(string(body), "-> "); ok {
			err = os.Symlink(to, file)
		} else {
			err = os.WriteFile(file, body, 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "one"}, {"clone", "-q", "--bare", ".", filepath.Join(root, "repo.git")}} {
		cmd := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	for _, f := range after {
		f(filepath.Join(root, "repo.git"))
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("cannot listen on the builder network's gateway (Docker is not on this host?): %v", err)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"},
	}}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + l.Addr().String() + "/repo.git"
}

// When the build is reported as cancelled, its RUN step is gone, and with the container the
// git token it was given.
func TestRealCancelledGitBuildStops(t *testing.T) {
	r := newShareRig(t, "iteststop")
	set, _ := r.b.cfg.Settings(r.ctx)
	_, release, err := r.b.acquire(r.ctx, set, NewLogBuffer(nil), false) // makes the network
	if err != nil {
		t.Fatal(err)
	}
	release(false)
	gw, err := exec.Command("docker", "network", "inspect", r.b.network(), "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SERVERDOCK_TESTHOOK_GIT_URL", serveRepo(t, strings.TrimSpace(string(gw)), map[string][]byte{
		"Dockerfile": []byte(shareHead + `RUN ["/tool","sleep"]` + "\n"), "tool": r.tool}))
	repo, err := ParseRepoURL("https://github.com/acme/app.git")
	if err != nil {
		t.Fatal(err)
	}
	running := func() bool {
		out, _ := exec.Command("docker", "top", r.name, "-eo", "pid,args").Output()
		return strings.Contains(string(out), "/tool sleep")
	}
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	log := NewLogBuffer(nil)
	ended := make(chan error, 1)
	tag := ImageTag(999997, 1)
	r.tags = append(r.tags, tag)
	go func() {
		_, err := r.b.Run(ctx, Request{Repo: repo, Ref: "main", Dockerfile: "Dockerfile", Tag: tag, Username: "x-access-token", Token: "not-a-real-token-0123456789"}, log, nil)
		ended <- err
	}()
	for !running() {
		if r.ctx.Err() != nil || len(ended) != 0 {
			text, _ := log.Text()
			t.Fatalf("the step did not start: %s", text)
		}
		time.Sleep(200 * time.Millisecond)
	}
	start := time.Now()
	cancel()
	err = <-ended
	t.Logf("cancel to the build's end: %s", time.Since(start).Round(10*time.Millisecond))
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeCancelled || bf.Left != "" {
		t.Fatalf("%v", err)
	}
	if running() {
		t.Error("the step still runs when the build is reported as cancelled")
	}
	if out, err := exec.Command("docker", "inspect", r.name).CombinedOutput(); err == nil {
		t.Errorf("the builder container is still there: %.200s", out)
	}
}

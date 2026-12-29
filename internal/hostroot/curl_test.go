package hostroot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// readable is a folder that the unprivileged child can reach.
func readable(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "sd-curl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

// curlFor is Curl against a test server: the test's authority, and without root the test's
// own user in place of nobody.
func curlFor(t *testing.T, srv *httptest.Server) *Curl {
	t.Helper()
	if _, err := os.Stat(curlPath); err != nil {
		t.Skip("no " + curlPath)
	}
	ca := readable(t) + "/ca.pem"
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &Curl{Log: io.Discard, extra: []string{"--cacert", ca}}
	if os.Geteuid() != 0 {
		c.cred = &syscall.Credential{Uid: uint32(os.Geteuid()), Gid: uint32(os.Getegid()), NoSetGroups: true}
	}
	return c
}

const body = "the program of the helper"

func listed(b string) release.File {
	s := sha256.Sum256([]byte(b))
	return release.File{Name: "p", Size: int64(len(b)), SHA256: hex.EncodeToString(s[:])}
}

func TestCurlDownloads(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok", "/{a,b}[1]":
			_, _ = w.Write([]byte(body))
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/to-http":
			http.Redirect(w, r, plain.URL, http.StatusFound)
		case "/to-file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		case "/one-more": // no Content-Length
			_, _ = w.Write([]byte(body))
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("x"))
		case "/longer":
			_, _ = w.Write([]byte(body + "xx"))
		case "/cut":
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write([]byte(body[:5]))
		case "/short":
			_, _ = w.Write([]byte(body[:5]))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// What would change curl if it saw the environment or a file of the user.
	home := readable(t)
	if err := os.WriteFile(home+"/.curlrc", []byte("url = "+plain.URL+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"HOME", "CURL_HOME"} {
		t.Setenv(v, home)
	}
	for _, v := range []string{"https_proxy", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(v, "http://127.0.0.1:1")
	}
	c, ctx := curlFor(t, srv), context.Background()
	dir := t.TempDir() // closed to the child: it gets no file
	for _, path := range []string{"/ok", "/moved", "/{a,b}[1]"} {
		got, err := c.FetchSmall(ctx, srv.URL+path, 1000)
		if err != nil || string(got) != body {
			t.Errorf("%s: %q %v", path, got, err)
		}
	}
	if err := c.FetchBinary(ctx, srv.URL+"/ok", dir+"/a", listed(body)); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(dir + "/a"); st.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", st.Mode())
	}
	for i, path := range []string{"/to-http", "/to-file", "/one-more", "/longer", "/cut", "/short", "/no"} {
		dest := filepath.Join(dir, strconv.Itoa(i))
		if err := c.FetchBinary(ctx, srv.URL+path, dest, listed(body)); err == nil {
			t.Errorf("%s was taken", path)
		}
		if st, err := os.Stat(dest); err == nil && st.Size() > int64(len(body)) {
			t.Errorf("%s: %d bytes written", path, st.Size())
		}
	}
	for _, path := range []string{"/one-more", "/longer"} {
		if got, err := c.FetchSmall(ctx, srv.URL+path, int64(len(body))); err == nil {
			t.Errorf("%s: %q", path, got)
		}
	}
	other := listed(body)
	other.SHA256 = strings.Repeat("0", 64)
	if err := c.FetchBinary(ctx, srv.URL+"/ok", dir+"/h", other); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Errorf("hash: %v", err)
	}
	if err := os.Symlink("/etc/passwd", dir+"/link"); err != nil {
		t.Fatal(err)
	}
	if err := c.FetchBinary(ctx, srv.URL+"/ok", dir+"/link", listed(body)); err == nil {
		t.Error("wrote through a link")
	}
	// https only, also for the first address.
	if got, err := c.FetchSmall(ctx, plain.URL, 1000); err == nil {
		t.Errorf("http: %q", got)
	}
}

// What curl says of a failure is for root's journal, cut short, and not part of the error.
func TestCurlWordsStayInTheJournal(t *testing.T) {
	script := readable(t) + "/curl"
	if err := os.WriteFile(script, []byte("#!/bin/sh\nfor i in $(seq 100); do echo secret-of-the-other-end >&2; done\nexit 22\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var journal bytes.Buffer
	c := &Curl{Log: &journal, path: script, trust: func(string) (string, error) { return script, nil }}
	if os.Geteuid() != 0 {
		c.cred = &syscall.Credential{Uid: uint32(os.Geteuid()), Gid: uint32(os.Getegid()), NoSetGroups: true}
	}
	_, err := c.FetchSmall(context.Background(), "https://example.test/x", 100)
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(journal.String(), "secret") || journal.Len() > 400 {
		t.Errorf("%v, %d bytes", err, journal.Len())
	}
}

// An address of root's own settings that is not https is refused too, also for this machine.
func TestHelperAddressIsHTTPSOnly(t *testing.T) {
	g, put := machine(t)
	put(EnvFile, "SERVERDOCK_RELEASE_BASE_URL=http://127.0.0.1:8080/r\n", 0o644)
	if base, err := (&Updater{Gate: g}).base(); err == nil {
		t.Error(base)
	}
}

// The time is limited from outside: a server that trickles does not hold the run lock.
func TestCurlTrickle(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}))
	defer srv.Close()
	defer close(done)
	c := curlFor(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if _, err := c.FetchSmall(ctx, srv.URL, 1<<20); err == nil || time.Since(start) > 15*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

// The one place that says how root runs curl (review 3, conditions 1, 4, 5, 7).
func TestCurlCommandIsPinned(t *testing.T) {
	c := &Curl{}
	cmd := c.command(context.Background(), curlPath, "https://example.test/x", 100, 55*time.Second)
	want := []string{curlPath, "-q", "--fail", "--silent", "--show-error", "--location", "--max-redirs", "5", "--proto", "=https",
		"--proto-redir", "=https", "--tlsv1.2", "--globoff", "--noproxy", "*", "--connect-timeout", "15", "--max-time", "55",
		"--speed-limit", "1024", "--speed-time", "60", "--max-filesize", "100", "--user-agent", "serverdock-host", "--url", "https://example.test/x"}
	if !slices.Equal(cmd.Args, want) {
		t.Errorf("%q", cmd.Args)
	}
	if !slices.Equal(cmd.Env, []string{"LC_ALL=C", "HOME=/nonexistent"}) || cmd.Dir != "/" || cmd.Stdin != nil || cmd.WaitDelay == 0 {
		t.Errorf("%q %q", cmd.Env, cmd.Dir)
	}
	a := cmd.SysProcAttr
	if a.Credential.Uid != 65534 || a.Credential.Gid != 65534 || a.Credential.Groups == nil || len(a.Credential.Groups) != 0 || a.Credential.NoSetGroups || a.Pdeathsig != syscall.SIGKILL {
		t.Errorf("%+v %v", a.Credential, a.Pdeathsig)
	}
	if curlPath != "/usr/bin/curl" {
		t.Error(curlPath)
	}
}

// The child has given up root and every other group before it runs.
func TestCurlRunsAsNobody(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("giving up root needs root")
	}
	script := readable(t) + "/curl"
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$(id -u):$(id -g):$(id -G)\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Curl{Log: io.Discard, path: script, trust: func(string) (string, error) { return script, nil }}
	got, err := c.FetchSmall(context.Background(), "https://example.test/", 100)
	if err != nil || string(bytes.TrimSpace(got)) != "65534:65534:65534" {
		t.Errorf("%q %v", got, err)
	}
}

// A curl that another account could change, or none, is not run.
func TestCurlMustBeRoots(t *testing.T) {
	root := readable(t)
	put := func(path string, mode os.FileMode) string {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := put("good/curl", 0o755)
	if _, err := trustedProgram(good, root, os.Geteuid()); err != nil {
		t.Error(err)
	}
	open := put("open/curl", 0o755)
	if err := os.Chmod(filepath.Dir(open), 0o777); err != nil {
		t.Fatal(err)
	}
	link := root + "/good/link"
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"missing": root + "/no", "writable": put("w/curl", 0o775), "in an open folder": open, "a link into one": link, "a folder": root + "/good"} {
		if _, err := trustedProgram(p, root, os.Geteuid()); err == nil {
			t.Errorf("%s was trusted", name)
		}
	}
	if _, err := trustedProgram(good, root, os.Geteuid()+1); err == nil {
		t.Error("another owner")
	}
	if err := (&Curl{path: root + "/no"}).Check(); !errors.Is(err, ErrNoCurl) {
		t.Errorf("%v", err)
	}
}

// Without curl nothing changes, not even the 10 minute stamp, and the helper goes on.
func TestUpdateWithoutCurl(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "six", p.key)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	p.u.Fetch = &Curl{path: p.gate.p("/no/curl")}
	if err := p.u.Update(context.Background(), time.Now()); !errors.Is(err, ErrNoCurl) || p.installed() != "six" {
		t.Errorf("%v %q", err, p.installed())
	}
	if p.gate.there(updateStamp) {
		t.Error("the stamp was written")
	}
}

package appcli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// upPanel answers a whole upload; sent holds the names in each archive that arrived.
func upPanel(t *testing.T) (*panel, *[][]string) {
	p := newPanel(t).
		on("services.get", m{"service": "shop/web"}).
		on("services.create", m{}).
		on("builds.upload_begin", m{"upload": "0123456789abcdef0123456789abcdef"}).
		on("builds.start_upload", m{"service": "shop/web", "build": 3, "status": "queued"}).
		on("builds.get", m{"build": m{"number": 3, "status": "running", "stage": "building"}}, m{"build": m{"number": 3, "status": "succeeded", "deploy": 8}}).
		on("deploys.get", m{"deploy": m{"number": 8, "status": "succeeded"}})
	sent := &[][]string{}
	p.put = func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+goodToken || r.URL.Path != "/api/v1/uploads/0123456789abcdef0123456789abcdef" || int64(len(body)) != r.ContentLength {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(m{"error": m{"code": "not_found", "message": "no such upload"}})
			return
		}
		var names []string
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			return
		}
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			names = append(names, h.Name)
		}
		p.mu.Lock()
		*sent = append(*sent, names)
		p.mu.Unlock()
		sum := sha256.Sum256(body)
		_ = json.NewEncoder(w).Encode(m{"sha256": hex.EncodeToString(sum[:])})
	}
	return p, sent
}

func (r *rig) up(t *testing.T, code int, errText string, args ...string) {
	t.Helper()
	r.stdout.Reset()
	r.stderr.Reset()
	r.json = false
	if got := r.runUp(args); got != code || !strings.Contains(r.stdout.String()+r.stderr.String(), errText) {
		t.Errorf("up %v: exit %d, want %d with %q\nstdout: %s\nstderr: %s", args, got, code, errText, r.stdout.String(), r.stderr.String())
	}
	if strings.Contains(r.stdout.String()+r.stderr.String(), goodToken) {
		t.Errorf("up %v printed the token", args)
	}
}

func TestUpSendsAsksAndFollows(t *testing.T) {
	p, sent := upPanel(t)
	r := signedIn(t, p)
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch", ".env": "PASSWORD=hunter2", "key.pem": "x", "app/main.go": "x", "junk/a": "x", ".dockerignore": "junk\n"})

	// Without a terminal nothing is asked, so nothing is sent.
	r.up(t, exitUsage, "--service", dir)
	r.up(t, exitUsage, "--yes", dir, "--service", "shop/web")
	// No at the prompt.
	r.tty, r.in = true, strings.NewReader("shop/web\nn\n")
	r.up(t, exitFailed, "nothing was sent", dir)
	if len(*sent) != 0 || len(r.targets()) != 0 {
		t.Fatalf("sent %v, remembered %v", *sent, r.targets())
	}

	r.in = strings.NewReader("shop/web\ny\n")
	r.up(t, exitOK, "Deploy #8 of shop/web is live.", dir)
	text := r.stderr.String()
	for _, want := range []string{"Left out, may hold secrets: .env", "may hold a key or a password: key.pem", "junk (.dockerignore)", "Deploy this folder to shop/web? [y/N]"} {
		if !strings.Contains(text, want) {
			t.Errorf("not shown: %q in %s", want, text)
		}
	}
	if strings.Index(text, ".env") > strings.Index(text, "junk") || strings.Contains(text, "hunter2") {
		t.Errorf("secrets are listed first, and never their content: %s", text)
	}
	if len(*sent) != 1 || !slices.Contains((*sent)[0], "app/main.go") || slices.Contains((*sent)[0], ".env") || slices.Contains((*sent)[0], "key.pem") {
		t.Fatalf("sent %v", *sent)
	}

	// The app is remembered for the folder, outside it.
	r.tty, r.in = false, strings.NewReader("")
	r.up(t, exitUsage, "--yes needs --service", "--yes", dir)
	r.tty, r.in = true, strings.NewReader("y\n")
	r.up(t, exitOK, "Deploy this folder to shop/web?", dir)
	if _, err := os.Stat(filepath.Join(dir, "up.json")); err == nil {
		t.Error("the target was written into the folder")
	}

	// --include and --include-env send what was asked for, and say so.
	p.on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}})
	r.tty = false
	r.up(t, exitOK, "SENT, although by its name it may hold a secret: key.pem", dir, "--service", "shop/web", "--yes", "--include", "key.pem", "--include-env")
	if last := (*sent)[len(*sent)-1]; !slices.Contains(last, "key.pem") || !slices.Contains(last, ".env") {
		t.Errorf("sent %v", last)
	}
}

func TestUpNeverSaysLiveWhenItIsNot(t *testing.T) {
	p, _ := upPanel(t)
	r := signedIn(t, p)
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	args := []string{dir, "--service", "shop/web", "--yes"}

	for name, c := range map[string]struct {
		action string
		answer any
		want   string
	}{
		"a failed build":  {"builds.get", m{"build": m{"status": "failed", "reason": "no such file"}}, "build #3 failed: no such file"},
		"a failed deploy": {"deploys.get", m{"deploy": m{"status": "failed", "reason": "unhealthy", "app_safe": "yes"}}, "deploy #8 failed: unhealthy The version before it still runs."},
		"a refused start": {"builds.start_upload", refuse{409, "conflict", "another build runs"}, "another build runs"},
		"a refused begin": {"builds.upload_begin", refuse{403, "denied", "needs an administrator"}, "needs an administrator"},
		"an unknown app":  {"services.get", refuse{404, "not_found", "no such service"}, "--create"},
	} {
		before := p.ans[c.action]
		p.on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}})
		p.on(c.action, c.answer)
		r.up(t, exitFailed, c.want, args...)
		if strings.Contains(r.stdout.String(), "is live") {
			t.Errorf("%s: said live", name)
		}
		p.ans[c.action] = before
		p.on("deploys.get", m{"deploy": m{"number": 8, "status": "succeeded"}})
	}

	// The panel's refusal of the archive, and a digest that is not the one sent.
	n, _ := p.calls("builds.start_upload")
	good := p.put
	p.put = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(m{"error": m{"code": "upload_refused", "message": "a device file"}})
	}
	r.up(t, exitFailed, "a device file", args...)
	p.put = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(m{"sha256": strings.Repeat("0", 64)})
	}
	r.up(t, exitFailed, "not what was sent", args...)
	if after, _ := p.calls("builds.start_upload"); after != n {
		t.Error("a build was started of an upload that did not arrive")
	}
	p.put = good
}

// The archive goes only to the certificate that was accepted at sign-in.
func TestUpPinsTheUpload(t *testing.T) {
	p, sent := upPanel(t)
	cl, err := newClient(profile{URL: p.srv.URL, Pin: "sha256:" + strings.Repeat("a", 64), Token: goodToken})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.put(t.Context(), "0123456789abcdef0123456789abcdef", strings.NewReader("x"), 1); err == nil || !strings.Contains(plain(err), "not the one you accepted") {
		t.Fatalf("%v", err)
	}
	if len(*sent) != 0 {
		t.Fatal("it was sent")
	}
}

func TestUpWithAOneAppTokenAndCreate(t *testing.T) {
	p, sent := upPanel(t)
	p.on("services.get", refuse{403, "denied", "this token may only upload to one app"}).
		on("system.info", refuse{403, "denied", "this token may only upload to one app"}).
		on("builds.upload_begin", m{"upload": "0123456789abcdef0123456789abcdef", "replaced_by_push": true})

	// Such a token is accepted at sign-in: the refusal of system.info says it works.
	r := newRig(t)
	r.in = strings.NewReader(goodToken + "\n")
	r.does(t, exitOK, "Signed in", "", "login", p.srv.URL, "--fingerprint", p.pin())
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	r.up(t, exitOK, "the next push replaces this", dir, "--service", "shop/web", "--yes")
	if len(*sent) != 1 {
		t.Fatalf("sent %v", *sent)
	}

	p.on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}})
	r.up(t, exitOK, "Created shop/new.", dir, "--service", "shop/new", "--yes", "--create", "--port", "3000")
	if _, body := p.calls("services.create"); body != `{"container_port":3000,"name":"new","project":"shop","upload":true}` {
		t.Errorf("created with %s", body)
	}
	r.up(t, exitUsage, "--port", dir, "--port", "3000")
	r.up(t, exitUsage, "PROJECT/NAME", dir, "--service", "web", "--yes")
}

func TestUpDryRunAndCompose(t *testing.T) {
	r := newRig(t) // not signed in: a dry run needs no panel
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch", ".env": "x"})
	r.up(t, exitOK, "Sends: Dockerfile", dir, "--dry-run")
	if !strings.Contains(r.stderr.String(), "Nothing was sent.") {
		t.Error(r.stderr.String())
	}
	if !strings.Contains(r.stderr.String(), "may hold secrets: .env") {
		t.Error(r.stderr.String())
	}
	compose := project(t, map[string]string{"compose.yaml": "services: {}"})
	r.up(t, exitFailed, "Compose page", compose, "--dry-run")
	p, sent := upPanel(t)
	r = signedIn(t, p)
	r.up(t, exitFailed, p.srv.URL+", on the Compose page", compose, "--service", "shop/web", "--yes")
	if len(*sent) != 0 {
		t.Error("sent")
	}
	r.up(t, exitUsage, "nonsense", dir, "--nonsense")
}

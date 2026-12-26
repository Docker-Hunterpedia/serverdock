package appcli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

func info(contextDir, dockerfile, config string) m {
	return m{"context_dir": contextDir, "dockerfile": dockerfile, "config_path": config}
}

// upPanel answers a whole upload; sent holds the names in each archive that arrived.
func upPanel(t *testing.T) (*panel, *[][]string) {
	p := newPanel(t).
		on("builds.upload_info", info("", "Dockerfile", "serverdock.toml")).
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
		"an unknown app":  {"builds.upload_info", refuse{404, "not_found", "no such service"}, "--create"},
		"a refused read":  {"builds.upload_info", refuse{403, "denied", "not your app"}, "not your app"},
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
	p.on("system.info", refuse{403, "denied", "this token may only upload to one app"}).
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

// The app's own settings say what is packed: a Dockerfile elsewhere, a context folder, the
// ignore file there, and serverdock.toml over the saved Dockerfile.
func TestUpPacksAsTheAppBuilds(t *testing.T) {
	for name, c := range map[string]struct {
		info   m
		files  map[string]string
		sent   []string
		unsent []string
	}{
		"another Dockerfile": {
			info("", "docker/Dockerfile", ""),
			map[string]string{"docker/Dockerfile": "FROM scratch", ".dockerignore": "docker\n", "compose.yaml": "x"},
			[]string{"docker/Dockerfile"}, nil,
		},
		"a context folder": {
			info("apps/web", "Dockerfile", "apps/web/serverdock.toml"),
			map[string]string{"apps/web/Dockerfile": "FROM scratch", "apps/web/.dockerignore": "node_modules\nconfig/credentials.json\n",
				"apps/web/src/a": "x", "apps/web/node_modules/b": "x", "apps/web/config/credentials.json": "x", ".dockerignore": "apps\n", "other/c": "x"},
			[]string{"apps/web/Dockerfile", "apps/web/src/a"},
			[]string{"apps/web/node_modules/b", "apps/web/config/credentials.json", "other/c", ".dockerignore"},
		},
		"the Dockerfile's own ignore file": {
			info("apps/web", "Dockerfile", ""),
			map[string]string{"apps/web/Dockerfile": "FROM scratch", "apps/web/Dockerfile.dockerignore": "*\n!src\n", "apps/web/src/a": "x", "apps/web/b": "x", "serverdock.toml": ""},
			[]string{"apps/web/src/a", "apps/web/Dockerfile"}, []string{"apps/web/b", "serverdock.toml"},
		},
		"serverdock.toml names it": {
			info("", "Dockerfile", "serverdock.toml"),
			map[string]string{"Dockerfile.prod": "FROM scratch", ".dockerignore": "Dockerfile*\n", "serverdock.toml": "[build]\ndockerfile = \"Dockerfile.prod\"\n"},
			[]string{"Dockerfile.prod", "serverdock.toml"}, nil,
		},
		"a config file outside the context": {
			info("app", "Dockerfile", "deploy/serverdock.toml"),
			map[string]string{"app/Dockerfile.x": "FROM scratch", "deploy/serverdock.toml": "[build]\ndockerfile = \"Dockerfile.x\"\n", "deploy/notes": "x"},
			[]string{"app/Dockerfile.x", "deploy/serverdock.toml"}, []string{"deploy/notes"},
		},
	} {
		p, sent := upPanel(t)
		p.on("builds.upload_info", c.info).on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}})
		r := signedIn(t, p)
		r.up(t, exitOK, "is live", project(t, c.files), "--service", "shop/web", "--yes")
		if len(*sent) != 1 {
			t.Errorf("%s: sent %v", name, *sent)
			continue
		}
		for _, f := range c.sent {
			if !slices.Contains((*sent)[0], f) {
				t.Errorf("%s: %s was not sent: %v", name, f, (*sent)[0])
			}
		}
		for _, f := range c.unsent {
			if slices.Contains((*sent)[0], f) {
				t.Errorf("%s: %s was sent", name, f)
			}
		}
	}
}

// Nothing to build is said before anything is sent, and before --create makes an app.
func TestUpWithoutADockerfile(t *testing.T) {
	p, sent := upPanel(t)
	r := signedIn(t, p)
	dir := project(t, map[string]string{"main.go": "x"})
	r.up(t, exitFailed, "there is no Dockerfile at Dockerfile", dir, "--service", "shop/web", "--yes", "--create")
	p.on("builds.upload_info", info("apps/web", "Dockerfile", ""))
	r.up(t, exitFailed, "give the root of the repository", dir, "--service", "shop/web", "--yes")
	if n, _ := p.calls("services.create"); n != 0 || len(*sent) != 0 {
		t.Errorf("made %d apps, sent %v", n, *sent)
	}
	if len(r.targets()) != 0 {
		t.Errorf("remembered %v", r.targets())
	}
}

func TestUpRemembersOnlyAnAppThePanelTook(t *testing.T) {
	p, _ := upPanel(t)
	r := signedIn(t, p)
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	p.on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}}).
		on("builds.upload_begin", refuse{403, "denied", "not your app"}, m{"upload": "0123456789abcdef0123456789abcdef"})
	r.up(t, exitFailed, "Nothing was built", dir, "--service", "shop/wbe", "--yes")
	if len(r.targets()) != 0 {
		t.Fatalf("remembered %v", r.targets())
	}
	for _, app := range []string{"shop/web", "shop/api"} {
		r.up(t, exitOK, "is live", dir, "--service", app, "--yes")
		if got := slices.Collect(maps.Values(r.targets())); !slices.Equal(got, []string{app}) {
			t.Errorf("remembered %v, want %s", got, app)
		}
	}
}

// What a failure part way means is said: whether anything may still be built.
func TestUpSaysWhatIsLeftAfterAFailure(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	args := []string{dir, "--service", "shop/web", "--yes"}
	for name, c := range map[string]struct {
		action string
		answer any
		want   []string
	}{
		"a lost start":           {"builds.start_upload", drop{}, []string{"It may have started all the same"}},
		"a proxy's answer":       {"builds.start_upload", refuse{502, "bad_gateway", "bad gateway"}, []string{"It may have started all the same"}},
		"panel away in a build":  {"builds.get", refuse{502, "bad_gateway", "bad gateway"}, []string{"Build #3 may still go on; its end is not known"}},
		"token gone in a deploy": {"deploys.get", refuse{401, "unauthenticated", "no"}, []string{"Deploy #8 may still go on; its end is not known"}},
	} {
		p, _ := upPanel(t)
		p.on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}}).on(c.action, c.answer)
		r := signedIn(t, p)
		for _, want := range c.want {
			r.up(t, exitFailed, want, args...)
		}
		if text := r.stderr.String(); strings.Contains(text, "Nothing was built") || strings.Contains(r.stdout.String(), "is live") {
			t.Errorf("%s: %s", name, text)
		}
	}
	// The connection cut while sending; after --create the app is there.
	p, _ := upPanel(t)
	p.put = func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	r := signedIn(t, p)
	r.up(t, exitFailed, "Nothing was built", args...)
	r.up(t, exitFailed, "Nothing was built, but shop/web exists now: run this again without --create", append(args, "--create")...)

	// Ctrl-C while the build is being queued: the program listens by then, and says the
	// build goes on.
	p, _ = upPanel(t)
	p.on("builds.get", m{"build": m{"status": "running"}})
	r = signedIn(t, p)
	r.listen = func() {
		if n, _ := p.calls("builds.start_upload"); n == 0 {
			r.signals <- os.Interrupt
			r.listen = func() {}
		}
	}
	r.up(t, exitStopped, "no longer waiting; build #3 goes on", args...)
}

// A dry run shows what a real run would send, or says what it took for granted.
func TestUpDryRunUsesTheApp(t *testing.T) {
	p, sent := upPanel(t)
	p.on("builds.upload_info", info("apps/web", "Dockerfile", ""))
	r := signedIn(t, p)
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch", "apps/web/Dockerfile": "FROM scratch", "apps/web/a": "x"})
	r.up(t, exitOK, "Sends: apps/web/a", dir, "--dry-run", "--service", "shop/web")
	if strings.Contains(r.stderr.String(), "Sends: Dockerfile") || strings.Contains(r.stderr.String(), "Assumed") {
		t.Error(r.stderr.String())
	}
	r.up(t, exitOK, "Assumed ./Dockerfile and all of the folder: no app is known", dir, "--dry-run")
	r.up(t, exitOK, "Assumed ./Dockerfile and all of the folder: --create makes a new app", dir, "--dry-run", "--create", "--service", "shop/new")
	r.up(t, exitUsage, "PROJECT/NAME", dir, "--dry-run", "--service", "web")
	newRig(t).up(t, exitOK, "so shop/web was not looked up", dir, "--dry-run", "--service", "shop/web")
	if n, _ := p.calls("builds.upload_begin"); n != 0 || len(*sent) != 0 || len(r.targets()) != 0 {
		t.Error("a dry run sent or kept something")
	}
}

// The upload has its own, longer limit than a call: a slow line is not cut after 90 s.
func TestUpTheUploadOutlastsTheCallLimit(t *testing.T) {
	p, _ := upPanel(t)
	p.put = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(300 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(m{"sha256": "x"})
	}
	cl, err := newClient(profile{URL: p.srv.URL, Pin: p.pin(), Token: goodToken})
	if err != nil {
		t.Fatal(err)
	}
	cl.http.Timeout = 100 * time.Millisecond
	if got, err := cl.put(t.Context(), "0123456789abcdef0123456789abcdef", strings.NewReader("x"), 1); err != nil || got != "x" {
		t.Fatalf("%q %v", got, err)
	}
}

// A port that only serverdock.toml names does not serve a domain, so that is said.
func TestUpSaysADomainNeedsTheAppsPort(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch", "serverdock.toml": "version = 1\n[app]\nport = 3000\n"})
	for _, noPort := range []bool{true, false} {
		p, _ := upPanel(t)
		p.on("builds.upload_begin", m{"upload": "0123456789abcdef0123456789abcdef", "no_port": noPort}).
			on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}})
		r := signedIn(t, p)
		r.up(t, exitOK, "is live", dir, "--service", "shop/web", "--yes")
		if said := strings.Contains(r.stderr.String(), "names port 3000, but the app has no port of its own. A domain or a public port can be added once this version is live."); said != noPort {
			t.Errorf("no_port %v: %s", noPort, r.stderr.String())
		}
	}
}

// A file that names no port has nothing to say about the app's.
func TestUpSaysNothingOfAPortTheFileDoesNotName(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch", "serverdock.toml": "version = 1\n"})
	p, _ := upPanel(t)
	p.on("builds.upload_begin", m{"upload": "0123456789abcdef0123456789abcdef", "no_port": true}).
		on("builds.get", m{"build": m{"status": "succeeded", "deploy": 8}})
	r := signedIn(t, p)
	r.up(t, exitOK, "is live", dir, "--service", "shop/web", "--yes")
	if strings.Contains(r.stderr.String(), "no port of its own") {
		t.Error(r.stderr.String())
	}
}

func TestUpCreateSaysWhatItDoesNotKnow(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	for name, c := range map[string]struct {
		answer refuse
		want   string
	}{
		"a gateway's answer":  {refuse{502, "bad_gateway", "bad gateway"}, "bad gateway. It may have started all the same"},
		"the app is there":    {refuse{409, "conflict", "service shop/web already exists"}, "already exists: run this again without --create"},
		"a refusal that says": {refuse{503, "unavailable", "not now."}, "not now."},
	} {
		p, sent := upPanel(t)
		p.on("services.create", c.answer)
		r := signedIn(t, p)
		r.up(t, exitFailed, c.want, dir, "--service", "shop/web", "--yes", "--create")
		if len(*sent) != 0 || strings.Contains(r.stderr.String(), "..") {
			t.Errorf("%s: %v %s", name, *sent, r.stderr.String())
		}
	}
	// No second full stop after a panel's own.
	p, _ := upPanel(t)
	p.on("builds.upload_begin", refuse{409, "conflict", "another upload is arriving."})
	signedIn(t, p).up(t, exitFailed, "arriving. Nothing was built", dir, "--service", "shop/web", "--yes")
}

// A panel from before "serverdock up" knows neither the read nor the new field.
func TestUpOnAnOlderPanel(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	for name, c := range map[string]struct {
		action string
		answer refuse
		args   []string
	}{
		"an app":   {"builds.upload_info", refuse{404, "unknown_action", "no such action"}, nil},
		"--create": {"services.create", refuse{422, "invalid_input", `unknown field "upload"`}, []string{"--create"}},
	} {
		p, sent := upPanel(t)
		p.on(c.action, c.answer)
		r := signedIn(t, p)
		r.up(t, exitFailed, "update ServerDock on the server first", append([]string{dir, "--service", "shop/web", "--yes"}, c.args...)...)
		if len(*sent) != 0 || strings.Contains(r.stderr.String(), "--create to make") {
			t.Errorf("%s: %v %s", name, *sent, r.stderr.String())
		}
	}
}

// A panel that refuses because it updates itself queued nothing.
func TestUpRefusedWhileThePanelUpdates(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "FROM scratch"})
	for _, code := range []string{"unavailable", "updating"} {
		p, _ := upPanel(t)
		p.on("builds.start_upload", refuse{503, code, "ServerDock is updating itself"})
		r := signedIn(t, p)
		r.up(t, exitFailed, "Nothing was built", dir, "--service", "shop/web", "--yes")
		if strings.Contains(r.stderr.String(), "may have started") {
			t.Errorf("%s: %s", code, r.stderr.String())
		}
	}
}

func TestUpSaysASyntaxLineIsNotFollowedBeforeSending(t *testing.T) {
	dir := project(t, map[string]string{"Dockerfile": "# syntax=docker/dockerfile:1.7\nFROM scratch"})
	p, sent := upPanel(t)
	r := signedIn(t, p)
	r.tty, r.in = true, strings.NewReader("n\n")
	r.up(t, exitFailed, "nothing was sent", dir, "--service", "shop/web")
	text := r.stderr.String()
	said, asked := strings.Index(text, "The line `# syntax=docker/dockerfile:1.7` is ignored"), strings.Index(text, "[y/N]")
	if said < 0 || asked < said || len(*sent) != 0 {
		t.Errorf("not said before the question: %s", text)
	}
	r.up(t, exitOK, "is ignored", dir, "--service", "shop/web", "--dry-run")
}

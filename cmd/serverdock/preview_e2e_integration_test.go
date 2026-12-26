//go:build integration

package main

// The preview of a pull request of an own branch, end to end (plan 0045, B2 and B5): the
// real binary with the test hooks, the real Docker, BuildKit and Pebble. A signed Gitea
// event makes the preview, its address answers over HTTPS, a new commit replaces it, a
// commit that the branch has moved past is not built, and closing removes everything.
//
//	go test -tags integration -run PreviewOfABranch ./cmd/serverdock
//
// No internet: the Git server is this process (as in the static site's test), and the
// repository saved is one that SERVERDOCK_TESTHOOK_GIT_URL replaces. Pebble as in the
// remote rig (testpebble); SD_TEST_APP_IMAGE is the image of the second service.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
	"github.com/Docker-Hunterpedia/serverdock/internal/testpebble"
)

const previewApp = `package main

import (
	"net/http"
	"os"
)

func main() {
	v, _ := os.ReadFile("/version.txt")
	_ = http.ListenAndServe(":8080", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(v) }))
}
`

// giteaPulls sends signed pull_request events of pull request 1, branch feature onto main,
// to the webhook at path.
func giteaPulls(t *testing.T, https, path, secret, base string) func(action, sha string) {
	panel := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	deliveries := 0
	return func(action, sha string) {
		t.Helper()
		deliveries++
		repo := map[string]any{"id": 1, "full_name": "acme/app", "html_url": "https://git.example.net/acme/app", "clone_url": "https://git.example.net/acme/app.git"}
		side := func(ref, sha string) map[string]any {
			return map[string]any{"ref": ref, "sha": sha, "repo_id": 1, "repo": repo}
		}
		body, err := json.Marshal(map[string]any{"action": action, "number": 1,
			"pull_request": map[string]any{"number": 1, "user": map[string]any{"login": "ada", "type": "User"}, "head": side("feature", sha), "base": side("main", base),
				"updated_at": time.Now().UTC().Format(time.RFC3339Nano)},
			"repository": repo, "sender": map[string]any{"login": "ada"}})
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req, err := http.NewRequest("POST", "https://"+https+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gitea-Event", "pull_request")
		req.Header.Set("X-Gitea-Delivery", "delivery-"+strconv.Itoa(deliveries))
		req.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
		resp, err := panel.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("the webhook answered %d: %s", resp.StatusCode, out)
		}
	}
}

// previewHook switches previews of project on and answers its webhook.
func previewHook(a *adminSession, in map[string]any) (path, secret string) {
	a.t.Helper()
	set := a.must("previews.settings_set", in)
	secret, _ = set["hook_secret"].(string)
	hook, _ := set["hook"].(map[string]any)
	path, _ = hook["path"].(string)
	if secret == "" || path == "" {
		a.t.Fatalf("no webhook (keys: %v)", keysOf(set))
	}
	return path, secret
}

// A preview on an enrolled server: the project is made there, its address is served by that
// server's own proxy, and closing removes it there. A project on an enrolled server holds no
// database and builds nothing there yet, so its services run the images the project runs.
func TestPreviewOnAnEnrolledServer(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
	const server, project, preview = "sd-pv-edge", "sd-pv-rem", "sd-pv-rem-pr-1"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)

	r.admin.must("services.create", map[string]any{"project": project, "name": "web", "image_ref": r.remoteImage, "container_port": 8080, "deploy": true,
		"health": map[string]any{"kind": "tcp", "timeout_s": 30, "passes": 1}, "drain_s": 10, "stop_grace_s": 2})
	r.waitSucceeded(project+"/web", 1, 3*time.Minute)
	r.admin.must("domains.add", map[string]any{"service": project + "/web", "name": "app.original.example.com"})

	path, secret := previewHook(r.admin, map[string]any{"project": project, "enabled": true, "provider": "gitea",
		"repository": "https://git.example.net/acme/app", "base_domain": "pr-previews.example.org", "server": server})
	sha := func(c string) string { return strings.Repeat(c, 40) }
	send := giteaPulls(t, r.hubHTTPS, path, secret, sha("0"))
	const host = "pr-1-web-" + project + ".pr-previews.example.org"
	active := func(want string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Minute)
		for {
			var state, applied, reason string
			r.scan(`SELECT state, ifnull(applied_sha, ''), ifnull(reason, '') FROM previews`, nil, &state, &applied, &reason)
			if state == "active" && applied == want {
				return
			}
			if state == "failed" || time.Now().After(deadline) {
				t.Fatalf("the preview is %s %q at %.7s, want active at %.7s", state, reason, applied, want)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	send("opened", sha("a"))
	active(sha("a"))
	var on string
	r.scan(`SELECT ifnull(server_name, '') FROM projects WHERE name = ?`, []any{preview}, &on)
	if on != server {
		t.Errorf("the preview's project is on %q", on)
	}
	id := r.serviceID(preview + "/web")
	if len(r.runningOf(a.instance, id)) != 1 || len(r.containers(r.hubInstance, id)) != 0 {
		t.Errorf("containers on the enrolled server %v, on the panel's %v", r.runningOf(a.instance, id), r.containers(r.hubInstance, id))
	}
	r.waitAnswer(host, 2*time.Minute, appAnswer)

	send("synchronized", sha("b"))
	active(sha("b"))
	r.waitAnswer(host, time.Minute, appAnswer)

	send("closed", sha("b"))
	deadline := time.Now().Add(3 * time.Minute)
	for {
		var state string
		r.scan(`SELECT state || ' ' || ifnull(reason, '') FROM previews`, nil, &state)
		if state == "closed " && len(r.containers(a.instance, id)) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not removed: %q, containers %v", state, r.containers(a.instance, id))
		}
		time.Sleep(500 * time.Millisecond)
	}
	var left int
	r.scan(`SELECT (SELECT COUNT(*) FROM projects WHERE name = ?1) + (SELECT COUNT(*) FROM domains WHERE name = ?2)`, []any{preview, host}, &left)
	if left != 0 {
		t.Error("its project or address is still there")
	}
	if code, body, _, err := r.httpsAnswer(host); err == nil && appAnswer(body) {
		t.Errorf("the address still answers: %d %q", code, body)
	}
}

// commit writes files on the branch now checked out, pushes it and answers the commit.
func (r *e2eRepo) commit(branch string, files map[string]string) string {
	r.t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(r.root, "work", name), []byte(body), 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "version")
	r.git("push", "-q", filepath.Join(r.root, "repo.git"), branch)
	out, err := exec.Command("git", "-C", filepath.Join(r.root, "work"), "rev-parse", "HEAD").Output()
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestPreviewOfABranch(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker CLI")
	}
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	testpebble.Need(t)

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(previewApp), 0o600); err != nil {
		t.Fatal(err)
	}
	gobuild := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", "server", "main.go")
	gobuild.Dir, gobuild.Env = src, append(os.Environ(), "CGO_ENABLED=0")
	if out, err := gobuild.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	server, err := os.ReadFile(filepath.Join(src, "server"))
	if err != nil {
		t.Fatal(err)
	}
	repo := newE2ERepo(t)
	repo.commit("main", map[string]string{"server": string(server), "version.txt": "main",
		"Dockerfile": "FROM scratch\nCOPY server /server\nCOPY version.txt /version.txt\nENTRYPOINT [\"/server\"]\n"})
	repo.git("checkout", "-q", "-b", "feature")
	v1 := repo.commit("feature", map[string]string{"version.txt": "v1"})

	k := &killRig{t: t}
	var ids []string // of the images built
	base := testbin.ShortDir(t)
	k.data, k.sock = filepath.Join(base, "data"), filepath.Join(base, "cp.sock")
	addrs, release := testbin.ReserveAddrs(t, 2)
	k.listen, k.https = addrs[0], addrs[1]
	k.releaseServer, k.releaseApp = release, func() {}
	port := func(addr string) int {
		_, p, _ := net.SplitHostPort(addr)
		n, _ := strconv.Atoi(p)
		return n
	}
	ca := testpebble.Start(t, testpebble.Opts{HTTPPort: port(k.listen), TLSPort: port(k.https), NoIPv6: true})
	roots := ca.IssuanceRoot()
	n := int(killSubnet.Add(1))
	k.args = []string{"server", "--data", k.data, "--control-socket", k.sock, "--listen", k.listen, "--https-listen", k.https,
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry",
		"--app-subnet", "10.231." + strconv.Itoa(n) + ".0/24", "--project-pool", "10.232." + strconv.Itoa(n) + ".0/24",
		"--acme-directory", ca.DirURL, "--acme-ca-root", ca.Root}
	t.Cleanup(func() {
		k.cleanup()
		label := "label=" + build.LabelBuilder + "=" + k.instance
		for _, id := range strings.Fields(k.docker("ps", "-aq", "--filter", label)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		for _, id := range strings.Fields(k.docker("network", "ls", "-q", "--filter", label)) {
			_ = exec.Command("docker", "network", "rm", id).Run()
		}
		for _, id := range strings.Fields(k.docker("volume", "ls", "-q", "--filter", label)) {
			_ = exec.Command("docker", "volume", "rm", "-f", id).Run()
		}
		// Only what this run built, by id: another run's images can have the same tags.
		for _, id := range built(k, &ids) {
			_ = exec.Command("docker", "image", "rm", "-f", id).Run()
		}
	})
	proc := k.server("SERVERDOCK_TESTHOOK_GIT_URL="+repo.url, "SSL_CERT_FILE="+ca.Root, "SERVERDOCK_TESTHOOK_ACME_DIRECTORY="+ca.DirURL)
	if err := proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	a := newAdminSession(t, k.https, k.data)
	k.waitFor("the install id", 10*time.Second, func() bool {
		return k.scan(`SELECT value FROM meta WHERE key = 'install_id'`, nil, &k.instance)
	})

	const project, preview = "sd-pv-e2e", "sd-pv-e2e-pr-1"
	a.must("services.create", map[string]any{"project": project, "name": "web", "container_port": 8080, "domain": "app.original.example.com", "deploy": true,
		"git": map[string]any{"repo_url": "https://git.example.net/acme/app.git", "branch": "main"}})
	a.must("services.create", map[string]any{"project": project, "name": "worker", "image_ref": image, "deploy": true})

	logs := func() string {
		var row string
		k.scan(`SELECT status || ' stage=' || COALESCE(stage, '') || ' ' || COALESCE(reason, '') || char(10) || COALESCE((SELECT CAST(log AS TEXT) FROM build_logs ORDER BY build_id DESC LIMIT 1), '') FROM builds ORDER BY id DESC LIMIT 1`, nil, &row)
		var state string
		k.scan(`SELECT ifnull((SELECT state || ' ' || ifnull(reason, '') FROM previews), '-') || ' | ' || ifnull((SELECT group_concat(kind || ' ' || state || ' ' || ifnull(error, ''), '; ') FROM jobs), '')`, nil, &state)
		return "preview: " + state + "\nlast build: " + row + "\ncontainers: " + k.docker("ps", "-a", "--format", "{{.Names}} {{.Status}}", "--filter", "label=serverdock.instance="+k.instance)
	}
	wait := func(what string, d time.Duration, cond func() bool) {
		t.Helper()
		start := time.Now()
		for !cond() {
			if time.Since(start) > d {
				t.Fatalf("timed out waiting for %s\n%s\n%s", what, logs(), proc.Logs())
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Logf("%s after %s", what, time.Since(start).Round(time.Second))
	}
	count := func(q string, args ...any) (n int) {
		k.scan("SELECT COUNT(*) FROM "+q, args, &n)
		return n
	}
	wait("the original's deploys", 5*time.Minute, func() bool { return count(`services WHERE active_deploy_id IS NOT NULL`) == 2 })

	path, secret := previewHook(a, map[string]any{"project": project, "enabled": true, "provider": "gitea",
		"repository": "https://git.example.net/acme/app", "base_domain": "pr-previews.example.org"})
	send := giteaPulls(t, k.https, path, secret, v1)
	event := func(action, sha string) { t.Helper(); send(action, sha) }
	// get reads the address with the certificate the test CA issued for it.
	get := func(host string, roots *x509.CertPool) (string, error) {
		cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: host}}}
		req, err := http.NewRequest("GET", "https://"+k.https+"/", nil)
		if err != nil {
			return "", err
		}
		req.Host = host
		resp, err := cl.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return strconv.Itoa(resp.StatusCode) + " " + string(b), err
	}
	const host = "pr-1-web-" + project + ".pr-previews.example.org"
	state := func() (state, applied string) {
		k.scan(`SELECT state, ifnull(applied_sha, '') FROM previews`, nil, &state, &applied)
		return state, applied
	}
	active := func(sha, body string) {
		t.Helper()
		wait("the preview at "+body, 6*time.Minute, func() bool {
			s, applied := state()
			if s == "failed" && applied == sha {
				t.Fatalf("the preview failed\n%s\n%s", logs(), proc.Logs())
			}
			return s == "active" && applied == sha
		})
		var last string
		defer func() {
			if t.Failed() {
				t.Log("last answer: ", last)
			}
		}()
		wait(host+" to answer "+body, 2*time.Minute, func() bool {
			got, err := get(host, roots)
			last = got
			if err != nil {
				last = err.Error()
			}
			return got == "200 "+body
		})
	}

	event("opened", v1)
	active(v1, "v1")
	list, _ := json.Marshal(a.must("previews.list", map[string]any{"project": project}))
	if !bytes.Contains(list, []byte(host)) {
		t.Errorf("the list does not name the address: %s", list)
	}
	var ref string
	k.scan(`SELECT g.pinned_ref FROM git_sources g JOIN services s ON s.id = g.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, []any{preview}, &ref)
	if ref != "refs/heads/feature" {
		t.Errorf("pinned ref %q", ref)
	}

	v2 := repo.commit("feature", map[string]string{"version.txt": "v2"})
	event("synchronized", v2)
	active(v2, "v2")

	// The branch has moved on: a commit that is not its head is not built, although the
	// server still has it.
	v3 := repo.commit("feature", map[string]string{"version.txt": "v3"})
	event("synchronized", v1)
	wait("the old commit to be refused", 4*time.Minute, func() bool { s, _ := state(); return s == "failed" })
	var buildLog string
	k.scan(`SELECT CAST(log AS TEXT) FROM build_logs ORDER BY build_id DESC LIMIT 1`, nil, &buildLog)
	if !strings.Contains(buildLog, "checksum") {
		t.Errorf("the build did not fail on the checksum:\n%s", buildLog)
	}
	if got, err := get(host, roots); got != "200 v2" {
		t.Errorf("the version that ran before does not answer: %q %v", got, err)
	}
	event("synchronized", v3)
	active(v3, "v3")
	// Rebuild with nothing changed: BuildKit answers the same image under a second name.
	a.must("previews.rebuild", map[string]any{"project": project, "number": 1})
	active(v3, "v3")

	var services []string
	for _, name := range []string{"web", "worker"} {
		var id int64
		if !k.scan(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, []any{preview, name}, &id) {
			t.Fatalf("the preview has no %s", name)
		}
		services = append(services, strconv.FormatInt(id, 10))
	}
	built(k, &ids) // for the cleanup: the delete takes the rows with it
	var previewImages string
	k.scan(`SELECT ifnull(group_concat(image_id, ' '), '') FROM builds WHERE service_id IN (`+strings.Join(services, ",")+`)`, nil, &previewImages)
	images := strings.Fields(previewImages)
	var twice bool
	for _, id := range images {
		names, err := exec.Command("docker", "image", "inspect", "--format", "{{len .RepoTags}}", id).Output()
		twice = twice || err == nil && strings.TrimSpace(string(names)) != "1" && strings.TrimSpace(string(names)) != "0"
	}
	if !twice {
		t.Errorf("no image has two names after a rebuild, so that removal is not covered: %v", images)
	}
	if len(images) < 3 {
		t.Errorf("the images of the builds: %v", images)
	}
	var projectID int64
	k.scan(`SELECT id FROM projects WHERE name = ?`, []any{preview}, &projectID)

	// From a Compose file at the commit (plan 0045, B8): the file is read in a run of its own,
	// the web is built from it and the service it adds runs beside it.
	a.must("previews.settings_set", map[string]any{"project": project, "enabled": true, "provider": "gitea", "compose_path": "compose.yaml",
		"repository": "https://git.example.net/acme/app", "base_domain": "pr-previews.example.org"})
	v4 := repo.commit("feature", map[string]string{"version.txt": "v4",
		"compose.yaml": "services:\n  web:\n    build: .\n  extra:\n    image: " + image + "\n"})
	event("synchronized", v4)
	active(v4, "v4")
	if got := count(`services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = 'extra' AND s.active_deploy_id IS NOT NULL`, preview); got != 1 {
		t.Errorf("the service of the file does not run: %s", logs())
	}

	built(k, &ids) // for the cleanup, as above
	event("closed", v4)
	wait("the preview to be closed", 4*time.Minute, func() bool { s, _ := state(); return s == "closed" })
	if got := count(`projects WHERE name = ?`, preview); got != 0 {
		t.Error("its project is still there")
	}
	if got := count(`domains WHERE name = ?`, host); got != 0 {
		t.Error("its address is still there")
	}
	ours := "label=serverdock.instance=" + k.instance
	wait("its containers and network to be gone", 2*time.Minute, func() bool {
		left := ""
		for _, id := range services {
			left += k.docker("ps", "-aq", "--filter", ours, "--filter", "label=serverdock.service="+id)
			left += k.docker("volume", "ls", "-q", "--filter", ours, "--filter", "label=serverdock.service="+id)
		}
		left += k.docker("network", "ls", "-q", "--filter", ours, "--filter", "label=serverdock.project="+strconv.FormatInt(projectID, 10))
		return left == ""
	})
	if got, err := get(host, roots); err == nil && strings.HasPrefix(got, "200 v") {
		t.Errorf("the address still answers: %q", got)
	}
	for _, id := range images {
		if exec.Command("docker", "image", "inspect", id).Run() == nil {
			t.Errorf("an image the preview built is still on the host: %s", id)
		}
	}
	// The original was not touched.
	wait("the original to answer", time.Minute, func() bool { got, _ := get("app.original.example.com", roots); return got == "200 main" })
}

// built adds the images of every build in the database to ids and answers them all: a
// deleted service takes its rows with it.
func built(k *killRig, ids *[]string) []string {
	var list string
	if k.scan(`SELECT ifnull(group_concat(image_id, ' '), '') FROM builds`, nil, &list) {
		*ids = append(*ids, strings.Fields(list)...)
	}
	slices.Sort(*ids)
	*ids = slices.Compact(*ids)
	return *ids
}

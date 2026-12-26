//go:build integration

package deploy

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// itBuild builds an image from the test app and more Dockerfile lines, and returns its id.
func itBuild(t *testing.T, tag, from, lines string) string {
	t.Helper()
	cmd := exec.Command("docker", "build", "-q", "-t", tag, "-")
	cmd.Stdin = strings.NewReader("FROM " + from + "\n" + lines)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker build: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", tag).Run() })
	return itDocker(t, "image", "inspect", "-f", "{{.Id}}", tag)
}

// sealed gives the runner a master key and the redactor that reads with it.
func (x *itRunner) sealed(t *testing.T) {
	x.r.cfg.Box = testBox(t, 7)
	x.r.cfg.Secrets = (&Secrets{DB: x.st, Box: x.r.cfg.Box}).For
}

// saveFiles stores one more version of the service's files and returns a change of a snapshot
// that runs with it.
func (x *itRunner) saveFiles(t *testing.T, files ...fileDocItem) snapMod {
	t.Helper()
	var id int64
	var version int
	if err := x.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT ifnull(MAX(version), 0) + 1 FROM service_file_versions WHERE service_id = ?`, x.svc).Scan(&version); err != nil {
			return err
		}
		var err error
		id, err = insertFileVersion(context.Background(), tx, x.r.cfg.Box, x.svc, version, files, adminTok, "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return fv(id, version)
}

// Config files against a real Docker: where a file lands, who owns it, what an existing
// directory keeps, that nothing reaches the host through a link of the image, and that a
// rollback brings the old files back.
func TestConfigFilesInRealDocker(t *testing.T) {
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	root, rules := itBindRoot(t, docker)
	host := filepath.Join(root, "files")
	if err := os.Mkdir(host, 0o700); err != nil {
		t.Fatal(err)
	}
	g, ref := newSwitchRigWith(t, func(d *agentops.Deps) { d.BindCheck = rules.Checker })
	x := newITRunner(t, g, func(c *RunnerConfig) { c.Binds = rules })
	x.sealed(t)
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)

	base := `RUN mkdir -p /etc/own /srv && chown 1234:1235 /etc/own && chmod 0711 /etc/own && ln -s /data /etc/app && ln -s ../data /etc/rel \
 && ln -s /nowhere /etc/gone && ln -s /data/file /etc/link.conf && adduser -D -u 1500 app
`
	tag := "sd-files-it-" + g.inst[:8]
	numeric := itBuild(t, tag+":numeric", ref, base+"VOLUME /config\nUSER 1000:1001\n")
	named := itBuild(t, tag+":named", ref, base+"USER app\n")
	snap := func(image string, mods ...snapMod) Snapshot {
		s := itStopFirstSnapshot(ref)
		s.ImageID = image
		for _, m := range mods {
			m(&s)
		}
		return s
	}
	bind := func(target string) snapMod {
		return func(s *Snapshot) { s.Mounts = []SnapMount{{Kind: "bind", Source: host, Target: target}} }
	}
	file := func(path string, mode int, content string) fileDocItem {
		return fileDocItem{Path: path, Mode: mode, Content: content, Secret: true}
	}
	hostIsEmpty := func(what string) {
		t.Helper()
		left, err := os.ReadDir(host)
		if err != nil || len(left) != 0 {
			t.Errorf("%s: on the host: %v %v", what, left, err)
		}
	}

	// The danger is real: Docker itself follows the link and writes to the host, even into a
	// container that never started.
	raw := itDocker(t, "create", "-v", host+":/data", numeric)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", raw).Run() })
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	itDocker(t, "cp", probe, raw+":/etc/app/probe")
	if err := os.Remove(filepath.Join(host, "probe")); err != nil {
		t.Fatalf("the premise of this test does not hold: %v", err)
	}

	for name, tc := range map[string]struct {
		image, target, path string
		mode                int
		want                string
	}{
		"a parent that links to the bind mount":      {numeric, "/data", "/etc/app/evil.conf", 0o444, "/etc/app is a symbolic link in this image and leads to /data"},
		"a relative link":                            {numeric, "/data", "/etc/rel/a/evil.conf", 0o444, "/etc/rel is a symbolic link in this image and leads to /data"},
		"a link that leads nowhere":                  {numeric, "/data", "/etc/gone/evil.conf", 0o444, "/etc/gone is a symbolic link"},
		"a target that is a link":                    {numeric, "/data", "/etc/link.conf", 0o444, "/etc/link.conf is a symbolic link in this image and leads to /data/file"},
		"a mount whose own path goes through a link": {numeric, "/etc/app/in", "/data/in/evil.conf", 0o444, "inside or above the mount at /etc/app/in"},
		"a directory":                                {numeric, "/data", "/etc/own", 0o444, "is a directory in this image"},
		"a file as a parent":                         {numeric, "/data", "/www/index.html/evil", 0o444, "is a file in this image"},
		"a named user who could not read it":         {named, "/data", "/etc/own/s.conf", 0o400, "use mode 0444"},
	} {
		d, err := x.deploy(t, snap(tc.image, bind(tc.target), x.saveFiles(t, file(tc.path, tc.mode, "FILE-SECRET-content"))))
		status, code, reason, _ := x.row(t, d)
		if err == nil || status != StatusFailed || code != CodeFilesFailed || !strings.Contains(reason, tc.want) || strings.Contains(reason, "FILE-SECRET") {
			t.Errorf("%s: %s %s %q", name, status, code, reason)
		}
		if n := x.containersOfDeploy(t, d); n != 0 {
			t.Errorf("%s: %d containers left", name, n)
		}
		hostIsEmpty(name)
	}

	// Where files do land: beside the mount, in directories that are there and that are not.
	v1 := x.saveFiles(t, file("/etc/own/s.conf", 0o400, "one"), file("/etc/new/deep/app.conf", 0o640, "deep\n"), file("/www/index.html", 0o444, "replaced"),
		file("/config/app.yml", 0o444, "in the image's own volume"), file("/etc/größe.conf", 0o444, "ü"))
	cat := &DeployCommand{Command: []string{"/bin/sh", "-c", "test \"$(cat /etc/own/s.conf)\" = one && test \"$(cat /etc/new/deep/app.conf)\" = deep"}, TimeoutS: 60}
	d1, err := x.deploy(t, snap(numeric, bind("/data"), v1, func(s *Snapshot) { s.Before = cat }))
	if err != nil {
		t.Fatalf("%v", err)
	}
	cid := x.idsOfDeploy(t, d1)[0]
	stat := func(cid, path string) string {
		return itDocker(t, "exec", "-u", "0", cid, "stat", "-c", "%u:%g %a", path)
	}
	for path, want := range map[string]string{
		"/etc/own": "1234:1235 711", "/etc/own/s.conf": "1000:1001 400", "/etc/new": "0:0 755", "/etc/new/deep": "0:0 755", "/etc/new/deep/app.conf": "1000:1001 640", "/config/app.yml": "1000:1001 444",
	} {
		if got := stat(cid, path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	for path, want := range map[string]string{"/etc/own/s.conf": "one", "/config/app.yml": "in the image's own volume", "/etc/größe.conf": "ü"} {
		if got := itDocker(t, "exec", cid, "cat", path); got != want { // as the image's own user
			t.Errorf("%s: %q", path, got)
		}
	}
	if code, body := itHTTP(t, "GET", "http://"+x.ipOf(t, d1)+":8080/", ""); code != 200 || body != "replaced" {
		t.Errorf("the app serves %d %q", code, body)
	}
	hostIsEmpty("a good deploy")

	// A named user: the file is root's, and readable when its mode says so.
	d2, err := x.deploy(t, snap(named, x.saveFiles(t, file("/etc/own/s.conf", 0o444, "two"))))
	if err != nil {
		t.Fatal(err)
	}
	cid = x.idsOfDeploy(t, d2)[0]
	if got := stat(cid, "/etc/own/s.conf") + " " + itDocker(t, "exec", cid, "cat", "/etc/own/s.conf"); got != "0:0 444 two" {
		t.Errorf("a named user: %s", got)
	}

	// Back to the first version: its snapshot names its files, and they come back.
	d3, err := x.deploy(t, snap(numeric, v1))
	if err != nil {
		t.Fatal(err)
	}
	if got := itDocker(t, "exec", x.idsOfDeploy(t, d3)[0], "cat", "/etc/own/s.conf"); got != "one" {
		t.Errorf("after the rollback: %q", got)
	}
	if l, err := x.cl.TaskList(g.ctx); err != nil || len(l) != 0 {
		t.Errorf("commands left behind: %v %v", l, err)
	}
}

// The most files at their largest, in a deploy of their own: it stays well inside its bounds.
func TestTheMostConfigFilesInRealDocker(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, nil)
	x.sealed(t)
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
	var files []fileDocItem
	for i := range 20 {
		n := (48<<10 - 32<<10) / 19
		if i == 0 {
			n = 32 << 10
		}
		files = append(files, fileDocItem{Path: fmt.Sprintf("/opt/a/b/c/d%d/e/file.conf", i), Mode: 0o444, Content: strings.Repeat("<", n)})
	}
	s := itStopFirstSnapshot(ref)
	s.ImageID = itDocker(t, "image", "inspect", "-f", "{{.Id}}", ref)
	x.saveFiles(t, files...)(&s)
	d, err := x.deploy(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if got := itDocker(t, "exec", x.idsOfDeploy(t, d)[0], "sh", "-c", "ls /opt/a/b/c | wc -l; wc -c < /opt/a/b/c/d0/e/file.conf"); got != "20\n32768" {
		t.Errorf("%q", got)
	}
}

package deploy

// Plan 0045, 45-D: the build method of a Git source.

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

func TestSwitchingToRailpack(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-rp")
	g.createGit("web", nil)
	source := func(extra m) (ServiceChangeOut, error) {
		git := m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}
		for k, v := range extra {
			git[k] = v
		}
		return callAs[ServiceChangeOut](g.svcRig, sess, "services.set_git_source", m{"service": "p/web", "git": git})
	}
	versions := func() (n int) {
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM service_env_versions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if s := g.get("p/web"); s.Git.Method != "dockerfile" {
		t.Fatalf("a new source: %q", s.Git.Method)
	}
	if _, err := source(m{"method": "railpack", "dockerfile": "docker/Dockerfile"}); err == nil {
		t.Error("a Dockerfile's path was taken with Railpack")
	}
	if _, err := source(m{"method": "nixpacks"}); err == nil {
		t.Error("an unknown method was taken")
	}
	out, err := source(m{"method": "railpack"})
	if err != nil || !strings.Contains(out.Notice, "PORT=80") || out.Service.Git.Method != "railpack" || versions() != 1 {
		t.Fatalf("%v %q versions %d", err, out.Notice, versions())
	}
	// Left out, it stays; and PORT is added once, when the method changes.
	out, err = source(nil)
	if err != nil || out.Service.Git.Method != "railpack" || versions() != 1 {
		t.Fatalf("%v %+v versions %d", err, out.Service.Git, versions())
	}
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	r := g.fb.reqs[0]
	if r.Method != build.MethodRailpack || r.SecretsMAC == nil {
		t.Fatalf("%+v", r)
	}
	if mac, err := hex.DecodeString(r.SecretsMAC([]byte("x"))); err != nil || len(mac) != 32 {
		t.Fatalf("the hash: %v %d", err, len(mac))
	}
	var method string
	if err := g.st.R.QueryRow(`SELECT method FROM builds WHERE number = 1`).Scan(&method); err != nil || method != "railpack" {
		t.Fatalf("recorded %q %v", method, err)
	}
	if got := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 1}); got.Build.Method != "railpack" {
		t.Errorf("builds.get says %q", got.Build.Method)
	}
}

func TestRailpackServiceKeepsItsOwnPORT(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("own", m{"env": []m{{"name": "PORT", "value": "3000"}}, "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "method": "railpack"}})
	g.createGit("bare", m{"git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "method": "railpack"}})
	count := func(name string) (n int) {
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM service_env_versions v JOIN services s ON s.id = v.service_id WHERE s.name = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("own") != 1 || count("bare") != 1 {
		t.Fatalf("versions: own %d, bare %d", count("own"), count("bare"))
	}
}

// Railpack and a folder of the repository served as it is exclude each other, both ways.
func TestRailpackAndAStaticFolderExcludeEachOther(t *testing.T) {
	g := newBuildRig(t)
	git := m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "method": "railpack"}
	_, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", m{"project": "p", "name": "both", "static": m{"dir": "public"}, "git": git})
	if err == nil || !strings.Contains(err.Error(), "Railpack") {
		t.Errorf("create: %v", err)
	}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "site", "static": m{"dir": "public"}, "git": m{"repo_url": git["repo_url"], "branch": "main"}})
	_, err = callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_git_source", m{"service": "p/site", "git": git})
	if err == nil || !strings.Contains(err.Error(), "Railpack") {
		t.Errorf("switch: %v", err)
	}
}

// PORT is added to what a person saved, never over variables that are lost, and a worker
// without a port gets none.
func TestRailpackAddsNoPORTWhereThereIsNothingToAddItTo(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-rp2")
	g.createGit("lost", nil)
	g.createGit("worker", m{"container_port": nil, "health": m{"kind": "running"}})
	mustExec(t, g.st, `UPDATE services SET env_lost = 1 WHERE name = 'lost'`)
	for _, name := range []string{"lost", "worker"} {
		git := m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "method": "railpack"}
		if _, err := callAs[ServiceChangeOut](g.svcRig, sess, "services.set_git_source", m{"service": "p/" + name, "git": git}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var n int
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM service_env_versions v JOIN services s ON s.id = v.service_id WHERE s.name = ?`, name).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d versions, %v", name, n, err)
		}
	}
}

func TestRailpackSaysWhenPORTIsNotTheAppsPort(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", m{"env": []m{{"name": "PORT", "value": "80"}}, "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "method": "railpack"}})
	const note = "PORT is 80, but the app's port is 3000"
	out := must[ServiceChangeOut](g.svcRig, "services.update", m{"service": "p/web", "container_port": 3000})
	if !strings.Contains(out.Notice, note) {
		t.Errorf("the notice: %q", out.Notice)
	}
	q, err := callAs[BuildStartOut](g.svcRig, adminTok, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	var said string
	g.fb.during = func() {
		g.e.live.Range(func(_, log any) bool { said, _ = log.(*build.LogBuffer).Text(); return true })
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said, note) {
		t.Errorf("the log: %q", said)
	}
}

// A secret PORT is never repeated, and the port serverdock.toml gives is the deploy's.
func TestThePORTNoteKeepsASecretAndReadsTheFilesPort(t *testing.T) {
	g := newBuildRig(t)
	git := m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "method": "railpack"}
	g.createGit("shy", m{"env": []m{{"name": "PORT", "value": "00000080", "secret": true}}, "git": git})
	if out := must[ServiceChangeOut](g.svcRig, "services.update", m{"service": "p/shy", "container_port": 3000}); strings.Contains(out.Notice, "PORT is") {
		t.Errorf("a secret PORT is said: %q", out.Notice)
	}
	g.createGit("web", m{"env": []m{{"name": "PORT", "value": "80"}}, "git": git})
	g.fb.file = []byte("version = 1\n[app]\nport = 4000\n")
	var said string
	g.fb.during = func() {
		g.e.live.Range(func(_, log any) bool { said, _ = log.(*build.LogBuffer).Text(); return true })
	}
	q, err := callAs[BuildStartOut](g.svcRig, adminTok, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said, "PORT is 80, but the app's port is 4000") {
		t.Errorf("the log: %q", said)
	}
}

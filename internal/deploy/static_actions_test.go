package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func gitFolderFlag(t *testing.T, g *buildRig, name string) (folder bool) {
	t.Helper()
	if err := g.st.R.QueryRow(`SELECT g.static_folder FROM git_sources g JOIN services s ON s.id = g.service_id WHERE s.name = ?`, name).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	return folder
}

// What services.create and services.set_static accept for a static site, and what they
// refuse, in words.
func TestStaticSiteSettings(t *testing.T) {
	g := newBuildRig(t)
	img := func(name string, extra m) m {
		in := m{"project": "p", "name": name, "image_ref": "nginx:1", "static": m{"dir": "/usr/share/nginx/html", "spa": true}}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}
	out := must[ServiceChangeOut](g.svcRig, "services.create", img("site", nil))
	if s := out.Service.Static; s == nil || s.Dir != "/usr/share/nginx/html" || !s.SPA {
		t.Fatalf("static %+v", s)
	}
	for name, c := range map[string]struct {
		in   m
		want string
	}{
		"the root":            {img("a", m{"static": m{"dir": "/"}}), "static.dir"},
		"a relative folder":   {img("a", m{"static": m{"dir": "dist"}}), "absolute folder of the image"},
		"a container port":    {img("a", m{"container_port": 80}), "has no container"},
		"a health check":      {img("a", m{"health": m{"kind": "running"}}), staticShapeMessage},
		"a strategy":          {img("a", m{"strategy": "stop_first"}), staticShapeMessage},
		"another server":      {img("a", m{"server": "web1"}), "this server only"},
		"a folder and a file": {m{"project": "p", "name": "a", "git": m{"repo_url": "https://github.com/acme/app", "branch": "main", "dockerfile": "D"}, "static": m{"dir": "dist"}}, "needs no dockerfile"},
	} {
		if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A project that is on another server takes no static site, named or not.
	mustExec(t, g.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(name, created_at, server_name) VALUES ('far', 'x', 'web1')`)
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", img("a", m{"project": "far"})); err == nil || !strings.Contains(err.Error(), "they run on this server") {
		t.Errorf("a project on another server: %v", err)
	}

	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "folder", "git": m{"repo_url": "https://github.com/acme/app", "branch": "main"}, "static": m{"dir": "dist"}})
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "file", "git": m{"repo_url": "https://github.com/acme/app", "branch": "main"}, "static": m{"dir": "/out"}})
	if !gitFolderFlag(t, g, "folder") || gitFolderFlag(t, g, "file") {
		t.Fatal("static_folder does not follow the form of static.dir")
	}

	// Who may change it, and what is refused.
	change := m{"service": "p/folder", "dir": "/public"}
	member := actions.UserActor("2", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))
	for name, a := range map[string]actions.Actor{"member": member, "write token": writeTok} {
		if _, err := callAs[ServiceChangeOut](g.svcRig, a, "services.set_static", change); err == nil {
			t.Errorf("%s changed a static site", name)
		}
	}
	res, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_static", change)
	if err != nil || res.Service.Static.Dir != "/public" || res.Notice != "Saved. Start a build to use it." || gitFolderFlag(t, g, "folder") {
		t.Fatalf("%+v %v", res, err)
	}
	res = must[ServiceChangeOut](g.svcRig, "services.set_static", m{"service": "p/folder", "dir": "out/web", "spa": true})
	if res.Notice != "Saved. Start a build to use it." || !gitFolderFlag(t, g, "folder") || !res.Service.Static.SPA {
		t.Fatalf("%+v", res)
	}
	var audited int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'services.set_static'`).Scan(&audited); err != nil || audited < 2 {
		t.Fatalf("audit rows %d %v", audited, err)
	}
	g.create("p", "app", nil)
	for name, c := range map[string]struct {
		action string
		in     m
		want   string
	}{
		"an app":                {"services.set_static", m{"service": "p/app", "spa": true}, "only a static site"},
		"a folder without git":  {"services.set_static", m{"service": "p/site", "dir": "dist"}, "absolute folder of the image"},
		"nothing":               {"services.set_static", m{"service": "p/site"}, "send dir, spa or both"},
		"an image for a folder": {"services.set_source", m{"service": "p/folder", "image_ref": "nginx:2"}, staticSourceMessage},
		"a port":                {"services.update", m{"service": "p/site", "container_port": 80}, StaticMessage},
		"a health check":        {"services.update", m{"service": "p/site", "health": m{"kind": "running"}}, StaticMessage},
		"a strategy":            {"services.update", m{"service": "p/site", "strategy": "stop_first"}, StaticMessage},
		"copies":                {"services.set_processes", m{"service": "p/site", "replicas": 2}, StaticMessage},
	} {
		if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), c.action, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A read that fails refuses: whether it is a static site is not known.
	if err := refuseStatic(context.Background(), g.st.R, 1); err == nil {
		t.Fatal("a static site was not refused")
	}
	mustExec(t, g.st, `ALTER TABLE services RENAME COLUMN static_json TO gone`)
	if err := refuseStatic(context.Background(), g.st.R, 1); err == nil {
		t.Fatal("a read that failed refused nothing")
	}
}

// The command before a deploy runs from the image like an app's; when it fails nothing is
// published.
func TestStaticCommandBeforeADeploy(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	before := func(s *Snapshot) { s.Before = &DeployCommand{Command: []string{"/bin/true"}, TimeoutS: 30} }
	d := g.publishOK(svc, before)
	if len(g.ops.started) != 1 || g.stages(d)[StageBefore] != StageOK || g.row(d).appSafe == AppSafeUnknown {
		t.Fatalf("tasks %d, %v", len(g.ops.started), g.stages(d))
	}
	g.ops.startErr = opErr("docker", `exec: "/bin/true": stat /bin/true: no such file or directory`)
	d2, job := g.deploy(svc, staticSnap, before)
	if s := g.wait(job); s != jobs.StateFailed || !strings.Contains(g.row(d2).reason, "no such file") || g.row(d2).code != CodeCommandFailed {
		t.Fatalf("job %s: %+v", s, g.row(d2))
	}
	g.serves(svc, d)
}

// Whatever needs a container is refused for a static site, on the server.
func TestStaticSiteRefusals(t *testing.T) {
	g := newBuildRig(t)
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "site", "image_ref": "nginx:1", "static": m{"dir": "/srv"}})
	admin := seedSession(t, g.svcRig, "sess-s")
	RegisterMetricsActions(g.reg, MetricsDeps{DB: g.st, Now: time.Now})
	RegisterLogActions(g.reg, &LiveLogs{DB: g.st, Src: &struct{ LiveLogSource }{}})
	for name, in := range map[string]m{
		"services.restart":       {"service": "p/site"},
		"services.set_command":   {"service": "p/site", "command": []string{"ls"}},
		"services.set_processes": {"service": "p/site", "replicas": 2},
		"services.set_volumes":   {"service": "p/site", "volumes": []m{{"kind": "volume", "name": "data", "target": "/data"}}},
		"metrics.service":        {"service": "p/site"},
		"logs.live":              {"service": "p/site"},
		"cron.create":            {"service": "p/site", "name": "j", "schedule": "0 3 * * *", "command": []string{"ls"}},
	} {
		if _, err := callAs[any](g.svcRig, admin, name, in); err == nil || !strings.Contains(err.Error(), StaticMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The commands that run in a container of the app: none for a static site.
func TestStaticSiteHasNoOneOffOrScheduledCommands(t *testing.T) {
	r := newCronRig(t)
	r.site("site")
	r.run()
	for name, in := range map[string]map[string]any{
		"services.run_command": {"service": "p/site", "command": []string{"ls"}},
		"cron.create":          {"service": "p/site", "name": "j", "schedule": "0 3 * * *", "command": []string{"ls"}},
	} {
		if _, err := r.invoke(adminTok, name, in); err == nil || !strings.Contains(err.Error(), StaticMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Config files and limits belong to a container: none is saved for a static site. An empty
// set, which takes such a setting away, is accepted.
func TestStaticSiteTakesNoFilesOrLimits(t *testing.T) {
	g := newBuildRig(t)
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "site", "image_ref": "nginx:1", "static": m{"dir": "/srv"}})
	admin := seedSession(t, g.svcRig, "sess-f")
	for name, in := range map[string]m{
		"files":  {"service": "p/site", "base_version": 0, "files": []m{{"path": "/etc/a.conf", "content": "x"}}},
		"memory": {"service": "p/site", "memory_mb": 128, "no_new_privileges": false},
		"cpus":   {"service": "p/site", "cpus_milli": 500, "no_new_privileges": false},
		"nnp":    {"service": "p/site", "no_new_privileges": true},
	} {
		action := "services.set_resources"
		if name == "files" {
			action = "services.files_set"
		}
		if _, err := callAs[any](g.svcRig, admin, action, in); err == nil || !strings.Contains(err.Error(), StaticMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for action, in := range map[string]m{
		"services.files_set":     {"service": "p/site", "base_version": 0, "files": []m{}},
		"services.set_resources": {"service": "p/site", "no_new_privileges": false},
	} {
		if _, err := callAs[any](g.svcRig, admin, action, in); err != nil {
			t.Errorf("%s with nothing set: %v", action, err)
		}
	}
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM services WHERE name = 'site' AND (memory_mb IS NOT NULL OR cpus_milli IS NOT NULL OR no_new_privileges = 1 OR file_version_id IS NOT NULL)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("saved: %d %v", n, err)
	}
}

// A public port goes to a container: ports.set refuses a static site and saves nothing.
func TestStaticSiteHasNoPublicPort(t *testing.T) {
	g, _ := portsRig(t)
	t.Cleanup(g.r.StopPorts)
	must[ServiceChangeOut](g, "services.create", m{"project": "p", "name": "site", "image_ref": "nginx:1", "static": m{"dir": "/srv"}})
	for _, proto := range []string{"tcp", "udp"} {
		_, err := callAs[PortChangeOut](g, adminActor(), "ports.set", m{"service": "p/site", "proto": proto, "public_port": 5100, "container_port": 9000, "public": true})
		if err == nil || !strings.Contains(err.Error(), "a static site has no port to open") {
			t.Errorf("%s: %v", proto, err)
		}
	}
	if n := g.num(`SELECT COUNT(*) FROM port_forwards p JOIN services s ON s.id = p.service_id WHERE s.name = 'site'`); n != 0 {
		t.Fatalf("%d ports saved", n)
	}
}

package deploy

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0045, B8: the services of a preview's Compose file are written as the file has them,
// and what the file does not say is what the base service has.
func TestDefinePreviewService(t *testing.T) {
	b := newBuildRig(t)
	b.createGit("web", nil)
	g := b.svcRig
	g.create("p", "api", m{"container_port": 8080})
	mustExec(t, g.st, `INSERT INTO projects(name, created_at) VALUES ('pr', 'x')`)
	id := func(project, name string) (n int64) {
		t.Helper()
		if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var pid int64
	if err := g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'pr'`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	kit := &PreviewKit{d: b.e.svc}
	define := func(base int64, in PreviewService) (int64, error) {
		t.Helper()
		var out int64
		err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
			out, err = kit.Define(context.Background(), tx, pid, base, in)
			return err
		})
		return out, err
	}
	row := func(service int64) (s string) {
		t.Helper()
		if err := g.st.R.QueryRow(`SELECT image_ref || ' ' || ifnull(container_port, '-') || ' ' || health_kind || ' ' || ifnull(command_json, '-') || ' ' || ifnull(memory_mb, '-') || ' ' ||
			ifnull((SELECT dockerfile || '@' || context_dir FROM git_sources g WHERE g.service_id = s.id), '-') || ' ' ||
			ifnull((SELECT group_concat(name || ':' || target) FROM service_volumes v WHERE v.service_id = s.id AND detached_at IS NULL), '-') FROM services s WHERE id = ?`, service).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// An added service that runs an image.
	cache, err := define(0, PreviewService{Name: "cache", Image: "redis:7.4", Command: []string{"redis-server"}, Port: 6379, StopGraceS: -1, MemoryMB: 100,
		Volumes: []VolumeIn{{Kind: policy.MountVolume, Name: "data", Target: "/data"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := row(cache); got != `redis:7.4 6379 tcp ["redis-server"] 100 - data:/data` {
		t.Fatal(got)
	}
	var guards int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM app_guard WHERE service_id = ?`, cache).Scan(&guards); err != nil || guards != 1 {
		t.Error("no guard", err)
	}
	// The next commit says less: nothing of the last one stays.
	if _, err := define(0, PreviewService{Name: "cache", Image: "redis:7.4", StopGraceS: -1}); err != nil {
		t.Fatal(err)
	}
	if got := row(cache); got != `redis:7.4 - running - - - -` {
		t.Fatal(got)
	}

	// Built from the repository, with the file's context; then as an image; then built again.
	built := PreviewService{Name: "web", ContextDir: "app", Dockerfile: "Dockerfile.prod", StopGraceS: -1}
	web, err := define(id("p", "web"), built)
	if err != nil {
		t.Fatal(err)
	}
	if got := row(web); got != placeholderImage+" 80 tcp - - Dockerfile.prod@app -" {
		t.Fatal(got)
	}
	if _, err := define(id("p", "web"), PreviewService{Name: "web", Image: "nginx:1", StopGraceS: -1}); err != nil {
		t.Fatal(err)
	}
	if got := row(web); got != "nginx:1 80 tcp - - - -" {
		t.Fatal(got)
	}
	if _, err := define(id("p", "web"), built); err != nil {
		t.Fatal(err)
	}
	if got := row(web); got != placeholderImage+" 80 tcp - - Dockerfile.prod@app -" {
		t.Fatal(got)
	}

	// What is refused.
	for what, c := range map[string]struct {
		base int64
		in   PreviewService
		want string
	}{
		"build of an added service":  {0, PreviewService{Name: "new", Dockerfile: "Dockerfile"}, "build is accepted only"},
		"build of an image service":  {id("p", "api"), PreviewService{Name: "api", Dockerfile: "Dockerfile"}, "build is accepted only"},
		"a reserved image":           {0, PreviewService{Name: "new", Image: "serverdock.invalid/s1:b1"}, "reserved"},
		"a folder of the server":     {0, PreviewService{Name: "new", Image: "nginx:1", Volumes: []VolumeIn{{Kind: policy.MountBind, Path: "/etc", Target: "/x"}}}, "no folder"},
		"a name that is not allowed": {0, PreviewService{Name: "No Good", Image: "nginx:1"}, "name"},
	} {
		if _, err := define(c.base, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", what, err)
		}
	}

	// With no version to copy, the deploy runs the service's own image.
	if _, err := define(0, PreviewService{Name: "cache", Image: "redis:7.4", StopGraceS: -1}); err != nil {
		t.Fatal(err)
	}
	var snap string
	err = g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		n, err := kit.Deploy(context.Background(), tx, cache, 0)
		snap = string(n.Snapshot)
		return err
	})
	if err != nil || !strings.Contains(snap, "redis:7.4") {
		t.Fatal(err, snap)
	}
}

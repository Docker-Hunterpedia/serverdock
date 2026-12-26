package deploy

// A static site whose folder serverdock.toml names (plan 0044 with 0043), and the last gaps
// of the code review.

import (
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// newFileSiteRig is p/web as a static site built from the folder "dist" of its repository.
func newFileSiteRig(t *testing.T) gitRig {
	g := gitRig{newBuildRig(t)}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "web", "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main"},
		"static": m{"dir": "dist"}})
	return g
}

const publicFolder = "[static]\ndir = \"public\"\n"

func (g gitRig) siteDir(number int) string {
	g.t.Helper()
	s := snapOf(g.t, g.st.R, "web", number)
	if s.Static == nil {
		g.t.Fatal("not a site")
	}
	return s.Static.Dir
}

func (g gitRig) builtDir() (folder, recorded string) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT source_dir FROM builds ORDER BY id DESC LIMIT 1`).Scan(&recorded); err != nil {
		g.t.Fatal(err)
	}
	return g.fb.reqs[len(g.fb.reqs)-1].Folder, recorded
}

func TestTheFilesFolderIsBuiltAndRecorded(t *testing.T) {
	g := newFileSiteRig(t)
	g.live(publicFolder)
	folder, recorded := g.builtDir()
	if folder != "public" || recorded != "public" || g.siteDir(1) != "public" {
		t.Fatalf("built %q, recorded %q, published %q", folder, recorded, g.siteDir(1))
	}
	// Without a file the source's folder is built.
	g.live("")
	if folder, recorded = g.builtDir(); folder != "dist" || recorded != "dist" || g.siteDir(2) != "dist" {
		t.Fatalf("built %q, recorded %q, published %q", folder, recorded, g.siteDir(2))
	}
}

// What is published is what the image holds, also when the switch goes off while it builds.
func TestTheSwitchGoesOffWhileASiteBuilds(t *testing.T) {
	g := newFileSiteRig(t)
	g.fb.during = func() { mustExec(t, g.st, `UPDATE git_sources SET config_path = NULL`) }
	if err := g.build(publicFolder); err != nil {
		t.Fatal(err)
	}
	if got := g.siteDir(1); got != "public" {
		t.Fatal(got)
	}
}

func TestRedeployOfASiteWithAFile(t *testing.T) {
	g := newFileSiteRig(t)
	g.live(publicFolder)
	// The panel's folder does not count while the file names one.
	if err := g.call(adminTok, "services.redeploy", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 2)
	if got := g.siteDir(2); got != "public" {
		t.Fatal(got)
	}
	// Switched off, the panel's folder counts, and the image does not hold it.
	mustExec(t, g.st, `UPDATE git_sources SET config_path = NULL`)
	if err := g.call(adminTok, "services.redeploy", m{"service": "p/web"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "start a build") {
		t.Fatalf("%v", err)
	}
}

// A rollback's file is read as its own version was built, not as the site is built today.
func TestARollbackToAFolderOfTheRepositoryAfterTheSiteChangedKind(t *testing.T) {
	g := newFileSiteRig(t)
	g.live(publicFolder)
	g.live(publicFolder)
	mustExec(t, g.st, `UPDATE git_sources SET static_folder = 0`)
	mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"/srv","spa":false}'`)
	if err := g.call(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Fatal(err)
	}
	if got := g.siteDir(3); got != "public" {
		t.Fatal(got)
	}
}

// A write token's rollback compares the folder with the live version's, as the port.
func TestAWriteTokenRollbackOfASiteComparesWithTheLiveFolder(t *testing.T) {
	rollback := func(g gitRig) error {
		return g.call(rigWrite, "services.rollback", m{"service": "p/web", "to": 1})
	}
	t.Run("the live folder, which the panel does not say", func(t *testing.T) {
		g := newFileSiteRig(t)
		g.live(publicFolder)
		g.live(publicFolder)
		if err := rollback(g); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the panel's folder, which is not the live one", func(t *testing.T) {
		g := newFileSiteRig(t)
		g.live("[static]\ndir = \"dist\"\n")
		g.live(publicFolder)
		var denied *actions.DeniedError
		if err := rollback(g); !errors.As(err, &denied) || !strings.Contains(denied.Reason, "than the live version") {
			t.Fatalf("%v", err)
		}
	})
}

func TestSetStaticSaysThatTheFileWins(t *testing.T) {
	g := newFileSiteRig(t)
	g.live(publicFolder + "spa = true\n")
	for _, c := range []struct {
		in   m
		want string
	}{{m{"dir": "out"}, "sets static.dir"}, {m{"spa": true}, "sets static.spa"}} {
		c.in["service"] = "p/web"
		out, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_static", c.in)
		if err != nil || !strings.Contains(out.Notice, c.want) || !strings.HasPrefix(out.Notice, "Saved, but serverdock.toml") {
			t.Errorf("%v: %v %q", c.in, err, out.Notice)
		}
	}
}

func TestARollbackLeavesOutTheCommandAfter(t *testing.T) {
	g := newGitRig(t)
	g.live("[deploy]\nafter = { command = [\"warm\"] }\n")
	g.live("")
	if err := g.call(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Fatal(err)
	}
	if s := snapOf(t, g.st.R, "web", 3); s.After != nil || s.ConfigFileID == 0 {
		t.Fatalf("%+v", s.After)
	}
}

// A domain exposes the app as a public port does.
func TestAForwardedPortOfAnAppWithADomainEndsTheBuild(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) SELECT 'app.example.com', 'app', id, 'acme', 'x' FROM services`)
	mustExec(t, g.st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
		SELECT id, 'tcp', 9000, 5432, 'plain', '["203.0.113.0/24"]', 1, 1 FROM services`)
	if err := g.build("[app]\nport = 5432\n"); err == nil || !strings.Contains(err.Error(), "forwarded") {
		t.Fatalf("%v", err)
	}
	var code string
	if err := g.st.R.QueryRow(`SELECT reason_code FROM builds`).Scan(&code); err != nil || code != build.CodeConfig {
		t.Fatal(err, code)
	}
}

// A build whose deploy was never made names its file, and keeps it.
func TestTheFileThatOnlyAKeptBuildNamesStays(t *testing.T) {
	g := newGitRig(t)
	g.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "no"}
	if err := g.build("[app]\nport = 3000\n"); err == nil {
		t.Fatal("built")
	}
	g.fb.err = nil
	if err := g.build("[app]\nport = 3001\n"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, g.st, "service_config_files"); n != 2 {
		t.Fatalf("%d files", n)
	}
}

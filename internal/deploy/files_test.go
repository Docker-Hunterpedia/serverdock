package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const (
	plainFile  = "listen = 8080\n"
	secretFile = "[db]\npassword = FILE-SECRET-sentinel-1\n"
	secretLine = "password = FILE-SECRET-sentinel-1"
)

func (c *cfgRig) setFiles(a actions.Actor, base int, files ...m) (FilesSetOut, error) {
	c.t.Helper()
	if files == nil {
		files = []m{}
	}
	out, err := c.invoke(a, "services.files_set", m{"service": "p/web", "base_version": base, "files": files})
	if err != nil {
		return FilesSetOut{}, err
	}
	return out.(FilesSetOut), nil
}

func (c *cfgRig) mustSetFiles(base int, files ...m) FilesSetOut {
	c.t.Helper()
	out, err := c.setFiles(adminTok, base, files...)
	if err != nil {
		c.t.Fatalf("files_set: %v", err)
	}
	return out
}

func (c *cfgRig) getFiles() FilesGetOut {
	c.t.Helper()
	out, err := c.invoke(rigWrite, "services.files_get", m{"service": "p/web"})
	if err != nil {
		c.t.Fatal(err)
	}
	return out.(FilesGetOut)
}

func (c *cfgRig) fileID(version int) int64 {
	c.t.Helper()
	var id int64
	if err := c.st.R.QueryRow(`SELECT id FROM service_file_versions WHERE service_id = ? AND version = ?`, c.svc, version).Scan(&id); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func fv(id int64, number int) snapMod {
	return func(s *Snapshot) { s.V, s.FileVersion, s.FileVersionID = SnapshotVersion, number, id }
}

func plain(path, content string) m  { return m{"path": path, "content": content, "secret": false} }
func secret(path, content string) m { return m{"path": path, "content": content, "secret": true} }
func keep(path string) m            { return m{"path": path, "secret": true, "keep": true} }

func TestFilesSetGetAndReveal(t *testing.T) {
	c := newCfgRig(t)
	if out := c.mustSetFiles(0, secret("/etc/app/secret.ini", secretFile), m{"path": "/etc/app/app.conf", "content": plainFile, "mode": "0640", "secret": false}); out.Version != 1 || out.Applied {
		t.Fatalf("%+v", out)
	}
	got := c.getFiles()
	if got.Version != 1 || len(got.Files) != 2 {
		t.Fatalf("%+v", got)
	}
	p, s := got.Files[0], got.Files[1]
	if p.Path != "/etc/app/app.conf" || p.Mode != "0640" || p.Content == nil || *p.Content != plainFile || p.Size != len(plainFile) {
		t.Errorf("plain: %+v", p)
	}
	if s.Path != "/etc/app/secret.ini" || s.Mode != "0444" || !s.Secret || s.Content != nil || s.Size != len(secretFile) {
		t.Errorf("secret: %+v", s)
	}

	// The secret is shown to a signed-in admin only, one file at a time.
	reveal := func(a actions.Actor, path string) (FileRevealOut, error) {
		out, err := c.invoke(a, "services.file_reveal", m{"service": "p/web", "path": path})
		if err != nil {
			return FileRevealOut{}, err
		}
		return out.(FileRevealOut), nil
	}
	if out, err := reveal(adminActor(), "/etc/app/secret.ini"); err != nil || out.Content != secretFile || out.Version != 1 {
		t.Errorf("reveal: %v", err)
	}
	if _, err := reveal(adminActor(), "/etc/app/app.conf"); err == nil {
		t.Error("a plain file was revealed")
	}
	if _, err := reveal(adminActor(), "/etc/app/none"); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("no such file: %v", err)
	}
	var de *actions.DeniedError
	if _, err := reveal(adminTok, "/etc/app/secret.ini"); !errors.As(err, &de) {
		t.Errorf("an API token revealed a file: %v", err)
	}
	if _, err := reveal(actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Hour)), "/etc/app/secret.ini"); !errors.As(err, &de) {
		t.Errorf("without fresh two-factor: %v", err)
	}
	if _, err := c.setFiles(rigWrite, 1); !errors.As(err, &de) {
		t.Errorf("a write token set files: %v", err)
	}
	if _, err := c.invoke(rigRead, "services.files_get", m{"service": "p/web"}); !errors.As(err, &de) {
		t.Errorf("a read token read files: %v", err)
	}
	// Neither the audit log nor the database file holds a content, plain or not.
	rows, err := c.st.R.Query(`SELECT ifnull(args_json, '') || ifnull(error, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		rows.Scan(&s)
		if strings.Contains(s, "FILE-SECRET") || strings.Contains(s, "listen = ") {
			t.Errorf("an audit row holds a content: %s", s)
		}
	}
	if b := dbBytes(t, c.st.Dir); bytes.Contains(b, []byte("FILE-SECRET")) || bytes.Contains(b, []byte("listen = ")) {
		t.Error("the database holds a content in the clear")
	}
}

func TestFilesSetRefusals(t *testing.T) {
	c := newCfgRig(t)
	c.mustSetFiles(0, secret("/etc/s", secretFile), plain("/etc/p", plainFile))
	var many []m
	for i := range policy.MaxFiles + 1 {
		many = append(many, plain(fmt.Sprintf("/etc/f%d", i), "x"))
	}
	big := strings.Repeat("s3cret-", policy.MaxFileBytes/7) // just under one file's limit
	for name, tc := range map[string]struct {
		files []m
		want  string
	}{
		"a secret file kept as a readable one": {[]m{{"path": "/etc/s", "secret": false, "keep": true}}, "keep needs secret: true"},
		"a plain file kept as a secret one":    {[]m{keep("/etc/p")}, "no secret content to keep"},
		"keep of a file that is not there":     {[]m{keep("/etc/other")}, "no secret content to keep"},
		"keep with a content":                  {[]m{{"path": "/etc/s", "secret": true, "keep": true, "content": "s3cret-1"}}, "keep takes no content"},
		"a mode that is not on the list":       {[]m{{"path": "/etc/x", "mode": "0755", "content": "s3cret-1", "secret": false}}, "mode must be"},
		"a mode that is not octal":             {[]m{{"path": "/etc/x", "mode": "rw-r", "content": "", "secret": false}}, "mode must be"},
		"a decimal mode":                       {[]m{{"path": "/etc/x", "mode": "444", "content": "", "secret": false}}, "mode must be"},
		"a relative path":                      {[]m{plain("etc/x", "s3cret-1")}, "absolute path"},
		"a path of the kernel":                 {[]m{plain("/proc/x", "s3cret-1")}, "/proc"},
		"Docker's own file":                    {[]m{plain("/etc/hosts", "s3cret-1")}, "belongs to Docker"},
		"the same path twice":                  {[]m{plain("/etc/x", "s3cret-1"), plain("/etc/x", "s3cret-1")}, "listed twice"},
		"a file under a file":                  {[]m{plain("/etc/x", "s3cret-1"), plain("/etc/x/y", "s3cret-1")}, "a file and a directory"},
		"more than 20 files":                   {many, "at most 20 files"},
		"a file over 32 KiB":                   {[]m{plain("/etc/x", big+"s3cret-s3cret-")}, "at most 32 KiB"},
		"more than 48 KiB together":            {[]m{plain("/etc/x", big), plain("/etc/y", big[:policy.MaxFilesBytes-len(big)+1])}, "more than 48 KiB"},
		"more than 48 KiB with a kept file":    {[]m{keep("/etc/s"), plain("/etc/x", big), plain("/etc/y", big[:policy.MaxFilesBytes-len(big)])}, "more than 48 KiB"},
		"a NUL":                                {[]m{plain("/etc/x", "s3cret-\x00")}, "UTF-8 text without NUL"},
	} {
		_, err := c.setFiles(adminTok, 1, tc.files...)
		if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error quotes a content", name)
		}
	}
	if _, err := c.setFiles(adminTok, 0, plain("/etc/x", "x")); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "reload") {
		t.Errorf("an old base version: %v", err)
	}
	if got := c.getFiles(); got.Version != 1 || len(got.Files) != 2 {
		t.Errorf("a refused save changed the files: %+v", got)
	}
	if _, err := c.invoke(adminTok, "services.files_set", m{"service": "p/none", "base_version": 0, "files": []m{plain("/x", "x")}}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("no such service: %v", err)
	}
}

func TestFilesVersions(t *testing.T) {
	c := newCfgRig(t)
	c.mustSetFiles(0, secret("/etc/s", secretFile))
	// The same set, in any form, writes no version; a kept file can take another mode.
	if out := c.mustSetFiles(1, keep("/etc/s")); out.Version != 1 || out.Notice != "No changes." {
		t.Errorf("%+v", out)
	}
	k := keep("/etc/s")
	k["mode"] = "0400"
	if out := c.mustSetFiles(1, k); out.Version != 2 {
		t.Errorf("%+v", out)
	}
	if out, err := c.invoke(adminActor(), "services.file_reveal", m{"service": "p/web", "path": "/etc/s"}); err != nil || out.(FileRevealOut).Content != secretFile {
		t.Errorf("a kept content: %v", err)
	}
	// Back to what the live deploy runs: the service points at that version again.
	c.fixture(1, snapWith(fv(c.fileID(1), 1)), true)
	c.pointFiles(c.fileID(2))
	if out := c.mustSetFiles(2, secret("/etc/s", secretFile)); out.Version != 1 || !out.Applied {
		t.Errorf("%+v", out)
	}
	// Only the newest versions are kept, and those a live deploy runs.
	base := 1
	for i := range KeepFileVersions + 5 {
		base = c.mustSetFiles(base, plain("/etc/p", fmt.Sprint("content ", i))).Version
	}
	var n int
	c.st.R.QueryRow(`SELECT COUNT(*) FROM service_file_versions WHERE service_id = ?`, c.svc).Scan(&n)
	if n != KeepFileVersions+1 || c.fileID(1) == 0 {
		t.Errorf("%d versions", n)
	}
	// Files that were lost: saving (none, too) clears the flag.
	mustExec(t, c.st, `UPDATE services SET file_version_id = NULL, files_lost = 1 WHERE id = ?`, c.svc)
	mustExec(t, c.st, `DELETE FROM service_file_versions WHERE service_id = ?`, c.svc)
	if got := c.getFiles(); !got.Lost || got.Version != 0 {
		t.Errorf("%+v", got)
	}
	c.mustSetFiles(0)
	if got := c.getFiles(); got.Lost {
		t.Errorf("%+v", got)
	}
	// Deleting a service takes its versions with it.
	if _, err := c.st.W.Exec(`UPDATE services SET active_deploy_id = NULL WHERE id = ?`, c.svc); err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `DELETE FROM deploys WHERE service_id = ?`, c.svc)
	mustExec(t, c.st, `DELETE FROM services WHERE id = ?`, c.svc)
	c.st.R.QueryRow(`SELECT COUNT(*) FROM service_file_versions`).Scan(&n)
	if n != 0 {
		t.Errorf("%d versions of a deleted service", n)
	}
}

func (c *cfgRig) pointFiles(id int64) {
	c.t.Helper()
	mustExec(c.t, c.st, `UPDATE services SET file_version_id = ? WHERE id = ?`, id, c.svc)
}

// The flag in the decrypted document decides what is secret, not paths_json.
func TestFilesSecretFlagComesFromTheDocument(t *testing.T) {
	c := newCfgRig(t)
	ct, err := c.box.Seal(fileAAD(c.svc, 1), []byte(`{"v":1,"files":[{"path":"/etc/s","mode":292,"content":"FILE-SECRET","secret":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT INTO service_file_versions(service_id, version, ciphertext, paths_json, actor_kind, actor_id, created_at) VALUES (?, 1, ?, '[{"path":"/etc/s","secret":false}]', 'user', '1', 'x')`, c.svc, ct)
	c.pointFiles(c.fileID(1))
	if got := c.getFiles(); len(got.Files) != 1 || !got.Files[0].Secret || got.Files[0].Content != nil {
		t.Errorf("%+v", got)
	}
}

func TestFilesAndMounts(t *testing.T) {
	c := newCfgRig(t)
	c.addVolume("data", "/data", false)
	for _, p := range []string{"/data/x.conf", "/data"} {
		if _, err := c.setFiles(adminTok, 0, plain(p, "x")); !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "the mount at /data") {
			t.Errorf("%s: %v", p, err)
		}
	}
	c.mustSetFiles(0, plain("/etc/app/x.conf", "x"))
	for _, target := range []string{"/etc/app", "/etc/app/x.conf", "/etc/app/x.conf/deep"} {
		if _, err := c.invoke(adminActor(), "services.set_volumes", m{"service": "p/web", "volumes": []m{{"kind": "volume", "name": "data", "target": target}}}); !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "/etc/app/x.conf") {
			t.Errorf("a volume at %s: %v", target, err)
		}
	}
	if _, err := c.invoke(adminActor(), "services.set_volumes", m{"service": "p/web", "volumes": []m{{"kind": "volume", "name": "data", "target": "/etc/application"}}}); err != nil {
		t.Errorf("a volume beside the file: %v", err)
	}

	// With a bind mount a file can change what the program does with the host's files.
	c.addBind("/srv/x", "/srv", true)
	var de *actions.DeniedError
	if _, err := c.setFiles(adminTok, 1, plain("/etc/app/x.conf", "y")); !errors.As(err, &de) || !strings.Contains(de.Reason, "bind mount") {
		t.Errorf("a token, with a bind mount: %v", err)
	}
	if _, err := c.setFiles(actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Hour)), 1); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("without fresh two-factor: %v", err)
	}
	if _, err := c.setFiles(adminActor(), 1, plain("/etc/app/x.conf", "y")); err != nil {
		t.Errorf("a signed-in admin: %v", err)
	}
}

func TestDeployWritesFilesBeforeTheStart(t *testing.T) {
	c := newCfgRig(t)
	c.mustSetFiles(0, m{"path": "/etc/app/s.ini", "content": secretFile, "mode": "0400", "secret": true}, plain("/etc/app/app.conf", plainFile))
	c.fixture(1, snapWith(nil), true)
	if s := must[ServiceOut](c.svcRig(), "services.get", m{"service": "p/web"}); !slices.Contains(s.PendingChanges, "files") {
		t.Errorf("pending: %v", s.PendingChanges)
	}
	mustExec(t, c.st, `UPDATE services SET before_deploy_json = '{"command":["migrate"],"timeout_s":60}' WHERE id = ?`, c.svc)
	out := c.deployVia(rigWrite)
	if s, _, _ := c.snapOf(c.deployID(out.Job)); s.FileVersion != 1 || s.FileVersionID != c.fileID(1) {
		t.Fatalf("snapshot %+v", s)
	}
	c.mustSetFiles(1, plain("/etc/app/app.conf", "changed after it was queued"))
	c.sched.OpenGate()
	if s := c.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("%s: %+v", s, c.row(c.deployID(out.Job)))
	}
	calls := c.ops.names()
	at := func(op string) int {
		return slices.IndexFunc(calls, func(s string) bool { return strings.HasPrefix(s, op+":") })
	}
	if cr, fp, st := at("create"), at("files_put"), at("start"); cr < 0 || fp < cr || st < fp || c.ops.count("files_put") != 1 {
		t.Errorf("order: %v", calls)
	}
	want := []FileMount{{Path: "/etc/app/app.conf", Mode: 0o444, Content: plainFile}, {Path: "/etc/app/s.ini", Mode: 0o400, Secret: true, Content: secretFile}}
	for _, got := range c.ops.files {
		if !slices.Equal(got, want) {
			t.Errorf("written: %v", got)
		}
	}
	if len(c.ops.files) != 1 || len(c.ops.started) != 1 || !slices.Equal(c.ops.started[0].Files, want) {
		t.Errorf("the command before the deploy did not get the files: %+v", c.ops.started)
	}
	RegisterDeployReadActions(c.reg, DeployReadDeps{DB: c.st})
	if d := must2[DeploysGetOut](t, c.rrig, "deploys.get", m{"service": "p/web", "number": c.number(c.deployID(out.Job))}); d.Config == nil || d.Config.FileVersion != 1 {
		t.Errorf("deploys.get: %+v", d.Config)
	}
}

func TestAFileThatCannotBeWrittenFailsTheDeploy(t *testing.T) {
	c := newCfgRig(t)
	c.runner.cfg.Secrets = (&Secrets{DB: c.st, Box: c.box}).For
	old := c.live(c.svc, 1, "10.250.0.2")
	c.mustSetFiles(0, secret("/etc/app/s.ini", secretFile))
	c.ops.filesErr = opErr(agent.CodePolicy, "/etc/app is a symbolic link in this image and leads to /data; "+secretLine)
	out := c.deployVia(rigWrite)
	c.sched.OpenGate()
	c.wait(out.Job)
	r := c.row(c.deployID(out.Job))
	if r.status != StatusFailed || r.code != CodeFilesFailed || r.appSafe != AppSafeYes || !strings.Contains(r.reason, "leads to /data") || strings.Contains(r.reason, "FILE-SECRET") {
		t.Errorf("%+v", r)
	}
	if c.ops.count("start") != 0 || c.ops.count("remove") != 1 || c.activeDeploy(c.svc) != old {
		t.Errorf("the container was started or left behind: %v", c.ops.names())
	}
}

// Everything that can be known early ends the deploy before anything is pulled.
// A stop-first app is stopped only once the files are in the new container: a path that the
// image makes impossible must not cost an outage.
func TestStopFirstWritesFilesBeforeTheStop(t *testing.T) {
	for _, fails := range []bool{false, true} {
		c := newCfgRig(t)
		c.runner.cfg.Secrets = (&Secrets{DB: c.st, Box: c.box}).For
		old := c.live(c.svc, 1, "10.250.0.2")
		mustExec(t, c.st, `UPDATE services SET strategy = 'stop_first' WHERE id = ?`, c.svc)
		c.mustSetFiles(0, plain("/var/run/app.conf", plainFile))
		if fails {
			c.ops.filesErr = opErr(agent.CodePolicy, "/var/run is a symbolic link in this image and leads to /run")
		}
		out := c.deployVia(rigWrite)
		c.sched.OpenGate()
		c.wait(out.Job)
		r, calls := c.row(c.deployID(out.Job)), c.ops.names()
		at := func(op string) int {
			return slices.IndexFunc(calls, func(s string) bool { return strings.HasPrefix(s, op+":") })
		}
		if fails { // the one stop is the clean-up of the new container; the old one was never touched
			if r.status != StatusFailed || r.code != CodeFilesFailed || r.appSafe != AppSafeYes || r.stage != StageStart || c.ops.count("stop") > 1 || c.ops.count("start") != 0 || c.activeDeploy(c.svc) != old {
				t.Errorf("%+v, %v", r, calls)
			}
			continue
		}
		if cr, fp, sp, st := at("create"), at("files_put"), at("stop"), at("start"); r.status != StatusSucceeded || cr < 0 || fp < cr || sp < fp || st < sp || c.ops.count("create") != 1 {
			t.Errorf("%+v, order: %v", r, calls)
		}
	}
}

// The new container exists before the stop when the app has config files. Docker answers neither
// the stop nor the removal: the previous version may well run on, so nothing says it is down.
func TestStopFirstWithoutAnAnswerToTheStopDoesNotSayTheAppIsDown(t *testing.T) {
	c := newCfgRig(t)
	c.runner.cfg.Secrets = (&Secrets{DB: c.st, Box: c.box}).For
	old := c.live(c.svc, 1, "10.250.0.2")
	mustExec(t, c.st, `UPDATE services SET strategy = 'stop_first' WHERE id = ?`, c.svc)
	c.mustSetFiles(0, plain("/etc/app.conf", plainFile))
	c.ops.mu.Lock()
	c.ops.stopErrFn = func(string) error { return opErr(agent.CodeTimeout, "timed out") }
	c.ops.removeErr = opErr(agent.CodeTimeout, "timed out")
	c.ops.mu.Unlock()
	out := c.deployVia(rigWrite)
	c.sched.OpenGate()
	c.wait(out.Job)
	var attention string
	c.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = ?`, c.svc).Scan(&attention)
	r := c.row(c.deployID(out.Job))
	if r.code != CodeStopFailed || r.appSafe != AppSafeUnknown || attention != AttentionVersionsKept || strings.Contains(r.reason, "is stopped") || !strings.Contains(r.reason, "could not confirm") {
		t.Errorf("code %q app_safe %q attention %q: %s", r.code, r.appSafe, attention, r.reason)
	}
	if !c.containerOf(old).running || c.ops.count("start") != 0 {
		t.Errorf("the previous version was touched: %v", c.ops.names())
	}
}

func TestRunTimeRefusesLostGoneForeignAndUnreadableFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		prep func(c *cfgRig) int64
		mod  snapMod
		code string
	}{
		"lost after queuing": {func(c *cfgRig) int64 {
			mustExec(t, c.st, `UPDATE services SET files_lost = 1 WHERE id = ?`, c.svc)
			return c.fileID(1)
		}, nil, CodeFilesLost},
		"version deleted": {func(c *cfgRig) int64 { return 999 }, nil, CodeFilesGone},
		"another service's version": {func(c *cfgRig) int64 {
			other := c.service("other")
			ct, _ := c.box.Seal(fileAAD(other, 1), []byte(`{"v":1,"files":[]}`))
			mustExec(t, c.st, `INSERT INTO service_file_versions(id, service_id, version, ciphertext, paths_json, actor_kind, actor_id, created_at) VALUES (77, ?, 1, ?, '[]', 'user', '1', 'x')`, other, ct)
			return 77
		}, nil, CodeFilesGone},
		"no key": {func(c *cfgRig) int64 { c.runner.cfg.Box = nil; return c.fileID(1) }, nil, CodeFilesUnreadable},
		"in the way of a mount of now": {func(c *cfgRig) int64 { return c.fileID(1) }, func(s *Snapshot) {
			s.Strategy, s.Mounts = jobs.StrategyStopFirst, []SnapMount{{Kind: "volume", Source: "data", Target: "/etc/app"}}
		}, CodePolicy},
		"an old agent": {func(c *cfgRig) int64 {
			c.runner.bundled, c.runner.server, c.runner.lease = true, RemoteServer("web1"), &Lease{}
			return c.fileID(1)
		}, nil, CodeAgentTooOld},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCfgRig(t)
			c.mustSetFiles(0, secret("/etc/app/s.ini", secretFile))
			mods := []snapMod{fv(tc.prep(c), 1)}
			if tc.mod != nil {
				mods = append(mods, tc.mod)
			}
			d, job := c.deploy(c.svc, mods...)
			c.sched.OpenGate()
			if s := c.wait(job); s != jobs.StateFailed {
				t.Fatalf("job %s", s)
			}
			if r := c.row(d); r.status != StatusFailed || r.code != tc.code || strings.Contains(r.reason, "FILE-SECRET") {
				t.Errorf("%+v", r)
			}
			if c.ops.count("pull") != 0 || c.ops.count("create") != 0 || !c.noContainers() {
				t.Errorf("something was pulled or created: %v", c.ops.names())
			}
		})
	}
}

func TestFilesLostRefusesEveryDeploy(t *testing.T) {
	c := newCfgRig(t)
	c.fixture(1, snapWith(nil), false)
	c.fixture(2, snapWith(nil), true)
	mustExec(t, c.st, `UPDATE services SET files_lost = 1 WHERE id = ?`, c.svc)
	for name, in := range map[string]m{"services.deploy": {"service": "p/web"}, "services.redeploy": {"service": "p/web"}, "services.rollback": {"service": "p/web", "to": 1}} {
		if _, err := c.invoke(adminTok, name, in); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "config files were lost with the master key") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if o := must[ServiceOut](c.svcRig(), "services.get", m{"service": "p/web"}); !o.FilesLost || o.EnvLost {
		t.Errorf("%+v", o)
	}
	c.mustSetFiles(0, plain("/etc/x", "x"))
	if _, err := c.invoke(rigWrite, "services.deploy", m{"service": "p/web"}); err != nil {
		t.Errorf("after the files were saved again: %v", err)
	}
}

func TestRollbackRestoresTheFiles(t *testing.T) {
	c := newCfgRig(t)
	c.mustSetFiles(0, plain("/etc/app.conf", "one"))
	c.mustSetFiles(1, plain("/etc/app.conf", "two"))
	c.fixture(1, snapWith(fv(c.fileID(1), 1)), false)
	c.fixture(2, snapWith(fv(c.fileID(2), 2)), false)
	c.fixture(3, snapWith(fv(c.fileID(2), 2)), true)
	c.fixture(4, snapWith(nil), false)

	// A write token goes back only to a version with the files of now.
	var de *actions.DeniedError
	for _, to := range []int{1, 4} {
		if _, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": to}); !errors.As(err, &de) || !strings.Contains(de.Reason, "config files") {
			t.Errorf("a write token, to %d: %v", to, err)
		}
	}
	if _, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 2}); err != nil {
		t.Errorf("the same files: %v", err)
	}
	out := c.deployOut(c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}))
	if s, _, _ := c.snapOf(c.deployID(out.Job)); s.FileVersion != 1 || s.FileVersionID != c.fileID(1) {
		t.Fatalf("%+v", s)
	}
	c.sched.OpenGate()
	c.wait(out.Job)
	found := false
	for _, fs := range c.ops.files {
		found = found || len(fs) == 1 && fs[0].Content == "one"
	}
	if !found {
		t.Errorf("the old file did not come back: %v", c.ops.files)
	}

	// Its files were pruned: refused, with the reason.
	c2 := newCfgRig(t)
	c2.mustSetFiles(0, plain("/etc/app.conf", "one"))
	c2.fixture(1, snapWith(fv(999, 9)), false)
	c2.fixture(2, snapWith(fv(c2.fileID(1), 1)), true)
	if _, err := c2.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "config files that deploy #1 ran with were removed") {
		t.Errorf("%v", err)
	}
}

// A snapshot of the version before still decodes, one with no files is written as before, and
// a ServerDock that does not know files refuses a snapshot that has some.
func TestSnapshotFilesAcrossVersions(t *testing.T) {
	type snapshotBefore struct { // Snapshot as plan 0037 left it
		V               int            `json:"v"`
		ImageRef        string         `json:"image_ref"`
		ContainerPort   int            `json:"container_port,omitempty"`
		Health          SnapHealth     `json:"health"`
		Strategy        string         `json:"strategy"`
		DrainS          int            `json:"drain_s"`
		StopGraceS      int            `json:"stop_grace_s"`
		ImageID         string         `json:"image_id,omitempty"`
		RepoDigest      string         `json:"repo_digest,omitempty"`
		EnvVersion      int            `json:"env_version,omitempty"`
		EnvVersionID    int64          `json:"env_version_id,omitempty"`
		StrategyForced  bool           `json:"strategy_forced,omitempty"`
		Mounts          []SnapMount    `json:"mounts,omitempty"`
		MemoryMB        int            `json:"memory_mb,omitempty"`
		CPUsMilli       int            `json:"cpus_milli,omitempty"`
		NoNewPrivileges bool           `json:"no_new_privileges,omitempty"`
		Commit          string         `json:"commit,omitempty"`
		Command         []string       `json:"command,omitempty"`
		PinDigest       string         `json:"pin_digest,omitempty"`
		FromRef         string         `json:"from_ref,omitempty"`
		Before          *DeployCommand `json:"before_deploy,omitempty"`
		After           *DeployCommand `json:"after_deploy,omitempty"`
	}
	full := snapWith(func(s *Snapshot) {
		s.EnvVersion, s.EnvVersionID, s.MemoryMB, s.Command = 3, 9, 256, []string{"serve"}
		s.Before = &DeployCommand{Command: []string{"migrate"}, TimeoutS: 60}
	})
	raw, err := full.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var old snapshotBefore
	if err := agent.DecodeArgs(raw, &old); err != nil {
		t.Errorf("the version before cannot read a snapshot with no files: %v", err)
	}
	was, _ := json.Marshal(old)
	if string(was) != string(raw) {
		t.Errorf("a snapshot with no files changed:\n%s\n%s", was, raw)
	}
	if got, err := ParseSnapshot(string(was)); err != nil || got.FileVersionID != 0 || got.EnvVersionID != 9 {
		t.Errorf("a snapshot of the version before: %+v %v", got, err)
	}
	fv(5, 2)(&full)
	raw, _ = full.Marshal()
	if err := agent.DecodeArgs(raw, &old); err == nil || !strings.Contains(err.Error(), "file_version") {
		t.Errorf("the version before would run a deploy without its files: %v", err)
	}
	if got, err := ParseSnapshot(string(raw)); err != nil || got.FileVersion != 2 || got.FileVersionID != 5 {
		t.Errorf("%+v %v", got, err)
	}
	for _, bad := range []Snapshot{snapWith(fv(5, 0)), snapWith(fv(0, 5)), snapWith(fv(-1, -1))} {
		if bad.Validate() == nil {
			t.Errorf("%d/%d was accepted", bad.FileVersion, bad.FileVersionID)
		}
	}
	v1 := snapWith(fv(5, 2))
	v1.V = 1
	if v1.Validate() == nil {
		t.Error("a version 1 snapshot with files was accepted")
	}
}

// What a log may not show: the lines of the secret files of the version a deploy ran, of the
// current one and of the live one.
func TestSecretsForCoversTheSecretFiles(t *testing.T) {
	c := newCfgRig(t)
	line := func(n int) string { return fmt.Sprintf("password = FILE-SECRET-%d", n) }
	for n := 1; n <= 4; n++ {
		c.mustSetFiles(n-1, secret("/etc/s", "[db]\n  "+line(n)+"\n"), plain("/etc/p", "visible = yes-it-is\n"))
	}
	c.fixture(1, snapWith(fv(c.fileID(2), 2)), true)
	d := c.fixture(2, snapWith(fv(c.fileID(1), 1)), false)
	all := strings.Join([]string{line(1), line(2), line(3), line(4), "visible = yes-it-is", "[db]"}, " ")
	s := &Secrets{DB: c.st, Box: c.box}
	rd, err := s.For(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got := rd.String(all); got != "[redacted] [redacted] "+line(3)+" [redacted] visible = yes-it-is [db]" {
		t.Errorf("a deploy: %s", got)
	}
	if rd, err = s.ForService(context.Background(), c.svc); err != nil {
		t.Fatal(err)
	}
	if got := rd.String(all); got != line(1)+" [redacted] "+line(3)+" [redacted] visible = yes-it-is [db]" {
		t.Errorf("a service: %s", got)
	}
	if _, err := (&Secrets{DB: c.st, Box: testBox(t, 9)}).For(context.Background(), d); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("the wrong key: %v", err)
	}
}

func TestFilesSetNeedsAnAgentThatCanWriteThem(t *testing.T) {
	g := newSvcRig(t)
	open(t, g.r)
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(name, server_name, created_at) VALUES ('p', 'web1', 'x')`)
	addServiceTo(t, g.st, 1, "web")
	gate := ErrAgentTooOld
	g2 := newSvcRig2(g, func() error { return gate }, func(d *ServiceDeps) { d.Box = testBox(t, 7) })
	in := m{"service": "p/web", "base_version": 0, "files": []m{plain("/etc/x", "x")}}
	_, err := callAs[FilesSetOut](g2, adminActor(), "services.files_set", in)
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != "server_agent_old" || !strings.Contains(err.Error(), "web1") {
		t.Errorf("%v", err)
	}
	if got := must[FilesGetOut](g2, "services.files_get", m{"service": "p/web"}); got.Version != 0 {
		t.Errorf("a refused save wrote version %d", got.Version)
	}
	gate = nil
	if out, err := callAs[FilesSetOut](g2, adminActor(), "services.files_set", in); err != nil || out.Version != 1 {
		t.Errorf("%+v %v", out, err)
	}
	gate = ErrAgentTooOld // removing the files needs no agent
	if out, err := callAs[FilesSetOut](g2, adminActor(), "services.files_set", m{"service": "p/web", "base_version": 1, "files": []m{}}); err != nil || out.Version != 2 {
		t.Errorf("%+v %v", out, err)
	}
}

// A task whose files were refused may have a container that never started: it is ended.
func TestTaskRefusedForItsFilesLeavesNothing(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	d := g.live(g.svc, 1, "10.250.0.2")
	g.ops.startErr = opErr(agent.CodePolicy, "/etc/app is a symbolic link in this image and leads to /data")
	left := strings.Repeat("d", 64)
	g.ops.tasks = map[string]*fakeTask{left: {args: agentops.TaskStartArgs{Name: "x"}, done: make(chan struct{})}}
	in := CreateInput{ProjectName: "p", ServiceName: "web", ProjectID: 1, ServiceID: g.svc, DeployID: 1, ImageID: testImageID,
		Network: agentops.NetworkName(instance), Subnet: "10.250.0.0/24", Instance: instance, Files: []FileMount{{Path: "/etc/app/x", Mode: 0o444, Content: "x"}}}
	args, err := BuildTask(in, 1, []string{"work"})
	if err != nil {
		t.Fatal(err)
	}
	g.ops.tasks[left].args = args
	end := g.runner.runTask(context.Background(), taskSpec{Service: g.svc, Kind: TaskBefore, Deploy: d, Version: 1, Command: []string{"work"}, Timeout: time.Minute, In: in})
	if end.State != TaskFailed || !strings.Contains(end.Reason, "leads to /data") || g.ops.left() != 0 {
		t.Errorf("%+v, %d left", end, g.ops.left())
	}
}

// A scheduled job of an app with files, on a server whose agent cannot write them, is refused
// before anything is created.
func TestScheduledJobWithFilesNeedsAnAgentThatCanWriteThem(t *testing.T) {
	g := newSyncRig(t)
	far := &fakeTasks{}
	g.box.extra = far.handlers()
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapTasks}
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(g.DB, log)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(RunnerConfig{DB: g.DB, Jobs: jobs.NewStore(g.DB, nil), Inv: actions.New(al, log).SystemInvoker(), Refresh: &fakeRefresh{}, Locks: &ServiceLocks{}, Log: log, Ops: newFakeOps(), Servers: g.ss, Instance: instance})
	c := NewCron(CronConfig{Runner: runner, Resolver: g.res, Log: log})
	svc := g.service(t, "web1", "shop", "api")
	g.start(t, "web1")
	spec := taskSpec{Service: svc, Kind: TaskCron, Command: []string{"work"}, Timeout: time.Minute, In: CreateInput{Files: []FileMount{{Path: "/etc/x", Mode: 0o444, Content: "x"}}}}
	var end *taskEnd
	for limit := time.Now().Add(10 * time.Second); time.Now().Before(limit); time.Sleep(10 * time.Millisecond) {
		if _, end = c.startOn(context.Background(), RemoteServer("web1"), 1, &spec); end != nil && strings.Contains(end.Reason, "too old") {
			break
		}
	}
	if end == nil || end.State != TaskFailed || !strings.Contains(end.Reason, "too old to write them") || !strings.Contains(end.Reason, "web1") || far.startedN() != 0 {
		t.Errorf("%+v, %d started", end, far.startedN())
	}
}

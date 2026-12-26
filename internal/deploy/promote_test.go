package deploy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// second makes p/staging with a live deploy of image; the rig's own service is p/web.
func (c *cfgRig) second(image string, mods ...snapMod) (service, live int64) {
	c.t.Helper()
	if _, err := c.invoke(adminTok, "services.create", m{"project": "p", "name": "staging", "image_ref": "nginx:1", "container_port": 9090}); err != nil {
		c.t.Fatal(err)
	}
	if err := c.st.R.QueryRow(`SELECT id FROM services WHERE name = 'staging'`).Scan(&service); err != nil {
		c.t.Fatal(err)
	}
	web := c.svc
	c.svc = service
	defer func() { c.svc = web }()
	mustExec(c.t, c.st, `UPDATE services SET image_ref = ? WHERE id = ?`, image, service)
	return service, c.fixture(1, snapWith(func(s *Snapshot) {
		s.ImageRef, s.ContainerPort, s.MemoryMB = image, 9090, 64
		for _, f := range mods {
			f(s)
		}
	}), true)
}

func (c *cfgRig) webImage() (ref string) {
	c.t.Helper()
	if err := c.st.R.QueryRow(`SELECT image_ref FROM services WHERE id = ?`, c.svc).Scan(&ref); err != nil {
		c.t.Fatal(err)
	}
	return ref
}

func (c *cfgRig) promote(a actions.Actor, extra m) (PromoteOut, error) {
	c.t.Helper()
	in := m{"from": "p/staging", "to": "p/web"}
	for k, v := range extra {
		in[k] = v
	}
	if _, said := in["deploy"]; !said {
		in["deploy"] = c.liveNumber("p/staging")
	}
	out, err := c.invoke(a, "services.promote", in)
	if err != nil {
		return PromoteOut{}, err
	}
	return out.(PromoteOut), nil
}

func (c *cfgRig) numbered(number int) Snapshot {
	c.t.Helper()
	var raw string
	if err := c.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE service_id = ? AND number = ?`, c.svc, number).Scan(&raw); err != nil {
		c.t.Fatal(err)
	}
	s, err := ParseSnapshot(raw)
	if err != nil {
		c.t.Fatal(err)
	}
	return s
}

func TestPromoteRunsTheSameImageWithTheTargetsOwnSettings(t *testing.T) {
	c := newCfgRig(t)
	c.second("nginx:2", func(s *Snapshot) { s.Commit = strings.Repeat("a", 40) })
	c.pointAt(c.envVersion(1, envDocVar{Name: "MODE", Value: "production"}))
	mustExec(t, c.st, `UPDATE services SET image_ref = 'nginx:1', memory_mb = 256 WHERE id = ?`, c.svc)
	var port int
	c.st.R.QueryRow(`SELECT container_port FROM services WHERE id = ?`, c.svc).Scan(&port)

	out, err := c.promote(rigWrite, nil) // the same repository: a write token may, as with services.deploy
	if err != nil {
		t.Fatal(err)
	}
	s := c.numbered(out.Deploy)
	if s.ImageRef != "nginx:2" || s.ImageID != testImageID || s.Commit == "" || s.MemoryMB != 256 || s.EnvVersion != 1 || s.ContainerPort != port {
		t.Errorf("snapshot: %+v", s)
	}
	if out.Service != "p/web" || out.Status != "queued" || out.Image != "nginx:2" || c.webImage() != "nginx:2" {
		t.Errorf("%+v, image %s", out, c.webImage())
	}
}

func TestPromoteOfAnotherImageNeedsAnAdminWhoSaysSo(t *testing.T) {
	c := newCfgRig(t)
	c.second("redis:7")
	mustExec(t, c.st, `UPDATE services SET image_ref = 'nginx:1' WHERE id = ?`, c.svc)
	mustExec(t, c.st, `INSERT INTO auto_update_policies(service_id, enabled, level, window_start, window_end, window_tz, notify, approved_repo, set_by_kind, set_by_id, set_at)
		VALUES (?, 1, 'patch', 180, 300, 'UTC', 'loud', 'docker.io/library/nginx', 'user', '1', 1)`, c.svc)
	var de *actions.DeniedError
	if _, err := c.promote(rigWrite, m{"ack_other_image": true}); !errors.As(err, &de) {
		t.Errorf("a write token replaced the program: %v", err)
	}
	var ue *actions.UserError
	if _, err := c.promote(adminTok, nil); !errors.As(err, &ue) || ue.Code != CodeOtherImage {
		t.Errorf("without the acknowledgement: %v", err)
	}
	// The refusal names what an acknowledgement would agree to.
	if ue == nil || !strings.Contains(ue.Msg, "It would be deploy #1 of p/staging (redis:7") {
		t.Errorf("the refusal names no version: %v", ue)
	}
	if c.webImage() != "nginx:1" {
		t.Errorf("a refusal changed the image to %s", c.webImage())
	}
	out, err := c.promote(adminTok, m{"ack_other_image": true})
	if err != nil {
		t.Fatal(err)
	}
	var on int
	var why string
	c.st.R.QueryRow(`SELECT enabled, off_reason FROM auto_update_policies WHERE service_id = ?`, c.svc).Scan(&on, &why)
	if on != 0 || !strings.Contains(why, "p/staging") || c.webImage() != "redis:7" || c.numbered(out.Deploy).ImageRef != "redis:7" {
		t.Errorf("auto-update %d %q, image %s", on, why, c.webImage())
	}
}

func TestPromoteOfABuiltImageKeepsTheTargetsSource(t *testing.T) {
	c := newCfgRig(t)
	c.second(build.ImageTag(77, 3))
	mustExec(t, c.st, `UPDATE services SET image_ref = 'nginx:1' WHERE id = ?`, c.svc)
	if _, err := c.promote(rigWrite, m{"ack_other_image": true}); err == nil {
		t.Error("a write token put a built image on another service")
	}
	out, err := c.promote(adminTok, m{"ack_other_image": true})
	if err != nil {
		t.Fatal(err)
	}
	if c.webImage() != "nginx:1" || !strings.Contains(out.Notice, "its own image again") || c.numbered(out.Deploy).ImageID != testImageID {
		t.Errorf("image %s, %+v", c.webImage(), out)
	}
	mustExec(t, c.st, `INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (?, 'git', 'https://example.com/a/b', 'main', 'x', 'x')`, c.svc)
	if out, err := c.promote(adminTok, m{"ack_other_image": true}); err != nil || !strings.Contains(out.Notice, "next build") {
		t.Errorf("%+v %v", out, err)
	}
}

func TestPromoteRefusals(t *testing.T) {
	c := newCfgRig(t)
	id, live := c.second("nginx:2")
	refused := func(name, part string, a actions.Actor) {
		t.Helper()
		if _, err := c.promote(a, m{"ack_other_image": true}); err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.invoke(adminTok, "services.promote", m{"from": "p/web", "to": "P/WEB"}); err == nil {
		t.Error("a service was promoted to itself")
	}
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, id)
	refused("nothing live", "no live version", adminTok)
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, live, id)
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'redis', '', '', 'x')`, id)
	refused("a database", "is a database", adminTok)
	mustExec(t, c.st, `DELETE FROM databases`)
	c.addBind("/srv/bind/x", "/x", false)
	refused("a bind mount and a token", "", adminTok)
	if _, err := c.promote(adminActor(), m{"ack_other_image": true}); err != nil {
		t.Errorf("a person with a fresh code: %v", err)
	}
	mustExec(t, c.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, c.svc)
	refused("lost variables", "", adminActor())
}

// ---- projects.clone ----

const (
	oldDB   = "old+db/password-0123456789"
	apiKey  = "API-KEY-sentinel-777"
	cloneMe = "p"
)

// cloneRig is project p with web (variables, files, volumes, a job, a redirect, a domain, a login)
// and db (a database with a backup schedule).
func cloneRig(t *testing.T) *cfgRig {
	c := newCfgRig(t)
	c.addVolume("uploads", "/uploads", false)
	c.addBind("/srv/bind/x", "/host", false)
	web := c.svc
	esc := url.QueryEscape(oldDB)
	c.pointAt(c.envVersion(1,
		envDocVar{Name: "MODE", Value: "production"},
		envDocVar{Name: "DATABASE_URL", Value: "postgres://app:" + esc + "@db:5432/app", Secret: true},
		envDocVar{Name: "API_KEY", Value: apiKey, Secret: true}))
	c.mustSetFilesAs(adminActor(), plain("/etc/app/app.conf", plainFile), secret("/etc/app/db.conf", "pw="+oldDB+"\n"), secret("/etc/app/key", apiKey))
	mustExec(t, c.st, `UPDATE services SET public_port = 9000, memory_mb = 128, command_json = '["run"]', maintenance = 1, needs_attention = 'x' WHERE id = ?`, web)
	mustExec(t, c.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at) VALUES (?, 'nightly', '0 3 * * *', 'UTC', '["x"]', 60, 1, 5, 1, 1)`, web)
	mustExec(t, c.st, `INSERT INTO path_redirects(service_id, path, target, created_at) VALUES (?, '/old', '/new', 1)`, web)
	mustExec(t, c.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'ana', 'HASH-sentinel', 1, 1)`, web)
	mustExec(t, c.st, `INSERT INTO git_sources(service_id, kind, repo_url, branch, auto_deploy, created_at, updated_at) VALUES (?, 'git', 'https://example.com/a/b', 'main', 1, 'x', 'x')`, web)
	c.fixture(1, snapWith(nil), true)
	if _, err := c.invoke(adminActor(), "services.create", m{"project": "p", "name": "db", "image_ref": "postgres:17", "strategy": "stop_first",
		"env": []m{{"name": "POSTGRES_PASSWORD", "value": oldDB, "secret": true}, {"name": "POSTGRES_USER", "value": "app"}}}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, schedule_cron, keep, created_at) SELECT id, 'postgres', 'app', 'app', '0 2 * * *', 9, 'x' FROM services WHERE name = 'db'`)
	return c
}

func (c *cfgRig) mustSetFilesAs(a actions.Actor, files ...m) {
	c.t.Helper()
	if _, err := c.setFiles(a, 0, files...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cfgRig) clone(a actions.Actor, in m) (CloneOut, error) {
	c.t.Helper()
	out, err := c.invoke(a, "projects.clone", in)
	if err != nil {
		return CloneOut{}, err
	}
	return out.(CloneOut), nil
}

// inside opens the variables and files of a service of the clone.
func (c *cfgRig) inside(ref string) (vars map[string]envDocVar, files map[string]fileDocItem, id int64) {
	c.t.Helper()
	ctx := context.Background()
	project, name, _ := strings.Cut(ref, "/")
	var env, fs int64
	if err := c.st.R.QueryRow(`SELECT s.id, ifnull(env_version_id, 0), ifnull(file_version_id, 0) FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &env, &fs); err != nil {
		c.t.Fatal(err)
	}
	vars, files = map[string]envDocVar{}, map[string]fileDocItem{}
	if env != 0 {
		_, doc, err := openEnvVersion(ctx, c.st.R, c.box, id, env)
		if err != nil {
			c.t.Fatal(err)
		}
		for _, v := range doc.Vars {
			vars[v.Name] = v
		}
	}
	if fs != 0 {
		_, list, err := openFileVersion(ctx, c.st.R, c.box, id, fs)
		if err != nil {
			c.t.Fatal(err)
		}
		for _, f := range list {
			files[f.Path] = f
		}
	}
	return vars, files, id
}

func TestCloneCopiesTheSettingsAndNothingThatActsOnTheOriginal(t *testing.T) {
	c := cloneRig(t)
	mustExec(t, c.st, `INSERT INTO app_guard(service_id, created_at, updated_at) SELECT s.id, 1, 1 FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = 'web'`, cloneMe)
	// The old data of an upgrade is a spare in state ready until it is kept.
	mustExec(t, c.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since)
		SELECT s.id, 'uploads', '00aa11bb', 'ready', 'upgrade', '/uploads', 'x', 'x' FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = 'web'`, cloneMe)
	out, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Services, []string{"staging/db", "staging/web"}) {
		t.Fatalf("%+v", out)
	}
	raw, _ := json.Marshal(out)
	for _, s := range []string{oldDB, apiKey, "HASH-sentinel"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("the answer holds a secret: %s", raw)
		}
	}
	for _, part := range []string{"public port 9000", "host folder /srv/bind/x at /host", "volume uploads starts empty", "the kept data of volume uploads is not copied", "job nightly is switched off", "logins (1) are not copied", "protection (limits, blocks, rules, bans, browser check) is not copied",
		"automatic deploys of branch main are off", "variable DATABASE_URL has the new password of db", "file /etc/app/db.conf has the new password of db", "POSTGRES_PASSWORD has a new password", "backup schedule (0 2 * * *)"} {
		if !strings.Contains(string(raw), part) {
			t.Errorf("the notes don't say %q: %s", part, raw)
		}
	}

	dbVars, _, _ := c.inside("staging/db")
	pw := dbVars["POSTGRES_PASSWORD"]
	if len(pw.Value) != 32 || !pw.Secret || dbVars["POSTGRES_USER"].Value != "app" {
		t.Fatalf("db variables: %d characters, secret %v", len(pw.Value), pw.Secret)
	}
	vars, files, id := c.inside("staging/web")
	if v := vars["DATABASE_URL"]; v.Value != "postgres://app:"+pw.Value+"@db:5432/app" || !v.Secret {
		t.Error("DATABASE_URL does not have the new password")
	}
	if vars["API_KEY"].Value != apiKey || !vars["API_KEY"].Secret || vars["MODE"].Value != "production" {
		t.Error("the variables were not copied")
	}
	if files["/etc/app/db.conf"].Content != "pw="+pw.Value+"\n" || files["/etc/app/key"].Content != apiKey || files["/etc/app/app.conf"].Content != plainFile {
		t.Error("the files were not copied")
	}
	row := func(q string) (s string) {
		t.Helper()
		if err := c.st.R.QueryRow(q, id).Scan(&s); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return s
	}
	if got := row(`SELECT json_array(image_ref, public_port, active_deploy_id, needs_attention, memory_mb, command_json, maintenance) FROM services WHERE id = ?`); got != `["`+placeholderImage+`",null,null,null,128,"[\"run\"]",0]` {
		t.Errorf("service: %s", got)
	}
	if got := row(`SELECT json_group_array(json_array(kind, name, target)) FROM service_volumes WHERE service_id = ?`); got != `[["volume","uploads","/uploads"]]` {
		t.Errorf("volumes: %s", got)
	}
	if got := row(`SELECT json_array(name, enabled, next_at) FROM cron_jobs WHERE service_id = ?`); got != `["nightly",0,null]` {
		t.Errorf("job: %s", got)
	}
	if got := row(`SELECT json_array(branch, auto_deploy, status_credential_id) FROM git_sources WHERE service_id = ?`); got != `["main",0,null]` {
		t.Errorf("git: %s", got)
	}
	for _, table := range []string{"site_logins", "domains", "webhooks", "deploys", "auto_update_policies"} {
		if got := row(`SELECT COUNT(*) FROM ` + table + ` WHERE service_id = ?`); got != "0" {
			t.Errorf("%s rows in the clone: %s", table, got)
		}
	}
	// The original is as it was.
	if vars, _, _ := c.inside("p/db"); vars["POSTGRES_PASSWORD"].Value != oldDB {
		t.Error("the original's password changed")
	}
}

func TestCloneWithoutSecretsListsThem(t *testing.T) {
	c := cloneRig(t)
	out, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": "names"})
	if err != nil {
		t.Fatal(err)
	}
	vars, files, _ := c.inside("staging/web")
	if len(vars) != 1 || len(files) != 1 || vars["MODE"].Value == "" || files["/etc/app/app.conf"].Content == "" {
		t.Errorf("%d variables and %d files were copied", len(vars), len(files))
	}
	dbVars, _, _ := c.inside("staging/db")
	if len(dbVars["POSTGRES_PASSWORD"].Value) != 32 {
		t.Error("the new database has no password")
	}
	raw, _ := json.Marshal(out.Notes)
	for _, part := range []string{"secret variable API_KEY is left out", "variable DATABASE_URL is left out", "secret file /etc/app/key is left out", "file /etc/app/db.conf is left out"} {
		if !strings.Contains(string(raw), part) {
			t.Errorf("the notes don't say %q", part)
		}
	}
}

func TestCloneRefusals(t *testing.T) {
	c := cloneRig(t)
	in := m{"from": cloneMe, "to": "staging", "secrets": "copy"}
	var de *actions.DeniedError
	if _, err := c.clone(adminTok, in); !errors.As(err, &de) {
		t.Errorf("an API token cloned a project: %v", err)
	}
	for name, bad := range map[string]m{
		"no such project": {"from": "none", "to": "x", "secrets": "copy"},
		"the same name":   {"from": cloneMe, "to": "P", "secrets": "copy"},
		"no choice":       {"from": cloneMe, "to": "x"},
	} {
		if _, err := c.clone(adminActor(), bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// It fails half way: nothing is left.
	mustExec(t, c.st, `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, 9, x'00', '[]', 'user', '1', 'x')`, c.svc)
	mustExec(t, c.st, `UPDATE services SET env_version_id = (SELECT id FROM service_env_versions WHERE service_id = services.id AND version = 9) WHERE id = ?`, c.svc)
	if _, err := c.clone(adminActor(), in); err == nil {
		t.Fatal("unreadable variables were cloned")
	}
	mustExec(t, c.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, c.svc)
	if _, err := c.clone(adminActor(), in); err == nil || !strings.Contains(err.Error(), "p/web were lost") {
		t.Errorf("lost variables: %v", err)
	}
	var n int
	c.st.R.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&n)
	if n != 1 {
		t.Errorf("%d projects after refusals", n)
	}
	mustExec(t, c.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'two', 'x')`)
	c.st.R.QueryRow(`SELECT COUNT(*) FROM services`).Scan(&n)
	for i := 0; n < policy.MaxServices-1; i, n = i+1, n+1 { // room for one, and project two has two
		mustExec(t, c.st, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (CASE WHEN ?1 < 2 THEN 90 ELSE (SELECT project_id FROM services WHERE id = ?2) END, 'f' || ?1, 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i, c.svc)
	}
	if _, err := c.clone(adminActor(), m{"from": "two", "to": "three", "secrets": "copy"}); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("over the limit: %v", err)
	}
}

// The old password must not go along in a setting that is copied as it is, whichever choice was made.
func TestCloneLeavesOutSettingsThatHoldADatabasePassword(t *testing.T) {
	for _, secrets := range []string{"copy", "names"} {
		c := cloneRig(t)
		arg, _ := json.Marshal([]string{"app", "--db", "postgres://app:" + url.QueryEscape(oldDB) + "@db/app"})
		mustExec(t, c.st, `UPDATE services SET command_json = ?1, before_deploy_json = ?1, after_deploy_json = ?1, health_kind = 'http', health_path = ?2 WHERE id = ?3`, string(arg), "/up?key="+url.QueryEscape(oldDB), c.svc)
		mustExec(t, c.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at) VALUES (?, 'dump', '0 3 * * *', 'UTC', ?, 60, 1, 5, 1, 1)`, c.svc, string(arg))
		mustExec(t, c.st, `INSERT INTO path_redirects(service_id, path, target, created_at) VALUES (?, '/db', ?, 1)`, c.svc, "/x?p="+url.QueryEscape(oldDB))
		out, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": secrets})
		if err != nil {
			t.Fatal(err)
		}
		_, _, id := c.inside("staging/web")
		var got string
		if err := c.st.R.QueryRow(`SELECT json_array(command_json, before_deploy_json, after_deploy_json, health_path,
			(SELECT group_concat(name) FROM cron_jobs WHERE service_id = s.id), (SELECT group_concat(path) FROM path_redirects WHERE service_id = s.id)) FROM services s WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != `[null,null,null,"/","nightly","/old"]` {
			t.Errorf("%s: %s", secrets, got)
		}
		var notes []string
		for _, n := range out.Notes {
			notes = append(notes, n.Text)
		}
		all := strings.Join(notes, "\n")
		for _, part := range []string{"the command is left out", "the command before a deploy is left out", "the command after a deploy is left out", "the health check path (now /) is left out", "job dump is left out", "the redirect of /db is left out", "job nightly is switched off"} {
			if !strings.Contains(all, part) {
				t.Errorf("%s: the notes don't say %q", secrets, part)
			}
		}
		if strings.Contains(all, "job dump is switched off") {
			t.Error("a job that is not there is listed as switched off")
		}
	}
}

// Two databases with one password: the clone's have one too, so every value that holds it is right.
func TestCloneOfDatabasesThatShareAPassword(t *testing.T) {
	c := cloneRig(t)
	if _, err := c.invoke(adminActor(), "services.create", m{"project": "p", "name": "cache", "image_ref": "redis:7", "strategy": "stop_first",
		"env": []m{{"name": "REDIS_PASSWORD", "value": oldDB, "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) SELECT id, 'redis', '', '', 'x' FROM services WHERE name = 'cache'`)
	out, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": "copy"})
	if err != nil {
		t.Fatal(err)
	}
	db, _, _ := c.inside("staging/db")
	cache, _, _ := c.inside("staging/cache")
	web, _, _ := c.inside("staging/web")
	pw := db["POSTGRES_PASSWORD"].Value
	if pw == oldDB || cache["REDIS_PASSWORD"].Value != pw || !strings.Contains(web["DATABASE_URL"].Value, pw) {
		t.Error("the passwords do not match")
	}
	if raw, _ := json.Marshal(out.Notes); !strings.Contains(string(raw), "DATABASE_URL has the new password of cache and db") {
		t.Errorf("%s", raw)
	}
}

func TestSwapPasswords(t *testing.T) {
	swaps := []swap{{"longer-password-1", "NEW1", []string{"db"}}, {"longer-password", "NEW2", []string{"cache"}}, {"app", "NEW3", []string{"small"}}}
	for in, want := range map[string]struct {
		out, held string
		ok        bool
	}{
		"x longer-password-1 y longer-password": {"x NEW1 y NEW2", "db cache", true},
		"nothing here":                          {"nothing here", "", true},
		"100% of \\ and \\u12":                  {"100% of \\ and \\u12", "", true},
		"redis://:app@small":                    {"", "small", false}, // too short to replace: it may be part of another word
	} {
		out, held, ok := swapPasswords(in, swaps)
		if ok != want.ok || strings.Join(held, " ") != want.held || (ok && out != want.out) {
			t.Errorf("%q: %q %v %v", in, out, held, ok)
		}
	}
	// Written another way it is not replaced, so the value is left out.
	typed := `p w"+&/é\9-long`
	one := []swap{{typed, "NEW", []string{"db"}}}
	js, _ := json.Marshal(typed)
	for name, in := range map[string]string{
		"JSON":                        `{"url":` + string(js) + `}`,
		"lower-case percent encoding": strings.ToLower(url.QueryEscape(typed)),
		"encodeURIComponent":          strings.ReplaceAll(url.QueryEscape(typed), "+", "%20"),
		"base64":                      base64.StdEncoding.EncodeToString([]byte(typed)),
		"base64 after 1":              base64.StdEncoding.EncodeToString([]byte("a" + typed + "b")),
		"base64 after 2":              "Basic " + base64.StdEncoding.EncodeToString([]byte("a:"+typed)),
		"base64 for URLs":             base64.RawURLEncoding.EncodeToString([]byte("user:" + typed + ":x")),
	} {
		if out, held, ok := swapPasswords(in, one); strings.Join(held, "") != "db" || (ok && len(holders(out, one)) > 0) || (ok && !strings.Contains(out, "NEW")) {
			t.Errorf("%s: %q %v %v", name, out, held, ok)
		}
	}
}

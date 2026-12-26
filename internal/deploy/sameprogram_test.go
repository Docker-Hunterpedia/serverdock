package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0039, "The same program": who may run an image built here on another environment.

// hookedQueue runs before between an action's checks and its enqueue transaction.
type hookedQueue struct {
	DeployQueue
	before func()
}

func (q *hookedQueue) EnqueueDeploy(ctx context.Context, n jobs.NewDeploy) (jobs.Enqueued, error) {
	if q.before != nil {
		q.before()
	}
	return q.DeployQueue.EnqueueDeploy(ctx, n)
}

// progRig is production p, staging p-staging and dev p-dev, each with a service web built from
// the same repository; lab is another project with a web of the same repository.
type progRig struct {
	*cfgRig
	q   *hookedQueue
	reg *actions.Registry
	web map[string]int64 // project -> its web
	bld map[string]int   // project -> the number of its newest build
}

const (
	savedAt = "2026-01-01T10:00:00.000Z"
	builtAt = "2026-01-01T11:00:00.000Z"
	later   = "2026-01-01T12:00:00.000Z"
)

func newProgRig(t *testing.T) *progRig {
	t.Helper()
	c := newCfgRig(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(c.st, log)
	if err != nil {
		t.Fatal(err)
	}
	r := &progRig{cfgRig: c, q: &hookedQueue{DeployQueue: c.sched}, reg: actions.New(al, log), web: map[string]int64{"p": c.svc}, bld: map[string]int{}}
	RegisterServiceActions(r.reg, ServiceDeps{DB: c.st, Routes: c.routes, Jobs: r.q, Box: c.box, Log: log})
	for i, name := range []string{"p-staging", "p-dev", "lab"} {
		env, of := any([]string{"staging", "dev", "production"}[i]), any("p")
		if name == "lab" {
			of = nil
		}
		mustExec(t, c.st, `INSERT INTO projects(id, name, environment, environment_of, created_at) VALUES (?, ?, ?, ?, 'x')`, 50+i, name, env, of)
		r.web[name] = addServiceTo(t, c.st, int64(50+i), "web")
	}
	for _, id := range r.web {
		r.source(id, "https://example.com/acme/app.git", "Dockerfile", "", savedAt)
	}
	return r
}

func (r *progRig) source(service int64, repo, dockerfile, dir, saved string) {
	mustExec(r.t, r.st, `INSERT OR REPLACE INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (?, 'git', ?, 'main', ?, ?, 'x', ?)`,
		service, repo, dockerfile, dir, saved)
}

// build records a succeeded build of the service of project, from the source it has now, and
// returns its image tag.
func (r *progRig) build(project string) string {
	r.bld[project]++
	id, n := r.web[project], r.bld[project]
	tag := build.ImageTag(id, n)
	mustExec(r.t, r.st, `INSERT INTO builds(service_id, number, status, trigger, ref, image_tag, image_id, actor_kind, actor_id, created_at, started_at, source_repo, source_dockerfile, source_dir)
		SELECT ?1, ?2, 'succeeded', 'user', 'main', ?3, ?4, 'user', '1', ?5, ?5, repo_url, dockerfile, context_dir FROM git_sources WHERE service_id = ?1`,
		id, n, tag, testImageID, builtAt)
	return tag
}

// run makes a live deploy of image on the project's web, as if it had been deployed.
func (r *progRig) run(project, image string, mods ...snapMod) int {
	r.t.Helper()
	var number int
	if err := r.st.R.QueryRow(`SELECT ifnull(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?`, r.web[project]).Scan(&number); err != nil {
		r.t.Fatal(err)
	}
	was := r.svc
	r.svc = r.web[project]
	defer func() { r.svc = was }()
	r.fixture(number, snapWith(func(s *Snapshot) {
		s.ImageRef = image
		for _, f := range mods {
			f(s)
		}
	}), true)
	return number
}

// took gives the deploy an action queued on project what the runner gives it when it goes live.
func (r *progRig) took(project string, number int) {
	r.t.Helper()
	mustExec(r.t, r.st, `UPDATE deploys SET status = 'succeeded', committed_at = 'x', image_id = ? WHERE service_id = ? AND number = ?`, testImageID, r.web[project], number)
	mustExec(r.t, r.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ?1 AND number = ?2) WHERE id = ?1`, r.web[project], number)
}

func (r *progRig) do(a actions.Actor, name string, in m) (DeployOut, error) {
	r.t.Helper()
	if _, said := in["deploy"]; name == "services.promote" && !said {
		if n := r.liveNumber(in["from"].(string)); n != 0 {
			in["deploy"] = n
		}
	}
	raw, _ := json.Marshal(in)
	res, err := r.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	switch out := res.Out.(type) {
	case DeployOut:
		return out, err
	case PromoteOut:
		return DeployOut{Deploy: out.Deploy, Job: out.Job}, err
	}
	return DeployOut{}, err
}

func (r *progRig) promoteWeb(a actions.Actor, from, to string) (DeployOut, error) {
	r.t.Helper()
	return r.do(a, "services.promote", m{"from": from + "/web", "to": to + "/web"})
}

func (r *progRig) back(a actions.Actor, project string, to int) (DeployOut, error) {
	r.t.Helper()
	return r.do(a, "services.rollback", m{"service": project + "/web", "to": to})
}

func notAdmins() map[string]actions.Actor {
	return map[string]actions.Actor{
		"a member":      actions.UserActor("1", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour)),
		"a write token": rigWrite,
	}
}

func needsAdmin(t *testing.T, what string, err error) {
	t.Helper()
	var de *actions.DeniedError
	if !errors.As(err, &de) || !strings.Contains(de.Reason, "needs an administrator") {
		t.Errorf("%s: %v", what, err)
	}
}

func TestTheSameProgramMayBePromotedAndRolledBack(t *testing.T) {
	for who, a := range notAdmins() {
		t.Run(who, func(t *testing.T) {
			r := newProgRig(t)
			must := func(what string) func(DeployOut, error) DeployOut {
				return func(out DeployOut, err error) DeployOut {
					t.Helper()
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					return out
				}
			}
			r.run("p", "nginx:1")
			// dev to staging to production; dev built it.
			v1 := r.build("p-dev")
			r.run("p-dev", v1)
			out := must("dev to staging")(r.promoteWeb(a, "p-dev", "p-staging"))
			r.took("p-staging", out.Deploy)
			mustExec(t, r.st, `INSERT INTO auto_update_policies(service_id, enabled, level, window_start, window_end, window_tz, notify, approved_repo, set_by_kind, set_by_id, set_at)
				VALUES (?, 1, 'patch', 180, 300, 'UTC', 'loud', 'docker.io/library/nginx', 'user', '1', 1)`, r.web["p"])
			first := must("staging to production")(r.promoteWeb(a, "p-staging", "p"))
			r.took("p", first.Deploy)
			var on int
			r.st.R.QueryRow(`SELECT enabled FROM auto_update_policies WHERE service_id = ?`, r.web["p"]).Scan(&on)
			if on != 1 {
				t.Error("the automatic updates were turned off for the same program")
			}
			// A redeploy on staging is another deploy of the same build.
			r.run("p-staging", v1)
			r.run("p-staging", v1)
			must("after a redeploy")(r.promoteWeb(a, "p-staging", "p"))
			// v2, then back to v1.
			r.run("p-staging", r.build("p-staging"))
			second := must("v2")(r.promoteWeb(a, "p-staging", "p"))
			r.took("p", second.Deploy)
			must("back to v1")(r.back(a, "p", first.Deploy))
			// Production's own build, on itself and on staging.
			own := r.run("p", r.build("p"))
			must("production's build to staging")(r.promoteWeb(a, "p", "p-staging"))
			r.run("p", r.build("p"))
			must("back to production's own build")(r.back(a, "p", own))
		})
	}
}

// Each of these makes the image another program; arising before the request or between its checks
// and its transaction.
func TestAnotherProgramNeedsAnAdministrator(t *testing.T) {
	changes := map[string]func(r *progRig){
		"built before the source was recorded": func(r *progRig) {
			mustExec(r.t, r.st, `UPDATE builds SET source_repo = NULL, source_dockerfile = NULL, source_dir = NULL`)
		},
		"another repository": func(r *progRig) { r.source(r.web["p"], "https://example.com/other/app.git", "Dockerfile", "", savedAt) },
		"another Dockerfile": func(r *progRig) {
			r.source(r.web["p"], "https://example.com/acme/app.git", "Dockerfile.prod", "", savedAt)
		},
		"another folder": func(r *progRig) {
			r.source(r.web["p"], "https://example.com/acme/app.git", "Dockerfile", "api", savedAt)
		},
		"another method": func(r *progRig) {
			mustExec(r.t, r.st, `UPDATE git_sources SET method = 'railpack' WHERE service_id = ?`, r.web["p"])
		},
		"a source that is gone": func(r *progRig) {
			mustExec(r.t, r.st, `DELETE FROM git_sources WHERE service_id = ?`, r.web["p"])
		},
		"a service of another name": func(r *progRig) {
			mustExec(r.t, r.st, `UPDATE services SET name = 'api' WHERE id = ?`, r.web["p-staging"])
		},
		"a build of another image": func(r *progRig) {
			mustExec(r.t, r.st, `UPDATE builds SET image_id = ?`, "sha256:"+strings.Repeat("e", 64))
		},
		"a failed build": func(r *progRig) { mustExec(r.t, r.st, `UPDATE builds SET status = 'failed'`) },
		"a pruned build": func(r *progRig) { mustExec(r.t, r.st, `DELETE FROM builds`) },
		"a detached staging": func(r *progRig) {
			mustExec(r.t, r.st, `UPDATE projects SET environment = 'production', environment_of = NULL WHERE name = 'p-staging'`)
		},
	}
	// good is staging's build live on production as deploy v1, with another version live since.
	good := func(t *testing.T) (r *progRig, v1 int) {
		t.Helper()
		r = newProgRig(t)
		r.run("p", "nginx:1")
		r.run("p-staging", r.build("p-staging"))
		out, err := r.promoteWeb(adminTok, "p-staging", "p") // the same program: no acknowledgement
		if err != nil {
			t.Fatal(err)
		}
		r.took("p", out.Deploy)
		r.run("p", "nginx:1")
		return r, out.Deploy
	}
	for name, change := range changes {
		for who, a := range notAdmins() {
			for _, when := range []string{"before", "between"} {
				for _, request := range []string{"promote", "rollback"} {
					t.Run(name+", "+who+", "+when+" "+request, func(t *testing.T) {
						r, v1 := good(t)
						from := "p-staging/web"
						if when == "between" {
							r.q.before = func() { change(r) }
						} else {
							change(r)
							if name == "a service of another name" {
								from = "p-staging/api"
							}
						}
						var err error
						if request == "promote" {
							_, err = r.do(a, "services.promote", m{"from": from, "to": "p/web"})
						} else {
							_, err = r.back(a, "p", v1)
						}
						needsAdmin(t, "refusal", err)
						// The reason does not claim another repository: it is the same app, and may be built again.
						want := "cannot show"
						if name == "built before the source was recorded" {
							want = "before ServerDock recorded the source"
						}
						if err != nil && (!strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "another image repository") || request == "promote" && !strings.Contains(err.Error(), "build it again")) {
							t.Errorf("the reason: %v", err)
						}
					})
				}
			}
		}
	}
}

func TestAnImagePromotedInFromAnotherProjectIsAnotherProgram(t *testing.T) {
	r := newProgRig(t)
	r.run("p", "nginx:1")
	r.run("lab", r.build("lab"))
	in := m{"from": "lab/web", "to": "p-staging/web", "ack_other_image": true}
	out, err := r.do(adminTok, "services.promote", in)
	if err != nil {
		t.Fatal(err)
	}
	r.took("p-staging", out.Deploy)
	for who, a := range notAdmins() {
		_, err := r.promoteWeb(a, "p-staging", "p")
		needsAdmin(t, who, err)
	}
	var ue *actions.UserError
	if _, err := r.promoteWeb(adminTok, "p-staging", "p"); !errors.As(err, &ue) || ue.Code != CodeOtherImage {
		t.Errorf("an admin still has to say so: %v", err)
	}
}

// The domain's route follows the container port of the live version, as a public port does.
func TestRollbackToAnotherPortBehindADomain(t *testing.T) {
	r := newProgRig(t)
	old := r.run("p", "nginx:1", func(s *Snapshot) { s.ContainerPort = 9999 })
	r.run("p", "nginx:1")
	mustExec(t, r.st, `UPDATE services SET image_ref = 'nginx:1', container_port = 8080 WHERE id = ?`, r.web["p"])
	domain := func() {
		mustExec(t, r.st, `INSERT OR IGNORE INTO domains(name, kind, service_id, created_at) VALUES ('a.example.com', 'app', ?, 'x')`, r.web["p"])
	}
	r.q.before = domain // it appears between the check and the transaction
	for who, a := range notAdmins() {
		_, err := r.back(a, "p", old)
		needsAdmin(t, who, err)
	}
	r.q.before = nil
	for who, a := range notAdmins() {
		_, err := r.back(a, "p", old)
		needsAdmin(t, who+", domain there before", err)
	}
	if _, err := r.back(adminTok, "p", old); err != nil {
		t.Errorf("an administrator: %v", err)
	}
}

// A bind mount shows the program the host's files: an image of another service asks who it is, also
// when it is the same program. (A member with fresh two-factor is refused by bindPerson, which plan
// 0039 step C1 narrows to administrators.)
func TestRollbackPastABindMountToAnImageAnotherServiceBuilt(t *testing.T) {
	r := newProgRig(t)
	r.run("p", "nginx:1")
	r.run("p-staging", r.build("p-staging"))
	out, err := r.promoteWeb(adminTok, "p-staging", "p")
	if err != nil {
		t.Fatal(err)
	}
	r.took("p", out.Deploy)
	own := r.build("p")
	r.run("p", own)
	mustExec(t, r.st, `UPDATE services SET image_ref = ? WHERE id = ?`, own, r.web["p"])
	r.addBind("/srv/bind/x", "/x", false)
	stale := actions.UserActor("1", actions.RoleMember, actions.ScopeWrite, time.Now().Add(-time.Minute))
	fresh := actions.UserActor("1", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))
	for who, c := range map[string]struct {
		a   actions.Actor
		why string
	}{
		"a member":                   {stale, MemberBindMessage},
		"a member with a fresh code": {fresh, MemberBindMessage},
		"a write token":              {rigWrite, BindGateMessage},
		"an admin's token":           {adminTok, BindGateMessage},
	} {
		var de *actions.DeniedError
		if _, err := r.back(c.a, "p", out.Deploy); !errors.As(err, &de) || !strings.Contains(de.Reason, c.why) {
			t.Errorf("%s: %v", who, err)
		}
	}
	if _, err := r.back(adminActor(), "p", out.Deploy); err != nil {
		t.Errorf("a person with a fresh code: %v", err)
	}
}

// The bind rule is asked again in the transaction: here the target is of the service's image
// repository at the request, and of another one by the time it is queued.
func TestRollbackAsksTheBindRuleAgainInItsTransaction(t *testing.T) {
	r := newProgRig(t)
	first := r.run("p", "nginx:1")
	r.run("p", "nginx:2")
	r.addBind("/srv/bind/x", "/x", false)
	mustExec(t, r.st, `UPDATE services SET image_ref = 'nginx:2' WHERE id = ?`, r.web["p"])
	r.q.before = func() { mustExec(t, r.st, `UPDATE services SET image_ref = 'redis:7' WHERE id = ?`, r.web["p"]) }
	var de *actions.DeniedError
	if _, err := r.back(adminTok, "p", first); !errors.As(err, &de) || !strings.Contains(de.Reason, BindGateMessage) {
		t.Errorf("%v", err)
	}
}

// A build of a repository an administrator has since retired is not the service's program any
// more, also on the service that built it: it would run with the variables of today.
func TestABuildOfARetiredSourceNeedsAnAdministrator(t *testing.T) {
	for who, a := range notAdmins() {
		t.Run(who, func(t *testing.T) {
			r := newProgRig(t)
			b1 := r.build("p")
			old := r.run("p", b1)
			r.run("p-staging", b1)
			// Production gets another repository, and builds from it.
			r.source(r.web["p"], "https://example.com/acme/new.git", "Dockerfile", "", "2026-01-01T12:00:00.000Z")
			b2 := r.build("p")
			mustExec(t, r.st, `UPDATE builds SET started_at = '2026-01-01T13:00:00.000Z' WHERE image_tag = ?`, b2)
			r.run("p", b2)
			mustExec(t, r.st, `UPDATE services SET image_ref = ? WHERE id = ?`, b2, r.web["p"])
			_, err := r.promoteWeb(a, "p-staging", "p")
			needsAdmin(t, "promoting it back", err)
			_, err = r.back(a, "p", old)
			needsAdmin(t, "rolling back to it", err)
			if err != nil && !strings.Contains(err.Error(), "no longer the service's source") {
				t.Errorf("the reason: %v", err)
			}
			var ue *actions.UserError
			if _, err := r.promoteWeb(adminTok, "p-staging", "p"); !errors.As(err, &ue) || ue.Code != CodeOtherImage {
				t.Errorf("an administrator still has to say so: %v", err)
			}
			if _, err := r.back(adminTok, "p", old); err != nil {
				t.Errorf("an administrator rolling back: %v", err)
			}
		})
	}
}

// Only the repository, the Dockerfile and the folder count: saving the source again, another
// branch say, changes none of them.
func TestASaveOfTheSourceDoesNotMakeAnotherProgram(t *testing.T) {
	for who, a := range notAdmins() {
		t.Run(who, func(t *testing.T) {
			r := newProgRig(t)
			r.run("p", "nginx:1")
			r.run("p-staging", r.build("p-staging"))
			save := func() {
				for _, p := range []string{"p", "p-staging"} {
					mustExec(t, r.st, `UPDATE git_sources SET branch = 'release', auto_deploy = 0, updated_at = ? WHERE service_id = ?`, later, r.web[p])
				}
			}
			save()
			out, err := r.promoteWeb(a, "p-staging", "p")
			if err != nil {
				t.Fatalf("promote after a save: %v", err)
			}
			r.took("p", out.Deploy)
			own := r.run("p", r.build("p"))
			r.run("p", r.build("p"))
			save()
			if _, err := r.back(a, "p", out.Deploy); err != nil {
				t.Errorf("rollback to the promoted build after a save: %v", err)
			}
			if _, err := r.back(a, "p", own); err != nil {
				t.Errorf("rollback to its own build after a save: %v", err)
			}
		})
	}
}

// The repository decides, so changing it back gives the old builds their standing again.
func TestARepositoryChangedBackIsTheSameProgramAgain(t *testing.T) {
	for who, a := range notAdmins() {
		t.Run(who, func(t *testing.T) {
			r := newProgRig(t)
			r.run("p", "nginx:1")
			r.run("p-staging", r.build("p-staging"))
			old := r.run("p", r.build("p"))
			r.run("p", r.build("p"))
			r.source(r.web["p"], "https://example.com/acme/new.git", "Dockerfile", "", later)
			_, err := r.promoteWeb(a, "p-staging", "p")
			needsAdmin(t, "promote", err)
			_, err = r.back(a, "p", old)
			needsAdmin(t, "rollback", err)
			r.source(r.web["p"], "https://example.com/acme/app.git", "Dockerfile", "", later)
			if _, err := r.back(a, "p", old); err != nil {
				t.Errorf("rollback after changing back: %v", err)
			}
			if _, err := r.promoteWeb(a, "p-staging", "p"); err != nil {
				t.Errorf("promote after changing back: %v", err)
			}
		})
	}
}

// A service's own earlier build stays within reach for an emergency: after another Dockerfile or
// folder, and when nothing records what it was built from.
func TestRollbackToTheServicesOwnBuild(t *testing.T) {
	for name, change := range map[string]func(r *progRig){
		"another Dockerfile": func(r *progRig) {
			r.source(r.web["p"], "https://example.com/acme/app.git", "Dockerfile.new", "", later)
		},
		"another folder": func(r *progRig) { r.source(r.web["p"], "https://example.com/acme/app.git", "Dockerfile", "api", later) },
		"no recorded source": func(r *progRig) {
			mustExec(r.t, r.st, `UPDATE builds SET source_repo = NULL, source_dockerfile = NULL, source_dir = NULL`)
		},
		"a pruned build": func(r *progRig) { mustExec(r.t, r.st, `DELETE FROM builds`) },
	} {
		for who, a := range notAdmins() {
			t.Run(name+", "+who, func(t *testing.T) {
				r := newProgRig(t)
				old := r.run("p", r.build("p"))
				now := r.build("p")
				r.run("p", now)
				mustExec(t, r.st, `UPDATE services SET image_ref = ? WHERE id = ?`, now, r.web["p"])
				change(r)
				if _, err := r.back(a, "p", old); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// Once the service runs a pulled image, its own old builds are another program: with another
// Dockerfile saved since, nothing says that the old one may still run.
func TestAnOwnBuildIsNoWayBackFromAPulledImage(t *testing.T) {
	for who, a := range notAdmins() {
		r := newProgRig(t)
		old := r.run("p", r.build("p"))
		r.run("p", "nginx:1")
		mustExec(t, r.st, `UPDATE services SET image_ref = 'nginx:1' WHERE id = ?`, r.web["p"])
		r.source(r.web["p"], "https://example.com/acme/app.git", "Dockerfile.new", "", later)
		_, err := r.back(a, "p", old)
		needsAdmin(t, who, err)
		if _, err := r.back(adminTok, "p", old); err != nil {
			t.Errorf("an administrator: %v", err)
		}
	}
}

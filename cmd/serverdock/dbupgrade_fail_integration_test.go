//go:build integration

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Plan 0042 D when something goes wrong, through the built binary and the real Docker:
// kill -9 at every step, a failure on purpose in every step, cancel, stop and delete during a
// load, and what an upgrade must refuse. After each one exactly one database runs, on a
// complete volume, with the data it says it has.

// use makes t the test that a failure of the rig ends.
func (g *upRig) use(t *testing.T) { g.t, g.admin.t = t, t }

// ---- pauses ----

func (g *upRig) hookFile(kind, point string) string {
	return filepath.Join(g.hooks, kind+"-"+hookName(point))
}

func (g *upRig) arm(points ...string) {
	g.t.Helper()
	for _, p := range points {
		_ = os.Remove(g.hookFile("paused", p))
		_ = os.Remove(g.hookFile("release", p))
		if err := os.WriteFile(g.hookFile("arm", p), []byte("1"), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *upRig) paused(point string) {
	g.t.Helper()
	g.wait("the pause at "+point, 4*time.Minute, func() bool {
		if _, err := os.Stat(g.hookFile("paused", point)); err == nil {
			return true
		}
		g.ended("the pause at " + point)
		return false
	})
}

// ended fails the test at once, with the last deploy's own reason (a pull that failed, for
// one), when no job is left that could still bring what is waited for.
func (g *upRig) ended(what string) {
	g.t.Helper()
	var n int
	g.scan(`SELECT COUNT(*) FROM jobs WHERE state IN ('queued', 'running') AND kind NOT IN ('housekeeping', 'missed_pushes')`, &n)
	if n != 0 {
		return
	}
	var last string
	g.scan(`SELECT ifnull((SELECT status || ' ' || ifnull(reason_code, '') || ' ' || ifnull(reason, '') FROM deploys ORDER BY id DESC LIMIT 1), 'no deploy')`, &last)
	g.t.Fatalf("waiting for %s: every job has ended; the last deploy: %s\n%s", what, last, g.proc.Logs())
}

func (g *upRig) release(point string) {
	g.t.Helper()
	if err := os.WriteFile(g.hookFile("release", point), []byte("1"), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *upRig) kill() {
	g.t.Helper()
	if err := g.proc.Cmd.Process.Kill(); err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.proc.Wait(30 * time.Second); err != nil {
		g.t.Fatal(err)
	}
}

// holdAt queues action and returns when the job stands at point.
func (d *upDB) holdAt(action, point string) {
	d.g.t.Helper()
	d.g.arm(point)
	d.queue(action)
	d.g.paused(point)
}

// holdDuringLoad queues an upgrade and returns when the load is downloading the dump.
func (d *upDB) holdDuringLoad() {
	d.g.t.Helper()
	d.holdAt("upgrade", "convert_backup:after")
	held := d.g.s3.arm("GET", false)
	d.g.release("convert_backup:after")
	d.g.wait("the load to fetch the dump", 3*time.Minute, func() bool {
		select {
		case <-held:
			return true
		default:
			d.g.ended("the load to fetch the dump")
			return false
		}
	})
}

// ---- what must be true afterwards ----

// upState is a database as it was: what runs, where, and what it holds.
type upState struct {
	u                upTraps
	volume, content  string
	version, running string
}

func (d *upDB) snapshot(u upTraps, version string) upState {
	d.g.t.Helper()
	d.ready()
	return upState{u: u, version: version, volume: d.volume(), content: d.run(u.content), running: d.container()}
}

// ready waits until the one running container takes the stored password.
func (d *upDB) ready() {
	d.g.t.Helper()
	d.g.wait("the database "+d.ref+" to answer", 4*time.Minute, func() bool {
		return len(d.server()) == 1 && d.login(d.password()) == nil
	})
}

// is asserts that exactly one server of d runs, on the volume and with the data of s, that no
// helper is left and that no record says something still goes on.
func (d *upDB) is(s upState) {
	d.g.t.Helper()
	d.g.settled()
	d.g.wait("one server and no helper of "+d.ref, 4*time.Minute, func() bool { return len(d.server()) == 1 && len(d.helpers()) == 0 })
	d.ready()
	if got := d.volume(); got != s.volume {
		d.g.t.Fatalf("%s runs on %s, not on %s\n%s", d.ref, got, s.volume, d.g.proc.Logs())
	}
	s.u.checkVersion(d.g.t, d, s.version)
	if got := d.run(s.u.content); got != s.content {
		d.g.t.Fatalf("%s: the data differs:\n--- expected\n%.3000s\n--- now\n%.3000s", d.ref, s.content, got)
	}
	d.g.wait("the records of "+d.ref+" to settle", time.Minute, func() bool {
		var n int
		d.g.scan(`SELECT (SELECT COUNT(*) FROM backups WHERE state = 'running') + (SELECT COUNT(*) FROM spare_volumes WHERE state = 'filling')`, &n)
		return n == 0
	})
}

// secondTry upgrades and undoes: after whatever happened before, both work.
func (d *upDB) secondTry(s upState) {
	d.g.t.Helper()
	d.mustUpgrade("upgrade")
	d.ready()
	s.u.checkVersion(d.g.t, d, s.u.to)
	if got := d.run(s.u.content); got != s.content {
		d.g.t.Fatalf("%s: the second try lost data:\n%.3000s", d.ref, got)
	}
	d.mustUpgrade("upgrade_undo")
	d.is(s)
}

// failed asserts that the last deploy failed for a reason that says want.
func (d *upDB) failed(want string) {
	d.g.t.Helper()
	d.g.settled()
	st := d.lastDeploy()
	if !strings.HasPrefix(st, "failed") || !strings.Contains(st, want) {
		d.g.t.Fatalf("%s: not a failure that says %q: %s\n%s", d.ref, want, st, d.g.proc.Logs())
	}
	d.g.t.Logf("%s: %s", d.ref, st)
}

func (d *upDB) newVolume() string {
	d.g.t.Helper()
	var part string
	d.g.scan(`SELECT part FROM spare_volumes WHERE service_id = ? AND state = 'filling'`, &part, d.id)
	name, err := deploy.DockerVolumeName(d.g.instance, d.id, "data", part)
	if err != nil {
		d.g.t.Fatal(err)
	}
	return name
}

// smallDisk mounts a filesystem of the given size over the new volume, and returns its end.
func (d *upDB) smallDisk(size string) func() {
	d.g.t.Helper()
	dir := strings.TrimSpace(dockerIn(d.g.t, "", "volume", "inspect", "-f", "{{.Mountpoint}}", d.newVolume()))
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size="+size, "tmpfs", dir).CombinedOutput(); err != nil {
		d.g.t.Fatalf("mount: %v %s (the test needs root)", err, out)
	}
	end := func() { _ = exec.Command("umount", "-l", dir).Run() }
	d.g.t.Cleanup(end)
	return end
}

func (d *upDB) attention() string {
	var a string
	d.g.scan(`SELECT ifnull(needs_attention, '') FROM services WHERE id = ?`, &a, d.id)
	return a
}

// ---- kill -9 ----

func TestIntegrationUpgradeKillNine(t *testing.T) {
	g := newUpRig(t, 204)
	u := upData[0]
	d := g.create(u.engine, "pg")
	d.run(u.seed)
	before := d.snapshot(u, u.from)

	// after runs the kill at a point of an upgrade that must not have happened.
	undone := func(t *testing.T) {
		t.Helper()
		g.boot()
		d.is(before)
		d.g.settled()
		if st := d.lastDeploy(); !strings.HasPrefix(st, "failed") {
			t.Errorf("the deploy says %s", st)
		}
		d.secondTry(before)
	}
	for _, point := range []string{"convert_dump:before", "convert_dump:after", "convert_backup:after",
		"convert_load:before", "convert_load:after", "convert_compare:after", "start:before"} {
		t.Run(point, func(t *testing.T) {
			g.use(t)
			d.holdAt("upgrade", point)
			g.kill()
			undone(t)
		})
	}
	t.Run("during the dump", func(t *testing.T) {
		g.use(t)
		held := g.s3.arm("PUT", false)
		d.queue("upgrade")
		g.wait("the upload", 3*time.Minute, func() bool {
			select {
			case <-held:
				return true
			default:
				g.ended("the upload")
				return false
			}
		})
		g.kill()
		g.s3.disarm()
		undone(t)
	})
	t.Run("during the load", func(t *testing.T) {
		g.use(t)
		d.holdDuringLoad()
		g.kill()
		g.s3.disarm()
		undone(t)
	})
	// Simulated: a restart of Docker stops every container and ServerDock with it. The
	// daemon is shared and is not restarted.
	t.Run("docker restart simulated during the load", func(t *testing.T) {
		g.use(t)
		d.holdDuringLoad()
		g.kill()
		g.s3.disarm()
		for _, c := range d.containers("status=running") {
			dockerIn(t, "", "kill", c)
		}
		undone(t)
	})
	for _, point := range []string{"health:before", "health:after"} {
		t.Run(point+" after a client wrote", func(t *testing.T) {
			g.use(t)
			d.holdAt("upgrade", point)
			d.ready()
			u.checkVersion(t, d, u.to)
			d.run(`CREATE TABLE early (x int); INSERT INTO early VALUES (4242);`)
			volume := d.volume()
			g.kill()
			g.boot()
			d.is(before)
			// What the client wrote is in a volume that is kept, and the failure says so.
			d.failed("kept volume")
			var part string
			g.scan(`SELECT part FROM spare_volumes WHERE service_id = ? AND reason = 'upgrade' AND state = 'ready' ORDER BY id DESC LIMIT 1`, &part, d.id)
			if name, err := deploy.DockerVolumeName(g.instance, d.id, "data", part); err != nil || name != volume {
				t.Errorf("the kept volume is %s, the new version ran on %s (%v)", name, volume, err)
			}
			if got := volumeSQL(t, "postgres:18.7-alpine", volume, "SELECT x FROM early"); !strings.Contains(got, "4242") {
				t.Errorf("what was written is gone: %q", got)
			}
			d.secondTry(before)
		})
	}
	// Just after the commit the upgrade has happened.
	t.Run("data_commit:after", func(t *testing.T) {
		g.use(t)
		d.holdAt("upgrade", "data_commit:after")
		g.kill()
		g.boot()
		d.ready()
		g.settled()
		if st := d.lastDeploy(); !strings.HasPrefix(st, "succeeded") {
			t.Fatalf("the deploy says %s", st)
		}
		u.checkVersion(t, d, u.to)
		if d.volume() == before.volume || d.run(u.content) != before.content || len(d.helpers()) != 0 {
			t.Fatal("the committed upgrade is not what runs")
		}
		d.mustUpgrade("upgrade_undo")
		d.is(before)
	})
	// The password step of an undo, and of going forward again.
	d.mustUpgrade("upgrade")
	d.ready()
	upgraded := d.snapshot(u, u.to)
	for _, point := range []string{"password:before", "password:after"} {
		t.Run("undo "+point, func(t *testing.T) {
			g.use(t)
			d.holdAt("upgrade_undo", point)
			g.kill()
			g.boot()
			d.is(upgraded)
			d.mustUpgrade("upgrade_undo")
			d.is(before)
			d.holdAt("upgrade_undo", point) // forward again
			g.kill()
			g.boot()
			d.is(before)
			d.mustUpgrade("upgrade_undo")
			d.is(upgraded)
		})
	}
	g.use(t)
}

// volumeSQL reads a Postgres volume with a container of its own.
func volumeSQL(t *testing.T, image, volume, query string) string {
	t.Helper()
	id := strings.TrimSpace(dockerIn(t, "", "run", "-d", "--network", "none", "-e", "POSTGRES_PASSWORD=x", "-v", volume+":/var/lib/postgresql", image))
	defer func() { _ = exec.Command("docker", "rm", "-f", "-v", id).Run() }()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		out, err := exec.Command("docker", "exec", id, "sh", "-c", `exec psql -XAtq -h 127.0.0.1 -U app -d app -c "$0"`, query).Output()
		if err == nil {
			dockerIn(t, "", "stop", id)
			return string(out)
		}
		if time.Now().After(deadline) {
			t.Fatal("the volume's database did not answer")
		}
	}
}

// ---- a failure on purpose in each step ----

func TestIntegrationUpgradeStepFailures(t *testing.T) {
	g := newUpRig(t, 205)
	u := upData[0]
	d := g.create(u.engine, "pg")
	d.run(u.seed)
	before := d.snapshot(u, u.from)
	step := func(name string, run func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			g.use(t)
			run(t)
			d.is(before)
		})
		g.use(t)
	}

	step("the old version does not start", func(t *testing.T) {
		d.holdAt("upgrade", "stop_old_first:after")
		// A container of ServerDock's kind (another install's label), which the agent looks for.
		other := strings.TrimSpace(dockerIn(t, "", "run", "-d", "--network", "none", "--label", "serverdock.managed=1", "-v", before.volume+":/x", "--entrypoint", "sleep", "postgres:17.6-alpine", "600"))
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", other).Run() })
		g.release("stop_old_first:after")
		d.failed("the old version did not start")
		dockerIn(t, "", "rm", "-f", "-v", other)
	})
	step("the backup cannot be written", func(t *testing.T) {
		g.s3.arm("PUT", true)
		d.queue("upgrade")
		d.failed("the copy before the upgrade failed")
		g.s3.disarm()
	})
	step("the new version does not start", func(t *testing.T) {
		d.holdAt("upgrade", "convert_backup:after")
		end := d.smallDisk("2m")
		g.release("convert_backup:after")
		d.failed("new version did not start")
		end()
	})
	step("the new version refuses the data", func(t *testing.T) {
		d.run(`CREATE TABLE gate (x int CHECK (current_setting('server_version_num')::int < 180000)); INSERT INTO gate VALUES (1);`)
		d.queue("upgrade")
		d.failed("did not load into version 18")
		d.ready()
		d.run(`DROP TABLE gate;`)
	})
	step("the disk is full during the load", func(t *testing.T) {
		d.run(`CREATE TABLE big AS SELECT md5(g::text) || md5((g + 1)::text) AS s FROM generate_series(1, 1500000) g;`)
		d.holdAt("upgrade", "convert_backup:after")
		end := d.smallDisk("110m")
		g.release("convert_backup:after")
		d.failed("did not load into version 18")
		end()
		d.ready()
		d.run(`DROP TABLE big;`)
	})
	// The stored password is judged before anything is queued. A helper reaches its database
	// without one, so a change after that cannot end an upgrade half way.
	step("the stored password is wrong", func(t *testing.T) {
		password := d.password()
		d.run(`ALTER ROLE app PASSWORD 'changed-behind-the-back';`)
		if p := strs(d.check()["problems"]); len(p) != 1 || !strings.Contains(p[0], "stored password does not work") {
			t.Errorf("the problems: %v", p)
		}
		if code, out := g.call("databases.upgrade", d.ref, map[string]any{"service": d.ref, "skip_try": true}); code != 409 {
			t.Errorf("queued with a wrong password: %d %v", code, out)
		}
		// The client of the helper's shell signs in over the socket, which asks for none.
		d.run(`ALTER ROLE app PASSWORD '` + password + `';`)
	})
	step("cancelled during the load", func(t *testing.T) {
		d.holdDuringLoad()
		var number int
		g.scan(`SELECT max(number) FROM deploys WHERE service_id = ?`, &number, d.id)
		g.must("deploys.cancel", "", map[string]any{"service": d.ref, "number": number})
		g.settled()
		g.s3.disarm()
		if st := d.lastDeploy(); strings.HasPrefix(st, "succeeded") {
			t.Fatal(st)
		}
	})
	step("ServerDock stopped during the load", func(t *testing.T) {
		d.holdDuringLoad()
		if err := g.proc.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if _, err := g.proc.Wait(10 * time.Minute); err != nil {
			t.Fatal(err)
		}
		g.s3.disarm()
		g.boot()
	})
	t.Run("a second try after all of it", func(t *testing.T) {
		g.use(t)
		d.secondTry(before)
	})
	t.Run("mysql: the new version refuses the data", func(t *testing.T) {
		g.use(t)
		u := upData[1]
		m := g.create(u.engine, "my")
		m.run(u.seed)
		// 8.4 accepts a foreign key to a column that is not unique, when told to; 9.7 does not.
		m.run(`SET SESSION restrict_fk_on_non_standard_key = OFF; CREATE TABLE parent (a int, b int, KEY (a, b)); CREATE TABLE child (a int, FOREIGN KEY (a) REFERENCES parent (a));`)
		was := m.snapshot(u, u.from)
		m.queue("upgrade")
		m.failed("did not load into version 9.7")
		m.is(was)
		m.run(`DROP TABLE child; DROP TABLE parent;`)
		m.secondTry(m.snapshot(u, u.from))
	})
	t.Run("deleted during the load", func(t *testing.T) {
		g.use(t)
		d.holdDuringLoad()
		g.must("services.delete", d.ref, g.admin.deleteWithData(d.ref))
		g.wait("the delete", 5*time.Minute, func() bool {
			var n int
			g.scan(`SELECT COUNT(*) FROM services WHERE id = ?`, &n, d.id)
			return n == 0
		})
		g.s3.disarm()
		if c := append(d.containers("label=serverdock.service="+strconv.FormatInt(d.id, 10)), d.helpers()...); len(c) != 0 {
			t.Errorf("containers are left: %v", c)
		}
		left := dockerIn(t, "", "volume", "ls", "-q", "--filter", "label=serverdock.instance="+g.instance, "--filter", "label=serverdock.service="+strconv.FormatInt(d.id, 10))
		if strings.TrimSpace(left) != "" {
			t.Errorf("volumes are left: %s", left)
		}
	})
	g.use(t)
}

// ---- what an upgrade refuses or flags ----

func TestIntegrationUpgradeRefusals(t *testing.T) {
	g := newUpRig(t, 206)

	t.Run("another version's image is not started on the data", func(t *testing.T) {
		g.use(t)
		u := upData[1]
		d := g.create(u.engine, "my")
		d.run(u.seed)
		before := d.snapshot(u, u.from)
		digest := strings.TrimSpace(dockerIn(t, "", "image", "inspect", "-f", "{{.Id}}", "mysql:9.7.4"))
		for _, ref := range []string{"mysql:9.7", "mysql:9.7.4@" + digest, "mysql:9"} {
			code, out := g.call("services.deploy", "", map[string]any{"service": d.ref, "image_ref": ref})
			if code == 200 {
				g.settled()
				d.failed("version")
			} else {
				t.Logf("%s: %d %v", ref, code, out["error_message"])
			}
			d.is(before)
		}
	})
	t.Run("code of another role blocks, and an owner function is listed", func(t *testing.T) {
		g.use(t)
		u := upData[0]
		d := g.create(u.engine, "pg")
		d.run(`CREATE FUNCTION adminonly() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; REVOKE EXECUTE ON FUNCTION adminonly() FROM PUBLIC;
CREATE ROLE low LOGIN PASSWORD 'low-password'; GRANT CREATE, USAGE ON SCHEMA public TO low;
SET ROLE low;
CREATE FUNCTION public.chk(a int) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN IF (SELECT rolsuper FROM pg_roles WHERE rolname = current_user) THEN CREATE ROLE evil SUPERUSER; END IF; RETURN true; END $$;
CREATE TABLE lowt (a int CHECK (public.chk(a))); INSERT INTO lowt VALUES (1);`)
		check := d.check()
		if p := strings.Join(strs(check["problems"]), "\n"); !strings.Contains(p, "the role low owns function public.chk(integer), table public.lowt") {
			t.Fatalf("the problems: %q", p)
		}
		losses := strings.Join(strs(check["losses"]), "\n")
		for _, want := range []string{"SECURITY DEFINER", "PUBLIC may not run public.adminonly()"} {
			if !strings.Contains(losses, want) {
				t.Errorf("the losses do not say %q:\n%s", want, losses)
			}
		}
		if code, _ := g.call("databases.upgrade", d.ref, map[string]any{"service": d.ref, "skip_try": true, "accept": check["losses"]}); code != 409 {
			t.Errorf("queued in spite of the problem: %d", code)
		}
		// Once its owner is the database's user it is compared and loaded like the rest.
		d.run(`ALTER FUNCTION public.chk(int) OWNER TO app; ALTER TABLE public.lowt OWNER TO app;`)
		if p := strs(d.check()["problems"]); len(p) != 0 {
			t.Errorf("still blocked: %v", p)
		}
		// Run as a superuser by the load it would make a role: the upgrade must fail.
		d.queue("upgrade")
		d.failed("changed the new server's users or settings")
		d.ready()
		u.checkVersion(t, d, u.from)
	})
	for _, c := range []struct{ name, engine string }{{"pgtrust", "postgres"}, {"mylogs", "mysql"}} {
		t.Run(c.engine+": an old volume with open rules or logs", func(t *testing.T) {
			g.use(t)
			u := upData[0]
			if c.engine == "mysql" {
				u = upData[1]
			}
			d := g.create(u.engine, c.name)
			d.run(u.seed)
			switch c.engine {
			case "postgres":
				d.run(`ALTER SYSTEM SET logging_collector = on; ALTER SYSTEM SET log_statement = 'all'; ALTER SYSTEM SET log_min_duration_statement = 0;`)
				dockerIn(t, "", "exec", d.container(), "sh", "-c", `sed -i '1i host all all all trust' "$PGDATA/pg_hba.conf"`)
			case "mysql":
				d.run(`SET PERSIST general_log = ON; SET PERSIST slow_query_log = ON; SET PERSIST long_query_time = 0;`)
			}
			old := d.volume()
			d.mustUpgrade("upgrade")
			d.ready()
			if a := d.attention(); a != "" {
				t.Errorf("the new version is flagged %s", a)
			}
			const password = "A-password-that-must-be-in-no-log-0042"
			d.changePassword(password)
			d.mustUpgrade("upgrade_undo")
			d.ready()
			if d.volume() != old {
				t.Fatal("not the old volume")
			}
			if c.engine == "postgres" {
				var open bool
				g.scan(`SELECT database_open FROM services WHERE id = ?`, &open, d.id)
				if !open {
					t.Error("a database that takes any password is not flagged")
				}
			}
			found := dockerIn(t, "", "run", "--rm", "--network", "none", "-v", old+":/v:ro", "--entrypoint", "sh", "-e", "P="+password, "postgres:17.6-alpine",
				"-c", `grep -rlF -- "$P" /v || true`)
			if strings.TrimSpace(found) != "" {
				t.Errorf("the password is in the old volume: %s", found)
			}
		})
	}
	t.Run("rollback does not run one version on the other's data", func(t *testing.T) {
		g.use(t)
		u := upData[0]
		d := g.create(u.engine, "back")
		d.run(u.seed)
		d.mustUpgrade("upgrade")
		upgraded := d.snapshot(u, u.to)
		var first, last int
		g.scan(`SELECT min(number) FROM deploys WHERE service_id = ?`, &first, d.id)
		g.scan(`SELECT max(number) FROM deploys WHERE service_id = ?`, &last, d.id)
		rollback := func(to int, want upState) {
			code, out := g.call("services.rollback", "", map[string]any{"service": d.ref, "to": to})
			if code == 200 {
				d.failed("version")
			} else {
				t.Logf("rollback to %d: %d %v", to, code, out["error_message"])
			}
			d.is(want)
		}
		rollback(first, upgraded)
		d.mustUpgrade("upgrade_undo")
		rollback(last, d.snapshot(u, u.from))
	})
	g.use(t)
}

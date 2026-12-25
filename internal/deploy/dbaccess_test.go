package deploy

// Database access from outside (plan 0043, D): who may open, when the port has a target,
// and what closes and removes it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const (
	dbPass = "correct-horse-battery-staple-42"
	dbIP   = "10.250.0.9"
)

// fakeCheck is the refusal check: it answers err, and waits for gate when one is set.
type fakeCheck struct {
	mu    sync.Mutex
	err   error
	calls []string
	gate  chan struct{}
}

func (f *fakeCheck) check(ctx context.Context, service int64, addr string) error {
	f.mu.Lock()
	f.calls = append(f.calls, addr)
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeCheck) set(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeCheck) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type accessRig struct {
	*svcRig
	fw     *fakeForwarder
	al     *fakeAlerts
	chk    *fakeCheck
	db     int64
	deploy int64
}

// newAccessRig is a live Postgres database p/db with a long password.
func newAccessRig(t *testing.T) *accessRig {
	t.Helper()
	box := testBox(t, 7)
	g := newSvcRig(t, func(d *ServiceDeps) { d.Box = box })
	a := &accessRig{svcRig: g, fw: &fakeForwarder{}, al: &fakeAlerts{}, chk: &fakeCheck{}}
	g.r.enablePorts(a.fw)
	g.r.PortAlerts, g.r.DatabaseCheck = a.al, a.chk.check
	t.Cleanup(g.r.StopPorts)
	open(t, g.r)
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: box, Now: g.clk.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	g.create("p", "db", m{"container_port": 5432})
	a.db = g.num(`SELECT id FROM services WHERE name = 'db'`)
	mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')`, a.db)
	a.live(dbPass)
	a.start("2026-12-24T10:00:00Z")
	return a
}

// live sets the password and makes a deploy with it the live one.
func (a *accessRig) live(password string) {
	a.t.Helper()
	base := a.num(`SELECT COALESCE((SELECT v.version FROM service_env_versions v JOIN services s ON s.env_version_id = v.id WHERE s.name = 'db'), 0)`)
	must[EnvSetOut](a.svcRig, "services.env_set", m{"service": "p/db", "base_version": base, "vars": []m{
		{"name": "POSTGRES_PASSWORD", "value": password, "secret": true}, {"name": "POSTGRES_USER", "value": "app", "secret": false}}})
	var id, number int64
	if err := a.st.R.QueryRow(`SELECT v.id, v.version FROM service_env_versions v JOIN services s ON s.env_version_id = v.id WHERE s.id = ?`, a.db).Scan(&id, &number); err != nil {
		a.t.Fatal(err)
	}
	var image string
	if err := a.st.R.QueryRow(`SELECT image_ref FROM services WHERE id = ?`, a.db).Scan(&image); err != nil {
		a.t.Fatal(err)
	}
	snap, _ := json.Marshal(m{"v": SnapshotVersion, "image_ref": image, "env_version": number, "env_version_id": id, "container_port": 5432,
		"health": m{"kind": "tcp", "timeout_s": 60, "passes": 3}, "strategy": "stop_first", "drain_s": 10, "stop_grace_s": 10})
	mustExec(a.t, a.st, `UPDATE deploys SET status = 'superseded' WHERE service_id = ?`, a.db)
	a.deploy = addDeployWithSnap(a.t, a.st, a.db, int(a.num(`SELECT count(*) FROM deploys`))+1, "succeeded", dbIP, string(snap))
	mustExec(a.t, a.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, a.deploy, a.db)
}

// start is the database's container running since at.
func (a *accessRig) start(at string) {
	a.r.Track(Container{ID: cid(9), Service: a.db, Deploy: a.deploy, State: StateRunning, IP: dbIP, StartedAt: at})
}

func (a *accessRig) apply() {
	a.t.Helper()
	if err := a.r.ApplyRoutes(a.t.Context(), func() error { return nil }); err != nil {
		a.t.Fatal(err)
	}
}

var openIn = m{"service": "p/db", "public_port": 6000, "allow": []string{"192.0.2.0/24"}, "names": []string{"db.example.com"}}

func (a *accessRig) open() PortChangeOut {
	a.t.Helper()
	return must[PortChangeOut](a.svcRig, "databases.open_access", openIn)
}

func (a *accessRig) list() []PortOut {
	a.t.Helper()
	return must[PortsOut](a.svcRig, "ports.list", m{}).Ports
}

// sent is the database port's entry in the last list the agent got.
func (a *accessRig) sent() (agentops.PortForward, bool) {
	a.fw.mu.Lock()
	defer a.fw.mu.Unlock()
	if len(a.fw.lists) > 0 {
		for _, f := range a.fw.lists[len(a.fw.lists)-1] {
			if f.Port == 6000 {
				return f, true
			}
		}
	}
	return agentops.PortForward{}, false
}

func (a *accessRig) target() string {
	f, _ := a.sent()
	return f.Target
}

// settle waits until no check is running and what it decided was sent.
func (a *accessRig) settle() {
	a.t.Helper()
	a.r.ports.db.wg.Wait()
}

func (a *accessRig) rows() int64 { return a.num(`SELECT count(*) FROM port_forwards`) }

func TestOpeningADatabase(t *testing.T) {
	a := newAccessRig(t)
	mustExec(t, a.st, `UPDATE services SET after_deploy_json = '{"command":["vacuum","all"],"timeout_s":60}' WHERE id = ?`, a.db)
	raw, _ := json.Marshal(openIn)
	res, err := a.reg.Invoke(context.Background(), adminActor(), "databases.open_access", raw, actions.Options{DryRun: true})
	if err != nil || res.Plan == nil || !slices.Equal(res.Plan.Steps, []string{"after each deploy: vacuum all"}) || a.rows() != 0 || a.chk.count() != 0 {
		t.Fatal(res.Plan, err)
	}
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn); err == nil || !strings.Contains(err.Error(), "accept all of it") {
		t.Fatal(err)
	}
	in := m{"accept": res.Plan.Steps}
	for k, x := range openIn {
		in[k] = x
	}
	out := must[PortChangeOut](a.svcRig, "databases.open_access", in)
	f, ok := a.sent()
	if !out.Applied || out.Port.State != "open" || !ok || f.Mode != agentops.PortModePostgres || f.Target != dbIP+":5432" ||
		f.Container != cid(9) || f.StartedAt != "2026-12-24T10:00:00Z" || !slices.Equal(f.Names, []string{"db.example.com"}) || f.Public {
		t.Fatalf("%+v %+v", out, f)
	}
	if a.chk.count() != 1 || a.chk.calls[0] != dbIP+":5432" {
		t.Fatal(a.chk.calls)
	}
	d := out.Port.Database
	if d == nil || d.Engine != "postgres" || d.Password != "POSTGRES_PASSWORD" ||
		d.URL != "postgres://app:<password>@db.example.com:6000/app?sslmode=verify-full&sslrootcert=serverdock-ca.pem&require_auth=scram-sha-256" {
		t.Fatalf("%+v", d)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), dbPass) {
		t.Fatal("the password is in the answer")
	}
	if n := a.num(`SELECT count(*) FROM audit_log WHERE action = 'databases.open_access'`); n == 0 {
		t.Error("not audited")
	}
}

func TestOpeningADatabaseIsRefused(t *testing.T) {
	a := newAccessRig(t)
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, a.clk.Now().Add(-time.Minute))
	member := actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour))
	for name, who := range map[string]actions.Actor{"a token": adminTok, "a member": member, "a stale code": stale} {
		if _, err := callAs[PortChangeOut](a.svcRig, who, "databases.open_access", openIn); !errors.Is(err, actions.ErrDenied) {
			t.Error(name, err)
		}
	}
	refused := func(want string, change m) {
		t.Helper()
		in := m{}
		for k, x := range openIn {
			in[k] = x
		}
		for k, x := range change {
			in[k] = x
		}
		if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", in); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(want, ":", err)
		}
		if a.rows() != 0 {
			t.Fatal(want, ": a port was saved")
		}
	}
	refused("never opened to everyone", m{"allow": []string{}})
	refused("wider than /16", m{"allow": []string{"10.0.0.0/15"}})
	refused("lowercase host name", m{"names": []string{"Bad Name"}})
	refused("own ports", m{"public_port": 8443})

	mustExec(t, a.st, `UPDATE services SET database_open = 1 WHERE id = ?`, a.db)
	refused("accepts a wrong password", nil)
	mustExec(t, a.st, `UPDATE services SET database_open = 0 WHERE id = ?`, a.db)

	mustExec(t, a.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, payload_json, actor_blob, enqueued_at, run_after, timeout_s, created_at) VALUES ('restore', ?, 'queued', 'user', '1', '{}', '', 'x', 'x', 60, 'x')`, fmt.Sprintf("service:%d", a.db))
	refused("queued or running", nil)
	mustExec(t, a.st, `DELETE FROM jobs`)

	a.live("short-password")
	a.start("2026-12-24T10:00:00Z")
	refused("shorter than 20", nil)
	a.live(dbPass)
	refused("no running container", nil) // the new deploy has no container yet
	a.start("2026-12-24T10:00:00Z")

	a.chk.set(fmt.Errorf("a command without sign-in was not refused: %w", ErrDatabaseNotRefused))
	refused("the database was not opened: a command without sign-in was not refused", nil)
	a.chk.set(errors.New("the database gave no clear refusal"))
	refused("could not be checked, so it was not opened", nil)
}

// After every start of the container, Docker's own restarts included, the port is closed
// until that start was checked.
func TestADatabasePortIsCheckedAfterEveryStart(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.chk.gate = make(chan struct{})
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	if a.target() != "" {
		t.Fatal("open before the check")
	}
	if l := a.list(); len(l) != 1 || l[0].State != "checking" {
		t.Fatalf("%+v", l)
	}
	close(a.chk.gate)
	a.settle()
	if f, _ := a.sent(); f.Target == "" || f.StartedAt != "2026-12-24T11:00:00Z" || a.chk.count() != 2 {
		t.Fatal(f, a.chk.count())
	}
	a.apply()
	if a.chk.count() != 2 {
		t.Error("checked again without a start")
	}
	// While the container is down the port has no target.
	a.r.Track(Container{ID: cid(9), Service: a.db, Deploy: a.deploy, State: "restarting", IP: dbIP, StartedAt: "2026-12-24T11:00:00Z"})
	a.apply()
	if a.target() != "" {
		t.Fatal("open to a stopped database")
	}
}

// A database that stops asking for its password is closed first, and only when that is
// confirmed is the access removed and reported.
func TestADatabaseThatLetsAnyoneInIsClosedThenRemoved(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.r.ports.first = time.Hour
	a.chk.gate = make(chan struct{})
	a.chk.set(fmt.Errorf("a sign-in with a wrong password was not refused: %w", ErrDatabaseNotRefused))
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	a.fw.mu.Lock()
	a.fw.sendFails = true
	a.fw.mu.Unlock()
	a.r.lock <- struct{}{}
	a.r.ports.unknown = true // the agent has not answered since
	a.r.release()
	close(a.chk.gate)
	a.settle()
	if a.rows() != 1 || len(a.al.raised) != 0 {
		t.Fatal("removed with no confirmation that the port is closed", a.al.raised)
	}
	a.fw.mu.Lock()
	a.fw.sendFails = false
	a.fw.mu.Unlock()
	a.apply()
	if a.rows() != 0 {
		t.Fatal("not removed")
	}
	var al alerts.Alert
	for _, x := range a.al.raised {
		if x.Kind == alerts.KindDatabaseAccessClosed {
			al = x
		}
	}
	if al.Key != DatabaseAccessClosedKey(a.db) || al.Quiet || !strings.Contains(al.Title, "p/db") || !strings.Contains(al.Detail, "wrong password was not refused") {
		t.Fatalf("%+v", a.al.raised)
	}
	// Recorded with the removal, unsent: a stop right after cannot lose it.
	if n := a.num(`SELECT count(*) FROM alerts WHERE kind = 'database_access_closed' AND send_state IS NULL AND resolved_at IS NULL`); n != 1 {
		t.Fatal(n, "alerts recorded")
	}
}

// What cannot be checked stays saved and closed, and is checked again.
func TestAnUncheckedDatabaseStaysClosedAndIsTriedAgain(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.r.ports.first = 20 * time.Millisecond
	a.chk.set(errors.New("it cannot be reached"))
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	a.settle()
	if a.target() != "" || a.rows() != 1 {
		t.Fatal(a.target(), a.rows())
	}
	// Listed from the second failure on.
	for end := time.Now().Add(10 * time.Second); len(a.r.PortProblems()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never listed", a.chk.count())
		}
	}
	if a.chk.count() < 3 { // the open and two failures
		t.Fatal("listed after one failure")
	}
	if p := a.r.PortProblems(); len(p) != 1 || !p[0].Database || !p[0].Unchecked || p[0].App != "p/db" {
		t.Fatalf("%+v", p)
	}
	if l := a.list(); l[0].State != "closed" && l[0].State != "checking" {
		t.Fatalf("%+v", l)
	}
	a.chk.set(nil)
	for end := time.Now().Add(10 * time.Second); a.target() == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never checked again", a.chk.count())
		}
	}
	a.settle()
	if p := a.r.PortProblems(); len(p) != 0 {
		t.Fatalf("%+v", p)
	}
}

// The flag of a database that accepts a wrong password removes its access.
func TestADatabaseFlaggedOpenLosesItsAccess(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	mustExec(t, a.st, `UPDATE services SET database_open = 1 WHERE id = ?`, a.db)
	a.r.DatabasesChanged(t.Context())
	if a.rows() != 0 || a.target() != "" {
		t.Fatal(a.rows(), a.target())
	}
}

// A restore of the data holds the port closed and has it checked afterwards; it does not
// begin when the port cannot be confirmed closed.
func TestARestoreHoldsTheDatabasePort(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	release, err := a.r.HoldDatabase(t.Context(), a.db)
	if err != nil || a.target() != "" {
		t.Fatal(err, a.target())
	}
	a.apply()
	if a.target() != "" {
		t.Fatal("opened while the data is being replaced")
	}
	release()
	release()
	a.settle()
	if a.target() == "" || a.chk.count() != 2 {
		t.Fatal(a.target(), a.chk.count())
	}
	a.r.ports.first = time.Hour
	a.fw.mu.Lock()
	a.fw.sendFails = true
	a.fw.mu.Unlock()
	if _, err := a.r.HoldDatabase(t.Context(), a.db); err == nil {
		t.Fatal("held though the port may be open")
	}
	a.fw.mu.Lock()
	a.fw.sendFails = false
	a.fw.mu.Unlock()
}

// While a database is open, what runs with its password is changed by a person only.
func TestTheAccessGate(t *testing.T) {
	a := newAccessRig(t)
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, a.clk.Now().Add(-time.Minute))
	base := a.num(`SELECT v.version FROM service_env_versions v JOIN services s ON s.env_version_id = v.id`)
	calls := map[string]any{
		"services.set_deploy_commands": m{"service": "p/db", "after": m{"command": []string{"psql"}}},
		"cron.create":                  m{"service": "p/db", "name": "x", "schedule": "* * * * *", "command": []string{"psql"}},
		"services.env_set":             m{"service": "p/db", "base_version": base, "vars": []m{{"name": "POSTGRES_PASSWORD", "value": "another-long-password-here", "secret": true}}},
	}
	invoke := func(who actions.Actor, name string) error {
		raw, _ := json.Marshal(calls[name])
		_, err := a.reg.Invoke(context.Background(), who, name, raw, actions.Options{})
		return err
	}
	a.open()
	for _, name := range []string{"services.set_deploy_commands", "cron.create"} {
		if err := invoke(adminTok, name); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "database access from outside is open") {
			t.Error(name, "a token:", err)
		}
		var denied *actions.DeniedError
		if err := invoke(stale, name); !errors.As(err, &denied) || denied.Code != "mfa_required" {
			t.Error(name, "a stale code:", err)
		}
	}
	// The variables are refused with the same reason, and left as they were.
	if err := invoke(adminTok, "services.env_set"); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "database access from outside is open") {
		t.Error("env_set as a token:", err)
	}
	var denied *actions.DeniedError
	if err := invoke(stale, "services.env_set"); !errors.As(err, &denied) || denied.Code != "mfa_required" {
		t.Error("env_set with a stale code:", err)
	}
	if n := a.num(`SELECT max(version) FROM service_env_versions`); n != base {
		t.Error("the variables changed", n)
	}
	// Closing is for anyone who may administer, and lifts the gate.
	out, err := callAs[DatabaseClosedOut](a.svcRig, adminTok, "databases.close_access", m{"service": "p/db"})
	if err != nil || !out.Applied || a.rows() != 0 || a.target() != "" {
		t.Fatal(out, err, a.rows())
	}
	if err := invoke(adminTok, "services.set_deploy_commands"); err != nil {
		t.Error("after closing:", err)
	}
	if _, err := callAs[DatabaseClosedOut](a.svcRig, adminTok, "databases.close_access", m{"service": "p/db"}); !errors.Is(err, actions.ErrNotFound) {
		t.Error(err)
	}
}

// Containers made with raw sockets keep the port closed: nothing is saved, and the apps
// are named.
func TestOpeningNamesTheAppsWithRawSockets(t *testing.T) {
	a := newAccessRig(t)
	a.create("p", "web", m{"container_port": 8080})
	a.fw.raw = []int64{a.num(`SELECT id FROM services WHERE name = 'web'`)}
	_, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn)
	if err == nil || !strings.Contains(err.Error(), "deployed again first: p/web") || a.rows() != 0 {
		t.Fatal(err, a.rows())
	}
}

// An upgrade, its undo and a data switch all queue a data deploy: none while access is open.
func TestNoDataSwitchWhileADatabaseIsOpen(t *testing.T) {
	c := newCfgRig(t)
	raw, err := switchSnap(SwitchRestore).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, c.svc)
	mustExec(t, c.st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
		VALUES (?, 'tcp', 6000, 5432, 'postgres', '["192.0.2.0/24"]', 1, 1)`, c.svc)
	n := jobs.NewDataDeploy{ServiceID: c.svc, Snapshot: raw, Actor: jobs.ActorOf(adminActor())}
	if _, err := c.js.EnqueueDataDeploy(context.Background(), n); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "close the access first") {
		t.Fatal(err)
	}
	mustExec(t, c.st, `DELETE FROM port_forwards`)
	if _, err := c.js.EnqueueDataDeploy(context.Background(), n); err != nil {
		t.Fatal(err)
	}
}

// ports.list shows a database with how to connect, without the password.
func TestPortsListShowsADatabaseWithoutItsPassword(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	out := must[PortsOut](a.svcRig, "ports.list", m{})
	read, err := callAs[PortsOut](a.svcRig, adminTok, "ports.list", m{})
	if err != nil || len(read.Ports) != 1 || read.Ports[0].State != "open" || read.Ports[0].Database == nil || read.Ports[0].Removed {
		t.Fatal(read, err)
	}
	for _, x := range []PortsOut{out, read} {
		if b, _ := json.Marshal(x); strings.Contains(string(b), dbPass) {
			t.Fatal("the password is listed")
		}
	}
	// ports.set never touches a database's port; ports.close removes it, which is safe.
	set := m{"service": "p/db", "proto": "tcp", "public_port": 6000, "container_port": 5432, "public": true}
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "ports.set", set); err == nil || a.num(`SELECT count(*) FROM port_forwards WHERE mode = 'postgres'`) != 1 {
		t.Fatal("ports.set changed the database's port:", err)
	}
	must[PortChangeOut](a.svcRig, "ports.close", m{"service": "p/db", "proto": "tcp", "public_port": 6000})
	if a.rows() != 0 || a.target() != "" {
		t.Fatal(a.rows(), a.target())
	}
}

// The strings are the ones the engines' own clients take (checked against the real images).
func TestDatabaseURLs(t *testing.T) {
	for engine, want := range map[string]string{
		"mysql":      "mysql://app:<password>@db.example.com:6000/app?ssl-mode=VERIFY_CA&ssl-ca=serverdock-mysql-ca.pem",
		"redis":      "rediss://default:<password>@db.example.com:6000?ssl_ca_certs=serverdock-ca.pem",
		"mongodb":    "mongodb://app:<password>@db.example.com:6000/?tls=true&tlsCAFile=serverdock-ca.pem&authSource=admin",
		"clickhouse": "clickhouse://app:<password>@db.example.com:6000/app?secure",
	} {
		if got := DatabaseURL(engine, "app", "app", "db.example.com:6000"); got != want {
			t.Error(engine, got)
		}
	}
}

// authority is the forwarder's agent with a MySQL container that has a certificate file.
type authority struct {
	*fakeForwarder
	mu    sync.Mutex
	err   error
	asked []string
}

func (a *authority) DBCaRead(_ context.Context, container string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, container)
	return "-----BEGIN CERTIFICATE-----\n", a.err
}

// MySQL is passed through: its port has its own mode, it is opened only when its own
// authority can be read, and root's password is held to the same length.
func TestOpeningMySQL(t *testing.T) {
	a := newAccessRig(t)
	ca := &authority{fakeForwarder: a.fw}
	a.r.StopPorts()
	a.r.enablePorts(ca)
	a.r.PrepareDatabaseCA = func() error { return errors.New("MySQL needs none of ours") }
	mustExec(t, a.st, `UPDATE databases SET engine = 'mysql'`)
	live := func(root string) {
		t.Helper()
		base := a.num(`SELECT v.version FROM service_env_versions v JOIN services s ON s.env_version_id = v.id WHERE s.name = 'db'`)
		must[EnvSetOut](a.svcRig, "services.env_set", m{"service": "p/db", "base_version": base, "vars": []m{
			{"name": "MYSQL_PASSWORD", "value": dbPass, "secret": true}, {"name": "MYSQL_USER", "value": "app", "secret": false},
			{"name": "MYSQL_ROOT_PASSWORD", "value": root, "secret": true}}})
		var id, number int64
		if err := a.st.R.QueryRow(`SELECT v.id, v.version FROM service_env_versions v JOIN services s ON s.env_version_id = v.id WHERE s.id = ?`, a.db).Scan(&id, &number); err != nil {
			t.Fatal(err)
		}
		var snap string
		if err := a.st.R.QueryRow(`SELECT json_set(snapshot_json, '$.env_version', ?, '$.env_version_id', ?) FROM deploys WHERE id = ?`, number, id, a.deploy).Scan(&snap); err != nil {
			t.Fatal(err)
		}
		mustExec(t, a.st, `UPDATE deploys SET status = 'superseded' WHERE service_id = ?`, a.db)
		a.deploy = addDeployWithSnap(t, a.st, a.db, int(a.num(`SELECT count(*) FROM deploys`))+1, "succeeded", dbIP, snap)
		mustExec(t, a.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, a.deploy, a.db)
		a.start("2026-12-24T11:00:00Z")
	}
	live("short-root-pw")
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn); err == nil || !strings.Contains(err.Error(), "MYSQL_ROOT_PASSWORD") {
		t.Fatal(err)
	}
	live(dbPass + "-root")
	// The agent's own words reach the person.
	ca.err = &agent.OpError{Code: agent.CodeConflict, Msg: "the database's certificate authority file is not a certificate"}
	if _, err := callAs[DatabaseCAOut](a.svcRig, adminActor(), "databases.access_ca", m{"service": "p/db"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "is not a certificate") {
		t.Fatal(err)
	}
	ca.err = errors.New("no file")
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn); err == nil || a.rows() != 0 {
		t.Fatal(err)
	}
	ca.err = nil
	a.open()
	if a.num(`SELECT count(*) FROM port_forwards WHERE mode = 'mysql'`) != 1 || a.target() != dbIP+":5432" {
		t.Fatal(a.target())
	}
	if sent, _ := a.sent(); sent.Mode != agentops.PortModeMySQL {
		t.Fatal(sent)
	}
	// The check is given what it signs in with, and the container's own authority.
	var got []string
	check := DatabaseCheck(a.st, testBox(t, 7), a.r.DatabaseAuthority, func(_ context.Context, engine, addr, user, dbName, password, root, authority string) error {
		got = []string{engine, addr, user, dbName, password, root, authority}
		return nil
	})
	ca.asked = nil
	if err := check(t.Context(), a.db, dbIP+":5432"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"mysql", dbIP + ":5432", "app", "app", dbPass, dbPass + "-root", "-----BEGIN CERTIFICATE-----\n"}; !slices.Equal(got, want) || !slices.Equal(ca.asked, []string{cid(9)}) {
		t.Fatal(got, ca.asked)
	}
	if err := check(t.Context(), a.db, "10.250.0.250:5432"); err == nil {
		t.Error("the authority of no container was taken")
	}
	// Its authority is its container's; another engine's is this install's.
	ca.asked = nil
	must[DatabaseCAOut](a.svcRig, "databases.access_ca", m{"service": "p/db"})
	must[DatabaseCAOut](a.svcRig, "databases.access_ca", m{})
	mustExec(t, a.st, `UPDATE databases SET engine = 'postgres'`)
	must[DatabaseCAOut](a.svcRig, "databases.access_ca", m{"service": "p/db"})
	if !slices.Equal(ca.asked, []string{cid(9), "", ""}) {
		t.Fatal(ca.asked)
	}
}

// A range of everything is refused however it is written.
func TestEveryoneIsNotAList(t *testing.T) {
	for _, list := range [][]string{{"0.0.0.0/0"}, {"::/0"}, {"0.0.0.0/1", "128.0.0.0/1"}, {"8000::/1", "::/1"},
		{"128.0.0.0/1", "0.0.0.0/2", "64.0.0.0/2", "192.0.2.1"}, {"10.0.0.0/8", "0.0.0.0/1", "128.0.0.0/1"},
		// All that can send from the internet.
		{"0.0.0.0/1", "128.0.0.0/2", "192.0.0.0/3"}, {"2000::/3"}, {"2000::/4"},
		// Everything but the private, shared, link-local and documentation ranges, so that
		// each of them counts for nobody.
		{"1.0.0.0/8", "2.0.0.0/7", "4.0.0.0/6", "8.0.0.0/7", "11.0.0.0/8", "12.0.0.0/6", "16.0.0.0/4", "32.0.0.0/3", "64.0.0.0/3", "96.0.0.0/6", "100.0.0.0/10", "100.128.0.0/9", "101.0.0.0/8", "102.0.0.0/7", "104.0.0.0/5", "112.0.0.0/5", "120.0.0.0/6", "124.0.0.0/7", "126.0.0.0/8", "128.0.0.0/3", "160.0.0.0/5", "168.0.0.0/8", "169.0.0.0/8", "170.0.0.0/7", "172.0.0.0/12", "172.32.0.0/11", "172.64.0.0/10", "172.128.0.0/9", "173.0.0.0/8", "174.0.0.0/7", "176.0.0.0/4", "192.0.0.0/9", "192.128.0.0/11", "192.160.0.0/13", "192.169.0.0/16", "192.170.0.0/15", "192.172.0.0/14", "192.176.0.0/12", "192.192.0.0/10", "193.0.0.0/8", "194.0.0.0/7", "196.0.0.0/6", "200.0.0.0/5", "208.0.0.0/4"},
		{"0.0.0.0/1", "128.0.0.0/3", "160.0.0.0/5", "168.0.0.0/8", "169.0.0.0/9", "169.128.0.0/10", "169.192.0.0/11", "169.224.0.0/12", "169.240.0.0/13", "169.248.0.0/14", "169.252.0.0/15", "169.255.0.0/16", "170.0.0.0/7", "172.0.0.0/6", "176.0.0.0/4", "192.0.0.0/3"},
		{"0.0.0.0/1", "128.0.0.0/2", "192.0.1.0/24", "192.0.3.0/24", "192.0.4.0/22", "192.0.8.0/21", "192.0.16.0/20", "192.0.32.0/19", "192.0.64.0/18", "192.0.128.0/17", "192.1.0.0/16", "192.2.0.0/15", "192.4.0.0/14", "192.8.0.0/13", "192.16.0.0/12", "192.32.0.0/11", "192.64.0.0/10", "192.128.0.0/9", "193.0.0.0/8", "194.0.0.0/7", "196.0.0.0/6", "200.0.0.0/5", "208.0.0.0/4"},
		{"0.0.0.0/1", "128.0.0.0/2", "192.0.0.0/6", "196.0.0.0/7", "198.0.0.0/12", "198.16.0.0/15", "198.20.0.0/14", "198.24.0.0/13", "198.32.0.0/12", "198.48.0.0/15", "198.50.0.0/16", "198.51.0.0/18", "198.51.64.0/19", "198.51.96.0/22", "198.51.101.0/24", "198.51.102.0/23", "198.51.104.0/21", "198.51.112.0/20", "198.51.128.0/17", "198.52.0.0/14", "198.56.0.0/13", "198.64.0.0/10", "198.128.0.0/9", "199.0.0.0/8", "200.0.0.0/7", "202.0.0.0/8", "203.0.0.0/18", "203.0.64.0/19", "203.0.96.0/20", "203.0.112.0/24", "203.0.114.0/23", "203.0.116.0/22", "203.0.120.0/21", "203.0.128.0/17", "203.1.0.0/16", "203.2.0.0/15", "203.4.0.0/14", "203.8.0.0/13", "203.16.0.0/12", "203.32.0.0/11", "203.64.0.0/10", "203.128.0.0/9", "204.0.0.0/6", "208.0.0.0/4"}} {
		if _, err := portRanges(list); !errors.Is(err, errEveryone) || !strings.Contains(err.Error(), "public: true") {
			t.Error(list, err)
		}
		if _, err := databaseRanges(list); err == nil || !strings.Contains(err.Error(), "never opened to everyone") || strings.Contains(err.Error(), "public") {
			t.Error("database", list, err)
		}
	}
	for _, list := range [][]string{{"0.0.0.0/1"}, {"0.0.0.0/1", "128.0.0.0/2"}, {"128.0.0.0/1", "0.0.0.0/2"}, {"0.0.0.0/1", "8000::/1"}, {"255.255.255.255"},
		// Some who can send are left out, and private ranges alone are nobody outside.
		{"0.0.0.0/1", "128.0.0.0/2", "192.0.0.0/4"}, {"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}, {"2000::/5"}, {"fd00::/8", "8000::/1"}} {
		if _, err := portRanges(list); err != nil {
			t.Error(list, err)
		}
	}
}

// A saved port whose database's variables cannot be read has no connection string. It is
// still saved: it is not listed as removed.
func TestASavedPortWithoutReadableVariablesIsNotRemoved(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.apply()
	mustExec(t, a.st, `UPDATE services SET active_deploy_id = NULL WHERE id = (SELECT service_id FROM databases)`)
	out := must[PortsOut](a.svcRig, "ports.list", m{"service": "p/db"})
	if len(out.Ports) != 1 {
		t.Fatalf("%+v", out)
	}
	if p := out.Ports[0]; p.Removed || p.Database == nil || p.Database.URL != "" || p.Database.Engine != "postgres" {
		t.Fatalf("%+v %+v", p, p.Database)
	}
}

// A database's removed port stays listed as the database's until its close is confirmed:
// while the server still holds it and when it does not answer. A restart of ServerDock
// ends it: the new process holds no port.
func TestAnUnconfirmedCloseOfADatabaseStaysListed(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.apply()
	list := func() PortsOut {
		t.Helper()
		return must[PortsOut](a.svcRig, "ports.list", m{"service": "p/db"})
	}
	entry := func(state string, answered bool) {
		t.Helper()
		out := list()
		if len(out.Ports) != 1 || out.Answered != answered {
			t.Fatalf("%+v", out)
		}
		p := out.Ports[0]
		if p.PublicPort != 6000 || p.State != state || !strings.Contains(p.Reason, "being closed") || !p.Removed || p.Database == nil || p.Database.Engine != "postgres" {
			t.Fatalf("%+v %+v", p, p.Database)
		}
	}
	a.fw.mu.Lock()
	a.fw.sendFails = true // it answers reads and takes no list
	a.fw.mu.Unlock()
	if out := must[DatabaseClosedOut](a.svcRig, "databases.close_access", m{"service": "p/db"}); out.Applied {
		t.Fatal(out)
	}
	entry("open", true)
	a.fw.failWith(errGone)
	entry("unknown", false)
	// ServerDock starts again, also where nothing can be sent: the mark is gone, and with it
	// the entry and what it refused.
	a.r.StopPorts()
	a.r.ports.sent = nil
	if err := ForgetClosingMarks(t.Context(), a.st); err != nil {
		t.Fatal(err)
	}
	a.r.enablePorts(&fakeForwarder{sendFails: true})
	if out := list(); len(out.Ports) != 0 || !out.Answered {
		t.Fatalf("%+v", out)
	}
	if open, err := DatabaseAccessOpen(t.Context(), a.st.R); err != nil || open {
		t.Fatal("still counted as open:", err)
	}
}

// Another app that takes the number before the close is confirmed is told of it.
func TestAPortTakenDuringAnUnconfirmedCloseSaysSo(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.apply()
	a.fw.mu.Lock()
	a.fw.sendFails = true
	a.fw.mu.Unlock()
	must[DatabaseClosedOut](a.svcRig, "databases.close_access", m{"service": "p/db"})
	a.create("p", "other", m{"container_port": 8080})
	must[PortChangeOut](a.svcRig, "ports.set", m{"service": "p/other", "proto": "tcp", "public_port": 6000, "container_port": 9000, "public": true})
	for _, service := range []string{"", "p/other"} {
		out := must[PortsOut](a.svcRig, "ports.list", m{"service": service})
		if len(out.Ports) != 1 || out.Ports[0].Service != "p/other" || !strings.Contains(out.Ports[0].Reason, "the last owner's close is not confirmed") {
			t.Fatalf("%q: %+v", service, out)
		}
	}
}

// The mark of an old port goes once the server takes the list, also when the database is
// open again on another.
func TestAReopenedDatabaseDropsTheOldPortsMark(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.apply()
	a.fw.mu.Lock()
	a.fw.sendFails = true
	a.fw.mu.Unlock()
	must[DatabaseClosedOut](a.svcRig, "databases.close_access", m{"service": "p/db"})
	a.fw.mu.Lock()
	a.fw.sendFails = false
	a.fw.mu.Unlock()
	must[PortChangeOut](a.svcRig, "databases.open_access", m{"service": "p/db", "public_port": 6001, "allow": []string{"192.0.2.0/24"}, "names": []string{"db.example.com"}})
	a.apply()
	out := must[PortsOut](a.svcRig, "ports.list", m{"service": "p/db"})
	if len(out.Ports) != 1 || out.Ports[0].PublicPort != 6001 || a.num(`SELECT count(*) FROM meta WHERE key LIKE 'database_port_open:%'`) != 0 {
		t.Fatalf("%+v", out)
	}
}

func TestAStaticSiteHasNoPortToOpen(t *testing.T) {
	a := newAccessRig(t)
	a.create("p", "site", m{"container_port": 8080})
	mustExec(t, a.st, `UPDATE services SET static_json = '{}' WHERE name = 'site'`)
	set := m{"service": "p/site", "proto": "tcp", "public_port": 6001, "container_port": 80, "public": true}
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "ports.set", set); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "a static site has no port to open") || a.rows() != 0 {
		t.Fatal(err)
	}
}

// A certificate authority that cannot be made opens nothing and saves nothing.
func TestNoRowWithoutACertificateAuthority(t *testing.T) {
	a := newAccessRig(t)
	a.r.PrepareDatabaseCA = func() error { return errors.New("disk full") }
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn); err == nil || !strings.Contains(err.Error(), "nothing was opened") || a.rows() != 0 {
		t.Fatal(err, a.rows())
	}
}

// The check of a database that stays unclear waits longer each time.
func TestAnUnclearCheckBacksOff(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.r.ports.first = 100 * time.Millisecond
	a.chk.set(errors.New("its access rules include other files"))
	before := a.chk.count()
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	time.Sleep(1600 * time.Millisecond) // at 0, 0.1, 0.3, 0.7 and 1.5 s
	if n := a.chk.count() - before; n < 2 || n > 5 {
		t.Fatal(n, "checks")
	}
	// A new start is checked at once, and waits the first step again.
	a.chk.set(nil)
	a.start("2026-12-24T12:00:00Z")
	a.apply()
	a.settle()
	if a.target() == "" {
		t.Fatal("not opened")
	}
}

// What was said of an unchecked database goes with its access.
func TestClosingAccessDropsItsProblem(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	a.r.ports.first = 10 * time.Millisecond
	a.chk.set(errors.New("it cannot be reached"))
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	for end := time.Now().Add(10 * time.Second); len(a.r.PortProblems()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never listed")
		}
	}
	must[DatabaseClosedOut](a.svcRig, "databases.close_access", m{"service": "p/db"})
	if p := a.r.PortProblems(); len(p) != 0 {
		t.Fatalf("%+v", p)
	}
}

// A check whose own time ran out while it waited for the route lock is still applied.
func TestAPassedCheckIsAppliedAfterAWaitForTheLock(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	was := databaseCheckBound
	databaseCheckBound = 50 * time.Millisecond
	defer func() { databaseCheckBound = was }()
	a.chk.gate = make(chan struct{})
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	a.r.lock <- struct{}{}
	free := sync.OnceFunc(a.r.release)
	defer free()
	close(a.chk.gate)
	time.Sleep(200 * time.Millisecond)
	free()
	a.settle()
	if a.target() == "" {
		t.Fatal("the verdict was lost")
	}
}

// The release of a restore's hold waits for the route lock however long that takes.
func TestAHoldIsReleasedAfterALongWaitForTheLock(t *testing.T) {
	a := newAccessRig(t)
	a.open()
	release, err := a.r.HoldDatabase(t.Context(), a.db)
	if err != nil {
		t.Fatal(err)
	}
	a.r.lock <- struct{}{}
	free := sync.OnceFunc(a.r.release)
	defer free()
	done := make(chan struct{})
	go func() { release(); close(done) }()
	time.Sleep(portApplyBound + time.Second)
	free()
	<-done
	a.settle()
	if a.target() == "" {
		t.Fatal("still held")
	}
}

// While access is open every rollback needs a person with a fresh code: an older version
// brings its variables, files and command with it, whatever the image.
func TestARollbackNeedsAPersonWhileADatabaseIsOpen(t *testing.T) {
	c := newCfgRig(t)
	// The same image, other variables: the old ones held a short password.
	v1 := c.envVersion(1, envDocVar{Name: "POSTGRES_PASSWORD", Value: "short", Secret: true})
	v2 := c.envVersion(2, envDocVar{Name: "POSTGRES_PASSWORD", Value: dbPass, Secret: true})
	c.fixture(1, snapWith(sv(v1, 1)), false)
	c.fixture(2, snapWith(sv(v2, 2)), true)
	c.pointAt(v2)
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, c.svc)
	mustExec(t, c.st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
		VALUES (?, 'tcp', 6000, 5432, 'postgres', '["192.0.2.0/24"]', 1, 1)`, c.svc)
	in := m{"service": "p/web", "to": 1}
	if _, err := c.invoke(adminTok, "services.rollback", in); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "database access from outside is open") {
		t.Fatal(err)
	}
	mustExec(t, c.st, `DELETE FROM port_forwards`)
	if _, err := c.invoke(adminTok, "services.rollback", in); err != nil {
		t.Fatal(err)
	}
}

// What was accepted and checked before the database was asked is looked at again inside
// the opening transaction.
func TestAChangeDuringTheCheckIsNotOpenedOver(t *testing.T) {
	for name, change := range map[string]func(a *accessRig){
		"a command": func(a *accessRig) {
			mustExec(a.t, a.st, `UPDATE services SET after_deploy_json = '{"command":["psql"],"timeout_s":60}' WHERE id = ?`, a.db)
		},
		"the flag":    func(a *accessRig) { mustExec(a.t, a.st, `UPDATE services SET database_open = 1 WHERE id = ?`, a.db) },
		"a new start": func(a *accessRig) { a.start("2026-12-24T11:00:00Z") },
		"variables": func(a *accessRig) {
			must[EnvSetOut](a.svcRig, "services.env_set", m{"service": "p/db", "base_version": 1, "vars": []m{{"name": "POSTGRES_PASSWORD", "value": "short", "secret": false}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAccessRig(t)
			a.chk.gate = make(chan struct{})
			got := make(chan error, 1)
			go func() {
				_, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn)
				got <- err
			}()
			for a.chk.count() == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			change(a)
			close(a.chk.gate)
			if err := <-got; !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "changed meanwhile") || a.rows() != 0 {
				t.Fatal(err, a.rows())
			}
		})
	}
}

// A password that became short closes the port, whatever refused it before.
func TestAShortPasswordKeepsTheDatabaseClosed(t *testing.T) {
	a := newAccessRig(t)
	a.r.DatabaseCheck = DatabaseCheck(a.st, testBox(t, 7), a.r.DatabaseAuthority, func(context.Context, string, string, string, string, string, string, string) error { return nil })
	a.open()
	a.settle()
	a.live("short-password")
	a.start("2026-12-24T11:00:00Z")
	a.apply()
	a.settle()
	if a.target() != "" || a.rows() != 1 || !strings.Contains(a.list()[0].Reason, "shorter than 20") {
		t.Fatal(a.target(), a.rows(), a.list())
	}
}

// Until the port is confirmed closed, removing the access does not lift the gate.
func TestTheGateHoldsUntilTheCloseIsConfirmed(t *testing.T) {
	for _, action := range []string{"databases.close_access", "ports.close"} {
		a := newAccessRig(t)
		a.open()
		a.settle()
		a.r.ports.first = time.Hour
		a.fw.mu.Lock()
		a.fw.sendFails = true
		a.fw.mu.Unlock()
		in := m{"service": "p/db"}
		if action == "ports.close" {
			in = m{"service": "p/db", "proto": "tcp", "public_port": 6000}
		}
		closing, _ := json.Marshal(in)
		if _, err := a.reg.Invoke(context.Background(), adminActor(), action, closing, actions.Options{}); err != nil {
			t.Fatal(action, err)
		}
		change := m{"service": "p/db", "after": m{"command": []string{"psql"}}}
		raw, _ := json.Marshal(change)
		if _, err := a.reg.Invoke(context.Background(), adminTok, "services.set_deploy_commands", raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "has not confirmed yet") {
			t.Fatal(action, "lifted the gate:", err)
		}
		// Raw sockets stay refused for as long.
		if open, err := DatabaseAccessOpen(t.Context(), a.st.R); err != nil || !open {
			t.Fatal(action, "not counted as open:", err)
		}
		a.fw.mu.Lock()
		a.fw.sendFails = false
		a.fw.mu.Unlock()
		a.apply()
		if open, err := DatabaseAccessOpen(t.Context(), a.st.R); err != nil || open {
			t.Fatal(action, "still counted as open:", err)
		}
		if _, err := a.reg.Invoke(context.Background(), adminTok, "services.set_deploy_commands", raw, actions.Options{}); err != nil {
			t.Fatal(action, "after the close was confirmed:", err)
		}
	}
}

// databases.create gives its service no container port: the database opens on its
// engine's own, and a port that was set wins.
func TestDatabaseAccessWithoutAContainerPort(t *testing.T) {
	a := newAccessRig(t)
	mustExec(t, a.st, `UPDATE services SET container_port = NULL WHERE id = ?`, a.db)
	var snap string
	if err := a.st.R.QueryRow(`SELECT json_set(json_remove(snapshot_json, '$.container_port'), '$.health.kind', 'running') FROM deploys WHERE id = ?`, a.deploy).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	mustExec(t, a.st, `UPDATE deploys SET status = 'superseded' WHERE id = ?`, a.deploy)
	a.deploy = addDeployWithSnap(t, a.st, a.db, 90, "succeeded", dbIP, snap)
	mustExec(t, a.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, a.deploy, a.db)
	a.start("2026-12-24T11:00:00Z")
	a.open()
	if n := a.num(`SELECT container_port FROM port_forwards`); n != 5432 {
		t.Fatalf("forwarded to port %d, want the engine's 5432", n)
	}
	if want := []string{net.JoinHostPort(dbIP, "5432")}; !slices.Equal(a.chk.calls, want) {
		t.Errorf("checked %q, want %q", a.chk.calls, want)
	}
}

// trustOps is the database's container, and a database that takes any password.
type trustOps struct {
	RunnerOps
	a *accessRig
}

func (o trustOps) ContainerList(context.Context) (agentops.ListResult, error) {
	return agentops.ListResult{Containers: []agentops.ListedContainer{{ID: cid(9), ConfiguredIP: dbIP,
		Labels: agentops.ListedLabels{Service: strconv.FormatInt(o.a.db, 10), Deploy: strconv.FormatInt(o.a.deploy, 10)}}}}, nil
}

func (o trustOps) ContainerInspect(context.Context, string) (agentops.ContainerState, error) {
	return agentops.ContainerState{ID: cid(9), Running: true, ConfiguredIP: dbIP, Owned: true,
		Labels: map[string]string{agentops.LabelService: strconv.FormatInt(o.a.db, 10), agentops.LabelDeploy: strconv.FormatInt(o.a.deploy, 10)}}, nil
}

func (o trustOps) DBCheck(context.Context, agentops.DBCheckArgs) (agentops.DBCheckResult, error) {
	return agentops.DBCheckResult{OK: true}, nil // the wrong password was accepted
}

// Plan 0044, trust condition 4: what databases.register asks of a running Postgres with a
// trust line is enough for open_access to refuse it, before it checks, stores or opens.
func TestARegisteredDatabaseThatTakesAnyPasswordIsNeverOpened(t *testing.T) {
	a := newAccessRig(t)
	rn := &Runner{cfg: RunnerConfig{DB: a.st, Box: testBox(t, 7), Ops: trustOps{a: a}}}
	open, err := rn.DatabaseOpen(context.Background(), a.db)
	if err != nil || !open {
		t.Fatal(open, err)
	}
	if got := must[ServiceOut](a.svcRig, "services.get", m{"service": "p/db"}); !got.DatabaseOpen {
		t.Error("the service does not say it")
	}
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn); err == nil || !strings.Contains(err.Error(), acceptsWrongPassword) {
		t.Fatal(err)
	}
	if _, sent := a.sent(); sent || a.rows() != 0 || a.chk.count() != 0 {
		t.Error("something was opened, stored or asked")
	}
}

// Condition 4, the case that matters: the first check could not run, so no flag stands, and
// the live check at the opening finds the database open.
func TestAnUnflaggedDatabaseThatTakesAnyPasswordIsNeverOpened(t *testing.T) {
	a := newAccessRig(t)
	a.chk.set(fmt.Errorf("a sign-in with a wrong password was not refused: %w", ErrDatabaseNotRefused))
	if _, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn); err == nil || !strings.Contains(err.Error(), "was not opened") {
		t.Fatal(err)
	}
	if _, sent := a.sent(); sent || a.rows() != 0 || a.chk.count() != 1 {
		t.Error("something was opened or stored, or the database was not asked")
	}
}

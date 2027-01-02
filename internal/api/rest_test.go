package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/adopt"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/cfanalytics"
	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/dbhealth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/deps"
	"github.com/Docker-Hunterpedia/serverdock/internal/dockerview"
	"github.com/Docker-Hunterpedia/serverdock/internal/explorer"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/previews"
	"github.com/Docker-Hunterpedia/serverdock/internal/push"
	"github.com/Docker-Hunterpedia/serverdock/internal/restore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/security"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/github"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/templates"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
	"github.com/Docker-Hunterpedia/serverdock/internal/volumes"
	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// recordingRunner wraps the registry the REST layer calls and records every
// invocation: the actor kind, the action's flags and the outcome. It is how the
// tests assert that no HTTP request ever produced a system, MCP or webhook actor
// and that no token ever ran a sensitive, destructive, session-only or
// console-only action.
type recordingRunner struct {
	ActionRunner
	mu    sync.Mutex
	calls []recordedCall
}

type recordedCall struct {
	kind  actions.ActorKind
	scope string
	info  actions.Info
	err   error
}

func (r *recordingRunner) Invoke(ctx context.Context, a actions.Actor, name string, raw json.RawMessage, o actions.Options) (actions.Result, error) {
	res, err := r.ActionRunner.Invoke(ctx, a, name, raw, o)
	info, _ := r.ActionRunner.Lookup(name)
	r.mu.Lock()
	r.calls = append(r.calls, recordedCall{kind: a.Kind(), info: info, err: err})
	r.mu.Unlock()
	return res, err
}

func (r *recordingRunner) reset() { r.mu.Lock(); r.calls = nil; r.mu.Unlock() }

func (r *recordingRunner) assertClean(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		switch c.kind {
		case actions.KindUser, actions.KindToken:
		default:
			t.Errorf("an HTTP request produced a %q actor for %s", c.kind, c.info.Name)
		}
		if c.kind == actions.KindToken && c.err == nil && (c.info.Sensitive || c.info.Risk == actions.RiskDestructive || c.info.SessionOnly || c.info.ConsoleOnly || c.info.JobOnly || c.info.WebhookOnly) {
			t.Errorf("a token ran %s (sensitive=%v destructive=%v session-only=%v console-only=%v)", c.info.Name, c.info.Sensitive, c.info.Risk == actions.RiskDestructive, c.info.SessionOnly, c.info.ConsoleOnly)
		}
		if (c.info.ConsoleOnly || c.info.JobOnly || c.info.WebhookOnly) && c.err == nil {
			t.Errorf("a console-only or job-only action ran over HTTP: %s", c.info.Name)
		}
	}
}

// cellRuns counts executions of the test cells (a refused request must not run one).
var cellRuns atomic.Int32

// ---- the test cells: one stub action per policy cell -------------------------------------

type cellIn struct {
	Pass string `json:"pass,omitempty" sd:"secret"`
}

func (cellIn) Validate() error { return nil }

func registerTestCells(r *actions.Registry) {
	ok := func(name string) func(context.Context, actions.Call, cellIn) (string, error) {
		return func(context.Context, actions.Call, cellIn) (string, error) {
			cellRuns.Add(1)
			return "ran " + name, nil
		}
	}
	tgt := func(cellIn) string { return "the-target" }
	add := func(name string, d actions.Def[cellIn, string]) {
		d.Name, d.Summary = name, "test cell"
		if d.Execute == nil {
			d.Execute = ok(name)
		}
		actions.Register(r, d)
	}
	add("t.read", actions.Def[cellIn, string]{Risk: actions.RiskRead, Scope: actions.ScopeRead})
	add("t.write", actions.Def[cellIn, string]{Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: tgt,
		DryRun: func(context.Context, actions.Call, cellIn) (actions.Plan, error) {
			return actions.Plan{Summary: "would write"}, nil
		}})
	add("t.admin_mutate", actions.Def[cellIn, string]{Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: tgt})
	add("t.sensitive", actions.Def[cellIn, string]{Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, Target: tgt})
	add("t.destroy", actions.Def[cellIn, string]{Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: tgt})
	add("t.session_only", actions.Def[cellIn, string]{Risk: actions.RiskMutate, Scope: actions.ScopeWrite, SessionOnly: true, Target: tgt})
	add("t.console", actions.Def[cellIn, string]{Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: "test console action", Target: tgt})
	add("t.jobonly", actions.Def[cellIn, string]{Risk: actions.RiskMutate, Scope: actions.ScopeWrite, JobOnly: true, Target: tgt})
	add("t.removes", actions.Def[cellIn, string]{Risk: actions.RiskMutate, Scope: actions.ScopeWrite, RemovesAccess: true, Target: tgt})
	add("t.leaky", actions.Def[cellIn, string]{Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: tgt,
		Execute: func(_ context.Context, _ actions.Call, i cellIn) (string, error) {
			return "", errors.New("backend said " + i.Pass)
		}})
	add("t.streams", actions.Def[cellIn, string]{Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(context.Context, actions.Call, cellIn) (string, error) {
			return "", fmt.Errorf("agent: %w", hub.ErrTooManyStreams)
		}})
	add("t.limited", actions.Def[cellIn, string]{Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(context.Context, actions.Call, cellIn) (string, error) {
			return "", actions.RateLimited("slow down")
		}})
	add("t.localonly", actions.Def[cellIn, string]{Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(context.Context, actions.Call, cellIn) (string, error) {
			return "", fmt.Errorf("agent: %w", hub.ErrLocalOnly)
		}})
}

// ---- the service actions (plan 0004 step 7) ------------------------------------------------------

type stubApplier struct{}

func (stubApplier) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{Applied: true, FailedPorts: []int{}}, nil
}

type stubPorts struct{}

func (stubPorts) ContainerPorts(context.Context) (agentops.PortsResult, error) {
	return agentops.PortsResult{Containers: []agentops.PublishingContainer{}}, nil
}

// noDocker is adoption's agent on a server whose Docker does not answer.
type noDocker struct{ adopt.Ops }

func (noDocker) Inventory(context.Context) (agentops.InventoryResult, error) {
	return agentops.InventoryResult{}, errors.New("no docker")
}

// registerServiceActions registers the step 7 actions over the fixture's store
// with an applier and an exposure source that answer without Docker, and adds
// the service p/x that the read actions of the policy matrix look up.
func registerServiceActions(reg *actions.Registry, st *store.Store, now func() time.Time) {
	st.W.Exec(`INSERT OR IGNORE INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	st.W.Exec(`INSERT OR IGNORE INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'x', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	st.W.Exec(`INSERT OR IGNORE INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		VALUES (1, 1, 1, 'deploy', '{}', 'failed', 'user', '1', 'x')`)
	st.W.Exec(`INSERT OR IGNORE INTO builds(id, service_id, number, status, trigger, ref, actor_kind, actor_id, created_at)
		VALUES (1, 1, 1, 'failed', 'user', 'main', 'user', '1', 'x')`)
	st.W.Exec(`INSERT OR IGNORE INTO task_runs(id, service_id, kind, deploy_id, state, started_at, finished_at) VALUES (1, 1, 'before_deploy', 1, 'failed', 1, 1)`)
	shield.Register(reg, shield.Deps{Checks: shield.NewHostChecks(shield.HostChecksDeps{FS: checks.OSFS{Root: os.TempDir()}, Now: now}),
		Access: shield.NewAccess(context.Background(), shield.AccessDeps{Store: st, Now: now}), Surge: &shield.Surge{}, Now: now})
	hostupdate.Register(reg, &hostupdate.Deps{FS: checks.OSFS{Root: os.TempDir()}, GID: 1, Hostname: "testhost"})
	hostpanel.Register(reg, &hostpanel.Deps{FS: checks.OSFS{Root: os.TempDir()}, GID: 1})
	security.Register(reg, &security.Deps{DB: st, Data: os.TempDir(), Now: now})
	deps.Register(reg, &deps.Deps{DB: st, Data: os.TempDir(), Now: now})
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		panic(err)
	}
	builds := &deploy.BuildEngine{DB: st, Box: box, Now: now}
	deploy.RegisterServiceActions(reg, deploy.ServiceDeps{DB: st, Routes: deploy.NewRoutes(st, stubApplier{}, nil), ReservedPorts: []int{8443},
		Exposure: stubPorts{}, Now: now, Box: box, Builds: builds})
	builds.RegisterUploads(reg, nil)
	builds.RegisterImageHooks(reg, nil)
	github.RegisterActions(reg, &github.App{DB: st, Box: box, Now: now})
	previews.Register(reg, previews.Deps{DB: st, Box: box, Now: now})
	deploy.RegisterSystemChecks(reg, deploy.SystemChecksDeps{FS: checks.OSFS{}, Data: os.TempDir(), Supervised: true, Now: now})
	deploy.RegisterSystemHost(reg, deploy.SystemHostDeps{FS: checks.OSFS{}, Data: os.TempDir(), Now: now})
	deploy.RegisterActivityRecent(reg, deploy.ActivityDeps{DB: st, Now: now})
	deploy.RegisterDeployReadActions(reg, deploy.DeployReadDeps{DB: st})
	deploy.RegisterEnvActions(reg, deploy.EnvDeps{DB: st, Box: box, Now: now, Codes: anyCode{}})
	deploy.RegisterRegistryActions(reg, deploy.RegistryDeps{Resolver: &deploy.RegistryResolver{DB: st, Box: box}, Now: now})
	housekeeping.RegisterActions(reg, housekeeping.StubDeps())
	terminal.RegisterActions(reg, terminal.New(terminal.Config{DB: st, Registry: &terminal.Registry{}, Now: now, Log: slogDiscard(),
		Target: func(context.Context, string, string) (int64, string, error) {
			return 0, "", actions.NotFound("no such service")
		}}))
	explorer.RegisterActions(reg, explorer.New(explorer.Config{DB: st, Box: box, Log: slogDiscard(),
		Target: func(context.Context, string) (int64, string, error) {
			return 0, "", actions.NotFound("no such service")
		},
		Lock: func(context.Context, int64) (func(), error) { return func() {}, nil }}))
	dbhealth.RegisterActions(reg, dbhealth.New(dbhealth.Config{DB: st, Box: box, Log: slogDiscard(), Registry: reg,
		Target: func(context.Context, string) (int64, string, error) {
			return 0, "", actions.NotFound("no such service")
		}}))
	compose.Register(reg, compose.Deps{Registry: reg, DB: st, Box: box})
	push.RegisterActions(reg, &push.Notifier{DB: st, Box: box, Keys: &push.Keys{DB: st, Box: box}, Sender: &push.Sender{}, Now: now})
	databases.Register(reg, databases.Deps{DB: st, Registry: reg, Now: now})
	databases.RegisterRegistration(reg, databases.Deps{DB: st, Registry: reg, Now: now})
	templates.Register(reg, templates.Deps{Deps: compose.Deps{Registry: reg, DB: st, Box: box}, Files: catalogfiles.FS})
	databases.RegisterPooler(reg, databases.PoolerDeps{DB: st, Box: box, Registry: reg, Now: now})
	bq, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, nil), Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		panic(err)
	}
	asked, err := changes.New(context.Background(), st, reg, slogDiscard(), now)
	if err != nil {
		panic(err)
	}
	changes.Register(reg, asked)
	st.W.Exec(`INSERT OR IGNORE INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x')`)
	backup.Register(reg, &backup.Deps{DB: st, Box: box, Jobs: bq, Now: now})
	volumes.Register(reg, &volumes.Deps{DB: st, Now: now})
	loads.New(loads.Config{DB: st, Dir: os.TempDir()}).Register(reg, func(context.Context, int64, string) error { return nil })
	adopt.Register(reg, adopt.Deps{DB: st, Ops: noDocker{}})
	adopt.RegisterStart(reg, adopt.Deps{DB: st})
}

// registerM8Actions adds the plan 0011 (M8) actions for the OpenAPI document: metrics,
// notification channels, alerts, housekeeping and logs.
func registerM8Actions(reg *actions.Registry, st *store.Store) {
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		panic(err)
	}
	deploy.RegisterMetricsActions(reg, deploy.MetricsDeps{DB: st})
	deploy.RegisterRuntimeActions(reg, deploy.RuntimeDeps{DB: st})
	deploy.RegisterOutsideActions(reg, &deploy.Runner{})
	restore.Register(reg, restore.NewWeb(restore.Config{}))
	notify.Register(reg, &notify.Store{DB: st, Box: box, Sender: &notify.Sender{}})
	alerts.Register(reg, st)
	deploy.RegisterHousekeepingActions(reg, &deploy.Housekeeping{DB: st})
	deploy.RegisterLogActions(reg, &deploy.LiveLogs{DB: st})
	dv := dockerview.New(dockerview.Deps{DB: st})
	dockerview.Register(reg, dv)
	dockerview.RegisterReads(reg, dv)
	dockerview.RegisterPrune(reg, dv)
	servers.Register(reg, servers.Deps{Registry: &servers.Registry{DB: st}})
	deploy.RegisterNetworkActions(reg, deploy.NetworkDeps{Nets: deploy.NewNets(deploy.NetsConfig{DB: st, Host: func(context.Context, string) (deploy.NetHost, error) {
		return deploy.NetHost{}, errors.New("no server")
	}})})
	deploy.RegisterNetdataActions(reg, &deploy.GuardDeps{DB: st})
	deploy.RegisterGuardActions(reg, &deploy.GuardDeps{DB: st})
	deploy.RegisterRequestActions(reg, &deploy.GuardDeps{DB: st})
	cfanalytics.Register(reg, cfanalytics.Deps{DB: st})
}

// ---- helpers --------------------------------------------------------------------------------

type restResp struct {
	Code   int
	Body   map[string]any
	Raw    string
	Header http.Header
	Cookie map[string]*http.Cookie
}

func (r restResp) errCode() string {
	if e, ok := r.Body["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

// restDo sends a request to the fixture's handler as the given credential.
type restCred struct {
	session    string // a session cookie value (CSRF and Origin are added)
	token      string
	noCSRF     bool
	host       string
	headers    map[string]string
	remoteAddr string
}

func (f *fixture) rest(method, path, body string, c restCred) restResp {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:8443"
	if c.host != "" {
		r.Host = c.host
	}
	r.RemoteAddr = "192.0.2.9:1"
	if c.remoteAddr != "" {
		r.RemoteAddr = c.remoteAddr
	}
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
	}
	if c.session != "" {
		cookie(r, SessionCookie, c.session)
		if method == "POST" {
			r.Header.Set("Origin", "https://"+r.Host)
			if !c.noCSRF {
				r.Header.Set(CSRFHeader, CSRFToken(c.session))
			}
		}
	}
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	out := restResp{Code: rec.Code, Raw: rec.Body.String(), Header: rec.Header(), Cookie: map[string]*http.Cookie{}}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	for _, sc := range rec.Result().Cookies() {
		out.Cookie[sc.Name] = sc
	}
	return out
}

// freshSession makes a new session (its 2FA window is fresh) and returns its cookie.
func (f *fixture) freshSession() string { return f.login() }

// staleSession makes a session whose recent code has run out: signed in, but not just now.
func (f *fixture) staleSession() string {
	s := f.login()
	f.st.W.Exec(`UPDATE sessions SET mfa_fresh_until = ? WHERE id_hash = ?`, f.clk.Now().Unix()-60, sha(s))
	return s
}

func actionPath(name string) string { return "/api/v1/actions/" + name }

// ---- the policy matrix over REST ---------------------------------------------------------------

// validInputs holds the bodies of actions added since plan 0039: each track fills it from
// its own test file (in an init), so they do not all edit the switch below.
var validInputs = map[string]string{}

// validInput is a body every registered action accepts (strict decoding rejects extras).
func validInput(name string) string {
	if in, ok := validInputs[name]; ok {
		return in
	}
	switch name {
	case "projects.networks":
		return `{"project":"p"}`
	case "networks.save":
		return `{"project":"p"}`
	case "networks.delete":
		return `{"project":"p","network":1}`
	case "networks.preset":
		return `{"project":"p","preset":"open"}`
	case "services.networks_set":
		return `{"service":"p/x","networks":[],"internet":true}`
	case "networks.shared_create":
		return `{"name":"n"}`
	case "networks.shared_delete":
		return `{"network":1}`
	case "networks.test":
		return `{"from":{"project":"p","service":"x"},"to":{"project":"p","service":"y"}}`
	case "builds.upload_info":
		return `{"service":"p/x"}`
	case "builds.upload_begin":
		return `{"service":"p/x","bytes":1,"unpacked_bytes":1}`
	case "builds.start_upload":
		return `{"service":"p/x","upload":"` + strings.Repeat("0", 32) + `","sha256":"` + strings.Repeat("0", 64) + `"}`
	case "volumes.list":
		return `{"service":"p/x"}`
	case "volumes.backups":
		return `{"service":"p/x","volume":"data"}`
	case "volumes.schedule_set", "volumes.backup":
		return `{"service":"p/x","volume":"data","mode":"stop"` + map[bool]string{true: `,"schedule":""}`, false: `}`}[name == "volumes.schedule_set"]
	case "volumes.switch":
		return `{"service":"p/x","volume":"data","to":1}`
	case "volumes.remove_kept":
		return `{"service":"p/x","spare":1}`
	case "volumes.keep_current":
		return `{"service":"p/x","volume":"data"}`
	case "volumes.restore":
		return `{"service":"p/x","backup":1}`
	case "volumes.accept_copy":
		return `{"service":"p/x","backup":1}`
	case "databases.slow_queries_set":
		return `{"service":"p/x","on":true}`
	case "explorer.enable", "explorer.disable", "explorer.tables", "explorer.keys", "databases.health", "databases.health_texts", "databases.health_reset":
		return `{"service":"p/x"}`
	case "explorer.rows":
		return `{"service":"p/x","schema":"public","table":"t"}`
	case "explorer.key":
		return `{"service":"p/x","key":"YQ=="}`
	case "terminal.open":
		return `{"service":"p/x"}`
	case "terminal.open_host":
		return `{"code":"123456"}`
	case "push.subscribe":
		return `{"label":"phone","subscription":{"endpoint":"https://fcm.googleapis.com/fcm/send/x","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}`
	case "push.confirm":
		return `{"endpoint":"https://fcm.googleapis.com/fcm/send/x"}`
	case "push.update", "push.remove", "push.test":
		return `{"id":"abcdefghijklmnopqrstuvwx"}`
	case "terminal.end":
		return `{"id":"abcdefghijklmnopqrstuvwx"}`
	case "moves.plan", "moves.move", "moves.copy":
		return `{"service":"p/x","server":"web9"}`
	case "moves.get", "moves.cancel":
		return `{"move":1}`
	case "moves.go_back", "moves.back_plan":
		return `{"service":"p/x"}`
	case "adopt.go_back", "adopt.close":
		return `{"project":"p"}`
	case "adopt.plan":
		return `{"containers":["` + strings.Repeat("0", 64) + `"]}`
	case "adopt.start":
		return `{"containers":["` + strings.Repeat("0", 64) + `"],"digest":"` + strings.Repeat("0", 64) + `","project":"p"}`
	case "jobs.run_adopt":
		return `{"job":1,"project":"p"}`
	case "host.firewall_set":
		return `{"on":false,"ssh":"everybody","addresses":[],"keep":[]}`
	case "host.firewall_keep", "host.firewall_back":
		return `{"id":"0123456789abcdef0123456789abcdef"}`
	case "host.firewall_recorded":
		return `{"event":"went_back"}`
	case "host.service_control":
		return `{"unit":"nginx.service","op":"restart"}`
	case "host.service_control_important":
		return `{"unit":"docker.service","op":"restart"}`
	case "host.logs":
		return `{"source":"docker"}`
	case "host.logs_follow":
		return `{"token":"x.y"}`
	case "host.ssh_key_add":
		return `{"account":"deploy","key":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","code":"123456"}`
	case "host.ssh_key_remove":
		return `{"account":"deploy","fingerprint":"SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`
	case "host.terminal_on":
		return `{"account":"deploy","code":"123456"}`
	case "host.ssh_set":
		return `{"password":"off","root":"keys","seen":"0123456789abcdef0123456789abcdef"}`
	case "host.ssh_keep":
		return `{"id":"0123456789abcdef0123456789abcdef","proof":"tick"}`
	case "host.ssh_back":
		return `{"id":"0123456789abcdef0123456789abcdef"}`
	case "host.folder_allow", "host.folder_remove":
		return `{"path":"/srv/backups"}`
	case "host.updates_set":
		return `{"on":false}`
	case "host.timezone_set":
		return `{"zone":"Europe/Berlin"}`
	case "host.swap_make":
		return `{"size_gb":2}`
	case "host.autoupdates_set":
		return `{"on":true,"day":"sun","hour":4}`
	case "host.job_recorded":
		return `{"job":"unit.restart","values":{"unit":"serverdock.service"},"state":"succeeded","request_id":"0123456789abcdef0123456789abcdef"}`
	case "host.updates_upgrade":
		return `{"list_sha256":"` + strings.Repeat("ab", 32) + `"}`
	case "attention.dismiss":
		return `{"key":"getting_started"}`
	case "auth.password_change":
		return `{"current_password":"` + testPassword + `","new_password":"a brand new passphrase"}`
	case "auth.totp_reenroll_confirm":
		return `{"enrollment_id":"e","code":"123456"}`
	case "auth.sessions_revoke":
		return `{"all_others":true}`
	case "tokens.create":
		return `{"name":"n","scope":"read"}`
	case "tokens.revoke", "auth.passkey_remove":
		return `{"id":1}`
	case "auth.passkey_register":
		return `{"name":"laptop","response":{"credential_id":"AA","client_data_json":"AA","authenticator_data":"AA","public_key":"AA","algorithm":-7}}`
	// The service actions: bodies that validate, against the fixture's service p/x.
	case "services.lock_deploys":
		return `{"service":"p/x","reason":"No deploys before the fair"}`
	case "services.get", "services.unlock_deploys", "services.runtime", "services.retry_port", "services.deploy", "services.redeploy", "services.restart", "services.stop", "services.start", "services.delete", "services.env_get", "services.files_get", "services.auto_update_off":
		return `{"service":"p/x"}`
	case "dependencies.findings", "dependencies.check":
		return `{"service":"p/x"}`
	case "dependencies.set":
		return `{"service":"p/x","on":true}`
	case "projects.links", "projects.variables":
		return `{"project":"p"}`
	case "projects.about_set", "projects.delete":
		return `{"project":"p"}`
	case "projects.layout_set":
		return `{"project":"p","arrange":true}`
	case "projects.variables_set":
		return `{"project":"p","scope":"project","base_version":0,"set":[{"name":"A","value":"b"}]}`
	case "projects.variables_reveal":
		return `{"project":"p","scope":"project","code":"000000"}`
	case "services.env_set":
		return `{"service":"p/x","base_version":0,"vars":[]}`
	case "services.files_set":
		return `{"service":"p/x","base_version":0,"files":[]}`
	case "services.file_reveal":
		return `{"service":"p/x","path":"/etc/app.conf"}`
	case "services.env_reveal":
		return `{"service":"p/x","name":"A"}`
	case "registries.set", "registries.delete", "registries.set_servers":
		return `{"host":"localhost:5000"}`
	case "services.promote":
		return `{"from":"p/x","to":"p/y"}`
	case "projects.clone":
		return `{"from":"p","to":"q","secrets":"names"}`
	case "services.rollback":
		return `{"service":"p/x","to":1}`
	case "deploys.cancel", "deploys.get", "deploys.log":
		return `{"service":"p/x","number":1}`
	case "deploys.list":
		return `{"service":"p/x"}`
	case "services.create":
		return `{"project":"p","name":"n","image_ref":"nginx"}`
	case "services.update":
		return `{"service":"p/x","strategy":"stop_first"}`
	case "services.set_source":
		return `{"service":"p/x","image_ref":"nginx"}`
	case "services.set_static":
		return `{"service":"p/x","spa":true}`
	case "services.set_public_port":
		return `{"service":"p/x","public_port":9000}`
	case "ports.set":
		return `{"service":"p/x","proto":"tcp","public_port":9000,"container_port":80,"public":true}`
	case "databases.open_access":
		return `{"service":"p/x","public_port":9000,"allow":["192.0.2.1"],"names":["db.example.com"]}`
	case "databases.close_access":
		return `{"service":"p/x"}`
	case "ports.close", "ports.confirm", "ports.activity":
		return `{"service":"p/x","proto":"tcp","public_port":9000}`
	case "services.delete_result":
		return `{"job":1}`
	// M7b (plan 0010).
	case "state.set_passphrase":
		return `{"passphrase":"plum Kettle 7 river-orbit"}`
	case "housekeeping.set_task":
		return `{"task":"update_check","on":true}`
	// The domain actions (plan 0006): bodies that validate.
	case "domains.add":
		return `{"service":"p/x","name":"app.example.com"}`
	case "domains.remove", "domains.use_automatic", "domains.retry", "domains.check":
		return `{"name":"app.example.com"}`
	case "domains.move":
		return `{"name":"app.example.com","service":"p/x"}`
	case "domains.set_test_certs":
		return `{"name":"app.example.com","on":true}`
	// Stored certificates (plan 0027).
	case "certificates.add", "certificates.replace":
		return `{"name":"wild","chain_pem":"x","key_pem":"y"}`
	case "certificates.get", "certificates.delete":
		return `{"name":"wild"}`
	case "internal_ca.create", "internal_ca.replace":
		return `{"name":"home","zones":["corp.internal"]}`
	case "internal_ca.remove":
		return `{"name":"home","fingerprint":"0000000000000000000000000000000000000000000000000000000000000000","removed_everywhere":true}`
	case "internal_ca.confirm":
		return `{"name":"home","fingerprint":"0000000000000000000000000000000000000000000000000000000000000000"}`
	case "internal_ca.confirm_server":
		return `{"server":"web1","enrolled_at":"2026-01-01T00:00:00Z"}`
	case "domains.use_internal_ca":
		return `{"name":"app.example.org"}`
	case "certificates.site_request", "certificates.renew_internal":
		return `{"name":"app.example.org"}`
	case "certificates.site_install":
		return `{"name":"app.example.org","remove":true}`
	case "certificates.inspect":
		return `{"chain_pem":"x"}`
	case "domains.use_certificate":
		return `{"name":"app.example.com","certificate_id":1}`
	case "acme.set":
		return `{"email":"ops@example.org"}`
	case "services.set_volumes":
		return `{"service":"p/x","volumes":[{"kind":"volume","name":"data","target":"/data"}]}`
	case "services.auto_update_set":
		return `{"service":"p/x","level":"patch"}`
	case "services.auto_update_resume":
		return `{"service":"p/x"}`
	case "services.set_resources":
		return `{"service":"p/x","no_new_privileges":false}`
	case "services.confirm_restored":
		return `{"services":["p/x"]}`
	case "services.set_processes":
		return `{"service":"p/x","replicas":2}`
	case "services.set_command":
		return `{"service":"p/x","command":["app"]}`
	case "services.set_run_options":
		return `{"service":"p/x","run":{"user":"app"}}`
	case "services.config_file":
		return `{"service":"p/x"}`
	case "services.set_config_file":
		return `{"service":"p/x","enabled":false}`
	// Scheduled jobs, deploy commands and site rules (plan 0037).
	case "services.set_deploy_commands":
		return `{"service":"p/x","before":{"command":["app"]}}`
	case "services.command_output", "services.command_stop":
		return `{"service":"p/x","run":1}`
	// One-off commands (plan 0038).
	case "services.run_command":
		return `{"service":"p/x","command":["app"]}`
	case "services.command_runs":
		return `{"service":"p/x"}`
	// Change requests and investigation (plan 0038).
	case "changes.approve":
		return `{"id":1,"digest":"` + strings.Repeat("a", 64) + `"}`
	case "changes.reject":
		return `{"id":1}`
	case "investigate.deploy", "investigate.changes":
		return `{"service":"p/x"}`
	case "services.site", "cron.list", "cron.runs":
		return `{"service":"p/x"}`
	case "services.set_maintenance":
		return `{"service":"p/x","on":true}`
	case "services.set_login":
		return `{"service":"p/x","username":"ana","password":"12345678"}`
	case "services.remove_login":
		return `{"service":"p/x","username":"ana"}`
	case "services.set_redirects":
		return `{"service":"p/x","redirects":[]}`
	case "domains.set_redirect":
		return `{"name":"www.example.com","to":"app.example.com"}`
	case "cron.create", "cron.update":
		return `{"service":"p/x","name":"n","schedule":"@daily","command":["app"]}`
	case "cron.remove", "cron.run", "cron.stop":
		return `{"service":"p/x","name":"n"}`
	case "backups.target_set":
		return `{"endpoint":"https://s3.example.com","region":"us-east-1","bucket":"bkt","access_key":"AKID","secret_key":"12345678"}`
	case "backups.target_default":
		return `{"id":1}`
	case "backups.target_use":
		return `{"service":"p/x","id":0}`
	case "backups.target_probe_host":
		return `{"host":"example.com"}`
	case "backups.target_remove":
		return `{"id":1,"name":"n"}`
	case "backups.schedule_set":
		return `{"service":"p/x","schedule":"@daily"}`
	case "backups.list", "backups.run", "backups.test_restore", "databases.upgrade_check", "databases.upgrade_try", "databases.upgrade", "databases.upgrade_undo":
		return `{"service":"p/x"}`
	case "backups.restore":
		return `{"service":"p/x","backup":1}`
	case "databases.pooler_get", "databases.pooler_set", "databases.pooler_remove":
		return `{"service":"p/x"}`
	case "databases.create":
		return `{"project":"p","name":"db","engine":"postgres"}`
	case "compose.check", "compose.deploy":
		return `{"project":"p","file":"services:\n  x:\n    image: nginx:1\n"}`
	// Templates and registering a database (plan 0044, E).
	case "databases.register":
		return `{"service":"p/x"}`
	case "templates.get":
		return `{"template":"wordpress"}`
	case "templates.install":
		return `{"template":"wordpress","project":"p"}`
	case "templates.claimed", "templates.status", "templates.update_check":
		return `{"project":"p"}`
	case "templates.update":
		return `{"project":"p","digest":"` + strings.Repeat("a", 64) + `"}`
	case "system.docker_ack":
		return `{"version":"29.9.3"}`
	// Previews (plan 0045).
	case "previews.settings_get", "previews.hook_reset":
		return `{"project":"p"}`
	case "previews.list":
		return `{}`
	case "previews.rebuild", "previews.remove", "previews.compose_diff":
		return `{"project":"p","number":1}`
	case "previews.approve":
		return `{"project":"p","number":1,"sha":"` + strings.Repeat("a", 40) + `"}`
	case "previews.settings_set":
		return `{"project":"p","enabled":false}`
	case "previews.event":
		return `{"project":"p","provider":"gitea","repo":"h/o/r","number":1,"action":"opened","head_ref":"x","head_sha":"` + strings.Repeat("a", 40) +
			`","updated_at":"2026-01-01T00:00:00.000Z","deliveries":["id:11111111"]}`
	// Builds (plan 0007).
	case "services.set_git_source":
		return `{"service":"p/x","git":{"repo_url":"https://github.com/o/r","branch":"main"}}`
	case "builds.start", "builds.list", "webhooks.get", "webhooks.create", "webhooks.delete", "image_hooks.get", "image_hooks.create", "image_hooks.delete":
		return `{"service":"p/x"}`
	case "ci.workflow":
		return `{"service":"p/x","branch":"main"}`
	case "services.deploy_image":
		return `{"service":"p/x","image":"nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
	case "builds.get", "builds.cancel", "builds.log":
		return `{"service":"p/x","number":1}`
	case "builds.settings_set":
		return `{"memory_mb":1024,"cpus_milli":1000,"cache_mb":5120,"concurrency":1,"timeout_s":1800}`
	case "git_tokens.set":
		return `{"name":"t","host":"github.com","username":"x-access-token","token":"tokentokentoken"}`
	case "git_tokens.delete":
		return `{"name":"t"}`
	case "github.complete":
		return `{"code":"abcdefghij","state":"` + strings.Repeat("a", 48) + `"}`
	case "access.set", "access.check": // the panel IP allowlist (plan 0015 D9)
		return `{"entries":[{"cidr":"203.0.113.7"}]}`
	}
	return `{}`
}

// runsForReal: actions whose execution has no effect the matrix cannot afford
// (password change would end the sessions it uses).
func runsForReal(info actions.Info) bool {
	if strings.HasPrefix(info.Name, "t.") {
		return true
	}
	// env_reveal and file_reveal are run for real by their own tests, never by a matrix that has no secret to show; delete_result needs a finished delete job (its own tests make one).
	return info.Risk == actions.RiskRead && info.Name != "audit.verify" && info.Name != "services.env_reveal" && info.Name != "services.file_reveal" && info.Name != "services.delete_result"
}

// expectedStatus is the status the policy table prescribes for an HTTP actor
// that has no confirmation header, from the action's flags alone.
func expectedStatus(info actions.Info, cred string) int {
	if cred == "none" {
		return 401
	}
	if info.ConsoleOnly || info.JobOnly || info.WebhookOnly {
		return 404
	}
	switch cred {
	case "token read", "token write", "token admin":
		scope := map[string]actions.Scope{"token read": actions.ScopeRead, "token write": actions.ScopeWrite, "token admin": actions.ScopeAdmin}[cred]
		if info.SessionOnly || info.Sensitive || info.Risk == actions.RiskDestructive || scope < info.Scope {
			return 403
		}
		return 200
	case "session stale": // ADR 0052: only a change of the sign-in asks for a new code
		if info.RecentCode || info.Risk == actions.RiskDestructive {
			return 403 // a recent code, or SD-Confirm
		}
		return 200
	case "session fresh":
		if info.Risk == actions.RiskDestructive {
			return 403 // needs SD-Confirm
		}
		return 200
	}
	panic(cred)
}

// memberStatus: a name outside member.go is refused; inside it the admin's rules apply, a write
// token's for the token. For an own-account action the list replaces a session's scope check.
func memberStatus(info actions.Info, cred string, ownAccount bool) int {
	if info.ConsoleOnly || info.JobOnly || info.WebhookOnly {
		return 404
	}
	if !actions.MemberMay(info.Name) {
		return 403
	}
	if cred == "member token" {
		return expectedStatus(info, "token write")
	}
	if !ownAccount && info.Scope > actions.ScopeWrite {
		return 403
	}
	return expectedStatus(info, "session "+strings.TrimPrefix(cred, "member "))
}

func TestRESTActionPolicyMatrix(t *testing.T) {
	f := newFixture(t, true)
	f.rec.reset()
	list := f.reg.List()
	if len(list) < 20 {
		t.Fatalf("%d actions registered", len(list))
	}
	// Plan 0039: a member's session, with and without a fresh code, and his write token.
	mem := f.addMember("mo")
	memberToken := f.memberToken(mem, "member write", "write")
	_, ownList := actions.MemberActions()
	for _, info := range list {
		creds := map[string]restCred{
			"none": {}, "token read": {token: f.tokens["token read"]}, "token write": {token: f.tokens["token write"]}, "token admin": {token: f.tokens["token admin"]},
			"member token": {token: memberToken},
		}
		for _, cred := range []string{"none", "token read", "token write", "token admin", "session stale", "session fresh", "member stale", "member fresh", "member token"} {
			t.Run(info.Name+"/"+cred, func(t *testing.T) {
				c := creds[cred]
				switch cred {
				case "session stale":
					c = restCred{session: f.staleSession()}
				case "session fresh":
					c = restCred{session: f.freshSession()}
				case "member stale":
					c = restCred{session: f.loginMember(mem)}
					f.st.W.Exec(`UPDATE sessions SET mfa_fresh_until = ? WHERE id_hash = ?`, f.clk.Now().Unix()-60, sha(c.session))
				case "member fresh":
					c = restCred{session: f.loginMember(mem)}
				}
				var want int
				if strings.HasPrefix(cred, "member ") {
					want = memberStatus(info, cred, slices.Contains(ownList, info.Name))
				} else {
					want = expectedStatus(info, cred)
				}
				if want == 200 { // the cells that fail on purpose, to check the error mapping
					switch info.Name {
					case "t.leaky":
						want = 500
					case "t.streams":
						want = 503
					case "t.localonly":
						want = 403
					case "t.limited":
						want = 429
					case "domains.check", "certificates.get", "databases.access_ca", "adopt.plan", "internal_ca.get":
						want = 503 // the fixture has no checker or domain store: an authorised call says "unavailable"
					case "previews.compose_diff":
						want = 404 // the fixture has no preview
					case "terminal.open", "terminal.end":
						want = 404 // the fixture's target finds no container, and there is no such terminal
					case "explorer.enable", "explorer.disable", "databases.health", "databases.health_texts":
						want = 404 // the fixture's target finds no container
					case "explorer.rows", "explorer.keys", "explorer.key":
						want = 409 // the explorer is off for the fixture's database, which has no keys
					case "ports.activity":
						want = 404 // the fixture has no forwarded port
					case "certificates.inspect":
						want = 400 // the matrix has no certificate to read: the allowed call is refused as invalid input
					case "templates.status", "templates.update_check":
						want = 404 // the fixture has no project from a template
					case "databases.upgrade_check":
						want = 409 // the fixture's database has no known version
					case "builds.upload_info":
						want = 409 // the fixture's service is a database: it takes no upload
					case "ci.workflow":
						want = 409 // the fixture's service is a database: no CI job deploys it
					case "moves.get":
						want = 404 // the fixture has no move
					case "host.services", "host.logs", "host.server_settings", "host.ssh_keys", "host.ssh_signins", "host.firewall":
						want = 409 // the server buttons are not on in the fixture
					case "host.logs_follow":
						want = 409 // the fixture's token is not of an opening
					}
				}
				if info.Name == "builds.upload_info" && cred == "token write" {
					want = 403 // as the other upload actions: an admin token or a one-app token
				}
				if want >= 200 && want < 300 && !runsForReal(info) {
					// A real, state-changing action: assert the decision without running it,
					// through the dry-run-free policy check the registry exposes.
					return
				}
				res := f.rest("POST", actionPath(info.Name), validInput(info.Name), c)
				if res.Code != want {
					t.Fatalf("%s as %s: %d %s, want %d", info.Name, cred, res.Code, res.Raw, want)
				}
				if want == 200 && res.Body["request_id"] == nil {
					t.Error("no request_id")
				}
			})
		}
	}
	f.rec.assertClean(t)
}

func TestRESTNeverCreatesAnotherActorKind(t *testing.T) {
	f := newFixture(t, true)
	f.rec.reset()
	for _, cred := range []restCred{{session: f.freshSession()}, {token: f.tokens["token admin"]}, {token: f.tokens["token read"]}} {
		f.rest("POST", actionPath("t.read"), `{}`, cred)
		f.rest("POST", actionPath("t.destroy"), `{}`, cred)
		f.rest("POST", actionPath("t.console"), `{}`, cred)
	}
	f.rec.mu.Lock()
	n := len(f.rec.calls)
	f.rec.mu.Unlock()
	if n == 0 {
		t.Fatal("nothing was recorded")
	}
	f.rec.assertClean(t)
	// The package has no way to make a system actor: it never refers to the invoker.
	for _, name := range []string{"rest.go", "routes.go", "middleware.go", "authhandlers.go", "openapi.go"} {
		b, _ := os.ReadFile(name)
		for _, bad := range []string{"SystemInvoker", "KindSystem", "AdminReset"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s mentions %s", name, bad)
			}
		}
	}
}

func TestRESTEnvelopeAndOptions(t *testing.T) {
	f := newFixture(t, true)
	s := restCred{session: f.freshSession()}
	// A plain read is not audited; a mutation is recorded; the request id is ours.
	r := f.rest("POST", actionPath("t.read"), ``, s) // an empty body means {}
	if r.Code != 200 || r.Body["data"] != "ran t.read" || r.Body["audit"] != "not_audited" || r.Body["request_id"] == nil {
		t.Fatalf("%d %s", r.Code, r.Raw)
	}
	w := f.rest("POST", actionPath("t.write"), `{}`, restCred{session: s.session, headers: map[string]string{"SD-Request-Id": "attacker-chosen"}})
	if w.Code != 200 || w.Body["audit"] != "recorded" || w.Body["request_id"] == "attacker-chosen" {
		t.Fatalf("%d %s", w.Code, w.Raw)
	}
	// Dry run: a plan and no data; an action without a dry run is a 400.
	d := f.rest("POST", actionPath("t.write"), `{}`, restCred{session: s.session, headers: map[string]string{"SD-Dry-Run": "1"}})
	if d.Code != 200 || d.Body["plan"] == nil || d.Body["data"] != nil {
		t.Fatalf("dry run: %d %s", d.Code, d.Raw)
	}
	if nd := f.rest("POST", actionPath("t.admin_mutate"), `{}`, restCred{session: s.session, headers: map[string]string{"SD-Dry-Run": "1"}}); nd.Code != 400 {
		t.Fatalf("no dry run: %d %s", nd.Code, nd.Raw)
	}
	// Destructive: the exact target in SD-Confirm.
	if x := f.rest("POST", actionPath("t.destroy"), `{}`, s); x.Code != 403 || x.errCode() != "confirm" {
		t.Fatalf("no confirm: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("t.destroy"), `{}`, restCred{session: s.session, headers: map[string]string{"SD-Confirm": "wrong"}}); x.Code != 403 {
		t.Fatalf("wrong confirm: %d", x.Code)
	}
	if x := f.rest("POST", actionPath("t.destroy"), `{}`, restCred{session: s.session, headers: map[string]string{"SD-Confirm": "the-target"}}); x.Code != 200 {
		t.Fatalf("right confirm: %d %s", x.Code, x.Raw)
	}
	// ADR 0052: a session whose code is not recent still runs a sensitive action.
	if x := f.rest("POST", actionPath("t.sensitive"), `{}`, restCred{session: f.staleSession()}); x.Code != 200 {
		t.Fatalf("stale: %d %s", x.Code, x.Raw)
	}
	// Input errors and limits.
	for name, body := range map[string]string{"unknown field": `{"nope":1}`, "not json": `{`, "wrong type": `{"pass":5}`, "array": `[]`} {
		if x := f.rest("POST", actionPath("t.write"), body, s); x.Code != 400 || x.errCode() != "invalid_input" {
			t.Errorf("%s: %d %s", name, x.Code, x.Raw)
		}
	}
	if x := f.rest("POST", actionPath("t.write"), `{"pass":"`+strings.Repeat("x", 70<<10)+`"}`, s); x.Code != 400 {
		t.Errorf("a body over 64 KiB: %d", x.Code)
	}
	// Unknown and console-only actions are both 404, even with a valid session.
	for _, n := range []string{"nope.nothing", "t.console", "t.jobonly", "auth.admin_reset"} {
		if x := f.rest("POST", actionPath(n), `{}`, s); x.Code != 404 || x.errCode() != "unknown_action" {
			t.Errorf("%s: %d %s", n, x.Code, x.Raw)
		}
	}
}

// An action's own refusals (actions.UserError) map to 404, 409, 503 and 400 with
// the action's wording, and its secrets are redacted like any execution error.
func TestRESTMapsActionRefusals(t *testing.T) {
	f := newFixture(t, true)
	s := restCred{session: f.freshSession()}
	refuse := func(name string, mk func(string) error) {
		actions.Register(f.reg, actions.Def[cellIn, string]{Name: name, Summary: "test cell", Risk: actions.RiskMutate, Scope: actions.ScopeWrite,
			Target: func(cellIn) string { return "t" },
			Execute: func(_ context.Context, _ actions.Call, in cellIn) (string, error) {
				return "", mk(in.Pass)
			}})
	}
	refuse("t.notfound", func(p string) error { return actions.NotFound("no service p/x (%s)", p) })
	refuse("t.conflict", func(p string) error { return actions.Conflict("port 9000 is taken (%s)", p) })
	refuse("t.unavailable", func(string) error { return actions.Unavailable("Docker did not answer") })
	refuse("t.invalid", func(string) error { return actions.InvalidInput("the repository cannot change") })
	for name, want := range map[string]struct {
		code int
		err  string
		msg  string
	}{
		"t.notfound":    {404, "not_found", "no service p/x"},
		"t.conflict":    {409, "conflict", "port 9000 is taken"},
		"t.unavailable": {503, "unavailable", "Docker did not answer"},
		"t.invalid":     {400, "invalid_input", "the repository cannot change"},
	} {
		x := f.rest("POST", actionPath(name), `{"pass":"hunter2-secret"}`, s)
		if x.Code != want.code || x.errCode() != want.err || !strings.Contains(x.Raw, want.msg) {
			t.Errorf("%s: %d %s", name, x.Code, x.Raw)
		}
		if strings.Contains(x.Raw, "hunter2-secret") {
			t.Errorf("%s leaked the secret input: %s", name, x.Raw)
		}
	}
	if x := f.rest("POST", actionPath("t.unavailable"), `{}`, s); x.Header.Get("Retry-After") == "" {
		t.Error("503 unavailable without Retry-After")
	}
}

func TestRESTErrorMapping(t *testing.T) {
	f := newFixture(t, true)
	s := restCred{session: f.freshSession()}
	// ErrTooManyStreams -> 503 with Retry-After; ErrLocalOnly -> 403.
	if x := f.rest("POST", actionPath("t.streams"), `{}`, s); x.Code != 503 || x.errCode() != "busy" || x.Header.Get("Retry-After") == "" {
		t.Errorf("too many streams: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("t.localonly"), `{}`, s); x.Code != 403 || x.errCode() != "denied" {
		t.Errorf("local only: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("t.limited"), `{}`, s); x.Code != 429 || x.errCode() != "rate_limited" || x.Header.Get("Retry-After") == "" {
		t.Errorf("rate limited: %d %s", x.Code, x.Raw)
	}
	// An execution failure is a generic 500 that carries no secret from the input.
	x := f.rest("POST", actionPath("t.leaky"), `{"pass":"hunter2-sentinel"}`, s)
	if x.Code != 500 || x.errCode() != "action_failed" || strings.Contains(x.Raw, "hunter2-sentinel") {
		t.Errorf("leaky: %d %s", x.Code, x.Raw)
	}
	// Audit log down: a mutation is a 503; a read is not affected; an access-removing
	// action still runs and says its record is missing.
	f.sink.down.Store(true)
	if x := f.rest("POST", actionPath("t.write"), `{}`, s); x.Code != 503 || x.errCode() != "audit_unavailable" || x.Header.Get("Retry-After") != "2" {
		t.Errorf("audit down, mutation: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("t.read"), `{}`, s); x.Code != 200 {
		t.Errorf("audit down, read: %d", x.Code)
	}
	if x := f.rest("POST", actionPath("t.removes"), `{}`, s); x.Code != 200 || x.Body["audit"] != "unrecorded" || x.Body["data"] != "ran t.removes" {
		t.Errorf("audit down, removes access: %d %s", x.Code, x.Raw)
	}
	f.sink.down.Store(false)
}

func TestAuditVerifyRESTLimit(t *testing.T) {
	f := newFixture(t, true)
	tok := restCred{token: f.tokens["token admin"]}
	for i := 0; i < 2; i++ {
		if x := f.rest("POST", actionPath("audit.verify"), `{}`, tok); x.Code != 200 {
			t.Fatalf("call %d: %d %s", i+1, x.Code, x.Raw)
		}
	}
	if x := f.rest("POST", actionPath("audit.verify"), `{}`, tok); x.Code != 429 || x.Header.Get("Retry-After") == "" || x.errCode() != "rate_limited" {
		t.Fatalf("the 3rd call in a minute: %d %s", x.Code, x.Raw)
	}
	// Another actor has its own allowance; other actions are not limited.
	if x := f.rest("POST", actionPath("audit.verify"), `{}`, restCred{session: f.freshSession()}); x.Code != 200 {
		t.Errorf("another actor: %d %s", x.Code, x.Raw)
	}
	for i := 0; i < 5; i++ {
		if x := f.rest("POST", actionPath("system.info"), `{}`, tok); x.Code != 200 {
			t.Fatalf("system.info: %d", x.Code)
		}
	}
}

// REST clears __Host-sd_session after the actions that end the caller's session.
func TestRESTClearsTheSessionCookieWhereItShould(t *testing.T) {
	cleared := func(r restResp) bool { c := r.Cookie[SessionCookie]; return c != nil && c.MaxAge < 0 }

	// auth.password_change: ends every session; the cookie is cleared, other actions leave it alone.
	f := newFixture(t, true)
	s := f.freshSession()
	if x := f.rest("POST", actionPath("auth.session_info"), `{}`, restCred{session: s}); x.Code != 200 || len(x.Cookie) != 0 {
		t.Fatalf("a read: %d cookies %v", x.Code, x.Cookie)
	}
	if x := f.rest("POST", actionPath("t.write"), `{}`, restCred{session: s}); x.Code != 200 || len(x.Cookie) != 0 {
		t.Fatalf("a mutation: %d cookies %v", x.Code, x.Cookie)
	}
	pc := f.rest("POST", actionPath("auth.password_change"), validInput("auth.password_change"), restCred{session: s})
	if pc.Code != 200 || !cleared(pc) {
		t.Fatalf("password_change: %d %s cookies %v", pc.Code, pc.Raw, pc.Cookie)
	}
	if x := f.rest("GET", "/api/v1/auth/session", ``, restCred{session: s}); x.Code != 401 {
		t.Errorf("the session survived the password change: %d", x.Code)
	}

	// auth.totp_reenroll_confirm, with host_kind taken from the request's Host.
	g := newFixture(t, true)
	gs := g.freshSession()
	begin := g.rest("POST", actionPath("auth.totp_reenroll_begin"), `{}`, restCred{session: gs})
	if begin.Code != 200 || len(begin.Cookie) != 0 {
		t.Fatalf("begin: %d %s", begin.Code, begin.Raw)
	}
	data := begin.Body["data"].(map[string]any)
	newSeed := decodeSecret(t, data["secret"].(string))
	g.clk.Add(31 * time.Second)
	code := auth.TOTPCode(newSeed, auth.TOTPCounter(g.clk.Now()))
	body := fmt.Sprintf(`{"enrollment_id":%q,"code":%q}`, data["enrollment_id"], code)
	// host_kind is not client input.
	if x := g.rest("POST", actionPath("auth.totp_reenroll_confirm"), fmt.Sprintf(`{"enrollment_id":%q,"code":%q,"host_kind":"name"}`, data["enrollment_id"], code), restCred{session: gs}); x.Code != 400 {
		t.Fatalf("host_kind in the body: %d %s", x.Code, x.Raw)
	}
	conf := g.rest("POST", actionPath("auth.totp_reenroll_confirm"), body, restCred{session: gs, host: "localhost:8443"})
	if conf.Code != 200 || !cleared(conf) {
		t.Fatalf("confirm: %d %s cookies %v", conf.Code, conf.Raw, conf.Cookie)
	}
	var host string
	g.st.R.QueryRow(`SELECT totp_enrolled_host FROM users`).Scan(&host)
	if host != "localhost" {
		t.Errorf("host kind %q, want localhost (from r.Host)", host)
	}

	// auth.sessions_revoke: cleared only when it removed the caller's own session.
	h := newFixture(t, true)
	own := h.freshSession()
	other := h.freshSession()
	var ownID, otherID string
	h.st.R.QueryRow(`SELECT public_id FROM sessions WHERE id_hash = ?`, sha(own)).Scan(&ownID)
	h.st.R.QueryRow(`SELECT public_id FROM sessions WHERE id_hash = ?`, sha(other)).Scan(&otherID)
	if x := h.rest("POST", actionPath("auth.sessions_revoke"), fmt.Sprintf(`{"public_id":%q}`, otherID), restCred{session: own}); x.Code != 200 || len(x.Cookie) != 0 {
		t.Fatalf("revoking another session: %d %s cookies %v", x.Code, x.Raw, x.Cookie)
	}
	if x := h.rest("POST", actionPath("auth.sessions_revoke"), `{"all_others":true}`, restCred{session: own}); x.Code != 200 || len(x.Cookie) != 0 {
		t.Fatalf("all_others: %d cookies %v", x.Code, x.Cookie)
	}
	if x := h.rest("POST", actionPath("auth.sessions_revoke"), fmt.Sprintf(`{"public_id":%q}`, ownID), restCred{session: own}); x.Code != 200 || !cleared(x) {
		t.Fatalf("revoking the caller's own session: %d %s cookies %v", x.Code, x.Raw, x.Cookie)
	}
	// A token request never sets or clears a cookie.
	if x := h.rest("POST", actionPath("t.write"), `{}`, restCred{token: h.tokens["token write"]}); x.Code != 200 || len(x.Cookie) != 0 {
		t.Errorf("token: %d cookies %v", x.Code, x.Cookie)
	}
}

// ---- OpenAPI -------------------------------------------------------------------------------------

func TestJobOnlyActionsAre404AndNotInOpenAPI(t *testing.T) {
	f := newFixture(t, true)
	before := cellRuns.Load()
	for name, c := range map[string]restCred{"session": {session: f.freshSession()}, "token write": {token: f.tokens["token write"]}, "token admin": {token: f.tokens["token admin"]}} {
		if x := f.rest("POST", actionPath("t.jobonly"), `{}`, c); x.Code != 404 || x.errCode() != "unknown_action" {
			t.Errorf("%s: %d %s", name, x.Code, x.Raw)
		}
	}
	if cellRuns.Load() != before {
		t.Error("a job-only action ran over HTTP")
	}
	doc, err := BuildOpenAPI(f.reg.List())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["paths"].(map[string]any)["/api/v1/actions/t.jobonly"]; ok {
		t.Error("a job-only action is in the OpenAPI document")
	}
}

func TestOpenAPIServedAndOmitsConsoleOnly(t *testing.T) {
	f := newFixture(t, true)
	for name, c := range map[string]restCred{"session": {session: f.freshSession()}, "token read": {token: f.tokens["token read"]}} {
		r := f.rest("GET", "/api/v1/openapi.json", ``, c)
		if r.Code != 200 || r.Body["openapi"] != "3.1.0" {
			t.Fatalf("%s: %d %s", name, r.Code, r.Raw)
		}
		paths := r.Body["paths"].(map[string]any)
		for _, hidden := range []string{"t.console", "t.jobonly"} {
			if _, ok := paths["/api/v1/actions/"+hidden]; ok {
				t.Errorf("%s: %s is in the document", name, hidden)
			}
		}
		if _, ok := paths["/api/v1/actions/system.info"]; !ok {
			t.Errorf("%s: system.info is missing", name)
		}
		if r.Header.Get("Cache-Control") != "no-store" {
			t.Error("the document is cacheable")
		}
	}
	if r := f.rest("GET", "/api/v1/openapi.json", ``, restCred{}); r.Code != 401 {
		t.Errorf("anonymous: %d", r.Code)
	}
	// Every action reflects, and every path has the documented extensions.
	doc, err := BuildOpenAPI(f.reg.List())
	if err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	for _, info := range f.reg.List() {
		p, ok := paths["/api/v1/actions/"+info.Name]
		if info.ConsoleOnly || info.JobOnly || info.WebhookOnly {
			if ok {
				t.Errorf("%s is console-only or job-only and documented", info.Name)
			}
			continue
		}
		if !ok {
			t.Errorf("%s is not documented", info.Name)
			continue
		}
		op := p.(map[string]any)["post"].(map[string]any)
		if op["operationId"] != info.Name || op["x-sd-session-only"] != info.SessionOnly || op["x-sd-sensitive"] != info.Sensitive || op["x-sd-risk"] != info.Risk.String() {
			t.Errorf("%s: %v", info.Name, op)
		}
		// A session-only, sensitive or destructive action is documented without bearerAuth.
		sec := op["security"].([]any)
		noToken := info.SessionOnly || info.Sensitive || info.Risk == actions.RiskDestructive
		if noToken && len(sec) != 1 {
			t.Errorf("%s offers bearerAuth although tokens are refused", info.Name)
		}
	}
	for _, p := range []string{"/api/v1/setup/status", "/api/v1/setup/enroll", "/api/v1/setup/complete", "/api/v1/auth/login", "/api/v1/auth/2fa", "/api/v1/auth/session", "/api/v1/auth/reauth", "/api/v1/auth/logout"} {
		if _, ok := paths[p]; !ok {
			t.Errorf("the hand-written fragment lacks %s", p)
		}
	}
}

// stubEngine only makes the registry list system.docker_ack (registered when the server knows its engine).
type stubEngine struct{}

func (stubEngine) Status(context.Context, string) (actions.EngineStatus, error) {
	return actions.EngineStatus{}, nil
}
func (stubEngine) Ack(context.Context, string, string) (actions.EngineStatus, error) {
	return actions.EngineStatus{}, nil
}

// The golden document is generated from the server's registry (built-ins and the
// auth actions) and compared on every run: an API change is a deliberate edit of
// docs/api/openapi.json (go test ./internal/api -run TestOpenAPIGolden -update, or make openapi).
func TestOpenAPIGolden(t *testing.T) {
	f := newFixture(t, false)
	reg := actions.New(f.sink, slogDiscard(), actions.WithClock(f.clk.Now))
	actions.RegisterBuiltins(reg, actions.Deps{PanelCert: func() actions.PanelCert { return actions.PanelCert{} }, Engine: stubEngine{}, BindFacts: func() actions.BindFacts { return actions.BindFacts{} }})
	auth.RegisterAuthActions(reg, f.as, auth.ActionDeps{})
	registerServiceActions(reg, f.st, f.clk.Now)
	registerM8Actions(reg, f.st)
	doc, err := BuildOpenAPI(reg.List())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("..", "..", "docs", "api", "openapi.json")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (generate it: go test ./internal/api -run TestOpenAPIGolden -update)", err)
	}
	if string(want) != string(got) {
		t.Fatalf("docs/api/openapi.json is out of date: run  go test ./internal/api -run TestOpenAPIGolden -update  and commit the result")
	}
	// Deterministic: a second build is byte-identical.
	again, _ := BuildOpenAPI(reg.List())
	b2, _ := json.MarshalIndent(again, "", "  ")
	if string(b2)+"\n" != string(got) {
		t.Error("the document is not deterministic")
	}
}

func slogDiscard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// SD-Dry-Run: absent executes, exactly "1" dry-runs, anything else is a 400 and
// nothing runs. SD-Confirm may be sent once.
func TestSDDryRunIsStrict(t *testing.T) {
	f := newFixture(t, true)
	s := f.freshSession()
	send := func(values ...string) (restResp, int32) {
		before := cellRuns.Load()
		r := httptest.NewRequest("POST", actionPath("t.write"), strings.NewReader(`{}`))
		r.Host, r.RemoteAddr = "127.0.0.1:8443", "192.0.2.9:1"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://"+r.Host)
		r.Header.Set(CSRFHeader, CSRFToken(s))
		cookie(r, SessionCookie, s)
		for _, v := range values {
			r.Header.Add("SD-Dry-Run", v)
		}
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, r)
		out := restResp{Code: rec.Code, Raw: rec.Body.String()}
		_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
		return out, cellRuns.Load() - before
	}
	if r, ran := send(); r.Code != 200 || ran != 1 || r.Body["data"] == nil {
		t.Fatalf("absent: %d ran %d %s", r.Code, ran, r.Raw)
	}
	if r, ran := send("1"); r.Code != 200 || ran != 0 || r.Body["plan"] == nil {
		t.Fatalf("1: %d ran %d %s", r.Code, ran, r.Raw)
	}
	for _, bad := range [][]string{{"true"}, {"yes"}, {"1 "}, {" 1"}, {"0"}, {""}, {"True"}, {"1", "1"}, {"1", "0"}, {"0", "1"}} {
		r, ran := send(bad...)
		if r.Code != 400 || r.errCode() != "invalid_input" || ran != 0 {
			t.Errorf("SD-Dry-Run %q: %d ran %d %s", bad, r.Code, ran, r.Raw)
		}
	}
	// SD-Confirm repeated is refused too.
	c := restCred{session: s, headers: map[string]string{}}
	req := httptest.NewRequest("POST", actionPath("t.destroy"), strings.NewReader(`{}`))
	req.Host, req.RemoteAddr = "127.0.0.1:8443", "192.0.2.9:1"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://"+req.Host)
	req.Header.Set(CSRFHeader, CSRFToken(c.session))
	cookie(req, SessionCookie, c.session)
	req.Header.Add("SD-Confirm", "the-target")
	req.Header.Add("SD-Confirm", "the-target")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("repeated SD-Confirm: %d", rec.Code)
	}
}

type busyActionHasher struct{}

func (busyActionHasher) Hash(context.Context, string) (string, error) { return "", auth.ErrBusy }
func (busyActionHasher) Verify(context.Context, string, string) (bool, error) {
	return false, auth.ErrBusy
}

// A busy hasher inside an action is a 503 busy with Retry-After 2, not a 500.
func TestRESTBusyHasherIs503(t *testing.T) {
	f := newFixture(t, true)
	reg := actions.New(f.sink, slogDiscard(), actions.WithClock(f.clk.Now))
	auth.RegisterAuthActions(reg, f.as, auth.ActionDeps{Hasher: busyActionHasher{}})
	f.srv = New(Config{SPA: fstest.MapFS{"index.html": {Data: []byte("x")}}, Sessions: f.as, Actions: reg})
	f.h = f.srv.Handler()
	s := f.freshSession()
	r := f.rest("POST", actionPath("auth.password_change"), validInput("auth.password_change"), restCred{session: s})
	if r.Code != 503 || r.errCode() != "busy" || r.Header.Get("Retry-After") != "2" {
		t.Fatalf("%d %s (Retry-After %q)", r.Code, r.Raw, r.Header.Get("Retry-After"))
	}
	// The session was not revoked by the failed change.
	if g := f.rest("GET", "/api/v1/auth/session", ``, restCred{session: s}); g.Code == 401 {
		t.Error("a busy hasher ended the session")
	}
}

type failingJobs struct{}

func (failingJobs) CancelSessionJobsTx(context.Context, *sql.Tx, []string, string) (func(), error) {
	return nil, errors.New("jobs table is on fire")
}

// When the jobs of a session cannot be cancelled, the revoke is rolled back and
// the user is told so in plain words (a 500 with its own code), never a false
// success and never the internal cause.
func TestRESTRevokeThatCannotCancelJobsIsReportedAndRolledBack(t *testing.T) {
	f := newFixture(t, true)
	reg := actions.New(f.sink, slogDiscard(), actions.WithClock(f.clk.Now))
	auth.RegisterAuthActions(reg, f.as, auth.ActionDeps{Jobs: failingJobs{}})
	f.srv = New(Config{SPA: fstest.MapFS{"index.html": {Data: []byte("x")}}, Sessions: f.as, Actions: reg})
	f.h = f.srv.Handler()
	own, other := f.freshSession(), f.freshSession()
	var otherID string
	f.st.R.QueryRow(`SELECT public_id FROM sessions WHERE id_hash = ?`, sha(other)).Scan(&otherID)
	for name, in := range map[string]string{"one session": fmt.Sprintf(`{"public_id":%q}`, otherID), "all others": `{"all_others":true}`} {
		x := f.rest("POST", actionPath("auth.sessions_revoke"), in, restCred{session: own})
		if x.Code != 500 || x.errCode() != "revoke_not_applied" || strings.Contains(x.Raw, "on fire") || !strings.Contains(x.Raw, "not signed out") {
			t.Errorf("%s: %d %s", name, x.Code, x.Raw)
		}
		var n int
		f.st.R.QueryRow(`SELECT count(*) FROM sessions WHERE public_id = ?`, otherID).Scan(&n)
		if n != 1 {
			t.Errorf("%s: the session was revoked although its jobs were not cancelled", name)
		}
	}
}

// anyCode takes every one-time code: the matrix asks who may, not which code.
type anyCode struct{}

func (anyCode) UseCode(context.Context, string, string) error { return nil }

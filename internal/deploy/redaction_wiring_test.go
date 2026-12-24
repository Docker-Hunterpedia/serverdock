package deploy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// lockedBuf is a log sink the runner's goroutines write to.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// wire sets the three redaction hooks the server sets from Secrets.
func wire(l *logRig, s *Secrets) {
	l.runner.cfg.Secrets = s.For
	l.runner.cfg.ServiceSecrets = s.ForService
	l.dl.Secrets = s.For
}

// A plain value, a secret value and a registry password flow through a real service:
// saved with env_set and registries.set, deployed through the real runner, failing
// with the secrets in the registry's and Docker's messages (a transient failure that
// is retried, then a final one), then a candidate whose output carries them and whose
// log is kept. Afterwards the secret and the password are in none of the places the
// plan lists, whichever way they are read; the plain value is not in the database
// bytes or the audit rows (it may be in the container's log, which is not redacted).
func TestAppSecretsNeverLeakThroughDeployReads(t *testing.T) {
	const plain = "PLAIN-SENTINEL-value-41"
	box := testBox(t, 7)
	l := newLogRig(t)
	srv := &lockedBuf{}
	l.runner.cfg.Log = slog.New(slog.NewTextHandler(srv, &slog.HandlerOptions{Level: slog.LevelDebug}))
	l.dl.Log = l.runner.cfg.Log
	s := &Secrets{DB: l.st, Box: box}
	wire(l, s)
	res := &RegistryResolver{DB: l.st, Box: box}
	l.runner.cfg.Registries = res
	l.runner.cfg.Box = box
	l.retryDelay = 500 * time.Millisecond // long enough for the poll below to read the first retry's detail
	l.start(false)
	l.services()
	RegisterEnvActions(l.reg, EnvDeps{DB: l.st, Box: box, Log: l.runner.cfg.Log})
	RegisterRegistryActions(l.reg, RegistryDeps{Resolver: res, Log: l.runner.cfg.Log})

	if _, err := l.invoke(adminTok, "registries.set", m{"host": "docker.io", "username": "hubuser", "secret": regSentinel}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.invoke(adminTok, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []v{
		{Name: "PLAIN", Value: plain}, {Name: "TOKEN", Value: secretSentinel, Secret: true}}}); err != nil {
		t.Fatal(err)
	}

	// Deploy 1: the pull fails with both secrets in the text (one copy with a control
	// character inside, one straddling the 240-byte cut), twice transient, then final.
	long := strings.Repeat("x", 215) + secretSentinel + " and " + regSentinel
	// What recordRetry writes lives for one retry delay (the next attempt starts the
	// stage list over), so it is caught by polling the table from the test.
	var caught atomic.Value
	pollCtx, stopPoll := context.WithCancel(context.Background())
	defer stopPoll()
	go func() {
		for pollCtx.Err() == nil {
			var d string
			if l.st.R.QueryRow(`SELECT COALESCE(detail, '') FROM deploy_stages WHERE detail LIKE 'waiting to retry%' LIMIT 1`).Scan(&d) == nil && d != "" {
				caught.CompareAndSwap(nil, d)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	l.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{}, opErr(agent.CodeDocker, "toomanyrequests: 429 for user hubuser password "+regSentinel+" token "+secretSentinel+
			" again SECRET-S\x07ENTINEL-value-77 "+long)
	}
	out1 := l.deployOut(l.invoke(adminTok, "services.deploy", m{"service": "p/web"}))
	if s := l.wait(out1.Job); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	d1 := l.deployID(out1.Job)
	stopPoll()
	retryDetail, _ := caught.Load().(string)
	if !strings.HasPrefix(retryDetail, "waiting to retry (attempt 2 of 3)") || !strings.Contains(retryDetail, "[redacted]") {
		t.Fatalf("the retry's detail (recordRetry) is not what the test needs: %q", retryDetail)
	}
	secretsIn := []string{secretSentinel, regSentinel, "SECRET-S", "SENTINEL-pass-93", "SENTINEL-value-77"}
	for _, bad := range secretsIn {
		if strings.Contains(retryDetail, bad) {
			t.Errorf("recordRetry wrote %q: %q", bad, retryDetail)
		}
	}
	if r := l.row(d1); r.status != StatusFailed || !strings.Contains(r.reason, "[redacted]") {
		t.Fatalf("the failing run did not look the way the test needs: %+v", r)
	}
	var jobErr string
	l.st.R.QueryRow(`SELECT COALESCE(error, '') FROM jobs WHERE id = ?`, out1.Job).Scan(&jobErr)
	if j, _ := l.js.Get(context.Background(), out1.Job); j.Attempt != 3 || !strings.Contains(jobErr, "[redacted]") {
		t.Fatalf("job: attempt %d, error %q (the test needs a retried run and a redacted job error)", j.Attempt, jobErr)
	}
	// Deploy 2: the pull works, the candidate exits at once with a log that holds the values.
	l.ops.pullFn = nil
	l.ops.startFn = func(c *fcont) { c.running, c.exit = false, 1 }
	l.src.gen = func(string) io.Reader {
		return strings.NewReader("starting\nDB password " + regSentinel + " token=" + secretSentinel + " plain=" + plain + "\nboom\n")
	}
	out2 := l.deployOut(l.invoke(adminTok, "services.deploy", m{"service": "p/web"}))
	if s := l.wait(out2.Job); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	d2 := l.deployID(out2.Job)
	if !l.hasLog(d2) {
		t.Fatalf("no log was kept for deploy 2: %+v", l.row(d2))
	}

	// What the reads return.
	var reads []string
	read := func(a actions.Actor, name string, in any) {
		t.Helper()
		out, err := l.invoke(a, name, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := json.Marshal(out)
		reads = append(reads, name+" "+string(b))
	}
	for _, n := range []int{1, 2} {
		read(rigRead, "deploys.get", m{"service": "p/web", "number": n})
		read(rigWrite, "deploys.log", m{"service": "p/web", "number": n})
	}
	read(rigRead, "deploys.list", m{"service": "p/web"})
	read(rigRead, "services.get", m{"service": "p/web"})
	read(rigRead, "services.list", m{})
	read(rigWrite, "services.env_get", m{"service": "p/web"})
	read(rigWrite, "registries.list", m{})
	logOut, _ := l.invoke(rigWrite, "deploys.log", m{"service": "p/web", "number": 2})
	if txt := logOut.(DeploysLogOut).Text; !strings.Contains(txt, "[redacted]") || !strings.Contains(txt, "boom") || !strings.Contains(txt, plain) {
		t.Fatalf("the kept log is not the redacted copy the test needs: %q", txt)
	}
	for _, name := range []string{"deploys.get", "deploys.list", "deploys.log", "services.get", "services.list", "services.env_get", "registries.list"} {
		if _, ok := l.reg.Lookup(name); !ok {
			t.Fatalf("%s is not registered in the rig", name)
		}
	}

	secrets := []string{secretSentinel, regSentinel, "SECRET-S", "SENTINEL-pass-93", "SENTINEL-value-77"}
	scan := func(where string, b []byte, allowPlain bool) {
		t.Helper()
		for _, bad := range secrets {
			if bytes.Contains(b, []byte(bad)) {
				t.Errorf("%s holds %q", where, bad)
			}
		}
		if !allowPlain && bytes.Contains(b, []byte(plain)) {
			t.Errorf("%s holds the plain value", where)
		}
	}
	for _, r := range reads {
		scan(strings.SplitN(r, " ", 2)[0]+" output", []byte(r), true)
	}
	// The plain value may be in env_get (it is not a secret) and in the container's own log.
	scan("the server log", []byte(srv.String()), false)
	// Every table that could hold text of a deploy: the whole database, open (the WAL included) and, below, closed.
	scan("the database (open)", dbBytes(t, l.st.Dir), false)
	for _, q := range []string{`SELECT group_concat(COALESCE(args_json,'') || COALESCE(target,'') || COALESCE(error,''), char(10)) FROM audit_log`,
		`SELECT group_concat(COALESCE(payload_json,'') || COALESCE(error,''), char(10)) FROM jobs`,
		`SELECT group_concat(COALESCE(reason,'') || COALESCE(snapshot_json,''), char(10)) FROM deploys`,
		`SELECT group_concat(COALESCE(detail,''), char(10)) FROM deploy_stages`} {
		var txt *string
		if err := l.st.R.QueryRow(q).Scan(&txt); err != nil || txt == nil {
			t.Fatalf("%s: %v", q, err)
		}
		scan(q[:40], []byte(*txt), false)
	}
	// The kept files on disk: the secrets are not in them (the plain value may be).
	files, _ := filepath.Glob(filepath.Join(l.root, "*", "*.log.gz"))
	if len(files) == 0 {
		t.Fatal("no deploy-log file")
	}
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		txt, _ := io.ReadAll(zr)
		scan("the file "+filepath.Base(f), txt, true)
		if bytes.Contains(raw, []byte(secretSentinel)) {
			t.Errorf("the compressed file holds the secret")
		}
	}
	l.stop()
	l.st.Close()
	scan("the database (closed)", dbBytes(t, l.st.Dir), false)
}

// A deploy log read is audited: the intent is recorded before the log is read, the
// outcome after; and when the intent cannot be written no log is shown.
func TestDeployLogReadIsAudited(t *testing.T) {
	g := newLogRig(t)
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	g.src.set("c1", "output line\n")
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	res, err := g.reg.Invoke(context.Background(), rigWrite, "deploys.log", json.RawMessage(`{"service":"p/web","number":1}`), actions.Options{})
	if err != nil || !strings.Contains(res.Out.(DeploysLogOut).Text, "output line") || !res.Audited || res.AuditIntentID == 0 {
		t.Fatalf("%+v %v", res, err)
	}
	var phases, targets string
	g.st.R.QueryRow(`SELECT group_concat(phase, ','), group_concat(DISTINCT target) FROM (SELECT phase, target FROM audit_log WHERE action = 'deploys.log' ORDER BY id)`).Scan(&phases, &targets)
	if phases != "intent,outcome" || targets != "p/web#1" {
		t.Errorf("audit rows: %q %q", phases, targets)
	}
	// No intent, no log.
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, _ := audit.New(g.st, log)
	bad := actions.New(&failAt{inner: al, n: 1}, log)
	RegisterDeployReadActions(bad, DeployReadDeps{DB: g.st, Logs: g.dl})
	res, err = bad.Invoke(context.Background(), rigWrite, "deploys.log", json.RawMessage(`{"service":"p/web","number":1}`), actions.Options{})
	if !errors.Is(err, audit.ErrAuditUnavailable) || res.Out != nil {
		t.Fatalf("a failed intent showed a log: %+v %v", res.Out, err)
	}
	// Secrets that cannot be gathered: 503 with the fixed text, and nothing is read.
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }
	_, err = g.invoke(rigWrite, "deploys.log", m{"service": "p/web", "number": 1})
	if !errors.Is(err, actions.ErrUnavailable) || !strings.Contains(err.Error(), "the log cannot be shown safely right now") {
		t.Errorf("secrets unavailable: %v", err)
	}
	// No hook at all is the same refusal: the raw text is never the fallback.
	g.dl.Secrets = nil
	if _, err = g.invoke(rigWrite, "deploys.log", m{"service": "p/web", "number": 1}); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("no hook: %v", err)
	}
}

// An orphan the reconciler removes keeps its log through the same redaction.
func TestKeptLogOfAnOrphanIsRedacted(t *testing.T) {
	const secret = "ORPHAN-SECRET-value-5150"
	box := testBox(t, 7)
	l := newLogRig(t)
	s := &Secrets{DB: l.st, Box: box}
	wire(l, s)
	e := &cfgRig{rrig: l.rrig, box: box}
	id := e.envVersion(1, envDocVar{Name: "TOKEN", Value: secret, Secret: true})
	e.pointAt(id)
	d := addDeployWithSnap(t, l.st, l.svc, 1, "failed", "10.250.0.2", snapFor("nginx:1", id))
	orphan := strings.Repeat("ab", 32)
	l.src.set(orphan, "boot\nTOKEN="+secret+"\nready\n")
	l.ops.mu.Lock()
	l.ops.cs[orphan] = &fcont{id: orphan, name: "x", running: true, labels: map[string]string{
		agentops.LabelService: "1", agentops.LabelDeploy: "1", agentops.LabelAttempt: "1"}}
	l.ops.mu.Unlock()
	rec := NewReconciler(ReconcilerConfig{DB: l.st, Ops: &recOps{fakeOps: l.ops}, Routes: l.routes, Locks: l.runner.cfg.Locks, Act: l.runner.cfg.Inv, Proxy: true,
		KeepLog: l.dl.Keep, ServiceSecrets: s.ForService})
	if _, err := rec.removeContainer(context.Background(), RemoveContainerIn{Service: l.svc, Deploy: d, Container: orphan, Grace: 0}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(l.root, "*", "*.log.gz"))
	if len(files) != 1 {
		t.Fatalf("%d log files", len(files))
	}
	raw, _ := os.ReadFile(files[0])
	zr, _ := gzip.NewReader(bytes.NewReader(raw))
	txt, _ := io.ReadAll(zr)
	if bytes.Contains(txt, []byte(secret)) || !bytes.Contains(txt, []byte("[redacted]")) || !bytes.Contains(txt, []byte("ready")) {
		t.Errorf("the orphan's kept log: %q", txt)
	}
	text, _, err := l.dl.ReadRedacted(context.Background(), l.svc, d)
	if err != nil || strings.Contains(text, secret) {
		t.Errorf("read: %v %q", err, text)
	}
}

// The text of a Docker error in a delete, a restart or a reconciler action has the
// service's secrets removed BEFORE it is cut to 240 bytes; when they cannot be
// gathered it is a fixed text.
func TestServiceScopedErrorTextIsRedactedBeforeTheCut(t *testing.T) {
	const secret = "SERVICE-SECRET-value-2468"
	box := testBox(t, 7)
	g := newRRig(t)
	e := &cfgRig{rrig: g, box: box}
	id := e.envVersion(1, envDocVar{Name: "TOKEN", Value: secret, Secret: true})
	e.pointAt(id)
	s := &Secrets{DB: g.st, Box: box}
	msg := strings.Repeat("z", 225) + secret + " tail SERVICE-SECRET\x07-value-2468"
	err := opErr(agent.CodeDocker, msg)
	ctx := context.Background()
	// Without redaction the 240-byte cut falls inside the secret: the test is real.
	if got := agent.CleanText(msg, 240); !strings.Contains(got, "SERVICE-SECRET") || strings.Contains(got, secret) {
		t.Fatalf("the cut does not split the secret: %q", got)
	}
	got := serviceOpText(ctx, s.ForService, g.svc, err, "fallback")
	if strings.Contains(got, "SERVICE-SE") || !strings.Contains(got, "[redacted]") || len(got) > 240 {
		t.Errorf("redacted text: %q", got)
	}
	if got := serviceOpText(ctx, func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }, g.svc, err, "fallback"); got != "details withheld: secrets unavailable" {
		t.Errorf("unavailable: %q", got)
	}
	if got := serviceOpText(ctx, s.ForService, g.svc, errors.New("plain error"), "fallback"); got != "fallback" {
		t.Errorf("no agent text: %q", got)
	}
	// A restart's run redacts through the live deploy's secrets.
	live := addDeployWithSnap(t, g.st, g.svc, 1, "succeeded", "10.250.0.2", snapFor("nginx:1", id))
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, live, g.svc)
	g.runner.cfg.Secrets = s.For
	rn := &run{r: g.runner, jobCtx: ctx, svc: svcInfo{id: g.svc, hasActive: true, activeDeploy: live}}
	if got := rn.opText(err, "fallback"); strings.Contains(got, "SERVICE-SE") || !strings.Contains(got, "[redacted]") {
		t.Errorf("restart text: %q", got)
	}
	// The error text a run returns (jobs.error) is redacted before the store cuts it.
	d, _ := g.deploy(g.svc, func(sn *Snapshot) { sn.V, sn.EnvVersion, sn.EnvVersionID = SnapshotVersion, 1, id })
	rn2 := &run{r: g.runner, jobCtx: ctx, deploy: d, svc: svcInfo{id: g.svc}}
	if got := rn2.errText(&failure{msg: "failed: " + msg}); strings.Contains(got, "SERVICE-SE") || strings.Contains(got, secret) || !strings.Contains(got, "[redacted]") {
		t.Errorf("job error text: %q", got)
	}
}

// cleanRedactCut and safeMsg clean with max(cleanWide, 3*len): a text longer than the
// wide cap, with invalid bytes before a secret at its end, still has the secret
// removed (a fixed 1 MiB cap would cut the tail before the redaction saw it).
func TestCleanRedactCutNeverCutsTheTailBeforeRedaction(t *testing.T) {
	const secret = "SECRET-TAIL-sentinel-9988"
	rd := redact.ForSecrets(secret)
	// Each lone invalid byte grows from 1 to 3 bytes when cleaned: 2/3 of the wide cap in, 4/3 of it out.
	text := strings.Repeat("\xffa", cleanWide/3+10) + strings.Repeat("y", 1000) + secret
	got := cleanRedactCut(rd, text, 1<<30)
	if strings.Contains(got, "SECRET-T") || !strings.HasSuffix(got, "[redacted]") {
		t.Errorf("the tail: %q", got[max(len(got)-40, 0):])
	}
	g := newRRig(t)
	g.runner.cfg.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	rn := &run{r: g.runner, jobCtx: context.Background(), deploy: 1}
	if got := rn.safeMsg(context.Background(), text); strings.Contains(got, "SECRET-T") || !strings.HasSuffix(got, "[redacted]") {
		t.Errorf("safeMsg tail: %q", got[max(len(got)-40, 0):])
	}
	if wideCap(10) != cleanWide || wideCap(cleanWide) != 3*cleanWide {
		t.Error("wideCap")
	}
	_ = time.Second
}

// A deploy that has no log file is told "no log", not "cannot be shown safely", whatever
// the secrets hook does (it fails, or is not set): there is nothing to hide. The 503 is
// for a log that exists and cannot be redacted, which the second half pins.
func TestDeployLogWithoutAFileSaysSoWhateverTheSecrets(t *testing.T) {
	g := newLogRig(t)
	addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	failing := func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }
	for name, hook := range map[string]SecretsFunc{"a hook that fails": failing, "no hook": nil} {
		g.dl.Secrets = hook
		out, err := g.invoke(rigWrite, "deploys.log", m{"service": "p/web", "number": 1})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if o := out.(DeploysLogOut); o.Kept || o.Message == "" || o.Text != "" {
			t.Errorf("%s: %+v", name, o)
		}
	}
	// With a log file, the same hooks are a 503; and so is the real Secrets with the wrong
	// key (the service has a secret it cannot open).
	e := &cfgRig{rrig: g.rrig, box: testBox(t, 7)}
	e.pointAt(e.envVersion(1, envDocVar{Name: "T", Value: "SOME-SECRET-value-1", Secret: true}))
	d := addDeploy(t, g.st, g.svc, 2, "failed", "10.250.0.3")
	g.src.set("c1", "output\n")
	g.dl.Secrets = noSecrets
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	for name, hook := range map[string]SecretsFunc{"a hook that fails": failing, "no hook": nil, "the wrong key": (&Secrets{DB: g.st, Box: testBox(t, 9)}).For} {
		g.dl.Secrets = hook
		_, err := g.invoke(rigWrite, "deploys.log", m{"service": "p/web", "number": 2})
		if !errors.Is(err, actions.ErrUnavailable) || !strings.Contains(err.Error(), "cannot be shown safely") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What to hide is read from two fields of the snapshot (json_extract), so a snapshot that
// does not pass every check of ParseSnapshot (an older or newer shape, a seeded fixture)
// still has the service's secrets hidden; a snapshot that is not JSON fails closed.
func TestSecretsForReadsOnlyWhatItNeedsFromTheSnapshot(t *testing.T) {
	const secret = "LOOSE-SNAPSHOT-secret-77"
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "TOKEN", Value: secret, Secret: true})
	s := &Secrets{DB: e.st, Box: e.box}
	hide := func(snap string) (string, error) {
		d := addDeployWithSnap(t, e.st, e.svc, int(e.nextNumber()), "failed", "10.250.0.9", snap)
		rd, err := s.For(context.Background(), d)
		if err != nil {
			return "", err
		}
		return rd.String("x " + secret + " y"), nil
	}
	for name, snap := range map[string]string{
		"only an image":  `{"image_ref":"nginx:1.27"}`,
		"another shape":  `{"v":9,"image_ref":"nginx:1.27","something_new":true}`,
		"nothing at all": `{}`,
	} {
		if got, err := hide(snap); err != nil || got != "x [redacted] y" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if _, err := hide(`not json`); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("a snapshot that is not JSON: %v", err)
	}
	// A version named by the snapshot that no longer exists is skipped, not an error.
	if got, err := hide(`{"image_ref":"nginx:1","env_version_id":99999}`); err != nil || got != "x [redacted] y" {
		t.Errorf("a pruned version: %q %v", got, err)
	}
}

func (e *envRig) nextNumber() int { nextDeployNumber++; return 1000 + nextDeployNumber }

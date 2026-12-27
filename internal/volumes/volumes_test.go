package volumes

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// fakeAgent answers volume_out with the tar of files.
type fakeAgent struct {
	files map[string]string
	args  []agentops.VolumeOutArgs
	res   func(*agentops.VolumeStreamResult)
	err   error
	stall bool
	trail int // bytes sent after the archive's end mark

	volumes map[string]bool // that exist
	removed []string
	// inWait is how long the agent reads the volume back, saying nothing.
	inWait time.Duration
	taken  bool // the next new name exists already
	inErr  error
	in     []agentops.VolumeInArgs
}

func (f *fakeAgent) VolumeCreateNew(_ context.Context, name string, _ int64) error {
	if f.taken {
		return &agent.OpError{Code: agent.CodeConflict, Msg: "the volume already exists"}
	}
	if f.volumes == nil {
		f.volumes = map[string]bool{}
	}
	f.volumes[name] = true
	return nil
}

func (f *fakeAgent) VolumeRemove(_ context.Context, name string, _ int64) error {
	f.removed = append(f.removed, name)
	delete(f.volumes, name)
	return nil
}

func (f *fakeAgent) VolumeIn(_ context.Context, a agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error) {
	f.in = append(f.in, a)
	var b bytes.Buffer
	if err := produce(&b); err != nil {
		return agentops.VolumeStreamResult{}, err
	}
	time.Sleep(f.inWait)
	if f.inErr != nil {
		return agentops.VolumeStreamResult{}, f.inErr
	}
	sum, err := agentops.SumTree(agentops.NewVolumeTar(&b, agentops.TarOptions{}))
	return agentops.VolumeStreamResult{Entries: sum.Entries, Bytes: sum.Bytes, TreeSHA256: sum.SHA256}, err
}

func (f *fakeAgent) VolumeOut(ctx context.Context, a agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	f.args = append(f.args, a)
	if f.err != nil {
		return agentops.VolumeStreamResult{}, f.err
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	res := agentops.VolumeStreamResult{Entries: 1, HoldMS: 1200}
	_ = w.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	for n, body := range f.files {
		_ = w.WriteHeader(&tar.Header{Name: "./" + n, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))})
		_, _ = w.Write([]byte(body))
		res.Entries++
		res.Bytes += int64(len(body))
	}
	_ = w.Close()
	var r io.Reader = &b
	if f.trail > 0 {
		r = io.MultiReader(r, bytes.NewReader(make([]byte, f.trail)))
	}
	if f.stall {
		r = io.MultiReader(bytes.NewReader(b.Bytes()[:512]), blocked{ctx})
	}
	if err := consume(r); err != nil {
		return res, err
	}
	if f.res != nil {
		f.res(&res)
	}
	return res, nil
}

type blocked struct{ ctx context.Context }

func (b blocked) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }

type refresher struct{}

func (refresher) RefreshJobActor(_ context.Context, a actions.Actor, _ time.Time) (actions.Actor, error) {
	if a.Kind() == actions.KindToken {
		return actions.TokenActor(a.ID(), actions.RoleAdmin, a.Scope()), nil
	}
	return actions.UserSessionActor(a.ID(), a.SessionID(), actions.RoleAdmin, a.Scope(), a.TwoFactorUntil()), nil
}

type rig struct {
	t        *testing.T
	d        *Deps
	reg      *actions.Registry
	agent    *fakeAgent
	sched    *jobs.Scheduler
	bucket   *s3test.Fake
	bd       *backup.Deps
	now      time.Time
	running  string
	problems []string
	hangGets atomic.Bool // the target takes a read and sends nothing
}

func admin() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

const svc = "shop/web"

func newRig(t *testing.T) *rig {
	t.Helper()
	st := storetest.Open(t)
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, reg: actions.New(al, log), agent: &fakeAgent{files: map[string]string{"a": "hello", "b": "world"}}, now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC), bucket: s3test.New()}
	clock := func() time.Time { return g.now }
	box, _ := secretbox.New(bytes.Repeat([]byte{5}, 32))
	if g.sched, err = jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, clock), Now: clock, Run: func(context.Context, jobs.Job) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && g.hangGets.Load() && strings.Contains(r.URL.Path, "/volumes/") {
			<-r.Context().Done()
			return
		}
		g.bucket.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dial := func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	bd := &backup.Deps{DB: st, Box: box, Jobs: g.sched, Locks: &deploy.ServiceLocks{}, Log: log, Now: clock, S3Dial: dial}
	backup.Register(g.reg, bd)
	g.bd = bd
	locks := &deploy.ServiceLocks{}
	g.d = &Deps{DB: st, Box: box, Ops: g.agent, Jobs: g.sched, Refresh: refresher{}, Instance: "0123456789abcdef", Log: log, Now: clock,
		Open: func(ctx context.Context, id, estimate int64, _ func(int)) (Place, error) {
			o, tid, err := bd.OpenTarget(ctx, id, estimate)
			if err != nil {
				return Place{}, err
			}
			return Place{Target: o.Target, ID: tid, Prefix: o.Info.Prefix, Scrub: o.Scrub}, nil
		},
		Hold: func(context.Context, int64) (*deploy.AppHold, error) {
			if g.running != "" {
				return nil, &deploy.CommandRunningError{Name: g.running}
			}
			return &deploy.AppHold{Containers: []string{strings.Repeat("c", 64)}, Grace: 7}, nil
		},
		Running: func(context.Context, int64) (string, error) { return g.running, nil },
		Lock:    locks.Lock,
		TryLock: locks.TryLock,
		Alert:   func(_ int64, _, problem string) { g.problems = append(g.problems, problem) },
	}
	Register(g.reg, g.d)
	g.d.SetInvoker(g.reg.SystemInvoker())
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (1, 1, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (1, 'volume', 'data', '/data', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func (g *rig) target() {
	g.t.Helper()
	g.must(admin(), "backups.target_set", map[string]any{"endpoint": "http://minio.test:9000", "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": "S3-SECRET-sentinel", "path_style": true, "allow_http": true, "allow_private": true})
}

func (g *rig) call(a actions.Actor, name string, in any) (any, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	return res.Out, err
}

func (g *rig) must(a actions.Actor, name string, in any) any {
	g.t.Helper()
	out, err := g.call(a, name, in)
	if err != nil {
		g.t.Fatal(name, ": ", err)
	}
	return out
}

func (g *rig) run(job int64) error {
	g.t.Helper()
	j, err := g.sched.Store().Get(context.Background(), job)
	if err != nil {
		g.t.Fatal(err)
	}
	err = g.d.Run(context.Background(), j)
	// The rig's scheduler does not run jobs: end this one so the next can be queued.
	if _, e := g.d.DB.W.Exec(`UPDATE jobs SET state = 'succeeded' WHERE id = ?`, job); e != nil {
		g.t.Fatal(e)
	}
	g.now = g.now.Add(time.Minute)
	return err
}

func (g *rig) copyNow(mode string) error {
	g.t.Helper()
	return g.run(g.must(admin(), "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": mode}).(QueuedOut).Job)
}

func (g *rig) copies() []BackupOut {
	g.t.Helper()
	return g.must(admin(), "volumes.backups", map[string]any{"service": svc, "volume": "data"}).(BackupsOut).Backups
}

func (g *rig) states() (s []string) {
	for _, b := range g.copies() {
		s = append(s, b.State)
	}
	return s
}

func (g *rig) schedule(extra map[string]any) VolumeOut {
	g.t.Helper()
	in := map[string]any{"service": svc, "volume": "data", "mode": "stop", "schedule": "@daily"}
	for k, v := range extra {
		in[k] = v
	}
	return g.must(admin(), "volumes.schedule_set", in).(VolumeOut)
}

func TestCopyIsStoredReadBackAndListed(t *testing.T) {
	g := newRig(t)
	if _, err := g.call(admin(), "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": "stop"}); err == nil || !strings.Contains(err.Error(), "no backup target") {
		t.Fatal(err)
	}
	g.target()
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	b := g.copies()[0]
	if b.State != "verified" || b.Label != "Verified" || b.Entries != 3 || b.RawBytes != 10 || b.HoldMS != 1200 || b.StoredBytes == 0 || len(g.bucket.Keys()) != 1 {
		t.Fatalf("%+v %v", b, g.bucket.Keys())
	}
	a := g.agent.args[0]
	if a.Volume != "sd-01234567-s1-data" || a.Hold == "" || a.Grace != 7 || a.MaxS != 30*60 || a.Live {
		t.Fatalf("%+v", a)
	}
	if b.TargetID != 1 {
		t.Fatalf("the copy does not say where it lies: %+v", b)
	}
	if _, err := g.call(admin(), "volumes.schedule_set", map[string]any{"service": svc, "volume": "data", "mode": "stop", "schedule": "", "target": 99}); err == nil {
		t.Fatal("a target that does not exist was saved")
	}
	if v := g.schedule(map[string]any{"schedule": "", "target": 1}); v.TargetID != 1 {
		t.Fatalf("%+v", v)
	}
	if o := g.bucket.Object(g.bucket.Keys()[0]); bytes.Contains(o, []byte("hello")) {
		t.Fatal("the object is not encrypted")
	}

	g.agent.res = func(r *agentops.VolumeStreamResult) {
		r.Changed, r.ChangedNames = 2, []string{"log", "wal"}
	}
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	b = g.copies()[0]
	if !strings.HasPrefix(b.Label, "Stored correctly.") || b.ChangedFiles != 2 || !slices.Equal(b.ChangedNames, []string{"log", "wal"}) || g.agent.args[1].Hold != "" || !g.agent.args[1].Live {
		t.Fatalf("%+v %+v", b, g.agent.args[1])
	}

	// What the agent says it read is checked against what was stored.
	g.agent.res = func(r *agentops.VolumeStreamResult) { r.Entries++ }
	if err := g.copyNow("stop"); err == nil {
		t.Fatal("a copy that does not match succeeded")
	}
	if b = g.copies()[0]; b.State != "failed" || !strings.Contains(b.Error, "read back") || len(g.bucket.Keys()) != 2 {
		t.Fatalf("%+v %v", b, g.bucket.Keys())
	}
}

// A folder on the server takes only ServerDock's own names: a volume copy's is one.
func TestCopyToAFolderTarget(t *testing.T) {
	g := newRig(t)
	g.bd.Dirs = targets.Dirs{Data: t.TempDir()}
	g.must(admin(), "backups.target_set", map[string]any{"kind": "local", "name": "disk"})
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	if b := g.copies()[0]; b.State != "verified" {
		t.Fatalf("%+v", b)
	}
}

// A copy the target did not take says why on its row: the target's own words, without a
// path of this server.
func TestFailedCopyShowsWhyTheTargetRefused(t *testing.T) {
	g := newRig(t)
	g.bd.Dirs = targets.Dirs{Data: t.TempDir()}
	g.must(admin(), "backups.target_set", map[string]any{"kind": "local", "name": "disk"})
	if err := os.Remove(filepath.Join(g.bd.Dirs.Default(), ".serverdock-target")); err != nil {
		t.Fatal(err)
	}
	if err := g.copyNow("stop"); err == nil {
		t.Fatal("copied to a folder without its marker")
	}
	b := g.copies()[0]
	if b.State != "failed" || !strings.Contains(b.Error, "the copy could not be stored in the backup target: the folder is there but the marker is not. Is the disk mounted?") {
		t.Fatalf("%+v", b)
	}
	if got := targetReason(&net.DNSError{Err: "server misbehaving", Name: "minio.test"}, "lookup minio.test: server misbehaving"); got != "the target could not be reached" {
		t.Errorf("a bare DNS error: %q", got)
	}
	got := targetReason(nil, "open /var/lib/serverdock/x/y.partial: no space left, see \"/srv/disk\" at http://minio:9000/bkt/key")
	if want := "open (a path on the server): no space left, see \"(a path on the server)\" at http://minio:9000/bkt/key"; got != want {
		t.Fatalf("%q", got)
	}
}

// Read tokens and AI clients read a copy's row, and the alert goes out: a network error
// becomes fixed words there, with no host, address or port.
func TestAFailedCopyNamesNoHostOrAddress(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := closed.Addr().String()
	closed.Close()
	for want, dial := range map[string]stream.DialFunc{
		"the target could not be reached": func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, addr)
		},
		"its name was not found": func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "minio.test", Server: "10.0.0.53:53", IsNotFound: true}}
		},
		"its certificate was not accepted": func(context.Context, string, string) (net.Conn, error) {
			return nil, &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
		},
		"it did not answer in time": func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		},
		// A name server that failed is not a name that does not exist.
		"the target could not be reached ": func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: "minio.test", Server: "10.0.0.53:53", IsTemporary: true}}
		},
	} {
		g := newRig(t)
		g.target()
		g.bd.S3Dial = func(bool) stream.DialFunc { return dial }
		if err := g.copyNow("stop"); err == nil {
			t.Fatal(want, ": copied")
		}
		full := "the copy could not be stored in the backup target: " + strings.TrimSpace(want)
		if b := g.copies()[0]; b.Error != full || len(g.problems) != 1 || g.problems[0] != full {
			t.Errorf("%s: row %q, alert %q", want, b.Error, g.problems)
		}
	}
}

func TestShrunkVolumeKeepsOldCopiesUntilAccepted(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"keep": 1})
	big := map[string]string{"a": strings.Repeat("a", 1000), "b": "b", "c": "c", "d": "d"}
	g.agent.files = big
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	g.agent.files = map[string]string{"a": "x"}
	for range 3 {
		if err := g.copyNow("stop"); err != nil {
			t.Fatal(err)
		}
	}
	if got := g.states(); strings.Join(got, " ") != "verified verified verified verified" {
		t.Fatal("something was deleted:", got)
	}
	newest := g.copies()[0]
	if newest.Warning == "" || g.problems[len(g.problems)-1] == "" {
		t.Fatalf("no warning: %+v %v", newest, g.problems)
	}
	g.must(admin(), "volumes.accept_copy", map[string]any{"service": svc, "backup": newest.ID})
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	if got := g.states(); strings.Join(got, " ") != "verified deleted deleted deleted deleted" || len(g.bucket.Keys()) != 1 {
		t.Fatal(got, g.bucket.Keys())
	}

	// The newest copy with Stop stays beside keep.
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	if got := g.states(); strings.Join(got[:2], " ") != "verified verified" {
		t.Fatal(got)
	}
}

// Keep counts for each target by itself; copies at a removed target count for nothing.
func TestRetentionCountsEachTargetByItself(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"schedule": "", "keep": 1})
	for range 2 {
		if err := g.copyNow("stop"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.d.DB.W.Exec(`INSERT INTO volume_backups(service_id, service_ref, volume, kind, mode, state, object_key, entries, raw_bytes, started_at)
		VALUES (1, 'shop/web', 'data', 'manual', 'live', 'verified', 'elsewhere', 1, 1, 'x')`); err != nil {
		t.Fatal(err)
	}
	g.d.prune(context.Background(), 1, "data", 1)
	if got := strings.Join(g.states(), " "); got != "verified verified deleted" {
		t.Fatal(got)
	}
}

func TestLimitFailuresPauseTheSchedule(t *testing.T) {
	g := newRig(t)
	g.target()
	queued := func() bool {
		_, ok, err := g.sched.Store().QueuedScheduledVolumeBackup(context.Background(), 1, "data")
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	scheduled := func() error {
		t.Helper()
		var id int64
		if err := g.d.DB.R.QueryRow(`SELECT id FROM jobs WHERE kind = ? AND state = 'queued'`, jobs.KindVolumeBackupScheduled).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := g.d.DB.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		return g.run(id)
	}
	if v := g.schedule(nil); v.NextRun == "" {
		t.Fatalf("%+v", v)
	}
	if err := scheduled(); err != nil || !queued() {
		t.Fatal("the next run was not queued: ", err)
	}

	g.agent.err = &agent.OpError{Code: agent.CodeTimeout, Msg: "the copy took longer than its limit"}
	if err := scheduled(); err == nil || queued() {
		t.Fatal("a limit did not pause the schedule")
	}
	v := g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut)
	if !strings.HasPrefix(v.Volumes[0].Paused, "Paused: ") || !v.Target {
		t.Fatalf("%+v", v)
	}
	if v := g.schedule(nil); v.Paused != "" || v.NextRun == "" {
		t.Fatalf("saving did not end the pause: %+v", v)
	}

	// No progress.
	g.agent.err, g.agent.stall, g.d.stall = nil, true, 100*time.Millisecond
	if err := scheduled(); err == nil || !strings.Contains(err.Error(), "no progress") || queued() {
		t.Fatal(err)
	}
	if len(g.bucket.Keys()) != 1 || g.bucket.Pending() != 0 {
		t.Fatal(g.bucket.Keys(), g.bucket.Pending())
	}
	// The last copy says it cannot fit: refused before the app is touched.
	g.schedule(map[string]any{"max_minutes": 1})
	if _, err := g.d.DB.W.Exec(`UPDATE volume_backups SET copy_ms = 120000 WHERE state = 'verified'`); err != nil {
		t.Fatal(err)
	}
	n := len(g.agent.args)
	if err := scheduled(); err == nil || len(g.agent.args) != n {
		t.Fatal(err)
	}
}

func TestCopyRefusals(t *testing.T) {
	g := newRig(t)
	g.target()
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": svc, "volume": "data", "mode": "stop"}
	refused := func(a actions.Actor, name string, in any, want string) {
		t.Helper()
		if _, err := g.call(a, name, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want %q", name, err, want)
		}
	}
	refused(token, "volumes.backup", in, "has a schedule")
	refused(token, "volumes.schedule_set", in, "")
	g.schedule(nil)
	refused(token, "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": "live"}, "schedule's mode")
	if err := g.run(g.must(token, "volumes.backup", in).(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	refused(token, "volumes.backup", in, "once in 6 hours")
	g.now = g.now.Add(7 * time.Hour)
	g.must(token, "volumes.backup", in)
	g.now = g.now.Add(-7 * time.Hour)
	if _, err := g.d.DB.W.Exec(`UPDATE jobs SET state = 'cancelled' WHERE kind = ? AND state = 'queued'`, jobs.KindVolumeBackup); err != nil {
		t.Fatal(err)
	}
	refused(admin(), "volumes.backup", map[string]any{"service": svc, "volume": "nope", "mode": "stop"}, "no volume")
	g.running = "the scheduled job nightly"
	refused(admin(), "volumes.backup", in, "nightly is running")

	// A scheduled copy waits for the command, then says which one it was.
	g.d.commandWait, g.d.commandPoll = 50*time.Millisecond, 10*time.Millisecond
	var id int64
	if err := g.d.DB.R.QueryRow(`SELECT id FROM jobs WHERE kind = ? AND state = 'queued'`, jobs.KindVolumeBackupScheduled).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := g.run(id); err == nil || !strings.Contains(err.Error(), "nightly was still running") {
		t.Fatal(err)
	}
	g.running = ""

	// The data of a database is copied with stop only.
	if _, err := g.d.DB.W.Exec(`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (1, 'postgres', 'app', 'app', '17', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE service_volumes SET target = '/var/lib/postgresql/data'`); err != nil {
		t.Fatal(err)
	}
	refused(admin(), "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": "live"}, "database")

	// A volume that is gone fails the copy and says so.
	job := g.must(admin(), "volumes.backup", in).(QueuedOut).Job
	if _, err := g.d.DB.W.Exec(`UPDATE service_volumes SET detached_at = 'x'`); err != nil {
		t.Fatal(err)
	}
	if err := g.run(job); err == nil || !strings.Contains(err.Error(), "no longer has") {
		t.Fatal(err)
	}
}

func TestRestoreFillsANewVolumeBesideTheOld(t *testing.T) {
	g := newRig(t)
	g.target()
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"service": svc, "backup": g.copies()[0].ID}
	restore := func() error {
		t.Helper()
		return g.run(g.must(admin(), "volumes.restore", in).(QueuedOut).Job)
	}
	spares := func() []SpareOut {
		t.Helper()
		return g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0].Spares
	}
	if _, err := g.call(admin(), "volumes.restore", map[string]any{"service": svc, "backup": 99}); err == nil {
		t.Fatal("a copy that does not exist was taken")
	}

	// A name that exists already leaves no row: a failed one would have the volume removed.
	g.agent.taken = true
	if err := restore(); err == nil || len(spares()) != 0 {
		t.Fatal(err, spares())
	}
	g.agent.taken = false

	g.agent.inErr = &agent.OpError{Code: agent.CodeDiskFull, Msg: "not enough free disk space"}
	if err := restore(); err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatal(err)
	}
	// The volume goes at once, so that it does not sit on a full disk until the next resync.
	if s := spares(); len(s) != 1 || s[0].State != "failed" || len(g.agent.removed) != 1 || len(g.agent.volumes) != 0 {
		t.Fatal(s, g.agent.removed, g.agent.volumes)
	}
	g.agent.inErr = nil

	// The next restore removes what the failed one made, and fills its own.
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	s := spares()
	if len(s) != 1 || s[0].State != "ready" || s[0].Reason != "restore" || len(g.agent.volumes) != 1 {
		t.Fatal(s, g.agent.removed, g.agent.volumes)
	}
	a := g.agent.in[len(g.agent.in)-1]
	if !strings.HasPrefix(a.Volume, "sd-01234567-s1-data.") || a.Bytes != 10 {
		t.Fatalf("%+v", a)
	}
	if _, err := g.call(admin(), "volumes.restore", in); err == nil || !strings.Contains(err.Error(), "waits already") {
		t.Fatal(err)
	}

	// An object that is not the verified one is refused.
	for _, q := range []string{`DELETE FROM spare_volumes`, `UPDATE volume_backups SET dump_sha256 = 'x'`} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := restore(); err == nil || spares()[0].State != "failed" {
		t.Fatal(err)
	}
}

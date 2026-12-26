package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
)

type uploadRig struct {
	*buildRig
	ups *uploads.Store
	dir string
}

func newUploadRig(t *testing.T) *uploadRig {
	t.Helper()
	g := newBuildRig(t)
	dir := filepath.Join(t.TempDir(), "uploads")
	ups := uploads.New(uploads.Config{Dir: dir, Free: func(string) (uint64, error) { return 1 << 40, nil }, InUse: UploadsInUse(g.st), Now: func() time.Time { return g.clk.t }})
	g.e.Uploads = ups
	g.e.RegisterUploads(g.reg, ups)
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	g.createGit("web", nil)
	return &uploadRig{g, ups, dir}
}

func onePack(t *testing.T) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "Dockerfile", Mode: 0o644, Size: 4}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("FROM"))
	_ = tw.Close()
	_ = gz.Close()
	sum := sha256.Sum256(b.Bytes())
	return b.Bytes(), hex.EncodeToString(sum[:])
}

// send begins an upload as a and delivers it.
func (u *uploadRig) send(a actions.Actor, service string) (string, string) {
	u.t.Helper()
	pack, sum := onePack(u.t)
	begun, err := callAs[UploadBeginOut](u.svcRig, a, "builds.upload_begin", m{"service": service, "bytes": len(pack), "unpacked_bytes": 4})
	if err != nil {
		u.t.Fatal(err)
	}
	if _, err := u.ups.Receive(context.Background(), uploads.OwnerOf(a), begun.Upload, bytes.NewReader(pack)); err != nil {
		u.t.Fatal(err)
	}
	return begun.Upload, sum
}

func (u *uploadRig) builds() (n int) {
	u.t.Helper()
	if err := u.st.R.QueryRow(`SELECT count(*) FROM builds WHERE source = 'upload'`).Scan(&n); err != nil {
		u.t.Fatal(err)
	}
	return n
}

func TestStartUploadQueuesABuildOfTheUploadAndTheSweepKeepsItsFile(t *testing.T) {
	u := newUploadRig(t)
	sess := seedSession(t, u.svcRig, "sess-up")
	id, sum := u.send(sess, "p/web")
	// Another checksum queues nothing, and the upload can still be used.
	if _, err := callAs[BuildStartOut](u.svcRig, sess, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": hex.EncodeToString(make([]byte, 32))}); err == nil || u.builds() != 0 {
		t.Fatalf("a wrong checksum: %v", err)
	}
	// Nor does another credential with the right id.
	if _, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum}); err == nil || u.builds() != 0 {
		t.Fatalf("another's upload: %v", err)
	}
	q, err := callAs[BuildStartOut](u.svcRig, sess, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil || q.Status != "queued" || q.Job == 0 {
		t.Fatalf("%+v %v", q, err)
	}
	var source, upload, got string
	var size int
	if err := u.st.R.QueryRow(`SELECT source, upload_id, upload_sha256, upload_bytes FROM builds WHERE job_id = ?`, q.Job).Scan(&source, &upload, &got, &size); err != nil {
		t.Fatal(err)
	}
	// upload_bytes is the size of the stored tar, which the build holds the file to.
	if st, err := os.Stat(filepath.Join(u.dir, upload+".tar")); err != nil || source != "upload" || upload != id || got != sum || int64(size) != st.Size() {
		t.Fatalf("build row %s %s %s %d", source, upload, got, size)
	}
	// Used once.
	if _, err := callAs[BuildStartOut](u.svcRig, sess, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum}); err == nil || u.builds() != 1 {
		t.Fatalf("used twice: %v", err)
	}
	// A queued build's file stays; when the build has ended it goes.
	u.clk.t = u.clk.t.Add(time.Hour)
	if err := u.ups.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(u.dir, id+".tar")
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the queued build's file: %v", err)
	}
	mustExec(t, u.st, `UPDATE builds SET status = 'failed'`)
	if err := u.ups.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the ended build's file: %v", err)
	}
}

// The build job builds what was uploaded, not the service's repository, and queues the
// deploy; an upload is never "the same program" as another build.
func TestAnUploadBuildsTheUploadedFolderAndDeploys(t *testing.T) {
	u := newUploadRig(t)
	id, sum := u.send(adminTok, "p/web")
	q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	r := u.fb.reqs[len(u.fb.reqs)-1]
	if r.Source == nil || r.Repo.URL != "" || r.Ref != "" {
		t.Fatalf("request %+v", r)
	}
	rc, err := r.Source.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if h, err := tar.NewReader(rc).Next(); err != nil || h.Name != "Dockerfile" {
		t.Fatalf("source: %v", err)
	}
	var status, repo string
	if err := u.st.R.QueryRow(`SELECT status, ifnull(source_repo, '') FROM builds WHERE job_id = ?`, q.Job).Scan(&status, &repo); err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" || repo != "" {
		t.Fatalf("%s %q", status, repo)
	}
}

// Without its file the build fails, and nothing is built from the repository instead.
func TestAnUploadWhoseFileIsGoneFails(t *testing.T) {
	u := newUploadRig(t)
	id, sum := u.send(adminTok, "p/web")
	q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(u.dir, id+".tar")); err != nil {
		t.Fatal(err)
	}
	if err := u.runJob(q.Job); err == nil || len(u.fb.reqs) != 0 {
		t.Fatalf("%v, %d builds", err, len(u.fb.reqs))
	}
}

func TestWhoAndWhatAnUploadIsRefused(t *testing.T) {
	u := newUploadRig(t)
	begin := func(a actions.Actor, service string) error {
		_, err := callAs[UploadBeginOut](u.svcRig, a, "builds.upload_begin", m{"service": service, "bytes": 100, "unpacked_bytes": 4})
		return err
	}
	mem := memberSession(t, u.svcRig, "sess-mem")
	sess := seedSession(t, u.svcRig, "sess-adm")
	for who, a := range map[string]actions.Actor{"a member": mem, "a member's token": memberTok, "an admin's write token": rigWrite} {
		if err := begin(a, "p/web"); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", who, err)
		}
	}
	for _, bad := range []m{
		{"service": "p/web", "bytes": 0, "unpacked_bytes": 1},
		{"service": "p/web", "bytes": 100<<20 + 1, "unpacked_bytes": 1},
		{"service": "p/web", "bytes": 1, "unpacked_bytes": 512<<20 + 1},
		{"service": "p/web", "bytes": 1, "unpacked_bytes": -1},
	} {
		if _, err := callAs[UploadBeginOut](u.svcRig, adminTok, "builds.upload_begin", bad); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%v: %v", bad, err)
		}
	}

	// A static site built from a folder of its repository has no way to build an upload.
	mustExec(t, u.st, `UPDATE git_sources SET static_folder = 1`)
	if err := begin(adminTok, "p/web"); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "static site built from a folder") {
		t.Errorf("an upload to a static site: %v", err)
	}
	mustExec(t, u.st, `UPDATE git_sources SET static_folder = 0`)

	// A database takes no upload.
	mustExec(t, u.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) SELECT id, 'redis', '', '', 'x' FROM services WHERE name = 'web'`)
	if err := begin(adminTok, "p/web"); err == nil {
		t.Error("an upload to a database")
	}
	mustExec(t, u.st, `DELETE FROM databases`)

	// A service of another server.
	mustExec(t, u.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, u.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('edge', 'pending', 'x', 'x')`)
	mustExec(t, u.st, `UPDATE projects SET server_name = 'edge'`)
	if err := begin(adminTok, "p/web"); err == nil {
		t.Error("an upload to another server")
	}
	mustExec(t, u.st, `UPDATE projects SET server_name = NULL`)

	// Beside a bind mount: no token at all, and a person with a fresh code; judged again when
	// the build is queued.
	id, sum := u.send(adminTok, "p/web")
	addBind(t, u.svcRig, "web")
	u.clk.t = time.Now()
	if _, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum}); !errors.Is(err, actions.ErrDenied) || u.builds() != 0 {
		t.Errorf("a bind mount added after the upload: %v", err)
	}
	stale := actions.UserSessionActor("1", "sess-adm", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	for who, a := range map[string]actions.Actor{"an admin token": adminTok, "a session without a fresh code": stale} {
		if err := begin(a, "p/web"); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("bind mount, %s: %v", who, err)
		}
	}
	if err := begin(sess, "p/web"); err != nil {
		t.Errorf("a fresh session beside a bind mount: %v", err)
	}
}

// uploadToken makes a token in the database that may only upload to the service, and the
// actor its requests have. The job runner reads the token again, with the real store.
func (u *uploadRig) uploadToken(service string) actions.Actor {
	u.t.Helper()
	mustExec(u.t, u.st, `INSERT OR IGNORE INTO users(id, username, scope, created_at, password_hash, totp_confirmed_at) VALUES (1, 'admin', 'admin', 1, 'x', 1)`)
	mustExec(u.t, u.st, `UPDATE users SET password_hash = 'x', totp_confirmed_at = 1 WHERE id = 1`)
	var app int64
	if err := u.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, service).Scan(&app); err != nil {
		u.t.Fatal(err)
	}
	mustExec(u.t, u.st, `INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, upload_only, upload_service_id)
		VALUES (77, 1, 'ci', 'abcdefgh', x'00', 'write', 1, 99999999999, 1, ?)`, app)
	u.e.Refresh = auth.NewStore(u.st, u.box, nil, auth.Options{})
	return actions.TokenActor("77", actions.RoleAdmin, actions.ScopeWrite).WithUploadOnly(app)
}

func TestAOneAppTokensBuildRunsForItsAppOnly(t *testing.T) {
	u := newUploadRig(t)
	token := u.uploadToken("web")
	u.createGit("other", nil)
	// Another app is refused by name, at every step.
	for name, in := range map[string]m{
		"builds.upload_begin": {"service": "p/other", "bytes": 1, "unpacked_bytes": 1},
		"builds.list":         {"service": "p/other"},
	} {
		if _, err := callAs[any](u.svcRig, token, name, in); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	id, sum := u.send(token, "p/web")
	q, err := callAs[BuildStartOut](u.svcRig, token, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.runJob(q.Job); err != nil {
		t.Fatalf("the token's own build: %v", err)
	}
	// The deploy that the build queued is this app's, so the limit lets its job run.
	var job, app int64
	if err := u.st.R.QueryRow(`SELECT job_id, service_id FROM deploys WHERE job_id IS NOT NULL ORDER BY id DESC LIMIT 1`).Scan(&job, &app); err != nil {
		t.Fatal(err)
	}
	limit := uploadLimit{u.st}
	for _, in := range []any{RunDeployIn{Job: job}, RunBuildIn{Job: q.Job, Service: "p/other"}} {
		if got, err := limit.Service(context.Background(), in); err != nil || got != app {
			t.Errorf("%+v: %d %v, want %d", in, got, err, app)
		}
	}
	// A queued build keeps the limit: the token is now for another app, so the job is refused.
	mustExec(t, u.st, `UPDATE builds SET status = 'queued'`)
	id, sum = u.send(token, "p/web")
	q, err = callAs[BuildStartOut](u.svcRig, token, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, u.st, `UPDATE api_tokens SET upload_service_id = (SELECT id FROM services WHERE name = 'other') WHERE id = 77`)
	builds := len(u.fb.reqs)
	if err := u.runJob(q.Job); !errors.Is(err, actions.ErrDenied) || len(u.fb.reqs) != builds {
		t.Fatalf("the job ran outside the token's app: %v", err)
	}
}

// What a one-app token is shown names no other app, in an answer or in a refusal.
func TestAOneAppTokenIsNotToldOtherAppsNames(t *testing.T) {
	u := newUploadRig(t)
	token := u.uploadToken("web")
	u.createGit("other", nil)
	id, sum := u.send(token, "p/web")
	q, err := callAs[BuildStartOut](u.svcRig, token, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, u.st, `UPDATE builds SET status = 'failed', reason = 'not started: p/other did not succeed' WHERE job_id = ?`, q.Job)
	out, err := callAs[BuildGetOut](u.svcRig, token, "builds.get", m{"service": "p/web", "number": q.Build})
	if err != nil || out.Build.Reason != "not started: another app did not succeed" {
		t.Fatalf("%q %v", out.Build.Reason, err)
	}
	list, err := callAs[BuildsListOut](u.svcRig, token, "builds.list", m{"service": "p/web"})
	if err != nil || strings.Contains(list.Builds[0].Reason, "p/other") {
		t.Fatalf("%+v %v", list, err)
	}
	// Somebody else still reads the name.
	if out := must[BuildGetOut](u.svcRig, "builds.get", m{"service": "p/web", "number": q.Build}); !strings.Contains(out.Build.Reason, "p/other") {
		t.Fatalf("%q", out.Build.Reason)
	}
}

// An adoption's service takes no upload, also with an archive that arrived before.
func TestAHeldServiceTakesNoUpload(t *testing.T) {
	u := newUploadRig(t)
	id, sum := u.send(adminTok, "p/web")
	var app int64
	if err := u.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&app); err != nil {
		t.Fatal(err)
	}
	holdService(t, u.st, app, "starting")
	for name, in := range map[string]m{
		"builds.upload_begin": {"service": "p/web", "bytes": 1, "unpacked_bytes": 1},
		"builds.start_upload": {"service": "p/web", "upload": id, "sha256": sum},
	} {
		if _, err := callAs[any](u.svcRig, adminTok, name, in); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if u.builds() != 0 {
		t.Fatal("a build of a held service was queued")
	}
}

// deploys.get names the apps a queued deploy waits for: not to a one-app token.
func TestAOneAppTokenIsNotToldWhichAppItsDeployWaitsFor(t *testing.T) {
	u := newUploadRig(t)
	token := u.uploadToken("web")
	u.createGit("other", nil)
	id, sum := u.send(token, "p/web")
	q, err := callAs[BuildStartOut](u.svcRig, token, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	first := must[BuildStartOut](u.svcRig, "builds.start", m{"service": "p/other"})
	mustExec(t, u.st, `INSERT INTO job_waits(job_id, after_job_id) SELECT job_id, ? FROM deploys ORDER BY id DESC LIMIT 1`, first.Job)
	in := m{"service": "p/web", "number": 1}
	if got := must[DeploysGetOut](u.svcRig, "deploys.get", in).WaitsFor; len(got) != 1 || got[0] != "p/other" {
		t.Fatalf("an administrator: %v", got)
	}
	out, err := callAs[DeploysGetOut](u.svcRig, token, "deploys.get", in)
	if err != nil || len(out.WaitsFor) != 1 || out.WaitsFor[0] != "another app" {
		t.Fatalf("the token: %v %v", out.WaitsFor, err)
	}
}

// serverdock up --create: a service with no image and no repository yet.
func TestAServiceCreatedForAnUpload(t *testing.T) {
	u := newUploadRig(t)
	out := must[ServiceChangeOut](u.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true, "container_port": 80})
	if out.Service.ImageRef != placeholderImage || out.Service.Git != nil {
		t.Fatalf("%+v", out.Service)
	}
	for name, extra := range map[string]m{
		"an image": {"image_ref": "nginx:1"}, "git": {"git": m{"repo_url": "https://github.com/a/b.git", "branch": "main"}},
		"a deploy": {"deploy": true}, "another server": {"server": "web1"},
	} {
		in := m{"project": "p", "name": "x", "upload": true}
		for k, v := range extra {
			in[k] = v
		}
		if _, err := callAs[any](u.svcRig, adminTok, "services.create", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Nothing to deploy until something was uploaded.
	if _, err := callAs[any](u.svcRig, adminTok, "services.deploy", m{"service": "p/laptop"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "serverdock up") {
		t.Errorf("deploy before an upload: %v", err)
	}
	id, sum := u.send(adminTok, "p/laptop")
	q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/laptop", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	if got := must[ServiceOut](u.svcRig, "services.get", m{"service": "p/laptop"}); got.ImageRef == placeholderImage {
		t.Fatal("the build's image is not the service's")
	}
	begun := must[UploadBeginOut](u.svcRig, "builds.upload_begin", m{"service": "p/web", "bytes": 1, "unpacked_bytes": 1})
	if !begun.ReplacedByPush {
		t.Error("a git service: the next push replaces an upload")
	}
}

// The uploaded files go when their build ends, however it ends, and not only at the next
// upload.
func TestAnUploadIsSweptWhenItsBuildEnds(t *testing.T) {
	u := newUploadRig(t)
	files := func() int {
		f, err := os.ReadDir(u.dir)
		if err != nil {
			t.Fatal(err)
		}
		return len(f)
	}
	queue := func() BuildStartOut {
		id, sum := u.send(adminTok, "p/web")
		q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	// A job that ran, whatever became of it.
	q := queue()
	u.e.DeployDone(jobs.Job{ID: q.Job, Kind: jobs.KindBuild})
	if files() != 1 {
		t.Fatal("a queued build lost its files")
	}
	if err := u.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	u.e.DeployDone(jobs.Job{ID: q.Job, Kind: jobs.KindBuild})
	if n := files(); n != 0 {
		t.Fatalf("%d files after the build", n)
	}
	// A queued build that is cancelled never runs.
	q = queue()
	must[BuildCancelOut](u.svcRig, "builds.cancel", m{"service": "p/web", "number": q.Build})
	if n := files(); n != 0 {
		t.Fatalf("%d files after the cancel", n)
	}
}

// The command line is told when the app has no port of its own, which a domain needs.
func TestUploadBeginSaysWhenTheAppHasNoPort(t *testing.T) {
	u := newUploadRig(t)
	for name, port := range map[string]any{"none": nil, "some": 80} {
		in := m{"project": "p", "name": name, "upload": true}
		if port != nil {
			in["container_port"] = port
		}
		must[ServiceChangeOut](u.svcRig, "services.create", in)
		out, err := callAs[UploadBeginOut](u.svcRig, adminTok, "builds.upload_begin", m{"service": "p/" + name, "bytes": 1, "unpacked_bytes": 1})
		if err != nil || out.NoPort != (port == nil) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
}

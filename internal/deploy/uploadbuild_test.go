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
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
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
	if pack, _ := onePack(t); source != "upload" || upload != id || got != sum || size != len(pack) {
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
	if err := begin(adminTok, "p/web"); err == nil {
		t.Error("an upload to a static site")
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

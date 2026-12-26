package deploy

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type imageLooks struct{ err error }

func (i *imageLooks) ImageInspect(context.Context, string, bool) (agentops.ImageInfo, error) {
	return agentops.ImageInfo{}, i.err
}

// An app made by "serverdock up --create" has no registry to pull from: Deploy runs the
// image of its newest upload again, pinned, or says to run "serverdock up".
func TestDeployOfAnUploadedAppRunsTheBuiltImage(t *testing.T) {
	u := newUploadRig(t)
	images := &imageLooks{}
	u.e.svc.Images = images
	must[ServiceChangeOut](u.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true, "container_port": 80})
	deploy := func(extra m) (DeployOut, error) {
		in := m{"service": "p/laptop"}
		for k, v := range extra {
			in[k] = v
		}
		return callAs[DeployOut](u.svcRig, adminTok, "services.deploy", in)
	}
	count := func() (n int) {
		if err := u.st.R.QueryRow(`SELECT count(*) FROM deploys`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	id, sum := u.send(adminTok, "p/laptop")
	q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/laptop", "upload": id, "sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	var tag, image string
	if err := u.st.R.QueryRow(`SELECT image_tag, image_id FROM builds WHERE job_id = ?`, q.Job).Scan(&tag, &image); err != nil {
		t.Fatal(err)
	}
	// The upload's own deploy is still queued: nothing replaces it.
	n := count()
	if _, err := deploy(nil); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "already on its way") || count() != n {
		t.Fatalf("over the upload's deploy: %v, %d deploys", err, count())
	}
	mustExec(t, u.st, `UPDATE deploys SET status = 'failed'`)
	mustExec(t, u.st, `UPDATE jobs SET state = 'failed'`)
	for name, extra := range map[string]m{"as it is": nil, "named": {"image_ref": tag}} {
		out, err := deploy(extra)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var raw string
		if err := u.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE number = ? AND service_id = (SELECT id FROM services WHERE name = 'laptop')`, out.Deploy).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		snap, err := ParseSnapshot(raw)
		if err != nil || snap.ImageID != image || snap.ImageRef != tag || snap.RepoDigest != "" {
			t.Fatalf("%s: %+v %v, want image %s", name, snap, err, image)
		}
		mustExec(t, u.st, `UPDATE deploys SET status = 'failed'`)
		mustExec(t, u.st, `UPDATE jobs SET state = 'failed'`)
	}
	n = count()
	if _, err := deploy(m{"image_ref": "serverdock.invalid/s9:b9"}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("another tag: %v", err)
	}
	images.err = &agent.OpError{Code: agent.CodeNotFound}
	if _, err := deploy(nil); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "run serverdock up again") {
		t.Errorf("a removed image: %v", err)
	}
	images.err = errors.New("Docker is away")
	if _, err := deploy(nil); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("no answer: %v", err)
	}
	images.err = nil
	mustExec(t, u.st, `UPDATE builds SET status = 'failed'`)
	if _, err := deploy(nil); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "serverdock up") {
		t.Errorf("no good build: %v", err)
	}
	if count() != n {
		t.Errorf("a refused deploy was queued: %d, want %d", count(), n)
	}
}

// The one read of a one-app token: where its own app's build looks for files.
func TestUploadInfo(t *testing.T) {
	u := newUploadRig(t)
	token := u.uploadToken("web")
	mustExec(t, u.st, `INSERT INTO projects(name, created_at) VALUES ('apps', 'x')`)
	u.createGit("web", m{"project": "apps"}) // its name is also the context folder's path
	mustExec(t, u.st, `UPDATE git_sources SET dockerfile = 'docker/Dockerfile', context_dir = 'apps/web', config_path = NULL WHERE service_id = (SELECT id FROM services WHERE name = 'web' AND project_id = (SELECT id FROM projects WHERE name = 'p'))`)
	info := func() UploadInfoOut {
		out, err := callAs[UploadInfoOut](u.svcRig, token, "builds.upload_info", m{"service": "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// A folder named like another app stays itself.
	if got := info(); got != (UploadInfoOut{Dockerfile: "docker/Dockerfile", ContextDir: "apps/web"}) {
		t.Errorf("%+v", got)
	}
	mustExec(t, u.st, `UPDATE git_sources SET config_path = 'deploy/serverdock.toml'`)
	if got := info(); got.ConfigPath != "deploy/serverdock.toml" {
		t.Errorf("%+v", got)
	}
	must[ServiceChangeOut](u.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true})
	if got, err := callAs[UploadInfoOut](u.svcRig, adminTok, "builds.upload_info", m{"service": "p/laptop"}); err != nil ||
		got != (UploadInfoOut{Dockerfile: "Dockerfile", ConfigPath: "serverdock.toml"}) {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := callAs[UploadInfoOut](u.svcRig, token, "builds.upload_info", m{"service": "p/laptop"}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("another app: %v", err)
	}
}

// An upload is built with a Dockerfile, so a Railpack app takes none, and serverdock up
// learns it before it packs anything.
func TestARailpackAppTakesNoUpload(t *testing.T) {
	u := newUploadRig(t)
	u.createGit("web", m{"project": "p", "name": "rp"})
	mustExec(t, u.st, `UPDATE git_sources SET method = 'railpack'`)
	_, info := callAs[UploadInfoOut](u.svcRig, adminTok, "builds.upload_info", m{"service": "p/rp"})
	_, begin := callAs[UploadBeginOut](u.svcRig, adminTok, "builds.upload_begin", m{"service": "p/rp", "bytes": 10, "unpacked_bytes": 10})
	for _, err := range []error{info, begin} {
		if err == nil || !strings.Contains(err.Error(), "built with Railpack from its repository: it takes no upload") {
			t.Error(err)
		}
	}
}

// Deploy of an uploaded app carries the serverdock.toml of the build whose image it runs.
func TestDeployOfAnUploadedAppKeepsItsConfigFile(t *testing.T) {
	g := newGitRig(t)
	g.e.Uploads = fakeUploads{}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true})
	if err := g.upload("laptop", "[app]\nport = 3000\ncommand = [\"/server\", \"serve\"]\n[env]\nMODE = \"live\"\n[deploy]\nbefore = { command = [\"migrate\"] }\n"); err != nil {
		t.Fatal(err)
	}
	built := snapOf(t, g.st.R, "laptop", 1)
	mustExec(t, g.st, `UPDATE builds SET image_id = ? WHERE source = 'upload'`, "sha256:"+strings.Repeat("b", 64))
	if built.Before == nil {
		t.Fatalf("the file's release step is not in the build's own deploy: %+v", built)
	}
	mustExec(t, g.st, `UPDATE deploys SET status = 'failed'`)
	mustExec(t, g.st, `UPDATE jobs SET state = 'failed'`)
	out, err := callAs[DeployOut](g.svcRig, adminTok, "services.deploy", m{"service": "p/laptop"})
	if err != nil {
		t.Fatal(err)
	}
	got := snapOf(t, g.st.R, "laptop", out.Deploy)
	if got.ContainerPort != 3000 || got.ConfigFileID == 0 || got.ConfigFileID != built.ConfigFileID || got.ImageID != "sha256:"+strings.Repeat("b", 64) || got.ImageRef != built.ImageRef {
		t.Fatalf("%+v", got)
	}
	want := built
	want.ImageID = got.ImageID
	if !reflect.DeepEqual(got, want) {
		t.Errorf("another deploy than the build's own:\n%+v\n%+v", got, want)
	}
}

// Of two successful uploads, Deploy takes the newest: its image, its file, its tag.
func TestDeployOfAnUploadedAppTakesTheNewestBuild(t *testing.T) {
	g := newGitRig(t)
	g.e.Uploads = fakeUploads{}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true})
	var tags []string
	for i, port := range []string{"3000", "4000"} {
		if err := g.upload("laptop", "[app]\nport = "+port+"\n"); err != nil {
			t.Fatal(err)
		}
		mustExec(t, g.st, `UPDATE builds SET image_id = ? WHERE number = ?`, "sha256:"+strings.Repeat(string(rune('b'+i)), 64), i+1)
		mustExec(t, g.st, `UPDATE deploys SET status = 'failed'`)
		mustExec(t, g.st, `UPDATE jobs SET state = 'failed'`)
		var tag string
		if err := g.st.R.QueryRow(`SELECT image_tag FROM builds WHERE number = ?`, i+1).Scan(&tag); err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag)
	}
	mustExec(t, g.st, `UPDATE services SET image_ref = ? WHERE name = 'laptop'`, tags[0])
	out, err := callAs[DeployOut](g.svcRig, adminTok, "services.deploy", m{"service": "p/laptop"})
	if err != nil {
		t.Fatal(err)
	}
	got := snapOf(t, g.st.R, "laptop", out.Deploy)
	if got.ContainerPort != 4000 || got.ImageRef != tags[1] || got.ImageID != "sha256:"+strings.Repeat("c", 64) {
		t.Errorf("not the newest: %+v", got)
	}
	var ref string
	if err := g.st.R.QueryRow(`SELECT image_ref FROM services WHERE name = 'laptop'`).Scan(&ref); err != nil || ref != tags[1] {
		t.Errorf("the service names %q, not %q: %v", ref, tags[1], err)
	}
}

// Between "up --create" and the first good build there is nothing to deploy, and the
// refusal does not claim that nothing was sent.
func TestDeployBeforeTheFirstUploadBuildSucceeded(t *testing.T) {
	u := newUploadRig(t)
	must[ServiceChangeOut](u.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true, "container_port": 80})
	refused := func(when string) {
		t.Helper()
		_, err := callAs[DeployOut](u.svcRig, adminTok, "services.deploy", m{"service": "p/laptop"})
		if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "no build of an upload has succeeded yet: run serverdock up again") {
			t.Errorf("%s: %v", when, err)
		}
	}
	id, sum := u.send(adminTok, "p/laptop")
	if _, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/laptop", "upload": id, "sha256": sum}); err != nil {
		t.Fatal(err)
	}
	refused("a queued first build")
	mustExec(t, u.st, `UPDATE builds SET status = 'failed'`)
	refused("a failed first build")
}

// uploaded builds an app "p/laptop" from an upload whose deploy then fails, and gives the
// image of that build.
func (u *uploadRig) uploaded() (image string) {
	u.t.Helper()
	must[ServiceChangeOut](u.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true, "container_port": 80})
	id, sum := u.send(adminTok, "p/laptop")
	q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/laptop", "upload": id, "sha256": sum})
	if err != nil {
		u.t.Fatal(err)
	}
	if err := u.runJob(q.Job); err != nil {
		u.t.Fatal(err)
	}
	if err := u.st.R.QueryRow(`SELECT image_id FROM builds WHERE job_id = ?`, q.Job).Scan(&image); err != nil {
		u.t.Fatal(err)
	}
	mustExec(u.t, u.st, `UPDATE deploys SET status = 'failed'`)
	mustExec(u.t, u.st, `UPDATE jobs SET state = 'failed'`)
	return image
}

// The first deploy failed (a variable was missing, say): the image was never live, and it
// is the only copy of the app, so clean-up keeps it for the next Deploy.
func TestTheNewestUploadBuildIsKeptThoughNeverLive(t *testing.T) {
	u := newUploadRig(t)
	image := u.uploaded()
	kept := func() bool {
		ks, err := keepSet(context.Background(), u.st.R)
		if err != nil {
			t.Fatal(err)
		}
		return ks.Kept(image)
	}
	if !kept() {
		t.Fatal("the image would be removed")
	}
	// A newer build takes its place; with a Git source the app can build again.
	mustExec(t, u.st, `UPDATE builds SET status = 'failed'`)
	if kept() {
		t.Error("the image of a failed build is kept")
	}
	mustExec(t, u.st, `UPDATE builds SET status = 'succeeded'`)
	mustExec(t, u.st, `UPDATE git_sources SET service_id = (SELECT id FROM services WHERE name = 'laptop')`)
	if kept() {
		t.Error("an app with a Git source is kept by its upload")
	}
}

// Beside a folder of the server, a build that was never live is a new program there.
func TestDeployOfAnUploadThatWasNeverLiveBesideAFolder(t *testing.T) {
	u := newUploadRig(t)
	u.e.svc.Images = &imageLooks{}
	image := u.uploaded()
	mustExec(t, u.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) SELECT id, 'bind', '/srv/x', '/x', 0, 'x' FROM services WHERE name = 'laptop'`)
	deploy := func() error {
		_, err := callAs[DeployOut](u.svcRig, rigWrite, "services.deploy", m{"service": "p/laptop"})
		return err
	}
	var de *actions.DeniedError
	if err := deploy(); !errors.As(err, &de) || !strings.Contains(de.Reason, BindGateMessage) {
		t.Fatalf("an image that was never live: %v", err)
	}
	// The one that is live may be deployed again, as before.
	mustExec(t, u.st, `UPDATE deploys SET status = 'succeeded', image_id = '`+image+`'`)
	mustExec(t, u.st, `UPDATE services SET active_deploy_id = (SELECT max(id) FROM deploys) WHERE name = 'laptop'`)
	if err := deploy(); err != nil {
		t.Errorf("the live image: %v", err)
	}
}

// What the builder could not stop is said in the build's own reason, superseded or not.
func TestAStoppedBuildSaysWhatMayStillRun(t *testing.T) {
	for reason, status := range map[string]string{"cancelled": "cancelled", jobs.ReasonSuperseded: "superseded"} {
		g := newGitRig(t)
		g.e.Uploads = fakeUploads{}
		must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true})
		ctx, cancel := context.WithCancelCause(context.Background())
		g.fb.during = func() { cancel(jobs.CancelCause{Reason: reason}) }
		g.fb.err = &build.Failure{Code: build.CodeCancelled, Msg: "the build was stopped; it may still run", Left: "; it may still run"}
		var service int64
		if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'laptop'`).Scan(&service); err != nil {
			t.Fatal(err)
		}
		q, err := g.e.Jobs.EnqueueBuild(context.Background(), jobs.NewBuild{ServiceID: service, Ref: "upload", Trigger: jobs.TriggerUser, TimeoutS: 600,
			Actor: jobs.ActorOf(adminTok), Upload: &jobs.BuildUpload{ID: strings.Repeat("u", 32), SHA256: strings.Repeat("a", 64), Bytes: 10}})
		if err != nil {
			t.Fatal(err)
		}
		j, err := jobs.NewStore(g.st, nil).Get(context.Background(), q.JobID)
		if err != nil {
			t.Fatal(err)
		}
		_ = g.e.Run(ctx, j)
		var got, why string
		if err := g.st.R.QueryRow(`SELECT status, reason FROM builds WHERE job_id = ?`, q.JobID).Scan(&got, &why); err != nil {
			t.Fatal(err)
		}
		if got != status || !strings.HasSuffix(why, "it may still run") {
			t.Errorf("%s: %s %q", reason, got, why)
		}
	}
}

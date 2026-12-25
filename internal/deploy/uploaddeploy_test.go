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
	if _, err := deploy(nil); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "run `serverdock up` again") {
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

// Deploy of an uploaded app carries the serverdock.toml of the build whose image it runs.
func TestDeployOfAnUploadedAppKeepsItsConfigFile(t *testing.T) {
	g := newGitRig(t)
	g.e.Uploads = fakeUploads{}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true})
	if err := g.upload("laptop", "[app]\nport = 3000\ncommand = [\"/server\", \"serve\"]\n[env]\nMODE = \"live\"\n"); err != nil {
		t.Fatal(err)
	}
	built := snapOf(t, g.st.R, "laptop", 1)
	mustExec(t, g.st, `UPDATE builds SET image_id = ? WHERE source = 'upload'`, "sha256:"+strings.Repeat("b", 64))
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

package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// Where a queued build runs when a builder is chosen, through the job itself: what place
// decides has to reach the build (plan 0045).
func TestABuildJobGoesWhereItIsPlaced(t *testing.T) {
	here := runtime.GOARCH
	for name, c := range map[string]struct {
		arch, builder   string // the app's server's processor, and the one the builder is for
		upload, fork    bool
		asksBuilder     bool
		localBuilds     int
		reason          string
		statusAndRecord bool
	}{
		"an ordinary build":            {arch: here, builder: here, asksBuilder: true, statusAndRecord: true},
		"an upload stays here":         {arch: here, builder: here, upload: true, localBuilds: 1},
		"a fork's build is refused":    {arch: here, builder: here, fork: true, reason: "kept for the previews of forks"},
		"the other processor's server": {arch: otherArch(), builder: otherArch(), asksBuilder: true},
	} {
		t.Run(name, func(t *testing.T) {
			var u *uploadRig
			var b *buildRig
			if c.upload {
				u = newUploadRig(t)
				b = u.buildRig
			} else {
				b = newBuildRig(t)
				b.createGit("web", nil)
			}
			statuses := &fakeStatuses{}
			b.e.Statuses = statuses
			onServer(t, b, "box")
			b.e.svc.Gate = gateFunc(func() error { return nil })
			asked := make(chan struct{}, 4)
			b.e.Servers = newSendTarget(t, t.TempDir(), func(ops map[string]agent.Handler) {
				info := ops[agent.OpServerInfo]
				ops[agent.OpServerInfo] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
					v, err := info(ctx, raw, out)
					if r, ok := v.(agent.ServerInfoResult); ok {
						r.Arch = c.arch
						return r, err
					}
					return v, err
				}
				ops[agent.OpBuildRun] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
					asked <- struct{}{}
					return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "visit evil.example"}
				}
			})
			if err := b.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
				return build.SaveDefaultBuilder(context.Background(), tx, c.builder, "maker")
			}); err != nil {
				t.Fatal(err)
			}
			if c.fork {
				b.e.Preview = &PreviewHooks{BeforeBuild: func(_ context.Context, _ int64, req *build.Request) error {
					req.Preview = &build.Preview{Project: 1, Fork: true}
					return nil
				}}
			}
			var job int64
			if c.upload {
				id, sum := u.send(adminTok, "p/web")
				q, err := callAs[BuildStartOut](b.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
				if err != nil {
					t.Fatal(err)
				}
				job = q.Job
				b.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "stop here"}
			} else {
				if _, err := callAs[BuildStartOut](b.svcRig, adminActor(), "builds.start", m{"service": "p/web"}); err != nil {
					t.Fatal(err)
				}
				if err := b.st.R.QueryRow(`SELECT job_id FROM builds ORDER BY id DESC LIMIT 1`).Scan(&job); err != nil {
					t.Fatal(err)
				}
			}
			if c.statusAndRecord {
				if _, err := b.e.gitTokenSet(context.Background(), GitTokenSetIn{Name: "st", Host: "git.example.com", Username: "u", Token: "status-token-value"}); err != nil {
					t.Fatal(err)
				}
				mustExec(t, b.st, `UPDATE git_sources SET status_provider = 'gitea', status_credential_id = (SELECT id FROM git_credentials WHERE name = 'st')`)
				mustExec(t, b.st, `UPDATE builds SET status_provider = 'gitea', status_host = 'git.example.com', status_repo = 'a/b', commit_sha = ? WHERE job_id = ?`, strings.Repeat("a", 40), job)
			}
			_ = b.runJob(job)
			var reason, builder string
			if err := b.st.R.QueryRow(`SELECT COALESCE(reason, ''), COALESCE(builder_name, '') FROM builds WHERE job_id = ?`, job).Scan(&reason, &builder); err != nil {
				t.Fatal(err)
			}
			if got := len(asked) > 0; got != c.asksBuilder {
				t.Errorf("the builder was asked: %v (%s)", got, reason)
			}
			if len(b.fb.reqs) != c.localBuilds {
				t.Errorf("%d builds here (%s)", len(b.fb.reqs), reason)
			}
			if !strings.Contains(reason, c.reason) {
				t.Errorf("reason %q", reason)
			}
			if want := map[bool]string{true: "maker"}[c.asksBuilder]; builder != want {
				t.Errorf("recorded as built on %q, want %q", builder, want)
			}
			if c.statusAndRecord {
				for _, s := range statuses.wait(t, 2) {
					if strings.Contains(s.Description, "evil.example") {
						t.Errorf("the builder wrote a public status: %q", s.Description)
					}
				}
				got := must[BuildGetOut](b.svcRig, "builds.get", m{"service": "p/web", "number": 1})
				if got.Build.Builder != "maker" || !strings.Contains(got.Build.Reason, "evil.example") {
					t.Errorf("in the panel: %+v", got.Build)
				}
			}
		})
	}
}

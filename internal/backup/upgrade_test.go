package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// upgradeOps adds what an upgrade asks of the agent to the fake.
type upgradeOps struct {
	*fakeOps
	check    agentops.DBCheckResult
	checked  []agentops.DBCheckArgs
	pulled   []string
	pullErr  error
	diskFree int64
}

const newImage = "sha256:" + "cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34"

func (f *upgradeOps) DBCheck(_ context.Context, a agentops.DBCheckArgs) (agentops.DBCheckResult, error) {
	f.checked = append(f.checked, a)
	return f.check, nil
}

func (f *upgradeOps) ImagePull(_ context.Context, ref string, _ time.Duration, _ func(agentops.PullProgress)) (agentops.PullResult, error) {
	f.pulled = append(f.pulled, ref)
	return agentops.PullResult{ImageID: newImage}, f.pullErr
}

func (f *upgradeOps) ServerInfo(context.Context) (agent.ServerInfoResult, json.RawMessage, error) {
	return agent.ServerInfoResult{DockerRootFreeBytes: f.diskFree}, nil, nil
}

func upgradeRig(t *testing.T) (*rig, *upgradeOps, *[]tested) {
	t.Helper()
	g, heard := testRig(t, "postgres")
	g.st.W.Exec(`UPDATE databases SET engine_version = '17'`)
	ops := &upgradeOps{fakeOps: g.ops, check: agentops.DBCheckResult{OK: true}, diskFree: 100 << 30}
	g.deps.Ops = ops
	return g, ops, heard
}

func (g *rig) upgradeCheck() UpgradeCheckOut {
	g.t.Helper()
	out, err := g.call(admin(), "databases.upgrade_check", map[string]any{"service": "shop/db"})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(UpgradeCheckOut)
}

func TestUpgradeCheck(t *testing.T) {
	g, ops, _ := upgradeRig(t)
	g.bucketTarget()
	ops.check.Roles = []string{"boss"}
	out := g.upgradeCheck()
	if out.From != "17" || out.To != "18" || out.Image != "postgres:18.7-alpine" || len(out.Facts) != 4 || !strings.Contains(out.Facts[1], "version 17 is kept") || len(out.Problems) != 0 || out.TriedAt != "" ||
		len(out.Losses) != 1 || out.Losses[0] != "user or role: boss" {
		t.Fatalf("%+v", out)
	}
	// db_check got the live variables; the password is in none of the answer.
	raw, _ := json.Marshal(out)
	pw := ""
	for _, e := range ops.checked[0].Env.Get() {
		if v, ok := strings.CutPrefix(e, "POSTGRES_PASSWORD="); ok {
			pw = v
		}
	}
	if pw == "" || len(ops.checked[0].Env.Get()) != 3 || strings.Contains(string(raw), pw) {
		t.Fatal(ops.checked, string(raw))
	}
}

func TestUpgradeCheckProblems(t *testing.T) {
	for name, c := range map[string]struct {
		change func(g *rig, ops *upgradeOps)
		want   string
	}{
		"wrong password": {func(_ *rig, o *upgradeOps) { o.check = agentops.DBCheckResult{Detail: "refused"} }, "stored password does not work"},
		"code of another role": {func(_ *rig, o *upgradeOps) {
			o.check = agentops.DBCheckResult{OK: true, Blockers: []string{"low owns function public.chk(integer)"}}
		}, "REASSIGN OWNED BY low TO app"},
		"a removed function in a table": {func(_ *rig, o *upgradeOps) {
			o.check = agentops.DBCheckResult{OK: true, NoLoad: []string{"column t.g"}}
		}, "cannot be loaded into MySQL 9.7: column t.g"},
		"disk too small": {func(_ *rig, o *upgradeOps) { o.diskFree = 1 << 20 }, "not enough disk space"},
		// Postgres needs eight times the dump, which three times would have let through.
		"disk too small for the load": {func(g *rig, o *upgradeOps) {
			g.st.W.Exec(`UPDATE backups SET raw_bytes = 1073741824 WHERE state = 'verified'`)
			o.diskFree = 5 << 30
		}, "not enough disk space"},
		"disk unknown": {func(_ *rig, o *upgradeOps) { o.diskFree = agent.FreeUnknown }, "cannot be read"},
		"not our image": {func(g *rig, _ *upgradeOps) {
			// A later deploy of another image (a snapshot itself cannot be changed).
			if _, err := g.st.W.Exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, committed_at)
				SELECT 8, 1, 2, kind, json_set(snapshot_json, '$.image_ref', 'postgres:17'), status, actor_kind, actor_id, created_at, committed_at FROM deploys WHERE id = 7`); err != nil {
				panic(err)
			}
			g.st.W.Exec(`UPDATE services SET active_deploy_id = 8`)
		}, "only ServerDock's own image"},
		"not live": {func(g *rig, _ *upgradeOps) { g.st.W.Exec(`UPDATE services SET active_deploy_id = NULL`) }, "deploy it first"},
		"no target": {func(g *rig, _ *upgradeOps) {
			g.st.W.Exec(`UPDATE backup_targets SET removed_at = 'x', secret = NULL, is_default = 0, state_archives = 0`)
		}, "backup target"},
	} {
		t.Run(name, func(t *testing.T) {
			g, ops, _ := upgradeRig(t)
			g.bucketTarget()
			c.change(g, ops)
			if out := g.upgradeCheck(); len(out.Problems) != 1 || !strings.Contains(out.Problems[0], c.want) {
				t.Fatalf("%q", out.Problems)
			}
		})
	}
}

// With no backup the size is unknown: the check says so and does not refuse for it.
func TestUpgradeCheckSaysWhenTheSizeIsUnknown(t *testing.T) {
	g, _, _ := upgradeRig(t)
	g.bucketTarget()
	g.st.W.Exec(`UPDATE backups SET state = 'failed'`)
	if out := g.upgradeCheck(); len(out.Problems) != 0 || len(out.Notes) != 1 || !strings.Contains(out.Notes[0], "not known") {
		t.Fatalf("%+v", out)
	}
}

func TestUpgradeTry(t *testing.T) {
	g, ops, heard := upgradeRig(t)
	try := func() (QueuedOut, error) {
		out, err := g.call(admin(), "databases.upgrade_try", map[string]any{"service": "shop/db"})
		if err != nil {
			return QueuedOut{}, err
		}
		return out.(QueuedOut), nil
	}
	q, err := try()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := try(); err == nil || !strings.Contains(err.Error(), "already queued") {
		t.Fatal(err)
	}
	// A try of an upgrade has the limits of a backup and the service's memory limit.
	if got := g.column(fmt.Sprintf(`SELECT timeout_s FROM jobs WHERE id = %d`, q.Job)); got != strconv.Itoa(jobs.BackupJobTimeoutS) {
		t.Error("the try's job limit is", got)
	}
	g.st.W.Exec(`UPDATE services SET memory_mb = 128`)
	ops.count = 3
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	g.st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE id = ?`, q.Job)
	if len(ops.pulled) != 1 || ops.pulled[0] != "postgres:18.7-alpine" || ops.starts[len(ops.starts)-1].ImageID != newImage {
		t.Fatal(ops.pulled, ops.starts)
	}
	if got := ops.starts[len(ops.starts)-1].MemoryMB; got != 128 {
		t.Error("the try's memory limit is", got)
	}
	// It is the upgrade's try: not the database's restore test, and no alert.
	if l := g.lastTest(); l.State != "" || len(*heard) != 0 {
		t.Fatal(l, *heard)
	}
	g.bucketTarget()
	if at := g.upgradeCheck().TriedAt; at == "" {
		t.Fatal("the passed try is not shown")
	}
	if try := g.upgradeCheck().Try; try == nil || try.State != "passed" {
		t.Fatal("the try's result is not shown:", try)
	}
	// A try that did not pass is shown too, with its reason.
	if _, err := g.st.W.Exec(`UPDATE restore_tests SET state = 'failed', detail = 'it did not load'`); err != nil {
		t.Fatal(err)
	}
	if out := g.upgradeCheck(); out.Try == nil || out.Try.State != "failed" || out.Try.Detail != "it did not load" || out.TriedAt != "" {
		t.Fatalf("%+v", out)
	}
	if _, err := g.st.W.Exec(`UPDATE restore_tests SET state = 'passed'`); err != nil {
		t.Fatal(err)
	}
	g.now = g.now.Add(TryValid + time.Minute)
	if at := g.upgradeCheck().TriedAt; at != "" {
		t.Fatal("a try of more than 7 days ago still counts:", at)
	}
}

func TestUpgradeRefused(t *testing.T) {
	g, _, _ := upgradeRig(t)
	for version, want := range map[string]string{"18": "newest", "": "not known"} {
		g.st.W.Exec(`UPDATE databases SET engine_version = NULLIF(?, '')`, version)
		for _, a := range []string{"databases.upgrade_check", "databases.upgrade_try"} {
			if _, err := g.call(admin(), a, map[string]any{"service": "shop/db"}); err == nil || !strings.Contains(err.Error(), want) {
				t.Error(a, version, err)
			}
		}
	}
	g.st.W.Exec(`UPDATE databases SET engine_version = '17'`)
	g.st.W.Exec(`UPDATE backups SET engine_version = '18'`)
	if _, err := g.call(admin(), "databases.upgrade_try", map[string]any{"service": "shop/db"}); err == nil || !strings.Contains(err.Error(), "no verified backup of version 17") {
		t.Error(err)
	}
	if _, err := g.call(actions.TokenActor("r", actions.RoleAdmin, actions.ScopeRead), "databases.upgrade_check", map[string]any{"service": "shop/db"}); err == nil {
		t.Error("a read token signed in to the database")
	}
}

// The facts name what stops working in the version that is gone to.
func TestUpgradeFactsNameRemovedFunctions(t *testing.T) {
	for _, c := range []struct{ engine, from, want string }{
		{"mysql", "8.4", "MD5(), SHA1()"},
		{"mysql", "8.4", "library"},
		{"postgres", "17", "23001"},
	} {
		if got := strings.Join(deploy.UpgradeFacts(c.engine, c.from), " "); !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %s", c.engine, c.from, got)
		}
	}
	if got := deploy.UpgradeFacts("redis", "7.4"); len(got) != 3 {
		t.Error(got)
	}
}

// The check's probe of the target is a name a folder and an SFTP server accept too: they
// refuse every name that is not one of ServerDock's own.
func TestUpgradeCheckWithAFolderOrSFTPTarget(t *testing.T) {
	g, _, _ := upgradeRig(t)
	g.deps.Dirs = targets.Dirs{Data: t.TempDir()}
	g.deps.S3Dial = dialLoopback
	srv := startSFTP(t)
	for _, in := range []obj{
		{"kind": "local", "name": "disk"},
		{"kind": "sftp", "name": "nas", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey},
	} {
		id := g.must(in).ID
		if _, err := g.st.W.Exec(`UPDATE backup_targets SET is_default = 0`); err != nil {
			t.Fatal(err)
		}
		if _, err := g.st.W.Exec(`UPDATE backup_targets SET is_default = 1 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if out := g.upgradeCheck(); len(out.Problems) != 0 {
			t.Errorf("%s: %q", in["name"], out.Problems)
		}
	}
}

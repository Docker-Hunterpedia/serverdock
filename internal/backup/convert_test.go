package backup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// convertOps is the agent of a convert stage. It records the calls, and fails the one named
// in fail.
type convertOps struct {
	*upgradeOps
	calls   []string
	fail    string
	compare agentops.Comparison // of the new side
	starts  []agentops.ConvertStartArgs
	loads   []agentops.ConvertLoadArgs

	passwords []agentops.DBSetPasswordArgs
	// readerKept: the helper could only shut the explorer's account.
	readerKept bool
	dumps      []agentops.ConvertDumpArgs
	onDump     func(key string) // what a copy leaves at the target
	bucket     *s3test.Fake
}

func (f *convertOps) do(name string) error {
	f.calls = append(f.calls, name)
	if f.fail == name {
		return &agent.OpError{Code: agent.CodeDocker, Msg: "boom " + name}
	}
	return nil
}

func (f *convertOps) VolumeCreateNew(context.Context, string, int64) error { return f.do("create") }
func (f *convertOps) VolumeRemove(context.Context, string, int64) error    { return f.do("remove") }

func (f *convertOps) ConvertStart(_ context.Context, a agentops.ConvertStartArgs) (agentops.ConvertStartResult, error) {
	if err := a.Check(); err != nil {
		return agentops.ConvertStartResult{}, err
	}
	f.starts = append(f.starts, a)
	side := "start old"
	if a.New {
		side = "start new"
	}
	return agentops.ConvertStartResult{}, f.do(side)
}

var oldCompare = agentops.Comparison{SHA256: strings.Repeat("1", 64), Items: 3, Rows: 40}

func (f *convertOps) ConvertDump(_ context.Context, a agentops.ConvertDumpArgs) (agentops.ConvertDumpResult, error) {
	if err := a.Check(); err != nil {
		return agentops.ConvertDumpResult{}, err
	}
	f.dumps = append(f.dumps, a)
	if f.onDump != nil {
		f.onDump(a.Key)
	}
	return agentops.ConvertDumpResult{Compare: oldCompare, Backup: agentops.BackupResult{DumpBytes: 10, DumpSHA256: strings.Repeat("2", 64), RawBytes: 20, StoredBytes: 30}}, f.do("dump")
}

func (f *convertOps) ConvertLoad(_ context.Context, a agentops.ConvertLoadArgs) (agentops.ConvertLoadResult, error) {
	if err := a.Check(); err != nil {
		return agentops.ConvertLoadResult{}, err
	}
	f.loads = append(f.loads, a)
	return agentops.ConvertLoadResult{Compare: f.compare}, f.do("load")
}

func (f *convertOps) DBSetPassword(_ context.Context, a agentops.DBSetPasswordArgs) (agentops.DBSetPasswordResult, error) {
	if err := a.Check(); err != nil {
		return agentops.DBSetPasswordResult{}, err
	}
	f.passwords = append(f.passwords, a)
	return agentops.DBSetPasswordResult{ReaderKept: f.readerKept}, f.do("password")
}

func (f *convertOps) ConvertEnd(_ context.Context, a agentops.ConvertEndArgs) (agentops.ConvertEndResult, error) {
	if a.Deploy == 0 {
		return agentops.ConvertEndResult{}, f.do("gone")
	}
	return agentops.ConvertEndResult{Removed: 1}, f.do("end")
}

func convertRig(t *testing.T) (*rig, *convertOps, deploy.DataDeploy) {
	t.Helper()
	g, up, _ := upgradeRig(t)
	bucket := g.bucketTarget()
	ops := &convertOps{upgradeOps: up, compare: oldCompare, bucket: bucket}
	g.deps.Ops = ops
	for _, q := range []string{
		`UPDATE deploys SET image_id = 'sha256:` + strings.Repeat("a", 64) + `' WHERE id = 7 AND image_id IS NULL`,
		`INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES (90, 'data_deploy', 'service:1', 'running', 'user', '1', '{}', '2026-01-01T00:00:00.000Z', '{}', '2026-01-01T00:00:00.000Z', 60, '2026-01-01T00:00:00.000Z')`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	dd := deploy.DataDeploy{Deploy: 9, Job: 90, Service: 1, ImageID: newImage,
		Snapshot: deploy.Snapshot{ImageRef: "postgres:18.7-alpine", Switch: &deploy.DataSwitch{Reason: deploy.SwitchUpgrade, Volume: "data", ToPart: "0123abcd", FromVersion: "17", ToVersion: "18"}},
		Input: deploy.CreateInput{Instance: strings.Repeat("e", 32), MemoryMB: 512, Env: []policy.EnvVar{
			{Name: "POSTGRES_USER", Value: "app"}, {Name: "POSTGRES_DB", Value: "app"}, {Name: "POSTGRES_PASSWORD", Value: "todays-password-123", Secret: true},
			{Name: "POSTGRES_HOST_AUTH_METHOD", Value: "trust"}}},
	}
	return g, ops, dd
}

func (g *rig) column(query string) string {
	g.t.Helper()
	var s string
	if err := g.st.R.QueryRow(query).Scan(&s); err != nil {
		g.t.Fatal(query, err)
	}
	return s
}

func TestConvert(t *testing.T) {
	g, ops, dd := convertRig(t)
	if err := (&Runner{d: g.deps}).Convert(context.Background(), dd); err != nil {
		t.Fatal(err)
	}
	if want := []string{"gone", "create", "start old", "dump", "end", "start new", "load", "end"}; !slices.Equal(ops.calls, want) {
		t.Fatal(ops.calls)
	}
	if got := g.column(`SELECT kind || ' ' || state || ' ' || engine_version || ' ' || dump_bytes FROM backups ORDER BY id DESC LIMIT 1`); got != "pre_upgrade verified 17 10" {
		t.Error(got)
	}
	// The row stays filling until the deploy's commit.
	if got := g.column(`SELECT state || ' ' || reason || ' ' || target || ' ' || engine_version FROM spare_volumes WHERE part = '0123abcd'`); got != "filling upgrade /var/lib/postgresql 18" {
		t.Error(got)
	}
	// The new version gets the template's variables only, and the dump is loaded without grants.
	env := ops.starts[1].Env.Get()
	if len(env) != 3 || !slices.Contains(env, "POSTGRES_PASSWORD=todays-password-123") || strings.Contains(strings.Join(env, " "), "trust") {
		t.Error("the new helper's variables")
	}
	if !slices.Contains(ops.loads[0].Dump.Get().Cmd, "--no-privileges") || ops.loads[0].DumpBytes != 10 {
		t.Error(ops.loads[0].Dump.Get().Cmd)
	}
}

func TestConvertFailuresLeaveNothing(t *testing.T) {
	steps := []string{"create", "start old", "dump", "end", "start new", "load", "compare"}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			g, ops, dd := convertRig(t)
			ops.fail = step
			if step == "compare" {
				ops.compare.Rows = 39
			}
			err := (&Runner{d: g.deps}).Convert(context.Background(), dd)
			var oe *agent.OpError
			if !errors.As(err, &oe) || oe.Msg == "" || strings.Contains(oe.Msg, "todays-password") {
				t.Fatal(err)
			}
			if got := g.column(`SELECT state FROM spare_volumes WHERE part = '0123abcd'`); got != "failed" {
				t.Error("the new volume's row is", got)
			}
			if step != "create" && ops.calls[len(ops.calls)-1] != "gone" {
				t.Error("the helpers were not confirmed gone:", ops.calls)
			}
			if n := g.column(`SELECT count(*) FROM backups WHERE state = 'running'`); n != "0" {
				t.Error("a backup row is left running")
			}
		})
	}
}

func TestConvertRefusesAChangedDatabase(t *testing.T) {
	for name, change := range map[string]func(dd *deploy.DataDeploy){
		"another version": func(dd *deploy.DataDeploy) { dd.Snapshot.Switch.FromVersion = "16" },
		"another image":   func(dd *deploy.DataDeploy) { dd.Snapshot.ImageRef = "postgres:18-alpine" },
		"not an upgrade":  func(dd *deploy.DataDeploy) { dd.Snapshot.Switch.Reason = deploy.SwitchUndo },
		"PGDATA": func(dd *deploy.DataDeploy) {
			dd.Input.Env = append(dd.Input.Env, policy.EnvVar{Name: "PGDATA", Value: "/var/lib/postgresql/data"})
		},
	} {
		g, ops, dd := convertRig(t)
		change(&dd)
		if (&Runner{d: g.deps}).Convert(context.Background(), dd) == nil || len(ops.calls) != 0 {
			t.Error(name, ops.calls)
		}
	}
}

// A row left filling by a job that ended is cleaned up; one of a running job, and every kept
// or found volume, stays.
func TestCleanSparesTakesAFillingRowWithoutAJob(t *testing.T) {
	g, ops, _ := convertRig(t)
	g.st.W.Exec(`INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES (91, 'data_deploy', 'service:1', 'failed', 'user', '1', '{}', '2026-01-01T00:00:00.000Z', '{}', '2026-01-01T00:00:00.000Z', 60, '2026-01-01T00:00:00.000Z')`)
	for part, row := range map[string]struct {
		state string
		job   int
	}{"aaaaaaaa": {"filling", 91}, "bbbbbbbb": {"filling", 90}, "cccccccc": {"kept", 91}, "dddddddd": {"found", 91}} {
		if _, err := g.st.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, job_id, created_at, since)
			VALUES (1, 'data', ?, ?, 'upgrade', '/x', ?, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, part, row.state, row.job); err != nil {
			t.Fatal(err)
		}
	}
	if err := deploy.CleanSpares(context.Background(), g.st, ops, strings.Repeat("e", 32), []int64{1}, nil, g.deps.Log); err != nil {
		t.Fatal(err)
	}
	if got := g.column(`SELECT group_concat(part, ' ') FROM (SELECT part FROM spare_volumes ORDER BY part)`); got != "bbbbbbbb cccccccc dddddddd" {
		t.Error(got)
	}
}

// A copy that failed its check is not left at the target, and the upload was sized from the
// last copy, or for the largest there is.
func TestConvertDeletesACopyThatFailed(t *testing.T) {
	for _, earlier := range []bool{true, false} {
		g, ops, dd := convertRig(t)
		bucket := ops.bucket
		if !earlier {
			g.st.W.Exec(`UPDATE backups SET state = 'failed'`)
		}
		ops.fail = "dump"
		ops.onDump = func(key string) { bucket.Lock(); bucket.Objects[key] = []byte("x"); bucket.Unlock() }
		if (&Runner{d: g.deps}).Convert(context.Background(), dd) == nil {
			t.Fatal("no error")
		}
		bucket.Lock()
		_, there := bucket.Objects[ops.dumps[0].Key]
		bucket.Unlock()
		if there {
			t.Error("the object is left")
		}
		if e := ops.dumps[0].Estimate; e <= 0 || (e == stream.MaxCopy) == earlier {
			t.Error("the estimate", earlier, e)
		}
	}
}

// Plan 0047: the password helper removes the data explorer's account from an old volume, and
// the record of it goes with it. A helper that failed leaves the record.
func TestPasswordHelperDropsTheReaderRecord(t *testing.T) {
	for _, fail := range []bool{false, true} {
		g, ops, dd := convertRig(t)
		if _, err := g.st.W.Exec(`INSERT INTO database_readers(service_id, account, password_enc, created_at) VALUES (1, 'serverdock_reader', x'00', 1)`); err != nil {
			t.Fatal(err)
		}
		if fail {
			ops.fail = "password"
		}
		if err := g.deps.BeforeStart(context.Background(), dd); (err != nil) != fail {
			t.Fatal(fail, err)
		}
		want := "0"
		if fail {
			want = "1"
		}
		if got := g.column(`SELECT count(*) FROM database_readers`); got != want || len(ops.passwords) != 1 {
			t.Errorf("failed %v: %s rows, %d helpers", fail, got, len(ops.passwords))
		}
	}
}

// An account the helper could only shut is stored, for the explorer's page; one it removed
// clears that.
func TestPasswordHelperStoresAReaderThatWasOnlyShut(t *testing.T) {
	g, ops, dd := convertRig(t)
	for _, c := range []struct {
		kept bool
		want string
	}{{true, "1"}, {false, "0"}} {
		ops.readerKept = c.kept
		if err := g.deps.BeforeStart(context.Background(), dd); err != nil {
			t.Fatal(err)
		}
		if got := g.column(`SELECT reader_kept FROM databases WHERE service_id = 1`); got != c.want {
			t.Errorf("kept %v: stored %s", c.kept, got)
		}
	}
}

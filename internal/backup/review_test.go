package backup

// The cases of the track A reviews.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// unmount puts an empty folder where the target's was, as a disk that is gone does.
func unmount(t *testing.T, dir string) (mount func()) {
	t.Helper()
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dir+".away", dir); err != nil {
			t.Fatal(err)
		}
	}
}

func (g *rig) works(id int64) bool {
	g.t.Helper()
	out, err := g.call(admin(), "backups.target_test", obj{"id": id})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(TestOut).OK
}

// Renaming a target while its disk is not mounted writes nothing to the disk underneath.
func TestRenameWithoutTheDisk(t *testing.T) {
	g := newRig(t)
	g.deps.Dirs = targets.Dirs{Data: t.TempDir()}
	g.deps.S3Dial = dialLoopback
	srv := startSFTP(t)
	local := g.must(obj{"kind": "local"})
	sftp := g.must(obj{"kind": "sftp", "name": "N", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey})
	if !g.works(local.ID) || !g.works(sftp.ID) {
		t.Fatal("not working to begin with")
	}
	for _, c := range []struct {
		id  int64
		dir string
		in  obj
	}{
		{local.ID, local.Dir, obj{"id": local.ID, "kind": "local", "name": "renamed"}},
		{sftp.ID, srv.Dir, obj{"id": sftp.ID, "kind": "sftp", "name": "renamed too", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "keep_secret": true, "host_key": srv.HostKey}},
	} {
		mount := unmount(t, c.dir)
		g.must(c.in)
		if g.works(c.id) {
			t.Error(c.id, "the empty folder was taken for the target")
		}
		if left, _ := filepath.Glob(filepath.Join(c.dir, "*")); len(left) != 0 {
			t.Error(c.id, "written on the disk underneath:", left)
		}
		mount()
		if !g.works(c.id) {
			t.Error(c.id, "the real disk is refused")
		}
	}
}

// Copies that cannot be reached do not push out copies that can.
func TestKeepCountsPerReachableTarget(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	var a int64
	if err := g.st.R.QueryRow(`SELECT id FROM backup_targets WHERE is_default = 1`).Scan(&a); err != nil {
		t.Fatal(err)
	}
	gone := g.must(s3In("gone", "other", ""))
	g.exec(`UPDATE backup_targets SET removed_at = 'x', secret = NULL WHERE id = ?`, gone.ID)
	g.exec(`UPDATE databases SET keep = 3`)
	row := func(n int, kind string, target int64) {
		key := "serverdock/shop-db/k" + string(rune('a'+n)) + ".sdbk"
		g.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at, target_id) VALUES (1, 'shop/db', 'postgres', ?, 'verified', ?, '2020-01-01T00:00:00.000Z', ?)`, kind, key, target)
		bucket.Lock()
		bucket.Objects[key] = []byte("x")
		bucket.Unlock()
	}
	row(0, "manual", a)
	row(1, "manual", a)
	row(2, "pre_update", a)
	for n := 3; n < 6; n++ {
		row(n, "manual", gone.ID)
	}
	row(6, "pre_update", gone.ID)
	g.run.prune(context.Background(), 1)
	states := g.states()
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		if s := states["serverdock/shop-db/k"+n+".sdbk"]; !strings.HasPrefix(s, "verified") {
			t.Error(n, s)
		}
	}
}

// The row is there, with its target, before the target is opened: a target that is moved
// meanwhile sees the copy, and one that is gone fails the backup.
func TestRowBeforeTheTarget(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	var moved error
	g.ops.onRun = func(string) {
		_, moved = g.set(obj{"id": 1, "endpoint": "https://10.255.255.1", "region": "eu-central-1", "bucket": "elsewhere", "access_key": "abc", "secret_key": "12345678"})
	}
	g.manualBackup()
	if !errors.Is(moved, actions.ErrConflict) {
		t.Error("moved under a running backup:", moved)
	}
	g.exec(`INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, started_at, target_id) VALUES (99, 1, 'shop/db', 'postgres', 'manual', 'running', 'k', 'x', 1)`)
	g.exec(`UPDATE backup_targets SET removed_at = 'x', secret = NULL, is_default = 0, state_archives = 0`)
	if _, err := g.run.prepare(context.Background(), 1, 99); err == nil || !strings.Contains(err.Error(), "was removed") {
		t.Error(err)
	}
}

// A restart during the read-back leaves a whole object, which goes.
func TestInterruptedCopyIsDeleted(t *testing.T) {
	for _, c := range []struct {
		name            string
		other, restored bool
		gone            bool
	}{{"another verified copy", true, false, true}, {"the only copy", false, false, false}, {"from a state archive", true, true, false}} {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(t)
			g.database("postgres")
			bucket := g.bucketTarget()
			if c.other {
				g.addCopy(bucket, 1, true)
			}
			const key = "serverdock/shop-db/cut.sdbk"
			g.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, error, object_key, started_at, finished_at, target_id) VALUES (1, 'shop/db', 'postgres', 'manual', 'failed', 'interrupted by restart', ?, '2026-01-01T00:00:00.000Z', '2030-01-01T00:00:00.000Z', (SELECT id FROM backup_targets WHERE is_default = 1))`, key)
			if c.restored {
				g.exec(`INSERT INTO meta(key, value) VALUES (?, '2026-06-01T00:00:00.000Z')`, statebackup.VolumesRestoredKey)
			}
			bucket.Lock()
			bucket.Objects[key] = []byte("whole")
			bucket.Unlock()
			g.deps.SettleInterrupted(context.Background(), g.now.AddDate(-1, 0, 0))
			bucket.Lock()
			defer bucket.Unlock()
			if _, there := bucket.Objects[key]; there == c.gone {
				t.Error("there:", there)
			}
		})
	}
}

// A folder changed while the first test marks it gets a marker of its own.
func TestMarkerOfAChangedFolder(t *testing.T) {
	g := newRig(t)
	g.deps.S3Dial = dialLoopback
	srv := startSFTP(t)
	if err := os.Mkdir(filepath.Join(srv.Dir, "new"), 0o700); err != nil {
		t.Fatal(err)
	}
	in := obj{"kind": "sftp", "name": "N", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey}
	one := g.must(in)
	read, err := g.deps.targetByID(context.Background(), one.ID) // as the first test read it
	if err != nil {
		t.Fatal(err)
	}
	in["id"], in["folder"] = one.ID, "new"
	g.must(in)
	if err := g.deps.ensurePlaced(context.Background(), &read); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := g.st.R.QueryRow(`SELECT marker FROM backup_targets WHERE id = ?`, one.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	there, err := os.ReadFile(filepath.Join(srv.Dir, "new", ".serverdock-target"))
	if err != nil || strings.TrimSpace(string(there)) != stored || read.Args.SFTP.Folder != "new" || !g.works(one.ID) {
		t.Fatal(stored, string(there), err)
	}
}

// Moving a database says how many copies stay, and where.
func TestTargetUseSaysWhatStays(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	g.manualBackup()
	g.manualBackup()
	two := g.must(s3In("second", "other", ""))
	out, err := g.call(admin(), "backups.target_use", obj{"service": "shop/db", "id": two.ID})
	if err != nil {
		t.Fatal(err)
	}
	left := out.(TargetUseOut).Left
	if len(left) != 1 || left[0].Copies != 2 || !strings.Contains(left[0].Place, "bucket") {
		t.Fatalf("%+v", left)
	}
	out, err = g.call(admin(), "backups.target_use", obj{"service": "shop/db", "id": 0})
	if err != nil || len(out.(TargetUseOut).Left) != 0 {
		t.Fatal(out, err)
	}
}

// A .partial that a cut-off backup left is removed by a later backup, after a restart too,
// and only where the marker is.
func TestLeftoverPartialIsRemoved(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.deps.Dirs = targets.Dirs{Data: t.TempDir()}
	local := g.must(obj{"kind": "local"})
	const key = "serverdock/shop-db/cut.sdbk"
	partial := filepath.Join(local.Dir, key+".partial")
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, error, object_key, started_at, finished_at, target_id) VALUES (1, 'shop/db', 'postgres', 'manual', 'failed', 'interrupted by restart', ?, '2026-12-09T00:00:00.000Z', '2026-12-09T00:00:00.000Z', ?)`, key, local.ID)
	// The same over SFTP.
	g.deps.S3Dial = dialLoopback
	srv := startSFTP(t)
	remote := g.must(obj{"kind": "sftp", "name": "N", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey})
	if !g.works(remote.ID) {
		t.Fatal("sftp")
	}
	there := filepath.Join(srv.Dir, key+"2.partial")
	if err := os.MkdirAll(filepath.Dir(there), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(there, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, error, object_key, started_at, finished_at, target_id) VALUES (1, 'shop/db', 'postgres', 'manual', 'failed', 'x', ?, '2026-12-09T00:00:00.000Z', '2026-12-09T00:00:00.000Z', ?)`, key+"2", remote.ID)
	// The restart finds the disk away.
	mount := unmount(t, local.Dir)
	g.deps.SettleInterrupted(context.Background(), g.now.AddDate(-1, 0, 0))
	g.run.sweepPartials(context.Background(), 1)
	mount()
	if _, err := os.Stat(partial); err != nil {
		t.Fatal(err)
	}
	g.manualBackup()
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("still there:", err)
	}
	if _, err := os.Stat(there); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("still on the SFTP server:", err)
	}
}

package agentops

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const testPass = "throwaway-password-0123456789"

func restoreTestDB(engine string) RestoreTestDB {
	return RestoreTestDB{Test: 4, Engine: engine, User: "app", DBName: "app", Password: testPass}
}

func startArgs(engine string) RestoreTestStartArgs {
	return RestoreTestStartArgs{DB: restoreTestDB(engine), ImageID: imgID, MemoryMB: 256, RawBytes: 1000}
}

// testBackup takes a real backup of dump into the fake bucket and returns what a load needs.
func testBackup(t *testing.T, r *rig, args BackupArgs, engine string, dump []byte) BackupArgs {
	t.Helper()
	r.fd.execOut = dump
	args.Dump.Engine = engine
	if engine == "redis" {
		args.Dump.Cmd = []string{"redis-cli", "--rdb", "-"}
	}
	res, err := r.cl.BackupRun(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	args.Wrapped, args.DumpBytes, args.DumpSHA256, args.RawBytes = "", res.DumpBytes, res.DumpSHA256, res.RawBytes
	args.Dump = DumpSpec{Engine: engine}
	if engine != "redis" {
		args.Dump.Cmd = []string{"the-restore-command"}
	}
	r.fd.execOut = nil
	return args
}

func (f *fakeDocker) testContainers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.containers {
		if c.Labels[LabelRestoreTest] != "" {
			n++
		}
	}
	return n
}

func TestRestoreTestEndToEnd(t *testing.T) {
	table := "odd`name; DROP"
	for engine, c := range map[string]struct {
		reply func(cmd []string) (string, int)
		env   string
		count int64
	}{
		"postgres": {func(cmd []string) (string, int) {
			if cmd[0] == "psql" {
				return "42\n", 0
			}
			return "", 0
		}, "POSTGRES_PASSWORD=" + testPass, 42},
		"mysql": {func(cmd []string) (string, int) {
			if strings.Contains(strings.Join(cmd, " "), "HEX(") {
				return hex.EncodeToString([]byte("users")) + "\n" + hex.EncodeToString([]byte(table)) + "\n", 0
			}
			return "a row of a table", 0
		}, "MYSQL_ROOT_PASSWORD=" + testPass, 2},
		"redis": {func(cmd []string) (string, int) {
			if cmd[len(cmd)-1] == "dbsize" {
				return "7\n", 0
			}
			return "PONG\n", 0
		}, "", 7},
	} {
		t.Run(engine, func(t *testing.T) {
			r, _, args := backupRig(t)
			ctx := context.Background()
			dump := []byte(strings.Repeat("a dump ", 2000))
			load := testBackup(t, r, args, engine, dump)
			r.fd.execReply = c.reply
			id, err := r.cl.RestoreTestStart(ctx, startArgs(engine))
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Labels     map[string]string
				Env        []string
				HostConfig map[string]any
			}
			if err := json.Unmarshal(r.fd.createBodies[len(r.fd.createBodies)-1], &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Labels) != 3 || body.Labels[LabelRestoreTest] != "4" || body.Labels[LabelInstance] != testInstance {
				t.Fatalf("labels: %v", body.Labels)
			}
			if body.HostConfig["NetworkMode"] != "none" || body.HostConfig["Mounts"] != nil || (c.env != "" && !strings.Contains(strings.Join(body.Env, " "), c.env)) {
				t.Fatalf("create body: %v", body.HostConfig)
			}
			load.Container = id
			if err := r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: restoreTestDB(engine), Backup: load}); err != nil {
				t.Fatal(err)
			}
			if engine == "redis" {
				if !bytes.Equal(r.fd.archives["/data/dump.rdb"], dump) {
					t.Fatal("the dump is not in the container")
				}
			} else if !bytes.Equal(r.fd.execStdin[len(r.fd.execStdin)-1], dump) {
				t.Fatal("the restore command did not get the dump")
			}
			n, err := r.cl.RestoreTestCheck(ctx, RestoreTestCheckArgs{DB: restoreTestDB(engine), ID: id})
			if err != nil || n != c.count {
				t.Fatalf("check: %d %v", n, err)
			}
			if engine == "mysql" {
				if got, want := string(r.fd.execStdin[len(r.fd.execStdin)-1]), "SELECT * FROM `users` LIMIT 1;\nSELECT * FROM `odd``name; DROP` LIMIT 1;\n"; got != want {
					t.Fatalf("the row queries: %q", got)
				}
			}
			if n, err := r.cl.RestoreTestEnd(ctx, 4); err != nil || n != 1 || r.fd.testContainers() != 0 {
				t.Fatalf("end: %d %v", n, err)
			}
			if q := r.fd.deleteQueries[len(r.fd.deleteQueries)-1]; !strings.Contains(q, "v=1") {
				t.Fatalf("the anonymous volume stays: %s", q)
			}
		})
	}
}

func TestRestoreTestStartRefusals(t *testing.T) {
	free, ferr := uint64(100<<30), error(nil)
	r := newRig(t, func(d *Deps) { d.freeBytes = func(string) (uint64, error) { return free, ferr } })
	r.fd.dataRoot = "/var/lib/docker"
	try := func(name, code, want string, change func(a *RestoreTestStartArgs)) {
		t.Helper()
		a := startArgs("postgres")
		change(&a)
		_, err := r.cl.RestoreTestStart(context.Background(), a)
		if !IsCode(err, code) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), testPass) {
			t.Errorf("%s: %v", name, err)
		}
	}
	try("no id", agent.CodeInvalid, "test", func(a *RestoreTestStartArgs) { a.DB.Test = 0 })
	try("another engine", agent.CodeInvalid, "engine", func(a *RestoreTestStartArgs) { a.DB.Engine = "mongo" })
	try("a user with a quote", agent.CodeInvalid, "user", func(a *RestoreTestStartArgs) { a.DB.User = "a'b" })
	try("a database that is an option", agent.CodeInvalid, "name", func(a *RestoreTestStartArgs) { a.DB.DBName = "-x" })
	try("a short password", agent.CodeInvalid, "password", func(a *RestoreTestStartArgs) { a.DB.Password = "x" })
	try("an image reference", agent.CodeInvalid, "image", func(a *RestoreTestStartArgs) { a.ImageID = "postgres:17" })
	try("no memory limit", agent.CodeInvalid, "memory", func(a *RestoreTestStartArgs) { a.MemoryMB = 0 })
	try("no size", agent.CodeInvalid, "size", func(a *RestoreTestStartArgs) { a.RawBytes = 0 })
	try("an image that is gone", agent.CodeNotFound, "not on this server", func(a *RestoreTestStartArgs) { a.ImageID = "sha256:" + strings.Repeat("e", 64) })
	free = 9<<30 - 1
	try("less than 8 times a Postgres dump and 1 GB", agent.CodeDiskFull, "needs 9216 MB", func(a *RestoreTestStartArgs) { a.RawBytes = 1 << 30 })
	free = 4<<30 - 1
	try("less than 3 times a MySQL dump and 1 GB", agent.CodeDiskFull, "needs 4096 MB", func(a *RestoreTestStartArgs) { a.DB.Engine, a.RawBytes = "mysql", 1<<30 })
	free = policy.MinFreeBytes
	try("a small dump and no more than 1 GB", agent.CodeDiskFull, "needs 1025 MB", func(a *RestoreTestStartArgs) {})
	free, ferr = 0, fmt.Errorf("statfs")
	try("free space unknown", agent.CodeDiskFull, "cannot be read", func(a *RestoreTestStartArgs) {})
	free, ferr = 100<<30, nil
	if r.fd.called("POST /containers/create") != 0 {
		t.Fatal("a refused start made a container")
	}
	free = 9 << 30
	r.fd.execReply = func([]string) (string, int) { return "", 0 }
	a := startArgs("postgres")
	a.RawBytes = 1 << 30
	if _, err := r.cl.RestoreTestStart(context.Background(), a); err != nil {
		t.Fatalf("exactly 8 times the dump and 1 GB: %v", err)
	}
}

// Every way a start can fail after the create takes the container away again.
func TestRestoreTestStartLeavesNothing(t *testing.T) {
	t.Run("out of memory", func(t *testing.T) {
		r := newRig(t)
		r.fd.execReply = func([]string) (string, int) {
			c := r.fd.containers[len(r.fd.containers)-1] // the fake holds its lock here
			c.State, c.OOM = "exited", true
			return "", 1
		}
		if _, err := r.cl.RestoreTestStart(context.Background(), startArgs("mysql")); err == nil || !strings.Contains(err.Error(), "out of memory") {
			t.Fatal(err)
		}
		if r.fd.testContainers() != 0 {
			t.Fatal("the container is still there")
		}
	})
	t.Run("stopped by the caller", func(t *testing.T) {
		r := newRig(t)
		// It answers, but not PONG: a Redis that is loading, or wants another password.
		r.fd.execReply = func([]string) (string, int) { return "NOAUTH Authentication required.\n", 0 }
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if _, err := r.cl.RestoreTestStart(ctx, startArgs("redis")); err == nil {
			t.Fatal("a Redis that does not answer PONG is ready")
		}
		for i := 0; r.fd.testContainers() != 0; i++ { // the op ends on its own time
			if i > 500 {
				t.Fatal("the container is still there")
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

// The disk is watched while the dump is loaded: when it gets low, or cannot be read any more,
// the restore stops, says so, and its container is gone with its volume.
func TestRestoreTestLoadStopsWhenTheDiskGetsLow(t *testing.T) {
	for name, c := range map[string]struct {
		free func(look int) (uint64, error) // look counts from 1 once the load has started
		want string                         // "": the load ends well
	}{
		"it gets low": {func(n int) (uint64, error) {
			if n < 4 {
				return policy.MinFreeBytes, nil
			}
			return policy.MinFreeBytes - 1, nil
		}, "not enough free disk space: the restore was stopped when only 1023 MB were free"},
		"it cannot be read": {func(int) (uint64, error) { return 0, errors.New("statfs") }, "the free disk space cannot be read, so the restore was stopped"},
		"it is not read now and then": {func(n int) (uint64, error) {
			if n%restoreTestDiskMisses != 0 {
				return 0, errors.New("statfs")
			}
			return policy.MinFreeBytes, nil
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var looks atomic.Int64
			r, _, args := backupRig(t, func(d *Deps) {
				d.diskEvery = 2 * time.Millisecond
				d.freeBytes = func(string) (uint64, error) { return c.free(int(looks.Add(1))) }
			})
			r.fd.dataRoot = "/var/lib/docker"
			ctx := context.Background()
			load := testBackup(t, r, args, "postgres", []byte("a dump"))
			load.Container = r.fd.add(&fakeContainer{Name: "t4", Labels: map[string]string{LabelManaged: "1", LabelInstance: testInstance, LabelRestoreTest: "4"}}).ID
			// The restore command takes its input and works on: only the watcher, or in the good
			// case the test after 20 looks, ends it.
			gone := make(chan struct{})
			t.Cleanup(func() { close(gone) })
			r.fd.extra = http.NewServeMux()
			r.fd.extra.HandleFunc("POST /exec/{id}/start", func(w http.ResponseWriter, _ *http.Request) {
				conn, brw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				brw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
				brw.Flush()
				_, _ = io.Copy(io.Discard, brw)
				for c.want != "" || looks.Load() < 20 {
					select {
					case <-gone:
						return
					case <-time.After(time.Millisecond):
					}
				}
			})
			err := r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: restoreTestDB("postgres"), Backup: load})
			if c.want == "" {
				if err != nil || r.fd.testContainers() != 1 {
					t.Fatalf("%v, %d containers", err, r.fd.testContainers())
				}
			} else {
				if !IsCode(err, agent.CodeDiskFull) || !strings.Contains(err.Error(), c.want) {
					t.Fatal(err)
				}
				if r.fd.testContainers() != 0 {
					t.Fatal("the container is still there")
				}
				if q := r.fd.deleteQueries[len(r.fd.deleteQueries)-1]; !strings.Contains(q, "v=1") {
					t.Fatalf("the anonymous volume stays: %s", q)
				}
			}
			n := looks.Load()
			time.Sleep(20 * time.Millisecond)
			if looks.Load() != n {
				t.Fatal("the watcher outlived the load")
			}
		})
	}
}

// Load and check take only the container of that test: not the database's own, not another
// test's, not one that also carries the labels of a service.
func TestRestoreTestOpsTakeOnlyTheirContainer(t *testing.T) {
	r, _, args := backupRig(t)
	ctx := context.Background()
	load := testBackup(t, r, args, "postgres", []byte("a dump"))
	labels := func(extra map[string]string) map[string]string {
		l := map[string]string{LabelManaged: "1", LabelInstance: testInstance, LabelRestoreTest: "4"}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	live := args.Container
	execs := len(r.fd.execs)
	for name, id := range map[string]string{
		"the live database": live,
		"another test":      r.fd.add(&fakeContainer{Name: "t5", Labels: labels(map[string]string{LabelRestoreTest: "5"})}).ID,
		"another install":   r.fd.add(&fakeContainer{Name: "t6", Labels: labels(map[string]string{LabelInstance: strings.Repeat("f", 32)})}).ID,
		"a service's label": r.fd.add(&fakeContainer{Name: "t7", Labels: labels(map[string]string{LabelService: "7"})}).ID,
	} {
		load.Container = id
		if err := r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: restoreTestDB("postgres"), Backup: load}); !IsCode(err, agent.CodeRefusedUnowned) {
			t.Errorf("load into %s: %v", name, err)
		}
		if _, err := r.cl.RestoreTestCheck(ctx, RestoreTestCheckArgs{DB: restoreTestDB("postgres"), ID: id}); !IsCode(err, agent.CodeRefusedUnowned) {
			t.Errorf("check of %s: %v", name, err)
		}
	}
	if len(r.fd.execs) != execs {
		t.Fatal("a command ran in a container that was refused")
	}
	mine := r.fd.add(&fakeContainer{Name: "t4", Labels: labels(nil)}).ID
	// The live restore never takes a test's container either.
	load.Container = mine
	if _, err := r.cl.BackupRestore(ctx, load); !IsCode(err, agent.CodeRefusedUnowned) {
		t.Errorf("backup_restore into a test: %v", err)
	}
	db := restoreTestDB("mysql")
	if err := r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: db, Backup: load}); !IsCode(err, agent.CodeInvalid) {
		t.Errorf("a dump of another engine: %v", err)
	}
	// The sweep takes the containers of our tests, running or not, and nothing else.
	r.fd.find(mine).State = "exited"
	n, err := r.cl.RestoreTestEnd(ctx, 0)
	if err != nil || n != 2 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if r.fd.find(live) == nil || r.fd.find("t6") == nil || r.fd.find("t7") == nil {
		t.Fatal("the sweep removed something that is not a test's")
	}
	if _, err := r.cl.RestoreTestEnd(ctx, -1); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("a negative test: %v", err)
	}
}

// What the database's programs print never leaves the agent: not in an error, not in the log.
func TestRestoreTestKeepsOutputToItself(t *testing.T) {
	const row = "alice@example.com, 4111-1111"
	log := &syncBuf{}
	r, bucket, args := backupRig(t, func(d *Deps) {
		d.Log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ctx := context.Background()
	load := testBackup(t, r, args, "postgres", []byte("a dump"))
	id := r.fd.add(&fakeContainer{Name: "t4", Labels: map[string]string{LabelManaged: "1", LabelInstance: testInstance, LabelRestoreTest: "4"}}).ID
	load.Container = id
	r.fd.execStderr = "ERROR: duplicate key " + row
	r.fd.execReply = func([]string) (string, int) { return "Key (email)=(" + row + ")", 1 }
	checks := []error{
		r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: restoreTestDB("postgres"), Backup: load}),
	}
	_, err := r.cl.RestoreTestCheck(ctx, RestoreTestCheckArgs{DB: restoreTestDB("postgres"), ID: id})
	checks = append(checks, err)
	r.fd.execReply = func([]string) (string, int) { return row, 0 } // it "works", with something that is no count
	_, err = r.cl.RestoreTestCheck(ctx, RestoreTestCheckArgs{DB: restoreTestDB("postgres"), ID: id})
	checks = append(checks, err)
	r.fd.find(id).OOM = true
	r.fd.execReply = func([]string) (string, int) { return row, 1 }
	oom := r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: restoreTestDB("postgres"), Backup: load})
	if oom == nil || !strings.Contains(oom.Error(), "out of memory") {
		t.Errorf("a load that ran out of memory: %v", oom)
	}
	bucket.Corrupt = true
	checks = append(checks, oom, r.cl.RestoreTestLoad(ctx, RestoreTestLoadArgs{DB: restoreTestDB("postgres"), Backup: load}))
	for i, err := range checks {
		if err == nil || strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "4111") {
			t.Errorf("%d: %v", i, err)
		}
	}
	for _, s := range []string{"alice", "4111", testPass, s3Secret} {
		if strings.Contains(log.String(), s) {
			t.Errorf("the log holds %q", s)
		}
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(f, RestoreTestLoadArgs{DB: restoreTestDB("mysql"), Backup: load}); strings.Contains(s, testPass) || strings.Contains(s, s3Secret) {
			t.Errorf("%s prints a secret", f)
		}
	}
}

// Only an agent that can reach a backup target says it can test one.
func TestRestoreTestCapability(t *testing.T) {
	has := func(r *rig) bool {
		infoDocker(r.fd)
		info, _, err := r.cl.ServerInfo(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return info.HasCap(agent.CapRestoreTest)
	}
	r, _, _ := backupRig(t)
	if !has(r) || has(newRig(t)) {
		t.Fatal("restore_test/1 must be listed with the S3 dialer, and only then")
	}
}

// What watches the apps never sees a test: its container is listed as not one of ours, and
// its events are not passed on.
func TestRestoreTestIsNoApp(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.fd.execReply = func([]string) (string, int) { return "", 0 }
	id, err := r.cl.RestoreTestStart(ctx, startArgs("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := r.cl.ContainerList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Containers {
		if e.ID == id && (!e.Unowned || e.Labels.Service != "") {
			t.Errorf("listed as a version of an app: %+v", e)
		}
	}
	if err := r.cl.ContainerStop(ctx, id, 0); !IsCode(err, agent.CodeRefusedUnowned) {
		t.Errorf("container_stop on a test: %v", err)
	}
	app := strings.Repeat("a", 64)
	r.fd.events = func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, strings.Replace(eventLine("die", id), `"Attributes":{`, `"Attributes":{"serverdock.restore_test":"4",`, 1))
		io.WriteString(w, eventLine("die", app))
	}
	var got []Event
	if err := r.cl.Events(ctx, nil, func(e Event) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != app {
		t.Fatalf("events: %+v", got)
	}
}

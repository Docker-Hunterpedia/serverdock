package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// The news file of a release (plan 0054 D10): shown only when it is signed by a release key, is for
// that version and is plain text. Whatever is wrong with it, the check itself still works.
func TestUpdateNews(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	good := release.NewsHeaderLine + "\n" + suNew + "\n- Server tasks have buttons.\n"
	other := releasetest.NewKey(t)
	for _, c := range []struct {
		name  string
		news  string
		sig   func([]byte) []byte
		wants []string
	}{
		{"a retired key", good, func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
		{"good", good, func(b []byte) []byte { return f.key.Sign(t, b) }, []string{"Server tasks have buttons."}},
		{"none", "", nil, nil},
		{"no signature", good, nil, nil},
		{"another key", good, func(b []byte) []byte { return other.Sign(t, b) }, nil},
		{"another version", strings.Replace(good, suNew, "0.1.9", 1), func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
		{"too large", good + strings.Repeat("x", release.MaxNewsSize), func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
		{"control characters", good + "a\x1b[2J\n", func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			release0 := f.srv.Config.Handler
			mux := http.NewServeMux()
			mux.Handle("/", release0)
			if c.news != "" {
				mux.HandleFunc("/download/v"+suNew+"/"+release.NewsName, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(c.news)) })
			}
			if c.sig != nil {
				sig := c.sig([]byte(c.news))
				mux.HandleFunc("/download/v"+suNew+"/"+release.NewsSigName, func(w http.ResponseWriter, _ *http.Request) { w.Write(sig) })
			}
			rootKeys := f.rootKeys
			if c.name == "a retired key" {
				rootKeys = t.TempDir()
				if err := os.CopyFS(rootKeys, os.DirFS(f.rootKeys)); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(rootKeys, "retired"), []byte(f.keys.Keys[0].ID+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(mux)
			defer srv.Close()
			data := newData(t)
			st, err := store.Open(context.Background(), data)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			m := &maintenance{data: data, version: suOld, st: st, jobs: jobs.NewStore(st, time.Now), log: quietLog(), now: time.Now,
				upd: &updater{BaseURL: srv.URL, HTTP: srv.Client(), RootKeys: rootKeys, Keys: func() (*release.KeySet, error) { return f.keys, nil }}}
			a, err := m.checkUpdate(context.Background())
			if err != nil || !a.Newer || !slices.Equal(a.News, c.wants) {
				t.Fatalf("%+v %v, want news %v", a, err, c.wants)
			}
			v, ok, err := m.getMeta(context.Background(), metaUpdateAvail)
			var kept availableUpdate
			if err != nil || !ok || json.Unmarshal([]byte(v), &kept) != nil || !slices.Equal(kept.News, c.wants) {
				t.Fatalf("kept %q %v", v, err)
			}
		})
	}
}

// Each step is told while the update job runs, and a failed job keeps the one it stopped at.
func TestUpdateSteps(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	var u *updater
	var seen []string
	check := func(context.Context, string) (versionInfo, error) {
		seen = append(seen, u.stepOf(7))
		return versionInfo{}, errors.New("no")
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u = &updater{Data: data, Version: suOld, BaseURL: f.srv.URL, HTTP: f.srv.Client(), RootKeys: f.rootKeys, GOOS: "linux", GOARCH: "amd64",
		Keys: func() (*release.KeySet, error) { return f.keys, nil }, SelfCheck: check}
	if err := u.run(context.Background(), jobs.Job{ID: 7}); err == nil {
		t.Fatal("a failed self-check did not fail the job")
	}
	if !slices.Equal(seen, []string{stepDownload}) || u.stepOf(7) != stepDownload || u.stepOf(8) != "" {
		t.Fatalf("seen %v, kept %q", seen, u.stepOf(7))
	}
}

// A trial whose "done" cannot be written opens nothing and ends as a failed try: else a later,
// ordinary restart would count against it and put back the state from before the update.
func TestTrialThatCannotRecordDoneDoesNotOpen(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	queueUpdate(t, a)
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
	withVersion(t, suNew)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.hooks.MarkDone = func(string, *update.State) error { return errors.New("no space left on device") }
	cfg.hooks.Trial = func(e string) {
		if e == "scheduler-start" || e == "reconciler-start" {
			t.Errorf("%s happened in a trial that was not recorded as done", e)
		}
	}
	ready, done, _ = runUntilExit(t, cfg)
	select {
	case <-ready:
		t.Fatal("the server said it was ready for use")
	case err := <-done:
		if err == nil || serverExitCode(err) == exitConfig {
			t.Fatalf("%v (exit %d)", err, serverExitCode(err))
		}
	case <-time.After(startWait):
		t.Fatal("the server did not exit")
	}
	if s, err := update.Read(data); err != nil || s == nil || s.Phase != update.PhaseTrial || s.Attempts != 1 {
		t.Fatalf("%+v %v", s, err)
	}
}

// A news file that never comes does not lose the result: the newer version is kept, also when the
// request that asked for the check has ended.
func TestUpdateCheckIsKeptWhenTheNewsStalls(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mux := http.NewServeMux()
	mux.Handle("/", f.srv.Config.Handler)
	mux.HandleFunc("/download/v"+suNew+"/"+release.NewsName, func(_ http.ResponseWriter, r *http.Request) {
		cancel() // the person who asked leaves
		<-r.Context().Done()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	st, err := store.Open(context.Background(), newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := &maintenance{version: suOld, st: st, log: quietLog(), now: time.Now,
		upd: &updater{BaseURL: srv.URL, HTTP: srv.Client(), RootKeys: f.rootKeys, Keys: func() (*release.KeySet, error) { return f.keys, nil }}}
	if _, err := m.checkUpdate(ctx); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := m.getMeta(context.Background(), metaUpdateAvail); err != nil || !ok || !strings.Contains(v, suNew) {
		t.Fatalf("not kept: %q %v", v, err)
	}
}

// A full disk while the trial's start is counted is not a refusal (exit 78 would keep ServerDock
// down for good): the start waits, and goes on by itself when there is space again.
func TestTrialOnAFullDiskWaitsAndIsNotARefusal(t *testing.T) {
	for _, freed := range []bool{false, true} {
		t.Run(fmt.Sprint("freed=", freed), func(t *testing.T) {
			data := installedData(t)
			withVersion(t, suNew)
			if err := update.Write(data, &update.State{Format: 1, From: suOld, To: suNew, Phase: update.PhaseTrial, StartedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			f := newRelFixture(t, suNew, newBinary, nil)
			cfg := suConfig(t, data, f, selfCheckOK(suNew))
			cfg.tune.DiskPause = 10 * time.Millisecond
			cfg.tune.DiskRetry = 200 * time.Millisecond
			if freed {
				cfg.tune.DiskRetry = startWait
			}
			was := update.WriteFile
			t.Cleanup(func() { update.WriteFile = was })
			var tries atomic.Int32
			update.WriteFile = func(path string, b []byte, mode os.FileMode) error {
				if n := tries.Add(1); freed && n > 40 {
					return was(path, b, mode)
				}
				return &fs.PathError{Op: "write", Path: path, Err: syscall.ENOSPC}
			}
			ready, done, _ := runUntilExit(t, cfg)
			select {
			case <-ready:
				if !freed {
					t.Fatal("ready with a full disk")
				}
			case err := <-done:
				if freed || err == nil || serverExitCode(err) == exitConfig {
					t.Fatalf("%v (exit %d)", err, serverExitCode(err))
				}
			case <-time.After(startWait):
				t.Fatal("no end")
			}
		})
	}
}

// After a rollback whose record failed (no audit row, no archived file), the job still ends as
// rolled back, not as "interrupted": the dashboard must not say that nothing was changed.
func TestOrphanedJobOfARollbackSaysRolledBack(t *testing.T) {
	st, err := store.Open(context.Background(), newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := jobs.FormatTime(time.Now())
	if _, err := st.W.Exec(`INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, low_priority)
		VALUES (9, ?, 'install:update', 'running', 'user', '1', '{}', ?, '{}', 1, 1, ?, 60, ?, 0)`, jobs.KindUpdate, now, now, now); err != nil {
		t.Fatal(err)
	}
	js := jobs.NewStore(st, time.Now)
	sched, err := jobs.NewScheduler(jobs.Config{Store: js, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	m := &maintenance{data: t.TempDir(), st: st, jobs: js, sched: sched, log: quietLog(),
		boot: update.Decision{State: &update.State{Format: 1, From: suOld, To: suNew, Phase: update.PhaseRolledBack, StartedAt: time.Now(), JobID: 9}}}
	m.settleOrphanUpdates(context.Background())
	var state, msg string
	if err := st.R.QueryRow(`SELECT state, COALESCE(error, '') FROM jobs WHERE id = 9`).Scan(&state, &msg); err != nil || state != jobs.StateFailed || !strings.HasPrefix(msg, "rolled back") {
		t.Fatalf("%v %v %q", err, state, msg)
	}
}

type noPause struct{}

func (noPause) Pause()         {}
func (noPause) Resume()        {}
func (noPause) BootID() string { return "this-boot" }

// The steps after the download: backing up and restarting, and waiting for a job that does not end.
func TestUpdateStepsAfterTheDownload(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	for _, wait := range []bool{false, true} {
		t.Run(fmt.Sprint("waits=", wait), func(t *testing.T) {
			data := installedData(t)
			withVersion(t, suOld)
			st, err := store.Open(context.Background(), data)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var seen []string
			u := &updater{Data: data, Version: suOld, BaseURL: f.srv.URL, HTTP: f.srv.Client(), RootKeys: f.rootKeys, GOOS: "linux", GOARCH: "amd64",
				Keys: func() (*release.KeySet, error) { return f.keys, nil }, SelfCheck: selfCheckOK(suNew),
				DB: st, Jobs: jobs.NewStore(st, time.Now), Sched: noPause{}, Gate: &writeGate{}, Wait: time.Millisecond, Poll: time.Millisecond}
			u.beforeSnapshot = func() { seen = append(seen, u.stepOf(7)) }
			u.Exit = func() { seen = append(seen, u.stepOf(7)); cancel() }
			if wait {
				now := jobs.FormatTime(time.Now())
				if _, err := st.W.Exec(`INSERT INTO jobs(id, kind, lock_key, state, boot_id, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, low_priority)
					VALUES (3, 'deploy', 'service:1', 'running', 'this-boot', 'user', '1', '{}', ?, '{}', 1, 1, ?, 60, ?, 0)`, now, now, now); err != nil {
					t.Fatal(err)
				}
			}
			err = u.run(ctx, jobs.Job{ID: 7})
			if wait {
				if err == nil || u.stepOf(7) != stepJobs || len(seen) != 0 {
					t.Fatalf("%v %q %v", err, u.stepOf(7), seen)
				}
				return
			}
			if !slices.Equal(seen, []string{stepBackup, stepRestart}) {
				t.Fatalf("%v %v", err, seen)
			}
			if _, err := os.Stat(filepath.Join(data, update.ReserveName)); err != nil {
				t.Fatal("no space was set aside:", err)
			}
		})
	}
}

// A full disk when the trial has passed: the snapshot makes room, and since even that does not
// help here, the server still opens (the trial has passed; the next start records it).
func TestTrialThatPassedOnAFullDiskOpens(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	queueUpdate(t, a)
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
	withVersion(t, suNew)
	was := update.WriteFile
	t.Cleanup(func() { update.WriteFile = was })
	update.WriteFile = func(path string, b []byte, mode os.FileMode) error {
		if bytes.Contains(b, []byte(`"phase": "done"`)) {
			return &fs.PathError{Op: "write", Path: path, Err: syscall.ENOSPC}
		}
		return was(path, b, mode)
	}
	ready, done, _ = runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	waitReady(t, ready, done)
	s, err := update.Read(data)
	if err != nil {
		t.Fatal(err)
	}
	if s != nil && !update.SnapshotGone(data, s) {
		t.Fatalf("the trial's snapshot is still there: %+v", s)
	}
}

// A start that fails with the disk full does not exit at once, whatever the error says (the
// database reports it as its own I/O error): it waits for space. With space it exits at once.
func TestFailedStartOnAFullDiskWaits(t *testing.T) {
	data := installedData(t)
	f := newRelFixture(t, suNew, newBinary, nil)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.hooks.Health = func(context.Context) error { return errors.New("disk I/O error") }
	cfg.tune.HealthDeadline = 50 * time.Millisecond
	cfg.tune.DiskPause = 10 * time.Millisecond
	cfg.tune.DiskRetry = startWait
	var full atomic.Bool
	var asked atomic.Int32
	full.Store(true)
	cfg.update.FreeSpace = func(string) (uint64, error) {
		asked.Add(1)
		if full.Load() {
			return 0, nil
		}
		return 1 << 30, nil
	}
	_, done, _ := runUntilExit(t, cfg)
	for end := time.Now().Add(startWait); asked.Load() < 3; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("it exited with a full disk: %v", err)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("free space was never looked at")
		}
	}
	full.Store(false)
	select {
	case err := <-done:
		if err == nil || serverExitCode(err) == exitConfig {
			t.Fatalf("%v (exit %d)", err, serverExitCode(err))
		}
	case <-time.After(startWait):
		t.Fatal("it did not exit after the space came back")
	}
}

// The wait outlasts the window in which systemd counts starts.
func TestDiskRetryOutlastsTheStartLimitWindow(t *testing.T) {
	m := regexp.MustCompile(`(?m)^StartLimitIntervalSec=(\d+)min$`).FindStringSubmatch(unitTemplate)
	if m == nil {
		t.Fatal("no StartLimitIntervalSec in minutes in the unit")
	}
	n, _ := strconv.Atoi(m[1])
	if window := time.Duration(n) * time.Minute; (startTuning{}).withDefaults().DiskRetry <= window {
		t.Fatalf("DiskRetry is not longer than %s", window)
	}
}

// A rolled-back update is MaxAttempts+1 starts. The unit leaves room for two of them and two other starts, and
// a program that exits at once still reaches the limit well inside its window.
func TestStartLimitLeavesRoomForRollbacks(t *testing.T) {
	num := func(re string) int {
		m := regexp.MustCompile(re).FindStringSubmatch(unitTemplate)
		if m == nil {
			t.Fatalf("the unit has no line %s", re)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	burst := num(`(?m)^StartLimitBurst=(\d+)$`)
	window := time.Duration(num(`(?m)^StartLimitIntervalSec=(\d+)min$`)) * time.Minute
	pause := time.Duration(num(`(?m)^RestartSec=(\d+)s$`)) * time.Second
	if want := 2*(update.MaxAttempts+1) + 2; burst < want {
		t.Errorf("StartLimitBurst is %d, want at least %d", burst, want)
	}
	if loop := time.Duration(burst) * (pause + time.Second); loop >= window/2 {
		t.Errorf("a quick crash loop takes %s to reach the limit, with a window of %s", loop, window)
	}
}

// A passed update that could not be recorded is recorded by the next housekeeping run.
func TestHousekeepingRecordsAPassedUpdate(t *testing.T) {
	data := installedData(t)
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := update.Write(data, &update.State{Format: 1, From: suOld, To: suNew, Phase: update.PhaseTrial, Snapshot: "gone.db", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	m := &maintenance{data: data, version: suNew, st: st, jobs: jobs.NewStore(st, time.Now), log: quietLog(), now: time.Now}
	m.finishLeftover(context.Background())
	if s, err := update.Read(data); err != nil || s != nil {
		t.Fatalf("still under way: %+v %v", s, err)
	}
}

// A stop asked for while a failed start waits for space is a clean stop: the unit must not show
// "failed".
func TestStopDuringTheWaitForSpaceIsClean(t *testing.T) {
	data := installedData(t)
	f := newRelFixture(t, suNew, newBinary, nil)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.hooks.Health = func(context.Context) error { return errors.New("disk I/O error") }
	cfg.tune.HealthDeadline = 50 * time.Millisecond
	cfg.tune.DiskPause = 10 * time.Millisecond
	cfg.tune.DiskRetry = startWait
	var asked atomic.Int32
	cfg.update.FreeSpace = func(string) (uint64, error) { asked.Add(1); return 0, nil }
	_, done, stop := runUntilExit(t, cfg)
	for end := time.Now().Add(startWait); asked.Load() < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never waited")
		}
	}
	stop()
	if err := waitExit(t, done); err != nil {
		t.Fatalf("a stop ended as %v (exit %d)", err, serverExitCode(err))
	}
}

// A database that cannot say the key id is not a refusal (exit 78 neither waits nor restarts).
func TestKeyIDReadErrorIsNotARefusal(t *testing.T) {
	data := newData(t)
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, err = recoverKeyFiles(context.Background(), st, data, true, quietLog())
	if err == nil || serverExitCode(keyFilesError(err)) == exitConfig {
		t.Fatalf("%v", err)
	}
}

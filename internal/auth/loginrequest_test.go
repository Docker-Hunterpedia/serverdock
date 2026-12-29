package auth

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Plan 0055 D10: one applier for every trigger. The file goes only after the commit.

func (e *env) applier() (*LoginApplier, *atomic.Int32) {
	applied := &atomic.Int32{}
	a := &LoginApplier{Data: e.dir, Auth: e.s, Now: e.clk.Now, Log: slog.New(slog.NewTextHandler(e.logs, nil))}
	a.Run = func(ctx context.Context, in LoginResetArgs) error {
		res, err := e.s.ResetLogin(ctx, in, LoginResetHooks{})
		if res.Applied {
			applied.Add(1)
		}
		return err
	}
	return a, applied
}

func (e *env) leave(in LoginResetArgs) RequestFile {
	e.t.Helper()
	f, err := WriteLoginRequest(e.dir, in)
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

// The command reads "file gone and no row" as "it failed": while a reset is being applied the
// file must still be there.
func TestApplierKeepsTheFileUntilTheCommit(t *testing.T) {
	a := newAEnv(t)
	ap, _ := a.applier()
	in := a.request("admin")
	f := a.leave(in)
	run := ap.Run
	ap.Run = func(ctx context.Context, in LoginResetArgs) error {
		if !f.Waiting() {
			t.Error("the file is gone before the reset is committed")
		}
		return run(ctx, in)
	}
	ap.Apply(ctx)
	if f.Waiting() || a.count(`SELECT count(*) FROM login_resets`) != 1 {
		t.Error("not carried out and removed")
	}
}

// Killed between the commit and the removal: the next start sees the file again.
func TestApplierKilledBetweenCommitAndRemove(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	f := a.leave(a.request("admin"))
	run := ap.Run
	ap.Run = func(ctx context.Context, in LoginResetArgs) error {
		if err := run(ctx, in); err != nil {
			t.Fatal(err)
		}
		panic("killed")
	}
	func() {
		defer func() { _ = recover() }()
		ap.Apply(ctx)
	}()
	if !f.Waiting() || a.count(`SELECT count(*) FROM login_resets`) != 1 {
		t.Fatal("the file must survive a kill after the commit")
	}
	next, again := a.applier()
	next.Apply(ctx)
	if f.Waiting() || applied.Load() != 1 || again.Load() != 0 {
		t.Error("the replay:", f.Waiting(), applied.Load(), again.Load())
	}
}

// A slow writer and two triggers at once: the second waits, and the reset happens once.
func TestApplierTwoTriggersAtOnce(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	f := a.leave(a.request("admin"))
	run := ap.Run
	var runs atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	ap.Run = func(ctx context.Context, in LoginResetArgs) error {
		runs.Add(1)
		entered <- struct{}{}
		<-release
		return run(ctx, in)
	}
	var wg sync.WaitGroup
	wg.Go(func() { ap.Apply(ctx) })
	<-entered
	second := make(chan struct{})
	wg.Go(func() { ap.ApplyThrottled(ctx); close(second) })
	select {
	case <-second:
		t.Error("the second trigger went on while the first had not committed: the code would be answered as wrong")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if runs.Load() != 1 || applied.Load() != 1 || f.Waiting() {
		t.Error("runs", runs.Load(), "applied", applied.Load())
	}
}

// Only the newest request of a person counts, whatever order the random names give.
func TestApplierNewestRequestPerPersonWins(t *testing.T) {
	a := newAEnv(t)
	ap, _ := a.applier()
	var codes []string
	var files []RequestFile
	for range 8 {
		code, hash, _ := NewResetCode()
		codes = append(codes, code)
		files = append(files, a.leave(LoginResetArgs{Username: "admin", CodeHash: hash, RequestedAt: a.clk.Now().UnixNano()}))
		a.clk.Add(time.Second)
	}
	var names []string
	run := ap.Run
	ap.Run = func(ctx context.Context, in LoginResetArgs) error {
		names = append(names, in.Username)
		return run(ctx, in)
	}
	ap.Apply(ctx)
	if len(names) != 1 {
		t.Error("carried out", len(names))
	}
	for i, code := range codes {
		_, _, err := a.s.ResetBegin(ctx, code)
		if (i == len(codes)-1) != (err == nil) {
			t.Error("code", i, err)
		}
		if files[i].Waiting() {
			t.Error("file left", i)
		}
	}
}

func TestApplierKeepsWhatMaySucceedLater(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	run := ap.Run
	ap.Run = func(context.Context, LoginResetArgs) error { return errors.New("the audit log cannot be written") }
	f := a.leave(a.request("admin"))
	ap.Apply(ctx)
	if !f.Waiting() {
		t.Fatal("a request that failed for now was thrown away")
	}
	ap.Run = run
	ap.Apply(ctx)
	if f.Waiting() || applied.Load() != 1 {
		t.Error("not carried out later")
	}
}

func TestApplierDropsWhatCanNeverSucceed(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	unknown := a.leave(a.request("nobody"))
	old := a.request("admin")
	old.RequestedAt = a.clk.Now().Add(-2 * time.Hour).UnixNano()
	future := a.request("admin")
	future.RequestedAt = a.clk.Now().Add(time.Hour).UnixNano()
	files := []RequestFile{unknown, a.leave(old), a.leave(future)}
	dir := filepath.Join(a.dir, LoginResetDir)
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte(`{"username":"admin","extra":1}`), 0o600)
	files = append(files, RequestFile{bad})
	ap.Apply(ctx)
	for i, f := range files {
		if f.Waiting() {
			t.Error("left", i)
		}
	}
	if applied.Load() != 0 {
		t.Error("applied", applied.Load())
	}
}

// A link, or a file others can read or write, is not a request.
func TestApplierTakesOnlyItsOwnPrivateFiles(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	f := a.leave(a.request("admin"))
	if err := os.Chmod(f.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	real := a.leave(a.request("admin"))
	moved := filepath.Join(a.dir, "elsewhere")
	os.Rename(real.Path, moved)
	if err := os.Symlink(moved, real.Path); err != nil {
		t.Fatal(err)
	}
	ap.Apply(ctx)
	if applied.Load() != 0 {
		t.Error("applied", applied.Load())
	}
}

func TestApplierDoesNothingWhileWritesAreClosed(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	ap.Closed = func() bool { return true }
	f := a.leave(a.request("admin"))
	ap.Apply(ctx)
	ap.ApplyThrottled(ctx)
	if !f.Waiting() || applied.Load() != 0 {
		t.Error("applied during a trial")
	}
}

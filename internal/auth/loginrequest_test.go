package auth

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth/webauthntest"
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

// Retry applies again only for the very code of a waiting request, without the throttle.
func TestApplierRetryNeedsTheCode(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	code, hash, _ := NewResetCode()
	other, _, _ := NewResetCode()
	f := a.leave(LoginResetArgs{Username: "admin", CodeHash: hash, RequestedAt: a.clk.Now().UnixNano()})
	run, runs, fail := ap.Run, 0, true
	ap.Run = func(ctx context.Context, in LoginResetArgs) error {
		runs++
		if fail {
			return errors.New("the writer is busy")
		}
		return run(ctx, in)
	}
	ap.ApplyThrottled(ctx)
	if ap.Retry(ctx, other) || runs != 1 {
		t.Error("a code that was not asked for ran the request:", runs)
	}
	if !ap.Retry(ctx, code) || runs != 2 {
		t.Error("still waiting:", runs)
	}
	fail = false
	if ap.Retry(ctx, " "+code+" ") || runs != 3 || applied.Load() != 1 || f.Waiting() {
		t.Error("not applied:", runs, applied.Load())
	}
}

// A request that cannot be READ is not a bad request: it stays for the next look.
func TestApplierKeepsAFileItCannotRead(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	f := a.leave(a.request("admin"))
	open := openLoginRequest
	openLoginRequest = func(path string, _ int, _ os.FileMode) (*os.File, error) {
		return nil, &os.PathError{Op: "open", Path: path, Err: syscall.EMFILE}
	}
	defer func() { openLoginRequest = open }()
	ap.Apply(ctx)
	if !f.Waiting() {
		t.Fatal("an unreadable request was deleted")
	}
	if !strings.Contains(a.logs.String(), "login reset") {
		t.Error("nothing was logged")
	}
	openLoginRequest = open
	ap.Apply(ctx)
	if f.Waiting() || applied.Load() != 1 {
		t.Error("not applied at the next look")
	}
	// What is not a request is deleted, and that is logged.
	bad := filepath.Join(a.dir, LoginResetDir, "junk")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	ap.Apply(ctx)
	if _, err := os.Lstat(bad); err == nil {
		t.Error("junk is left")
	}
	if !strings.Contains(a.logs.String(), "request removed") {
		t.Error("the removal was not logged:", a.logs.String())
	}
}

// A sign-in that was checked before a reset does not become a session after it.
func TestResetBeatsSignInInFlight(t *testing.T) {
	a := newAEnv(t)
	u, ok, err := a.s.UserByName(ctx, "admin")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	k := webauthntest.NewES256()
	a.enrolPasskey(k)
	use, err := a.s.checkPasskey(ctx, asr(k.Assert(a.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})), PurposeLogin, 0, pkRP, pkOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.s.ResetLogin(ctx, a.request("admin"), LoginResetHooks{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.s.CreatePendingFor(ctx, u, "1.2.3.4"); !errors.Is(err, ErrPendingInvalid) {
		t.Error("a password checked before the reset:", err)
	}
	err = a.s.write(ctx, func(tx *sql.Tx) error { return use.record(ctx, tx, a.clk.Now().Unix()) })
	if err == nil {
		t.Error("a passkey checked before the reset still counts")
	}
}

// The audit of the outcome can fail after the commit: the reset is done and the file goes.
func TestApplierRemovesTheFileWhenOnlyTheOutcomeWasNotRecorded(t *testing.T) {
	a := newAEnv(t)
	ap, applied := a.applier()
	f := a.leave(a.request("admin"))
	run := ap.Run
	ap.Run = func(ctx context.Context, in LoginResetArgs) error {
		if err := run(ctx, in); err != nil {
			t.Fatal(err)
		}
		return errors.New("the outcome row could not be written")
	}
	ap.Apply(ctx)
	if f.Waiting() || applied.Load() != 1 {
		t.Error("kept a request that was carried out")
	}
}

package agentcmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
)

// installedLayout makes a DATA/bin like an installed agent's and points the program's own path at
// it (the seam of the tests).
func installedLayout(t *testing.T) (data string) {
	t.Helper()
	data = t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(data, "bin", "serverdock-agent")
	if err := os.WriteFile(exe, []byte("program"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := executablePath
	executablePath = func() (string, error) { return exe, nil }
	t.Cleanup(func() { executablePath = old })
	return data
}

func trialState(t *testing.T, data, from, to, phase string) {
	t.Helper()
	l := agentupgrade.Layout{Binary: filepath.Join(data, "bin", "serverdock-agent"), Data: data}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := agentupgrade.WriteState(l, agentupgrade.State{From: from, To: to, Phase: phase, StartedAt: now, At: now}); err != nil {
		t.Fatal(err)
	}
}

func enrolled(t *testing.T) (env *hubtest.Env, data string, cfg Config) {
	t.Helper()
	env = hubtest.New(t)
	add, err := env.Reg.Add(context.Background(), "web1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	data = installedLayout(t)
	if _, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: env.URL, CAFingerprint: env.FP, Token: add.Token, Data: data, Euid: os.Geteuid()}); err != nil {
		t.Fatal(err)
	}
	cert, id, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return env, data, Config{Server: env.URL, CAFingerprint: env.FP, ID: id, Cert: cert, DockerSocket: "/nonexistent", Data: data}
}

func phaseOf(t *testing.T, data string) string {
	t.Helper()
	l := agentupgrade.Layout{Binary: filepath.Join(data, "bin", "serverdock-agent"), Data: data}
	s, ok, err := agentupgrade.ReadState(l)
	if err != nil || !ok {
		t.Fatalf("upgrade.json: %v %v", ok, err)
	}
	return s.Phase
}

// W7: a hello on an enrolled session ends the trial of the program that was just installed (the
// OnHello wiring of Run), and records done.
func TestRunEndsTheTrialOnTheFirstHello(t *testing.T) {
	_, data, cfg := enrolled(t)
	trialState(t, data, "9.9.8", "9.9.9", agentupgrade.PhaseTrial) // slim() is 9.9.9
	if err := os.WriteFile(filepath.Join(data, "bin", "serverdock-agent.prev"), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- slim().Run(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	deadline := time.Now().Add(10 * time.Second)
	for phaseOf(t, data) != agentupgrade.PhaseDone && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if got := phaseOf(t, data); got != agentupgrade.PhaseDone {
		t.Fatalf("phase %s after a hello", got)
	}
	if _, err := os.Stat(filepath.Join(data, "bin", "serverdock-agent.prev")); err == nil {
		t.Error(".prev was kept after done")
	}
}

// W7: a trial that finds no hub ends the run with errHubTimeout, which exits 75 (the guard decides).
func TestRunWithNoHubInTheTrialReturnsHubTimeout(t *testing.T) {
	_, data, cfg := enrolled(t)
	cfg.Server = "wss://127.0.0.1:1/agent/connect" // nobody there
	trialState(t, data, "9.9.8", "9.9.9", agentupgrade.PhaseTrial)
	old := trialWindow
	trialWindow = 150 * time.Millisecond
	defer func() { trialWindow = old }()
	done := make(chan error, 1)
	go func() { done <- slim().Run(context.Background(), cfg, slog.New(slog.DiscardHandler)) }()
	select {
	case err := <-done:
		if !errors.Is(err, errHubTimeout) || exitCode(err) != 75 {
			t.Fatalf("%v (exit %d)", err, exitCode(err))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the trial did not end the run")
	}
	if got := phaseOf(t, data); got != agentupgrade.PhaseHubTimeout {
		t.Errorf("phase %s", got)
	}
	if exitCode(fmt.Errorf("x: %w", errIdentityUnusable)) != ExitConfig || exitCode(errors.New("other")) != 1 {
		t.Error("the other exit codes")
	}
}

// Q1: at its start the program settles an upgrade.json that names its own version as the one that
// was left: the swap did not take. Nothing refuses the next upgrade then.
func TestStartUpgradeSettlesAStaleTrial(t *testing.T) {
	data := installedLayout(t)
	trialState(t, data, "9.9.9", "10.0.0", agentupgrade.PhaseTrial) // From is slim()'s own version
	prev := filepath.Join(data, "bin", "serverdock-agent.prev")
	if err := os.WriteFile(prev, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	var timedOut atomicBool
	up, trial := slim().startUpgrade(data, slog.New(slog.DiscardHandler), func() {}, &timedOut.Bool)
	defer trial.Stop()
	if up == nil {
		t.Fatal("upgrade is off in an installed layout")
	}
	if got := phaseOf(t, data); got != agentupgrade.PhaseRolledBack {
		t.Errorf("phase %s", got)
	}
	if _, err := os.Stat(prev); err == nil {
		t.Error(".prev was left")
	}
	if l := up.Last(); l == nil || l.Phase != agentupgrade.PhaseRolledBack {
		t.Errorf("last_upgrade %+v", l)
	}
}

// P3: a manual upgrade must run as the user that owns the program's directory, and the message
// gives the full command.
func TestManualUpgradeNeedsTheOwnerOfTheProgramDirectory(t *testing.T) {
	data := installedLayout(t)
	l := agentupgrade.Layout{Binary: filepath.Join(data, "bin", "serverdock-agent"), Data: data}
	if err := ownsBinDir(l, os.Geteuid(), false); err != nil {
		t.Errorf("the owner was refused: %v", err)
	}
	err := ownsBinDir(l, os.Geteuid()+1, false)
	want := "sudo -u serverdock-agent " + l.Binary + " upgrade"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a stranger: %v", err)
	}
	if err := ownsBinDir(l, os.Geteuid()+1, true); err == nil || !strings.Contains(err.Error(), l.Binary+" agent upgrade") {
		t.Errorf("edge: %v", err)
	}
}

// W3: by hand, with no address recorded in this shell's environment, the upgrade refuses instead of
// quietly fetching from the official address; with --base-url it says which address it uses.
func TestManualUpgradeNeedsTheReleaseAddress(t *testing.T) {
	data := installedLayout(t)
	t.Setenv(EnvBaseURL, "")
	var errb lockedBuffer
	var out strings.Builder
	if code := slim().upgradeMain([]string{"--data", data}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "--base-url") || !strings.Contains(errb.String(), "official one is https://") {
		t.Fatalf("%d %s", code, errb.String())
	}
	errb = lockedBuffer{}
	out.Reset()
	// With an address it goes on (and fails for lack of a server: the point is the printed address).
	code := slim().upgradeMain([]string{"--data", data, "--base-url", "https://127.0.0.1:1/releases", "--version", "99.0.0"}, &out, &errb)
	if code == 0 || !strings.Contains(out.String(), "Fetching the signed release from https://127.0.0.1:1/releases") {
		t.Fatalf("%d out=%q err=%q", code, out.String(), errb.String())
	}
	if code := slim().upgradeMain([]string{"--data", data, "--base-url", "http://insecure.example/x"}, &out, &errb); code != 2 {
		t.Errorf("an http address was accepted: %d", code)
	}
}

// atomicBool is an atomic.Bool the tests can name in one line.
type atomicBool struct{ atomic.Bool }

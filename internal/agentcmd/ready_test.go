package agentcmd

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
)

// TestAgentSendsReadyAfterStartup: the installed unit is Type=notify, so a start that never says
// READY=1 is killed after TimeoutStartSec (plan 0032, review V1). Run says it once its start-up
// (identity, handlers) is done, for the slim agent and for the full binary's agent mode alike.
func TestAgentSendsReadyAfterStartup(t *testing.T) {
	for name, a := range map[string]Agent{"slim": slim(), "full": edgeCapable()} {
		t.Run(name, func(t *testing.T) {
			env := hubtest.New(t)
			add, err := env.Reg.Add(context.Background(), "web1", 0, false)
			if err != nil {
				t.Fatal(err)
			}
			data := t.TempDir()
			if _, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: env.URL, CAFingerprint: env.FP, Token: add.Token, Data: data, Euid: os.Geteuid()}); err != nil {
				t.Fatal(err)
			}
			cert, id, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			sock := filepath.Join(t.TempDir(), "notify")
			pc, err := net.ListenPacket("unixgram", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer pc.Close()
			t.Setenv("NOTIFY_SOCKET", sock)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- a.Run(ctx, Config{Server: env.URL, CAFingerprint: env.FP, ID: id, Cert: cert, DockerSocket: "/nonexistent", Data: data}, slog.New(slog.DiscardHandler))
			}()
			buf := make([]byte, 256)
			_ = pc.SetReadDeadline(time.Now().Add(10 * time.Second))
			n, _, err := pc.ReadFrom(buf)
			cancel()
			<-done
			if err != nil || !strings.Contains(string(buf[:n]), "READY=1") {
				t.Fatalf("no READY=1: %q %v", buf[:n], err)
			}
		})
	}
}

// TestUpgradeCommandsRefuseOutsideAnInstall: `upgrade` needs the program in DATA/bin, and the guard
// never fails the start, whatever it finds.
func TestUpgradeCommandsRefuseOutsideAnInstall(t *testing.T) {
	var errb lockedBuffer
	if code := slim().Main([]string{"upgrade", "--data", t.TempDir(), "--from", t.TempDir()}, &errb); code != 1 || !strings.Contains(errb.String(), "not installed under") {
		t.Errorf("upgrade: %d %s", code, errb.String())
	}
	if code := slim().Main([]string{"upgrade", "--version", "v1"}, &errb); code == 0 {
		t.Error("a bad version")
	}
	if code := slim().Main([]string{"upgrade-guard", "--data", t.TempDir()}, &errb); code != 0 {
		t.Errorf("guard: %d", code)
	}
	if code := slim().Main([]string{"upgrade-guard", "--bogus"}, &errb); code != 0 {
		t.Errorf("guard with a bad flag must still not fail the start: %d", code)
	}
}

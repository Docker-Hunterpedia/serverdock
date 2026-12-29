package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostroot"
)

const fpA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const agentLine = "serverdock-agent:x:997:996::/var/lib/serverdock-agent:/usr/sbin/nologin\n"

const ourLine = "serverdock-journal:x:998:190:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n"

type server struct {
	t   *testing.T
	h   host
	ran []string
}

func newServer(t *testing.T) *server {
	s := &server{t: t}
	s.h = host{euid: os.Geteuid(), sockets: []string{t.TempDir() + "/socket"}, curl: func() error { return nil }}
	s.h.gate = hostroot.Gate{Root: t.TempDir(), RootUID: os.Geteuid(), Run: func(_ context.Context, name string, args ...string) error {
		s.ran = append(s.ran, name)
		switch name {
		case "useradd":
			s.put("/etc/passwd", agentLine+ourLine)
		case "userdel":
			s.put("/etc/passwd", agentLine)
		}
		return nil
	}}
	s.put("/etc/passwd", agentLine)
	s.put("/etc/group", "systemd-journal:x:190:\n")
	s.put("/etc/systemd/system/other.service", "x")
	s.put(hostroot.EnvFile, "SERVERDOCK_AGENT_FLAGS=--ca-fingerprint "+fpA+"\n")
	return s
}

func (s *server) put(abs, text string) {
	p := filepath.Join(s.h.gate.Root, abs)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	_ = os.Chmod(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		s.t.Fatal(err)
	}
	_ = os.Chmod(p, 0o644)
}

func (s *server) run(args string) (int, string) {
	var out strings.Builder
	code := s.h.run(strings.Fields(args), &out, &out)
	return code, out.String()
}

func TestOnOffStatus(t *testing.T) {
	s := newServer(t)
	if code, out := s.run("status"); code != 0 || !strings.HasPrefix(out, "Off:") {
		t.Errorf("before: %d %q", code, out)
	}
	code, out := s.run("on")
	if code != 0 || !strings.Contains(out, "level updates") || !strings.Contains(out, "cannot use the server buttons yet") || !strings.Contains(out, fpA) || !slices.Contains(s.ran, "useradd") {
		t.Fatalf("on: %d %q %v", code, out, s.ran)
	}
	if code, out := s.run("on --level care"); code != 0 || !strings.Contains(out, "logs") {
		t.Errorf("care: %d %q", code, out)
	}
	if code, out := s.run("status"); code != 0 || !strings.Contains(out, "level care") || !strings.Contains(out, fpA) {
		t.Errorf("status: %d %q", code, out)
	}
	if code, out := s.run("off"); code != 0 || !slices.Contains(s.ran, "userdel") {
		t.Errorf("off: %d %q %v", code, out, s.ran)
	}
	if code, out := s.run("status"); code != 0 || !strings.Contains(out, "turned off here") {
		t.Errorf("after off: %d %q", code, out)
	}
	s.put("/var/lib/serverdock-host/jobs/last.json", "{}")
	if code, out := s.run("uninstall"); code != 0 || !strings.Contains(out, "sudo rm -rf -- /var/lib/serverdock-host/jobs") {
		t.Errorf("uninstall: %d %q", code, out)
	}
	// The record of a machine with its own panel is that panel's.
	s.put(hostroot.PanelUnit, "x")
	if code, out := s.run("uninstall"); code != 0 || strings.Contains(out, "rm -rf") {
		t.Errorf("uninstall beside a panel: %d %q", code, out)
	}
}

// Without curl the helper is on all the same, and says that it cannot update itself.
func TestStatusSaysThatCurlIsMissing(t *testing.T) {
	s := newServer(t)
	s.h.curl = func() error { return hostroot.ErrNoCurl }
	for _, c := range []string{"on", "status"} {
		if code, out := s.run(c); code != 0 || !strings.Contains(out, "curl is missing") {
			t.Errorf("%s: %d %q", c, code, out)
		}
	}
}

func TestOnRefuses(t *testing.T) {
	for name, spoil := range map[string]func(s *server){
		"a panel of its own": func(s *server) { s.put(hostroot.PanelUnit, "x") },
		"no panel":           func(s *server) { s.put(hostroot.EnvFile, "") },
		"no agent":           func(s *server) { s.put("/etc/passwd", "") },
		"a foreign account": func(s *server) {
			s.put("/etc/passwd", agentLine+"serverdock-journal:x:1000:1000:Bob:/home/bob:/bin/sh\n")
		},
		"not root": func(s *server) { s.h.euid++ },
	} {
		s := newServer(t)
		spoil(s)
		code, out := s.run("on")
		if _, err := os.Lstat(filepath.Join(s.h.gate.Root, hostroot.LevelFile)); code != 1 || err == nil || slices.Contains(s.ran, "useradd") {
			t.Errorf("%s: %d %q %v", name, code, out, s.ran)
		}
	}
}

func TestCommands(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	s := newServer(t)
	// A build without its version stamp fails its own check (review 2, R3).
	version = "dev"
	if code, _ := s.run("selfcheck"); code != 1 {
		t.Error("selfcheck passes without a version")
	}
	version = "0.7.0"
	if code, out := s.run("selfcheck"); code != 0 || out != "0.7.0 "+runtime.GOOS+" "+runtime.GOARCH+"\n" {
		t.Errorf("selfcheck: %q", out)
	}
	for args, want := range map[string]int{"version": 0, "ping": 1, "": 2, "serve": 2, "job-helper": 2, "read-helper": 2, "on --level root": 2, "on care": 2, "off now": 2} {
		if got := s.h.run(strings.Fields(args), io.Discard, io.Discard); got != want {
			t.Errorf("%q: %d", args, got)
		}
	}
}

// Root runs this program: it links no database, nothing of the panel and no SSH library, so
// the code for keys, the terminal, folders and repair cannot be in it (plan 0062 D1, D2).
func TestDeps(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	out, err := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const mod = "github.com/Docker-Hunterpedia/serverdock/"
	for _, dep := range strings.Fields(string(out)) {
		for _, p := range []string{"modernc.org/sqlite", "golang.org/x/crypto/ssh", "github.com/caddyserver/", mod + "internal/store",
			mod + "internal/jobs", mod + "internal/actions", mod + "internal/hostpanel", mod + "internal/hostssh", mod + "cmd/serverdock/",
			// The checks bring Docker, the build and the agent with them (size, 2.5 MB).
			mod + "internal/checks", mod + "internal/agent", mod + "internal/agent/", mod + "internal/bundle", mod + "internal/netpolicy",
			// Root downloads with curl, without root: no HTTP or TLS of Go runs in this program.
			"net/http", "crypto/tls", mod + "internal/agentupgrade", mod + "internal/release/httpfetch"} {
			if dep == p || strings.HasPrefix(dep, strings.TrimSuffix(p, "/")+"/") {
				t.Errorf("serverdock-host links %s", dep)
			}
		}
	}
}

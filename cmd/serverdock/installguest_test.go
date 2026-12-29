package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

func besideReport(panel string) *checks.Report {
	return &checks.Report{Format: 1, Mode: checks.ModeInstall, DockerGroup: "docker", Exit: checks.ExitBeside,
		Beside: &checks.Beside{Panel: panel, Containers: []string{"dokploy-traefik"}}}
}

func guestOK() *checks.Report {
	r := okReport("docker")
	r.Beside = &checks.Beside{Panel: checks.PanelDokploy, Containers: []string{"dokploy-traefik"}}
	return r
}

const askBesideWords = "Dokploy uses ports 80 and 443. Install beside it, with the panel on port 8443? Nothing of Dokploy is changed. [y/N]"

func TestInstallAsksAndInstallsBeside(t *testing.T) {
	h := newHost(t)
	h.reports = []*checks.Report{besideReport(checks.PanelDokploy), guestOK()}
	h.answers = []string{"y"}
	code := runInstall(context.Background(), h.env, h.release("0.3.0", "0.1.0"))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, h.out)
	}
	if len(h.asked) != 1 || h.asked[0] != askBesideWords {
		t.Errorf("asked %q", h.asked)
	}
	if m, err := front.Read(h.p(instData)); err != nil || m != front.Guest {
		t.Errorf("front %q %v", m, err)
	}
	env, err := os.ReadFile(h.p(instServerEnv))
	if err != nil {
		t.Fatal(err)
	}
	if string(env) != serverEnvTemplate {
		t.Error("server.env is not the plain template: a guest sets no flag")
	}
	out := h.out.String()
	tunnel, addr := strings.Index(out, "ssh -L 8443:127.0.0.1:8443"), strings.Index(out, "https://203.0.113.5:8443/setup")
	if tunnel < 0 || addr < 0 || tunnel > addr {
		t.Errorf("the tunnel must come first:\n%s", out)
	}
	for _, want := range []string{"Through the tunnel they do not.", "runs beside Dokploy"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "allow port 443") || strings.Contains(out, "127.0.0.1:443") {
		t.Errorf("words about port 443 on a guest:\n%s", out)
	}
}

// Without a yes nothing is changed: no user, no directory, no file.
func TestInstallBesideNeedsAYes(t *testing.T) {
	for name, set := range map[string]func(*fakeHost){
		"no":          func(h *fakeHost) { h.answers = []string{"n"} },
		"enter":       func(h *fakeHost) { h.answers = []string{""} },
		"no terminal": func(h *fakeHost) { h.noTTY = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			set(h)
			h.reports = []*checks.Report{besideReport(checks.PanelDokploy), guestOK()}
			o := h.release("0.3.0", "0.1.0")
			o.Yes = true // answers the update's questions, not this one
			if code := runInstall(context.Background(), h.env, o); code != 1 {
				t.Fatalf("exit %d:\n%s", code, h.out)
			}
			if !strings.Contains(h.out.String(), "--beside") || !strings.Contains(h.out.String(), "Nothing was changed") {
				t.Errorf("%s", h.out)
			}
			if _, err := os.Lstat(h.p(instData)); err == nil || len(h.users) != 0 {
				t.Error("something was changed")
			}
		})
	}
}

func TestInstallWithBesideFlagDoesNotAsk(t *testing.T) {
	h := newHost(t)
	h.reports = []*checks.Report{guestOK()}
	h.noTTY = true
	o := h.release("0.3.0", "0.1.0")
	o.Beside = true
	if code := runInstall(context.Background(), h.env, o); code != 0 {
		t.Fatalf("exit %d:\n%s", code, h.out)
	}
	if len(h.asked) != 0 || !h.env.frontIsGuest() {
		t.Errorf("asked %q, guest %v", h.asked, h.env.frontIsGuest())
	}
}

// --beside where nothing holds the ports installs as usual and writes no front file.
func TestBesideWithFreePortsInstallsAsUsual(t *testing.T) {
	h := newHost(t)
	o := h.release("0.3.0", "0.1.0")
	o.Beside = true
	if code := runInstall(context.Background(), h.env, o); code != 0 {
		t.Fatalf("exit %d:\n%s", code, h.out)
	}
	if _, err := os.Lstat(h.p(instData + "/" + front.Name)); err == nil {
		t.Error("a front file on a server that is not a guest")
	}
	if !strings.Contains(h.out.String(), "installed as usual") || !strings.Contains(h.out.String(), "allow port 443") {
		t.Errorf("%s", h.out)
	}
}

// An installed guest is upgraded without the flag or a question and stays a guest.
func TestAGuestIsUpgradedAsAGuest(t *testing.T) {
	h := newHost(t)
	h.reports = []*checks.Report{guestOK()}
	o := h.release("0.3.0", "0.1.0")
	o.Beside = true
	if code := runInstall(context.Background(), h.env, o); code != 0 {
		t.Fatalf("install: exit %d:\n%s", code, h.out)
	}
	if err := os.WriteFile(h.p(instData+"/serverdock.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.out.Reset()
	o = h.release("0.4.0", "0.1.0")
	o.Yes = true
	if code := runInstall(context.Background(), h.env, o); code != 0 {
		t.Fatalf("upgrade: exit %d:\n%s", code, h.out)
	}
	if len(h.asked) != 0 || !h.env.frontIsGuest() || !strings.Contains(h.out.String(), "8443:127.0.0.1:8443") {
		t.Errorf("asked %q:\n%s", h.asked, h.out)
	}
}

// A guest install that stopped before the first start left only DATA/front and the program's
// directory: the next run finishes it without --beside, and it stays a guest.
func TestAStoppedGuestInstallIsFinished(t *testing.T) {
	h := newHost(t)
	h.reports = []*checks.Report{guestOK()}
	if err := os.MkdirAll(h.p(instData), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := front.Write(h.p(instData), front.Guest); err != nil {
		t.Fatal(err)
	}
	h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	if code := runInstall(context.Background(), h.env, h.release("0.3.0", "0.1.0")); code != 0 {
		t.Fatalf("exit %d:\n%s", code, h.out)
	}
	if len(h.asked) != 0 || !h.env.frontIsGuest() {
		t.Errorf("asked %q", h.asked)
	}
}

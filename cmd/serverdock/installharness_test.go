package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// fakeHost is a machine under a temporary directory: files, a user table, a fake
// systemctl, a fake wrapper and a scripted pre-flight report. Nothing needs root.
type fakeHost struct {
	t    *testing.T
	root string
	key  releasetest.Key
	keys *release.KeySet

	mu          sync.Mutex
	users       map[string]userInfo
	calls       []string // programs run through Run
	execs       []string // files run through Exec
	log         []string
	active      bool
	enabled     bool
	wrapperFail bool
	execBlock   bool
	reports     []*checks.Report // answered in order; the last one repeats
	checkCalls  int
	env         *installEnv
	out         *bytes.Buffer
	n           int
}

func okReport(group string) *checks.Report {
	return &checks.Report{Format: 1, Mode: checks.ModeInstall, DockerGroup: group}
}

func newHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{t: t, root: t.TempDir(), key: releasetest.NewKey(t), users: map[string]userInfo{}, out: &bytes.Buffer{}}
	ks, err := release.NewKeySet(h.key.PublicPEM, []byte(release.PlaceholderMarker))
	if err != nil {
		t.Fatal(err)
	}
	h.keys = ks
	h.reports = []*checks.Report{okReport("docker")}
	for _, d := range []string{"/var/lib", "/etc/systemd/system", "/usr/local/bin", "/run"} {
		if err := os.MkdirAll(h.p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.env = &installEnv{
		Root: h.root, EUID: os.Geteuid(), RootUID: os.Geteuid(),
		Run: h, Exec: h.exec,
		LookupUser: func(name string) (userInfo, bool, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			u, ok := h.users[name]
			return u, ok, nil
		},
		Checks: func(ctx context.Context) *checks.Report {
			h.mu.Lock()
			defer h.mu.Unlock()
			i := h.checkCalls
			h.checkCalls++
			if i >= len(h.reports) {
				i = len(h.reports) - 1
			}
			return h.reports[i]
		},
		Compat: func(string) error { return nil }, Schema: func(string) int { return 6 },
		Keys: ks, GOOS: "linux", GOARCH: "amd64", Signals: &osSignals{}, Out: h.out,
		Log: func(s string) { h.mu.Lock(); h.log = append(h.log, s); h.mu.Unlock() },
	}
	return h
}

func (h *fakeHost) p(abs string) string { return filepath.Join(h.root, abs) }

// Run is the fake systemctl, useradd and setpriv.
func (h *fakeHost) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "useradd":
		home := ""
		for i, a := range args {
			if a == "--home-dir" && i+1 < len(args) {
				home = args[i+1]
			}
		}
		h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: home}
		return nil, nil
	case "systemctl":
		switch args[0] {
		case "stop":
			h.active = false
			return nil, nil
		case "is-active":
			if h.active {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), errors.New("exit status 3")
		case "is-enabled":
			if h.enabled {
				return []byte("enabled\n"), nil
			}
			return []byte("disabled\n"), errors.New("exit status 1")
		}
		return nil, nil
	case "setpriv":
		return h.fakeVersion(args[len(args)-3])
	}
	return nil, fmt.Errorf("unexpected program %s", name)
}

// exec is the fake wrapper: it only answers `version --json`, from the installed fake binary.
func (h *fakeHost) exec(ctx context.Context, path string, args ...string) ([]byte, error) {
	h.mu.Lock()
	h.execs = append(h.execs, path+" "+strings.Join(args, " "))
	block, fail := h.execBlock, h.wrapperFail
	h.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if fail {
		return nil, errors.New("the installed binary does not match a signed manifest")
	}
	return h.fakeVersion(h.p(instData + "/bin/serverdock"))
}

// fakeVersion reads "FAKE <version> <floor> <caps>" from a fake installed binary.
func (h *fakeHost) fakeVersion(binPath string) ([]byte, error) {
	b, err := os.ReadFile(binPath)
	if err != nil {
		return nil, err
	}
	f := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	if len(f) < 3 || f[0] != "FAKE" {
		return nil, errors.New("not a fake binary")
	}
	var caps []string
	if len(f) > 3 {
		caps = strings.Split(f[3], ",")
	}
	return json.Marshal(versionInfo{Format: 1, Version: f[1], Floor: f[2], Capabilities: caps})
}

// release prepares a staged release of version ver (floor flr) and returns the options for it.
func (h *fakeHost) release(ver, flr string, caps ...string) installOpts {
	h.t.Helper()
	stage := h.p(instVarLib + "/" + instStagePrefix + "cur")
	os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		h.t.Fatal(err)
	}
	body := []byte(fmt.Sprintf("FAKE %s %s %s\n%s\n", ver, flr, strings.Join(caps, ","), strings.Repeat("x", 200)))
	self := filepath.Join(stage, "serverdock")
	if err := os.WriteFile(self, body, 0o700); err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	m := release.Manifest{Version: ver, Floor: flr, Files: []release.File{{Name: release.NameAMD64, OS: "linux", Arch: "amd64", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}}}
	mb, err := m.Marshal()
	if err != nil {
		h.t.Fatal(err)
	}
	os.WriteFile(filepath.Join(stage, "serverdock-release.txt"), mb, 0o600)
	os.WriteFile(filepath.Join(stage, "serverdock-release.txt.sig"), h.key.Sign(h.t, mb), 0o600)
	h.env.Version, h.env.SelfPath = ver, self
	return installOpts{Stage: stage, Manifest: filepath.Join(stage, "serverdock-release.txt"), Sig: filepath.Join(stage, "serverdock-release.txt.sig")}
}

// run runs the installer and returns its exit status and output.
func (h *fakeHost) run(o installOpts) (int, string) {
	h.t.Helper()
	h.out.Reset()
	code := runInstall(context.Background(), h.env, o)
	return code, h.out.String()
}

func (h *fakeHost) logIndex(prefix string) int {
	for i, l := range h.log {
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

func (h *fakeHost) read(abs string) string {
	b, err := os.ReadFile(h.p(abs))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

func (h *fakeHost) exists(abs string) bool {
	_, err := os.Lstat(h.p(abs))
	return err == nil
}

// snapshot lists every file under the root (not /run) with its mode and a hash of its
// content, so two hosts can be compared. lifecycle.json is reduced to its event kinds.
func (h *fakeHost) snapshot() string {
	var lines []string
	filepath.WalkDir(h.root, func(path string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(h.root, path)
		if rel == "." || strings.HasPrefix(rel, "run") {
			return nil
		}
		info, _ := d.Info()
		line := fmt.Sprintf("%s %s", rel, info.Mode())
		if info.Mode().IsRegular() {
			b, _ := os.ReadFile(path)
			if filepath.Base(path) == lifecycleFileName {
				doc, _, _ := parseLifecycle(b)
				var ks []string
				for _, ev := range doc.Events {
					ks = append(ks, ev.Kind+":"+ev.To)
				}
				line += " events=" + strings.Join(ks, ",")
			} else if ext := filepath.Ext(path); ext == ".sig" || ext == ".pem" {
				line += " (signature or key: random per host)"
			} else {
				sum := sha256.Sum256(b)
				line += " " + hex.EncodeToString(sum[:4])
			}
		}
		lines = append(lines, line)
		return nil
	})
	sort.Strings(lines)
	h.mu.Lock()
	var us []string
	for n, u := range h.users {
		us = append(us, fmt.Sprintf("user %s %s", n, u.Home))
	}
	h.mu.Unlock()
	return strings.Join(append(lines, us...), "\n")
}

func (h *fakeHost) installed(ver, flr string, caps ...string) {
	h.t.Helper()
	o := h.release(ver, flr, caps...)
	if code, out := h.run(o); code != 1 || !strings.Contains(out, "NOT started") {
		h.t.Fatalf("install of %s: %d\n%s", ver, code, out)
	}
	h.mu.Lock()
	h.log, h.calls, h.execs = nil, nil, nil
	h.mu.Unlock()
}

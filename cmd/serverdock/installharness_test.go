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
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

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

	// Step 6b: the fake systemd, the terminal, the status answer and the clock.
	inv             string              // the unit's InvocationID
	restarted       bool                // a restart was issued
	showScript      []map[string]string // answers to `systemctl show` after the restart, in order (the last repeats)
	showCalls       int
	onShow          func(n int) // runs at each show after the restart
	restartFail     bool
	answers         []string // answers the terminal gives, in order; "" is Enter
	asked           []string
	noTTY           bool
	statusJSON      string
	statusFail      bool
	clock           time.Time
	deadlines       []callLimit
	failCalls       []string // a program call that starts with one of these fails
	openSockets     []string // is-active answers "active" for these
	disabledSockets bool     // is-enabled does not answer "enabled" for a .socket
	invSeq          int
	detached        []string // programs run through the detached runner (no controlling terminal)
	stopBlocks      bool     // `systemctl stop` waits for its time limit and then fails
	onRestart       func()   // runs when `systemctl restart` is served
	onStop          func()   // runs when `systemctl stop` is served
	stopFail        bool     // `systemctl stop` fails at once

	// A start queued by an earlier run, still in flight: is-active says "activating" while it lasts, and each
	// `systemctl show` serves the next entry (the last repeats). An entry with ActiveState active ends it as running;
	// a state other than activating, deactivating, or inactive with a Job ends it as not running.
	activating   bool
	inflight     []map[string]string
	inflightShow int
}

// detachedFake is the runner for a program with no controlling terminal; it records the call and answers like Run.
type detachedFake struct{ h *fakeHost }

func (d detachedFake) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	d.h.mu.Lock()
	d.h.detached = append(d.h.detached, name+" "+strings.Join(args, " "))
	d.h.mu.Unlock()
	return d.h.Run(ctx, name, args...)
}

// callLimit is the time limit one external call was given.
type callLimit struct {
	Name string
	Has  bool
	Left time.Duration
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
	h.inv = "" // a unit that has never run has no invocation id
	h.clock = time.Now()
	h.statusJSON = `{"format":1,"exit":0,"jobs":{"known":true,"running":0,"queued":0,"stale":false,"list":[],"meaning":""}}`
	for _, d := range []string{"/var/lib", "/etc/systemd/system", "/usr/local/bin", "/run"} {
		if err := os.MkdirAll(h.p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.env = &installEnv{
		Root: h.root, EUID: os.Geteuid(), RootUID: os.Geteuid(),
		Run: h, Detached: detachedFake{h}, Exec: h.exec,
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
		Keys: ks, GOOS: "linux", GOARCH: "amd64", Out: h.out,
		Ask: h.ask, Now: h.now, Sleep: h.sleep,
		LocalAddrs: func() ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("203.0.113.5"),
				netip.MustParseAddr("fe80::1"), netip.MustParseAddr("2001:db8::1")}, nil
		},
		Log: func(s string) { h.mu.Lock(); h.log = append(h.log, s); h.mu.Unlock() },
	}
	return h
}

func (h *fakeHost) p(abs string) string { return filepath.Join(h.root, abs) }

// Run is the fake systemctl, useradd and setpriv.
func (h *fakeHost) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noteLimit(ctx, name+" "+strings.Join(args, " "))
	h.calls = append(h.calls, name+" "+strings.Join(args, " "))
	for _, f := range h.failCalls {
		if strings.HasPrefix(name+" "+strings.Join(args, " "), f) {
			return nil, errors.New("exit status 1")
		}
	}
	switch name {
	case "useradd":
		if args[len(args)-1] == checks.JournalUser {
			return nil, h.addJournalUser(args)
		}
		home := ""
		for i, a := range args {
			if a == "--home-dir" && i+1 < len(args) {
				home = args[i+1]
			}
		}
		h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: home}
		return nil, nil
	case "systemctl":
		// The server buttons' sockets are not the service.
		if strings.HasSuffix(args[len(args)-1], ".socket") {
			if args[0] == "is-active" && slices.Contains(h.openSockets, args[1]) {
				return []byte("active\n"), nil
			}
			if args[0] == "is-enabled" && !h.disabledSockets {
				return []byte("enabled\n"), nil
			}
			return nil, nil
		}
		switch args[0] {
		case "show":
			return h.show(args), nil
		case "enable":
			h.enabled = true
			return nil, nil
		case "restart":
			if h.onRestart != nil {
				h.onRestart()
			}
			if err := ctx.Err(); err != nil {
				return nil, err // a request given an ended context was not issued
			}
			if h.restartFail {
				return nil, errors.New("exit status 1")
			}
			h.restarted = true
			h.invSeq++
			h.inv = fmt.Sprintf("inv-%d", h.invSeq)
			if len(h.showScript) == 0 {
				h.active = true
			}
			return nil, nil
		case "stop":
			if h.onStop != nil {
				h.onStop()
			}
			if h.stopFail {
				return nil, errors.New("exit status 1")
			}
			if h.stopBlocks {
				h.mu.Unlock()
				<-ctx.Done()
				h.mu.Lock()
				return nil, ctx.Err()
			}
			h.active, h.activating = false, false
			return nil, nil
		case "is-active":
			if h.activating {
				// The state of the script entry the next `show` will return (is-active does not advance it).
				i := min(h.inflightShow, len(h.inflight)-1)
				st := h.inflight[i]["ActiveState"]
				if st == "active" {
					return []byte("active\n"), nil
				}
				if st == "" {
					st = "activating"
				}
				return []byte(st + "\n"), errors.New("exit status 3")
			}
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
	case "apparmor_parser":
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected program %s", name)
}

// addJournalUser is useradd for the read helper's user; h.mu is held.
func (h *fakeHost) addJournalUser(args []string) error {
	val := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	h.users[checks.JournalUser] = userInfo{UID: os.Getuid() + 1, GID: 190, Home: val("--home-dir")}
	if err := os.MkdirAll(h.p("/etc"), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(h.p("/etc/passwd"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s:x:989:190:%s:%s:%s\n", checks.JournalUser, val("--comment"), val("--home-dir"), val("--shell"))
	return err
}

// exec is the fake wrapper: it only answers `version --json`, from the installed fake binary.
func (h *fakeHost) exec(ctx context.Context, path string, args ...string) ([]byte, error) {
	h.mu.Lock()
	h.noteLimit(ctx, path+" "+strings.Join(args, " "))
	h.execs = append(h.execs, path+" "+strings.Join(args, " "))
	block, fail := h.execBlock, h.wrapperFail
	statusJSON, statusFail := h.statusJSON, h.statusFail
	h.mu.Unlock()
	if len(args) > 0 && args[0] == "status" && !block && !fail {
		if statusFail {
			return nil, errors.New("exit status 4")
		}
		return []byte(statusJSON), nil
	}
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
	return installOpts{Stage: stage, Yes: true, Manifest: filepath.Join(stage, "serverdock-release.txt"), Sig: filepath.Join(stage, "serverdock-release.txt.sig")}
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
		if rel == "." || strings.HasPrefix(rel, "run") || strings.Contains(rel, instStagePrefix) {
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
	sort.Strings(us)
	return strings.Join(append(lines, us...), "\n")
}

func (h *fakeHost) installed(ver, flr string, caps ...string) {
	h.t.Helper()
	o := h.release(ver, flr, caps...)
	if code, out := h.run(o); code != 0 || !strings.Contains(out, "is running") && !strings.Contains(out, "and running") {
		h.t.Fatalf("install of %s: %d\n%s", ver, code, out)
	}
	// The server has run once: its database exists.
	if err := os.WriteFile(h.p(instData+"/serverdock.db"), nil, 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.mu.Lock()
	h.active, h.enabled = false, false
	h.restarted, h.showCalls = false, 0
	h.log, h.calls, h.execs, h.deadlines = nil, nil, nil, nil
	h.mu.Unlock()
}

func (h *fakeHost) noteLimit(ctx context.Context, name string) {
	dl, ok := ctx.Deadline()
	c := callLimit{Name: name, Has: ok}
	if ok {
		c.Left = time.Until(dl)
	}
	h.deadlines = append(h.deadlines, c)
}

// show is the fake `systemctl show serverdock --property=...`. Before the restart it describes the
// unit as the harness holds it; after it, the script (or the default: active with a new id).
func (h *fakeHost) show(args []string) []byte {
	props := map[string]string{
		"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead", "Result": "success",
		"ExecMainStatus": "0", "MainPID": "0", "NRestarts": "0", "StatusText": "", "InvocationID": h.inv,
		"ActiveEnterTimestamp": "Mon 2026-12-07 10:00:00 UTC",
	}
	if h.active {
		props["ActiveState"], props["SubState"], props["MainPID"] = "active", "running", "1234"
	}
	// The in-flight script advances on EVERY `systemctl show` while the unit is activating, so a
	// show call added to gather (or anywhere before the wait) shifts the scripts of the tests that use it.
	if h.activating {
		i := h.inflightShow
		if i >= len(h.inflight) {
			i = len(h.inflight) - 1
		}
		h.inflightShow++
		for k, v := range h.inflight[i] {
			props[k] = v
		}
		switch props["ActiveState"] {
		case "active":
			h.active, h.activating = true, false
		case "activating", "deactivating":
		case "inactive":
			// A queued job keeps the start in flight.
			if props["Job"] == "" {
				h.active, h.activating = false, false
			}
		default:
			h.active, h.activating = false, false
		}
	}
	if h.restarted {
		h.showCalls++
		if h.onShow != nil {
			h.onShow(h.showCalls)
		}
		if n := len(h.showScript); n > 0 {
			i := h.showCalls - 1
			if i >= n {
				i = n - 1
			}
			for k, v := range h.showScript[i] {
				props[k] = v
			}
		}
	}
	var want []string
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--property="); ok {
			want = strings.Split(v, ",")
		}
	}
	var b strings.Builder
	for _, k := range want {
		fmt.Fprintf(&b, "%s=%s\n", k, props[k])
	}
	return []byte(b.String())
}

// ask is the terminal: the next scripted answer, or no terminal at all.
func (h *fakeHost) ask(q string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, q)
	if h.noTTY {
		return "", false
	}
	if len(h.answers) == 0 {
		return "", true
	}
	a := h.answers[0]
	h.answers = h.answers[1:]
	return a, true
}

func (h *fakeHost) now() time.Time { return h.clock }

// sleep moves the fake clock; it ends when ctx does.
func (h *fakeHost) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.clock = h.clock.Add(d)
	return ctx.Err()
}

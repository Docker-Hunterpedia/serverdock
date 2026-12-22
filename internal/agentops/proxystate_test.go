package agentops

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0031 D7: DATA/proxy-state.json.

type stateRig struct {
	dir   string
	store *ProxyStateStore
	ap    *fakeDesired
	apply agent.Handler
	logs  *strings.Builder
}

func newStateRig(t *testing.T, dir string) *stateRig {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	r := &stateRig{dir: dir, store: NewProxyStateStore(dir), ap: &fakeDesired{}, logs: &strings.Builder{}}
	ops, err := Handlers(Deps{
		Docker: dockerapi.New("/nonexistent"), Instance: testInstance, CheckCreate: policy.CheckCreateAgent, Remote: true,
		Proxy: r.ap, ProxyStore: r.store, AppSubnet: func(context.Context) (string, error) { return testSubnet, nil },
		Log: slog.New(slog.NewTextHandler(r.logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.apply = ops[agent.OpProxyApply]
	return r
}

func (r *stateRig) call(t *testing.T, a ApplyArgs) (ApplyResult, error) {
	t.Helper()
	raw, _ := json.Marshal(a)
	res, err := r.apply(context.Background(), raw, nil)
	if err != nil {
		return ApplyResult{}, err
	}
	return res.(ApplyResult), nil
}

func (r *stateRig) restore() bool {
	return RestoreProxyState(context.Background(), r.store, r.apply, slog.New(slog.NewTextHandler(r.logs, nil)))
}

func (r *stateRig) file() string { return filepath.Join(r.dir, ProxyStateFile) }

var stateArgs = ApplyArgs{
	Domains: []DomainSpec{{Host: "app.example.com", Upstream: "10.250.7.2:8080"}, {Host: "off.example.com", Page: PageNotRunning}},
	ACME:    &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/directory", Email: "ops@example.com"},
}

func TestProxyStateSavedAndAppliedBeforeDial(t *testing.T) {
	r := newStateRig(t, "")
	// An apply with an upstream would need the own-container check (Docker); the saved
	// state is written only after one passes, so write it by a page-only apply first.
	res, err := r.call(t, ApplyArgs{Domains: []DomainSpec{{Host: "off.example.com", Page: PageNotRunning}}})
	if err != nil || res.Saved == nil || !*res.Saved || res.SaveReason != "" {
		t.Fatalf("apply: %+v %v", res, err)
	}
	st, err := os.Stat(r.file())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", st, err)
	}
	if _, err := os.Stat(r.file() + ".tmp"); err == nil {
		t.Error("a temporary file was left")
	}
	var env map[string]any
	b, _ := os.ReadFile(r.file())
	if err := json.Unmarshal(b, &env); err != nil || env["v"] != float64(1) || env["applied_at"] == "" || env["args"] == nil {
		t.Fatalf("envelope: %s", b)
	}
	if ok, why := r.store.Status(); !ok || why != "" {
		t.Errorf("status %v %q", ok, why)
	}

	// A new process: the saved list is applied through the same checks, and an upstream is
	// accepted without the running-container check (Docker may not have started the
	// containers yet; the file is this agent's own record of a checked apply).
	if err := os.WriteFile(r.file(), mustState(t, 1, stateArgs), 0o600); err != nil {
		t.Fatal(err)
	}
	r2 := newStateRig(t, r.dir)
	if !r2.restore() {
		t.Fatalf("not restored: %s", r2.logs)
	}
	if len(r2.ap.want) != 1 || len(r2.ap.want[0].TLS.Domains) != 2 || r2.ap.want[0].TLS.Domains[0].Upstream != "10.250.7.2:8080" ||
		r2.ap.want[0].TLS.ACME.Directory != "https://acme-v02.api.letsencrypt.org/directory" {
		t.Fatalf("restored: %+v", r2.ap.want)
	}
	// Restoring does not rewrite the file.
	if after, _ := os.ReadFile(r.file()); string(after) != string(mustState(t, 1, stateArgs)) {
		t.Errorf("the restore rewrote the file: %s", after)
	}
	// A live request still needs the own-running-container check (this rig has no Docker).
	if _, err := r2.call(t, stateArgs); err == nil {
		t.Error("an upstream was accepted on a live request with no own container")
	}
}

func mustState(t *testing.T, v int, args any) []byte {
	t.Helper()
	a, _ := json.Marshal(args)
	b, _ := json.Marshal(map[string]any{"v": v, "applied_at": "2026-12-13T10:00:00Z", "args": json.RawMessage(a)})
	return b
}

func TestProxyStateUnknownVersionStartsEmpty(t *testing.T) {
	good := mustState(t, 1, ApplyArgs{Domains: []DomainSpec{{Host: "off.example.com", Page: PageNotRunning}}})
	cases := map[string][]byte{
		"newer version": mustState(t, ProxyStateVersion+1, ApplyArgs{Domains: []DomainSpec{{Host: "off.example.com", Page: PageNotRunning}}}),
		"version 0":     mustState(t, 0, ApplyArgs{}),
		"not json":      []byte("{nope"),
		"empty":         {},
		"too large":     append([]byte(`{"v":1,"pad":"`), append([]byte(strings.Repeat("a", maxProxyStateBytes)), []byte(`"}`)...)...),
		"panel":         mustState(t, 1, ApplyArgs{Panel: &PanelSpec{Domain: "panel.example.com"}}),
		"routes":        mustState(t, 1, ApplyArgs{Routes: []Route{{Port: 9000, Page: PageNotRunning}}}),
		"uploaded":      mustState(t, 1, ApplyArgs{Uploaded: []string{"a.example.com"}}),
		"other CA":      mustState(t, 1, ApplyArgs{ACME: &ACMESpec{Directory: "https://10.0.0.5/dir"}}),
	}
	for name, content := range cases {
		r := newStateRig(t, "")
		if err := os.WriteFile(r.file(), content, 0o600); err != nil {
			t.Fatal(err)
		}
		if r.restore() || len(r.ap.want) != 0 {
			t.Errorf("%s: applied", name)
		}
		if !strings.Contains(r.logs.String(), "starts with no routes") {
			t.Errorf("%s: no log line: %s", name, r.logs)
		}
	}
	// No file: nothing to do and nothing to log.
	r := newStateRig(t, "")
	if r.restore() || r.logs.Len() != 0 {
		t.Errorf("no file: %q", r.logs)
	}
	// A symlink in place of the file is not followed.
	if err := os.Symlink(filepath.Join(r.dir, "other"), r.file()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "other"), good, 0o600); err != nil {
		t.Fatal(err)
	}
	if r.restore() {
		t.Error("a symlink was followed")
	}
	// A version 1 file with a field this binary does not know applies the fields it knows.
	r = newStateRig(t, "")
	withExtra := strings.Replace(string(good), `"args":{`, `"args":{"future":{"x":1},`, 1)
	if err := os.WriteFile(r.file(), []byte(withExtra), 0o600); err != nil {
		t.Fatal(err)
	}
	if !r.restore() || len(r.ap.want) != 1 {
		t.Errorf("unknown field: %s", r.logs)
	}
}

func TestProxyStateWriteFailureReportedNotFatal(t *testing.T) {
	dir := t.TempDir()
	r := newStateRig(t, filepath.Join(dir, "missing"))
	res, err := r.call(t, ApplyArgs{Domains: []DomainSpec{{Host: "off.example.com", Page: PageNotRunning}}})
	if err != nil {
		t.Fatalf("a failed write failed the apply: %v", err)
	}
	if !res.Applied || res.Saved == nil || *res.Saved || res.SaveReason == "" {
		t.Fatalf("result: %+v", res)
	}
	if strings.Contains(res.SaveReason, dir) || strings.Contains(res.SaveReason, ProxyStateFile) {
		t.Errorf("the reason names a path: %q", res.SaveReason)
	}
	if len(r.ap.want) != 1 {
		t.Error("the apply did not reach the proxy")
	}
	if ok, why := r.store.Status(); ok || why != res.SaveReason {
		t.Errorf("status %v %q", ok, why)
	}
	// The next good write clears it.
	if err := os.Mkdir(filepath.Join(dir, "missing"), 0o700); err != nil {
		t.Fatal(err)
	}
	if res, _ := r.call(t, ApplyArgs{}); res.Saved == nil || !*res.Saved {
		t.Errorf("after the directory exists: %+v", res)
	}
	if ok, _ := r.store.Status(); !ok {
		t.Error("status stayed unsaved")
	}
	// A config error (the domain part did not load) rewrites nothing: the file keeps the last
	// state that loaded, and the result and the status say the saved routes are not current.
	r.ap.res.ConfigError = "Caddy refused the configuration"
	before, _ := os.ReadFile(filepath.Join(dir, "missing", ProxyStateFile))
	res, _ = r.call(t, ApplyArgs{Domains: []DomainSpec{{Host: "other.example.com", Page: PageNotRunning}}})
	after, _ := os.ReadFile(filepath.Join(dir, "missing", ProxyStateFile))
	if res.Saved == nil || *res.Saved || res.SaveReason == "" || string(before) != string(after) {
		t.Errorf("a config error was saved or not marked stale: %+v", res)
	}
	if ok, why := r.store.Status(); ok || why == "" {
		t.Errorf("status after a config error: %v %q", ok, why)
	}
	// The next apply that loads saves again and clears it.
	r.ap.res.ConfigError = ""
	if res, _ := r.call(t, ApplyArgs{Domains: []DomainSpec{{Host: "other.example.com", Page: PageNotRunning}}}); res.Saved == nil || !*res.Saved {
		t.Errorf("after the config loaded: %+v", res)
	}
}

// The saved file is read under the rules of the token and identity files: a regular file owned by
// the agent's user and not writable by group or others. Anything else starts the proxy with no
// routes (a fifo is not even opened for reading to block).
func TestProxyStateLoadIsStrict(t *testing.T) {
	good := mustState(t, 1, ApplyArgs{Domains: []DomainSpec{{Host: "off.example.com", Page: PageNotRunning}}})
	cases := map[string]func(t *testing.T, r *stateRig){
		"group writable": func(t *testing.T, r *stateRig) {
			os.WriteFile(r.file(), good, 0o600)
			os.Chmod(r.file(), 0o620)
		},
		"world writable": func(t *testing.T, r *stateRig) {
			os.WriteFile(r.file(), good, 0o600)
			os.Chmod(r.file(), 0o602)
		},
		"symlink": func(t *testing.T, r *stateRig) {
			other := filepath.Join(r.dir, "other.json")
			os.WriteFile(other, good, 0o600)
			if err := os.Symlink(other, r.file()); err != nil {
				t.Fatal(err)
			}
		},
		"fifo": func(t *testing.T, r *stateRig) {
			if err := syscall.Mkfifo(r.file(), 0o600); err != nil {
				t.Skip("no fifo here")
			}
		},
		"directory": func(t *testing.T, r *stateRig) {
			if err := os.Mkdir(r.file(), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"another owner": func(t *testing.T, r *stateRig) {
			os.WriteFile(r.file(), good, 0o600)
			r.store.euid = os.Geteuid() + 1
		},
	}
	for name, setup := range cases {
		r := newStateRig(t, "")
		setup(t, r)
		done := make(chan bool, 1)
		go func() { done <- r.restore() }()
		select {
		case ok := <-done:
			if ok || len(r.ap.want) != 0 {
				t.Errorf("%s: the file was applied", name)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: the load blocked", name)
		}
	}
	// The same file with the right owner and mode loads (the control of the cases above).
	r := newStateRig(t, "")
	os.WriteFile(r.file(), good, 0o640) // group-readable is fine: only write bits count
	os.Chmod(r.file(), 0o640)
	if !r.restore() {
		t.Errorf("a good file was refused: %s", r.logs)
	}
}

// Applies and saves run one at a time, so the file is the last apply's, and each write has its
// own temporary file (no shared ".tmp" name, none left behind).
func TestProxyStateApplyAndSaveAreSerialised(t *testing.T) {
	r := newStateRig(t, "")
	var in, peak atomic.Int32
	r.ap.hook = func() {
		n := in.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		in.Add(-1)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			host := fmt.Sprintf("h%d.example.com", i)
			if _, err := r.call(t, ApplyArgs{Domains: []DomainSpec{{Host: host, Page: PageNotRunning}}}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if peak.Load() != 1 {
		t.Errorf("%d applies were in the proxy at once", peak.Load())
	}
	ents, _ := os.ReadDir(r.dir)
	for _, e := range ents {
		if e.Name() != ProxyStateFile {
			t.Errorf("a leftover file: %s", e.Name())
		}
	}
	// What is saved is the last apply that reached the proxy.
	last := r.ap.want[len(r.ap.want)-1].TLS.Domains[0].Host
	b, _ := os.ReadFile(r.file())
	if !strings.Contains(string(b), last) {
		t.Errorf("the file does not hold the last applied list (%s): %s", last, b)
	}
}

// A local agent keeps no state file and its result has no saved fields.
func TestLocalProxyApplyHasNoSavedFields(t *testing.T) {
	f := &fakeDesired{}
	r := domainRig(t, f)
	raw, err := r.rawCall(agent.OpProxyApply, ApplyArgs{Domains: []DomainSpec{{Host: "off.example.com", Page: PageNotRunning}}})
	if err != nil || strings.Contains(string(raw), "saved") {
		t.Errorf("%s %v", raw, err)
	}
}

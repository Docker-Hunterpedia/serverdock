package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

const (
	gateEnv   = "SERVERDOCK_E2E_SYSTEMD"
	dataDir   = "/var/lib/serverdock"
	cliDir    = "/var/lib/serverdock-cli"
	etcDir    = "/etc/serverdock"
	wrapper   = "/usr/local/bin/serverdock"
	unitFile  = "/etc/systemd/system/serverdock.service"
	testKeys  = "/etc/serverdock-e2e/test-keys.pem"
	killAfter = "/etc/serverdock-e2e/kill-after" // read by the test build of the installer (cmd/serverdock/installhook_testkeys.go)
	dataBin   = dataDir + "/bin/serverdock"
	appImage  = "127.0.0.1:5000/sd-testapp:1"
	regImage  = "registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"
	serverEnv = etcDir + "/server.env"
)

// result is what a command did. Out and Err are its standard output and error.
type result struct {
	Out, Err string
	Code     int
	Elapsed  time.Duration
}

func (r result) All() string { return r.Out + r.Err }
func (r result) OK() bool    { return r.Code == 0 }

type opts struct {
	Timeout time.Duration
	Stdin   string
	Dir     string
	Env     []string
	Silent  bool // the output is not copied to the transcript (a command that prints a secret on purpose)
}

// host is one scenario's view of the machine.
type host struct {
	t    *testing.T
	set  *relset.Set
	srv  *relset.Server
	user string

	mu         sync.Mutex
	transcript bytes.Buffer
	secrets    map[string]string // what must never appear in anything printed or logged
	logDir     string
	root       *testing.T    // the scenario itself (h.t is a subtest while one runs)
	cmdLimit   time.Duration // the limit of an install.sh or upgrade run; 0 means the default
}

// defaultInstallLimit is how long one install.sh or `serverdock upgrade` run may take; a scenario that cuts runs
// short sets a smaller h.cmdLimit, so a hang fails one subtest and not the whole scenario.
const defaultInstallLimit = 25 * time.Minute

func (h *host) installLimit() time.Duration {
	if h.cmdLimit > 0 {
		return h.cmdLimit
	}
	return defaultInstallLimit
}

var (
	setOnce sync.Once
	theSet  *relset.Set
	setErr  error
)

// loadSet finds the prepared release set or builds one, and makes the test keys trusted by the test builds.
func loadSet(t *testing.T) *relset.Set {
	setOnce.Do(func() {
		dir := os.Getenv("SERVERDOCK_E2E_RELEASE_DIR")
		if dir == "" {
			repo, err := repoRoot()
			if err != nil {
				setErr = err
				return
			}
			dir, err = os.MkdirTemp("", "serverdock-e2e-set-")
			if err != nil {
				setErr = err
				return
			}
			if _, err := relset.Build(relset.Options{Repo: repo, Out: dir, Log: os.Stderr}); err != nil {
				setErr = err
				return
			}
		}
		theSet, setErr = relset.LoadSet(dir)
		if setErr != nil {
			return
		}
		// An artifact download does not keep the execute bit.
		if m, err := filepath.Glob(filepath.Join(dir, relset.SiteDir, "download", "*", "serverdock-linux-*")); err == nil {
			for _, f := range m {
				_ = os.Chmod(f, 0o755)
			}
		}
		// The test build trusts this file (internal/release/keys_testkeys.go). It is a public key.
		for _, a := range [][]string{{"mkdir", "-p", filepath.Dir(testKeys)}, {"install", "-m", "0644", filepath.Join(dir, relset.TestKeys), testKeys}} {
			if b, err := exec.Command("sudo", append([]string{"-n"}, a...)...).CombinedOutput(); err != nil {
				setErr = fmt.Errorf("%v: %v %s", a, err, b)
				return
			}
		}
	})
	if setErr != nil {
		t.Fatalf("the release set: %v", setErr)
	}
	return theSet
}

func repoRoot() (string, error) {
	if r := os.Getenv("SERVERDOCK_E2E_REPO"); r != "" {
		return r, nil
	}
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		if p := filepath.Dir(d); p != d {
			d = p
			continue
		}
		return "", fmt.Errorf("no go.mod above the working directory; set SERVERDOCK_E2E_REPO")
	}
}

// newHost starts a scenario: skip without the gate, refuse a host that is not clean, start the release server.
func newHost(t *testing.T) *host {
	t.Helper()
	if os.Getenv(gateEnv) != "1" {
		t.Skip("install end-to-end scenario: set " + gateEnv + "=1 on a throw-away systemd host (see internal/e2e/doc_test.go)")
	}
	set := loadSet(t)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{t: t, root: t, set: set, user: u.Username, secrets: map[string]string{}}
	h.logDir = os.Getenv("SERVERDOCK_E2E_LOGS")
	if h.logDir == "" {
		h.logDir = t.TempDir()
	}
	_ = os.MkdirAll(h.logDir, 0o755)
	if h.dirty() {
		if os.Getenv("SERVERDOCK_E2E_RESET") != "1" {
			t.Fatal("this host already has a ServerDock install (or its user, data or unit). The scenarios change the whole host: use a fresh VM, or set SERVERDOCK_E2E_RESET=1 to let them wipe it")
		}
		h.wipe()
	}
	h.srv, err = relset.NewServer(set, relset.New)
	if err != nil {
		t.Fatal(err)
	}
	h.logf("host: %s, runner %q, release server %s, set arch %s, base schema %d", h.kernel(), os.Getenv("SERVERDOCK_E2E_RUNNER"), h.srv.URL(), set.Arch, set.Base)
	t.Cleanup(h.finish)
	return h
}

func (h *host) kernel() string {
	r := h.run(opts{Silent: true}, "uname", "-sr")
	return strings.TrimSpace(r.Out)
}

func (h *host) dirty() bool {
	for _, p := range []string{dataDir, cliDir, etcDir, unitFile, wrapper} {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return exec.Command("id", "-u", "serverdock").Run() == nil
}

// finish runs at the end of a scenario: logs, the secret check, the wipe.
func (h *host) finish() {
	h.srv.Close()
	jr := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "journalctl", "-u", "serverdock", "--no-pager", "-o", "short-iso", "--since", "-3h")
	_ = os.WriteFile(filepath.Join(h.logDir, h.t.Name()+".journal.txt"), []byte(jr.Out), 0o644)
	h.writeTranscript()
	// The setup token and the other secrets must be in neither the transcript nor the journal.
	h.mu.Lock()
	for name, v := range h.secrets {
		if v == "" {
			continue
		}
		if strings.Contains(h.transcript.String(), v) {
			h.t.Errorf("the %s appears in the printed output of this scenario", name)
		}
		if strings.Contains(jr.Out, v) {
			h.t.Errorf("the %s appears in the journal of the service", name)
		}
	}
	h.mu.Unlock()
	if h.t.Failed() {
		h.snapshotOnFailure()
	}
	if os.Getenv("SERVERDOCK_E2E_RESET") == "1" {
		h.wipe()
	}
}

// writeTranscript writes what has been printed so far. A scenario that runs for a long time calls it after each
// subtest, so a killed job still leaves the transcript of the points that finished.
func (h *host) writeTranscript() {
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = os.WriteFile(filepath.Join(h.logDir, h.root.Name()+".transcript.txt"), h.transcript.Bytes(), 0o644)
}

func (h *host) snapshotOnFailure() {
	var b strings.Builder
	for _, c := range [][]string{
		{"sudo", "-n", "systemctl", "status", "serverdock", "--no-pager", "-l"},
		{"sudo", "-n", "systemctl", "show", "serverdock", "-p", "ActiveState,SubState,Result,ExecMainStatus,NRestarts,StatusText"},
		{"sudo", "-n", "ss", "-H", "-ltnup"},
		{"sudo", "-n", "docker", "ps", "-a"},
		{"sudo", "-n", "ls", "-la", dataDir, dataDir + "/bin", etcDir, cliDir},
		{"df", "-h"},
	} {
		r := h.run(opts{Silent: true, Timeout: time.Minute}, c[0], c[1:]...)
		fmt.Fprintf(&b, "$ %s\n%s%s\n", strings.Join(c, " "), r.Out, r.Err)
	}
	_ = os.WriteFile(filepath.Join(h.logDir, h.t.Name()+".state.txt"), []byte(b.String()), 0o644)
}

// wipe removes every trace of an install: the service, the files, the user and the app containers.
func (h *host) wipe() {
	script := `
systemctl stop serverdock 2>/dev/null
systemctl disable serverdock 2>/dev/null
systemctl kill -s KILL serverdock 2>/dev/null
rm -rf /etc/systemd/system/serverdock.service /etc/systemd/system/serverdock.service.d /etc/systemd/system/multi-user.target.wants/serverdock.service
systemctl daemon-reload
systemctl reset-failed serverdock 2>/dev/null
if command -v docker >/dev/null 2>&1; then
  ids=$(docker ps -aq --filter label=serverdock.managed=1 2>/dev/null); [ -z "$ids" ] || docker rm -f $ids >/dev/null 2>&1
  nets=$(docker network ls -q --filter label=serverdock.managed=1 2>/dev/null); [ -z "$nets" ] || docker network rm $nets >/dev/null 2>&1
  vols=$(docker volume ls -q --filter label=serverdock.managed=1 2>/dev/null); [ -z "$vols" ] || docker volume rm $vols >/dev/null 2>&1
fi
rm -rf /var/lib/serverdock /var/lib/serverdock-cli /etc/serverdock /var/lib/.serverdock-install.* /usr/local/bin/serverdock /run/serverdock-e2e
rm -f /etc/serverdock-e2e/kill-after
systemctl disable --now serverdock-host-read.socket serverdock-host-job.socket 2>/dev/null
rm -rf /etc/systemd/system/serverdock-host-read* /etc/systemd/system/serverdock-host-job* /var/lib/serverdock-host
# A firewall that is left would fail at the next boot, its rules gone with the folder above.
systemctl disable serverdock-firewall.service 2>/dev/null
rm -rf /etc/systemd/system/serverdock-firewall*
nft delete table inet serverdock 2>/dev/null
systemctl daemon-reload
userdel serverdock-journal 2>/dev/null
userdel serverdock 2>/dev/null
getent group serverdock >/dev/null && groupdel serverdock 2>/dev/null
exit 0`
	h.run(opts{Silent: true, Timeout: 3 * time.Minute}, "sudo", "-n", "sh", "-c", script)
}

func (h *host) logf(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	h.mu.Lock()
	h.transcript.WriteString("# " + line + "\n")
	h.mu.Unlock()
	h.t.Log(line)
}

// addSecret registers a value that must never be printed or logged. A value shorter than 12 bytes is not
// registered: it would match by chance.
func (h *host) addSecret(name, v string) {
	if len(v) >= 12 {
		h.mu.Lock()
		if _, taken := h.secrets[name]; taken && h.secrets[name] != v {
			name = fmt.Sprintf("%s (%d)", name, len(h.secrets)+1) // a second token after a reset is another secret
		}
		h.secrets[name] = v
		h.mu.Unlock()
	}
}

// run executes one command with no controlling terminal (a new session), a time limit and the output kept.
func (h *host) run(o opts, name string, args ...string) result {
	if o.Timeout == 0 {
		o.Timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = o.Dir
	if o.Env != nil {
		cmd.Env = append(os.Environ(), o.Env...)
	}
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if o.Stdin != "" {
		cmd.Stdin = strings.NewReader(o.Stdin)
	}
	start := time.Now()
	err := cmd.Run()
	r := result{Out: so.String(), Err: se.String(), Elapsed: time.Since(start)}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			r.Code = ee.ExitCode()
			if r.Code < 0 {
				r.Code = 128 + int(ee.Sys().(syscall.WaitStatus).Signal())
			}
		} else {
			r.Code = 127
			r.Err += err.Error() + "\n"
		}
	}
	if ctx.Err() != nil {
		r.Code = 124
		r.Err += "e2e: the command ran out of time\n"
	}
	h.mu.Lock()
	fmt.Fprintf(&h.transcript, "$ %s %s\n", name, strings.Join(args, " "))
	if !o.Silent {
		h.transcript.WriteString(r.Out)
		h.transcript.WriteString(r.Err)
	}
	fmt.Fprintf(&h.transcript, "(exit %d, %s)\n", r.Code, r.Elapsed.Round(time.Millisecond))
	h.mu.Unlock()
	return r
}

func (h *host) sh(script string) result { return h.run(opts{}, "sh", "-c", script) }
func (h *host) sudo(args ...string) result {
	return h.run(opts{}, "sudo", append([]string{"-n"}, args...)...)
}
func (h *host) sudoO(o opts, args ...string) result {
	return h.run(o, "sudo", append([]string{"-n"}, args...)...)
}
func (h *host) rootSh(script string) result {
	return h.run(opts{}, "sudo", "-n", "sh", "-c", script)
}

// sd runs the installed command the way an operator does: sudo serverdock ... (through the root wrapper).
func (h *host) sd(args ...string) result { return h.sudo(append([]string{wrapper}, args...)...) }

func (h *host) must(r result, what string) result {
	h.t.Helper()
	if r.Code != 0 {
		h.t.Fatalf("%s: exit %d\n%s", what, r.Code, tail(r.All(), 3000))
	}
	return r
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

func (h *host) expectCode(r result, want int, what string) {
	h.t.Helper()
	if r.Code != want {
		h.t.Errorf("%s: exit %d, want %d\n%s", what, r.Code, want, tail(r.All(), 2500))
	}
}

func (h *host) expectText(r result, what string, parts ...string) {
	h.t.Helper()
	all := r.All()
	for _, p := range parts {
		if !strings.Contains(all, p) {
			h.t.Errorf("%s: the output does not contain %q\n%s", what, p, tail(all, 2500))
		}
	}
}

func (h *host) expectNoText(r result, what string, parts ...string) {
	h.t.Helper()
	all := r.All()
	for _, p := range parts {
		if strings.Contains(all, p) {
			h.t.Errorf("%s: the output contains %q\n%s", what, p, tail(all, 2500))
		}
	}
}

// waitFor polls until f is true or the time is up.
func (h *host) waitFor(what string, limit, every time.Duration, f func() bool) bool {
	h.t.Helper()
	end := time.Now().Add(limit)
	for {
		if f() {
			return true
		}
		if time.Now().After(end) {
			h.t.Errorf("gave up waiting for %s after %s", what, limit)
			return false
		}
		time.Sleep(every)
	}
}

// ---- installing ----

func (h *host) skipFlags() []string {
	var out []string
	for _, n := range strings.Split(os.Getenv("SERVERDOCK_E2E_SKIP_CHECKS"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, "--skip-check", n)
		}
	}
	return out
}

// script is the stamped install.sh of a version.
func (h *host) script(version string) string {
	return filepath.Join(h.set.ArtifactDir(version), "install.sh")
}

// installSh runs the install.sh of `of` against the local release server, as a person would: sudo sh install.sh ...
// The --skip-check flags of this host (SERVERDOCK_E2E_SKIP_CHECKS) are added here, so no caller repeats them.
func (h *host) installSh(of string, args ...string) result {
	a := append([]string{"-n", "sh", h.script(of), "--base-url", h.srv.URL()}, args...)
	a = append(a, h.skipFlags()...)
	return h.run(opts{Timeout: h.installLimit()}, "sudo", a...)
}

// installShCmd is installSh without waiting: the command, for a scenario that kills it part way.
func (h *host) installShCmd(of string, args ...string) *exec.Cmd {
	a := append([]string{"-n", "sh", h.script(of), "--base-url", h.srv.URL()}, args...)
	a = append(a, h.skipFlags()...)
	cmd := exec.Command("sudo", a...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// upgradeArgs is `serverdock upgrade` with the release server's address.
func (h *host) upgrade(args ...string) result {
	return h.run(opts{Timeout: h.installLimit()}, "sudo", append([]string{"-n", wrapper, "upgrade", "--base-url", h.srv.URL()}, args...)...)
}

// fresh installs a version on a clean host with install.sh and waits for the service to be ready.
func (h *host) fresh(version string) result {
	h.t.Helper()
	r := h.installSh(version, "--version", version, "--yes")
	h.must(r, "install.sh --version "+version)
	h.expectText(r, "the fresh install", "is installed and running")
	h.waitReady(2 * time.Minute)
	return r
}

type statusDoc struct {
	Exit    int `json:"exit"`
	Service struct {
		State          string `json:"state"`
		ActiveState    string `json:"active_state"`
		SubState       string `json:"sub_state"`
		Result         string `json:"result"`
		ExecMainStatus int    `json:"exec_main_status"`
		MainPID        int    `json:"main_pid"`
		NRestarts      int    `json:"restarts"`
		StatusText     string `json:"status_text"`
		Meaning        string `json:"meaning"`
	} `json:"service"`
	Program struct {
		Version string `json:"version"`
		Binary  string `json:"binary"`
	} `json:"program"`
	DB struct {
		Schema       string `json:"schema"`
		AdminSetUp   bool   `json:"admin_set_up"`
		SetupPending bool   `json:"setup_pending"`
	} `json:"database"`
	Jobs struct {
		Known   bool `json:"known"`
		Running int  `json:"running"`
		Queued  int  `json:"queued"`
	} `json:"jobs"`
}

func (h *host) status() (statusDoc, result) {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", wrapper, "status", "--json")
	var d statusDoc
	_ = json.Unmarshal([]byte(r.Out), &d)
	return d, r
}

// waitReady waits until `serverdock status` says the service is running (READY was sent).
func (h *host) waitReady(limit time.Duration) {
	h.t.Helper()
	var last statusDoc
	ok := h.waitFor("the service to be running (READY)", limit, 2*time.Second, func() bool {
		last, _ = h.status()
		return last.Service.State == "running" && last.Exit == 0
	})
	if !ok {
		h.t.Fatalf("the service is %q (%s/%s, result %s): %s", last.Service.State, last.Service.ActiveState, last.Service.SubState, last.Service.Result, last.Service.Meaning)
	}
}

func (h *host) systemctlShow(props ...string) map[string]string {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "systemctl", "show", "serverdock", "--no-pager", "-p", strings.Join(props, ","))
	out := map[string]string{}
	for _, l := range strings.Split(r.Out, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

func (h *host) active() string {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "systemctl", "is-active", "serverdock")
	return strings.TrimSpace(r.Out)
}

// ---- files and the database ----

// tamperBinary changes one byte of the installed program the way someone with the service user's rights could. The file is
// replaced (a running program cannot be opened for writing).
func (h *host) tamperBinary() {
	h.t.Helper()
	h.must(h.rootSh("cp -p "+dataBin+" "+dataBin+".t && printf x >> "+dataBin+".t && mv -f "+dataBin+".t "+dataBin), "changing a byte of the installed binary")
}

func (h *host) readRoot(path string) string {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "cat", path)
	return r.Out
}

func (h *host) exists(path string) bool {
	return h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "test", "-e", path).Code == 0
}

func (h *host) sha(path string) string {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "sha256sum", path)
	f := strings.Fields(r.Out)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// treeHash lists the SHA-256 of every file under the given directories of DATA, sorted by name.
func (h *host) treeHash(dirs ...string) string {
	script := "cd " + dataDir + " && find " + strings.Join(dirs, " ") + " -type f -print0 | sort -z | xargs -0 -r sha256sum"
	r := h.run(opts{Silent: true, Timeout: 2 * time.Minute}, "sudo", "-n", "sh", "-c", script)
	if r.Code != 0 {
		h.t.Fatalf("hashing %v: %s", dirs, r.All())
	}
	return r.Out
}

var dbMu sync.Mutex

// dbQuery copies the database (and its log) to a temporary directory and runs one query on the copy, so the
// running service is never disturbed. The copy can be caught half-way between two writes; a failed integrity
// check is retried.
func (h *host) dbQuery(query string, args ...any) [][]string {
	h.t.Helper()
	dbMu.Lock()
	defer dbMu.Unlock()
	var lastErr error
	for try := 0; try < 4; try++ {
		dir := h.t.TempDir()
		r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "sh", "-c",
			fmt.Sprintf("cd %s && cp -p serverdock.db %s/ && { [ ! -f serverdock.db-wal ] || cp -p serverdock.db-wal %s/; } && chown -R %s %s", dataDir, dir, dir, h.user, dir))
		if r.Code != 0 {
			lastErr = fmt.Errorf("copying the database: %s", r.All())
			continue
		}
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "serverdock.db")+"?_pragma=busy_timeout(5000)")
		if err != nil {
			lastErr = err
			continue
		}
		rows, err := func() ([][]string, error) {
			defer db.Close()
			var ic string
			if err := db.QueryRow("PRAGMA integrity_check").Scan(&ic); err != nil || ic != "ok" {
				return nil, fmt.Errorf("integrity_check on the copy: %q %v", ic, err)
			}
			rs, err := db.Query(query, args...)
			if err != nil {
				return nil, err
			}
			defer rs.Close()
			cols, _ := rs.Columns()
			var out [][]string
			for rs.Next() {
				vals := make([]sql.NullString, len(cols))
				ptrs := make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rs.Scan(ptrs...); err != nil {
					return nil, err
				}
				row := make([]string, len(cols))
				for i, v := range vals {
					row[i] = v.String
				}
				out = append(out, row)
			}
			return out, rs.Err()
		}()
		if err == nil {
			return rows
		}
		lastErr = err
		time.Sleep(500 * time.Millisecond)
	}
	h.t.Fatalf("database query %q: %v", query, lastErr)
	return nil
}

func (h *host) dbScalar(query string, args ...any) string {
	h.t.Helper()
	rows := h.dbQuery(query, args...)
	if len(rows) == 0 || len(rows[0]) == 0 {
		return ""
	}
	return rows[0][0]
}

func (h *host) schemaNumber() int {
	n, _ := strconv.Atoi(h.dbScalar("SELECT max(version) FROM schema_migrations"))
	return n
}

// lifecycleRows counts the outcome rows of system.lifecycle_recorded whose arguments name `to` (and `from`, when given).
// The server writes the row while it starts, so a count of 0 is asked again for up to 30 seconds.
func (h *host) lifecycleRows(to, from string) int { return h.lifecycleRowsAtLeast(to, from, 1) }

// lifecycleRowsAtLeast is lifecycleRows that asks again (up to 30 seconds) until there are at least min rows, and
// returns what is there: a caller that wants an exact number compares the result, so a row that is still being
// written is waited for and an extra row is still seen.
func (h *host) lifecycleRowsAtLeast(to, from string, min int) int {
	h.t.Helper()
	n := 0
	for try := 0; try < 30; try++ {
		n = 0
		for _, r := range h.dbQuery(`SELECT args_json FROM audit_log WHERE action='system.lifecycle_recorded' AND phase='outcome' AND result='ok'`) {
			var a struct{ From, To string }
			if json.Unmarshal([]byte(r[0]), &a) != nil {
				continue
			}
			if a.To == to && (from == "" || a.From == from) {
				n++
			}
		}
		if n >= min {
			break
		}
		time.Sleep(time.Second)
	}
	return n
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,}$`)

// setupToken reads the setup token from its file (as root) and registers it as a secret that must never be
// printed. Only this function reads it; its text never reaches the transcript.
func (h *host) setupToken() string {
	h.t.Helper()
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "cat", dataDir+"/setup-token")
	if r.Code != 0 {
		h.t.Fatalf("the setup token file is not there: %s", r.Err)
	}
	tok := strings.TrimSpace(r.Out)
	if !tokenRe.MatchString(tok) {
		h.t.Fatalf("the setup token file holds something that does not look like a token (%d bytes)", len(tok))
	}
	h.addSecret("setup token", tok)
	return tok
}

// summary appends Markdown to the job's step summary (footprint numbers; not a gate).
func (h *host) summary(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	h.logf("%s", line)
	if p := os.Getenv("SERVERDOCK_E2E_SUMMARY"); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			fmt.Fprintf(f, "- %s: %s (%s)\n", h.t.Name(), line, os.Getenv("SERVERDOCK_E2E_RUNNER"))
			f.Close()
		}
	}
}

// ---- subtests, the kill hook, doctor, containers ----

// sub runs fn as a subtest of the scenario. The host's helpers report on the subtest while it runs (a Fatal ends
// only it), and on the scenario again afterwards.
func (h *host) sub(name string, fn func()) {
	parent := h.t
	parent.Run(name, func(t *testing.T) {
		h.t = t
		defer func() { h.t = parent }()
		defer h.writeTranscript()
		fn()
	})
}

// setKillAfter makes the TEST build of the installer SIGKILL its process group right after the named step
// (cmd/serverdock/installhook_testkeys.go). The file is root's and mode 0644, which is what the hook requires.
func (h *host) setKillAfter(step string) {
	h.t.Helper()
	h.must(h.run(opts{Silent: true}, "sudo", "-n", "sh", "-c",
		fmt.Sprintf("mkdir -p %s && printf '%%s\\n' %s > %s && chown root:root %s && chmod 0644 %s", filepath.Dir(killAfter), shq(step), killAfter, killAfter, killAfter)),
		"writing "+killAfter)
}

func (h *host) clearKillAfter() {
	h.run(opts{Silent: true}, "sudo", "-n", "rm", "-f", killAfter)
}

// doctorReport is `serverdock doctor --json`.
type doctorReport struct {
	Exit    int `json:"exit"`
	Results []struct {
		ID     string `json:"id"`
		State  string `json:"state"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
	} `json:"results"`
}

func (h *host) doctor() (doctorReport, result) {
	h.t.Helper()
	r := h.sd("doctor", "--json")
	var rep doctorReport
	if err := json.Unmarshal([]byte(r.Out), &rep); err != nil {
		h.t.Errorf("doctor --json: %v\n%s", err, tail(r.All(), 2000))
	}
	return rep, r
}

// expectDoctorOK requires doctor to exit 0 and every named check to be "ok" (not warn, skipped or unknown).
func (h *host) expectDoctorOK(label string, ids ...string) {
	h.t.Helper()
	rep, r := h.doctor()
	h.expectCode(r, 0, label+": doctor")
	for _, id := range ids {
		found := false
		for _, x := range rep.Results {
			if x.ID == id {
				found = true
				if x.State != "ok" {
					h.t.Errorf("%s: doctor check %s is %q, want ok: %s", label, id, x.State, x.Detail)
				}
			}
		}
		if !found {
			h.t.Errorf("%s: doctor has no result for %s", label, id)
		}
	}
}

// treeHashExisting is treeHash for the directories of DATA that exist (a host that never ran has no pki/).
func (h *host) treeHashExisting(dirs ...string) string {
	var have []string
	for _, d := range dirs {
		if h.exists(dataDir + "/" + d) {
			have = append(have, d)
		}
	}
	if len(have) == 0 {
		return ""
	}
	return h.treeHash(have...)
}

// testKeyIDs are the ids of the two throwaway release keys the test builds trust.
func (h *host) testKeyIDs() []string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.set.Dir, relset.TestKeys))
	if err != nil {
		h.t.Fatal(err)
	}
	var ids []string
	for {
		blk, rest := pem.Decode(b)
		if blk == nil {
			break
		}
		pub, err := release.ParsePublicKey(pem.EncodeToMemory(blk))
		if err != nil {
			h.t.Fatal(err)
		}
		id, err := release.KeyID(pub)
		if err != nil {
			h.t.Fatal(err)
		}
		ids = append(ids, id)
		b = rest
	}
	if len(ids) == 0 {
		h.t.Fatal("no key in test-keys.pem")
	}
	return ids
}

// container is a container ServerDock manages.
type container struct{ ID, Name string }

// managedContainers lists the containers that carry the label serverdock.managed=1 (running or not), oldest id first.
func (h *host) managedContainers() []container {
	h.t.Helper()
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "docker", "ps", "-a", "--no-trunc", "--filter", "label=serverdock.managed=1", "--format", "{{.ID}} {{.Names}}")
	var out []container
	for _, l := range strings.Split(strings.TrimSpace(r.Out), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			out = append(out, container{f[0], f[1]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// onlyManagedContainer is the one container the scenario made (it fails when there are none or several).
func (h *host) onlyManagedContainer() container {
	h.t.Helper()
	cs := h.managedContainers()
	if len(cs) != 1 {
		h.t.Fatalf("want exactly one managed container, have %v", cs)
	}
	return cs[0]
}

func (h *host) inspect(id, format string) string {
	h.t.Helper()
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "docker", "inspect", "-f", format, id)
	if r.Code != 0 {
		h.t.Fatalf("docker inspect %s: %s", id, r.All())
	}
	return strings.TrimSpace(r.Out)
}

// containerIP is the container's address on its (app) network, reachable from the host with no Docker-published port.
func (h *host) containerIP(id string) string {
	h.t.Helper()
	ip := strings.Fields(h.inspect(id, `{{range $k, $v := .NetworkSettings.Networks}}{{$v.IPAddress}} {{end}}`))
	if len(ip) == 0 {
		h.t.Fatalf("container %s has no address on any network", id)
	}
	return ip[0]
}

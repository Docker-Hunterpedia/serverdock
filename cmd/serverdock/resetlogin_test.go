package main

import (
	"bytes"
	"context"
	"encoding/base32"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// Plan 0055, A14: `serverdock admin reset-login`, with the server running and stopped.

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuf) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func resetEnv(typed string) resetLoginEnv {
	return resetLoginEnv{in: strings.NewReader(typed + "\n"), tty: true, euid: os.Geteuid(), now: time.Now, wait: 10 * time.Second,
		terminal: func() bool { return false }}
}

func resetLogin(env resetLoginEnv, args ...string) (int, string, string) {
	var out, errOut syncBuf
	code := adminResetLogin(args, env, &out, &errOut)
	return code, out.String(), errOut.String()
}

func codeIn(t *testing.T, out string) string {
	t.Helper()
	i := strings.Index(out, auth.ResetCodePrefix)
	if i < 0 {
		t.Fatalf("no code in:\n%s", out)
	}
	return strings.Fields(out[i:])[0]
}

// files is everything written under dir, as one string (the database's files included).
func files(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			all.Write(b)
		}
		return nil
	})
	return all.String()
}

// stoppedServer is a data directory with one administrator and no server.
func stoppedServer(t *testing.T) (serverConfig, string) {
	t.Helper()
	cfg := baseCfg(t)
	cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, cfg)
	a := newAdminSession(t, addrs.HTTPS, cfg.Data)
	_ = a
	var name string
	if err := addrs.db.R.QueryRow(`SELECT username FROM users`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	return cfg, name
}

func query[T any](t *testing.T, data, q string, args ...any) T {
	t.Helper()
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var v T
	if err := ro.DB.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestResetLoginRefusals(t *testing.T) {
	cfg, name := stoppedServer(t)
	hash := query[string](t, cfg.Data, `SELECT password_hash FROM users`)
	unchanged := func(what string) {
		t.Helper()
		if query[string](t, cfg.Data, `SELECT password_hash FROM users`) != hash || query[int](t, cfg.Data, `SELECT count(*) FROM login_resets`) != 0 {
			t.Error(what, "changed something")
		}
	}
	env := resetEnv(name)
	env.tty = false
	if code, out, errOut := resetLogin(env, name, "--data", cfg.Data); code != 2 || out != "" || !strings.Contains(errOut, "terminal") {
		t.Error(code, out, errOut)
	}
	if code, _, _ := resetLogin(resetEnv(name), name, "--data", cfg.Data, "--yes"); code != 2 {
		t.Error("--yes was taken")
	}
	env = resetEnv(name)
	env.terminal = func() bool { return true }
	if code, out, errOut := resetLogin(env, name, "--data", cfg.Data); code != 1 || out != "" || !strings.Contains(errOut, "SSH") {
		t.Error(code, out, errOut)
	}
	if code, _, errOut := resetLogin(resetEnv("x"), "nobody", "--data", cfg.Data); code != 1 || !strings.Contains(errOut, name+" (admin)") {
		t.Error(code, errOut)
	}
	if code, out, errOut := resetLogin(resetEnv("no"), name, "--data", cfg.Data); code != 1 || strings.Contains(out, auth.ResetCodePrefix) || !strings.Contains(errOut, "not confirmed") {
		t.Error(code, out, errOut)
	}
	unchanged("a refusal")
	// Root on another user's directory.
	if os.Geteuid() == 0 {
		dir := t.TempDir()
		if err := os.Chown(dir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := resetLogin(resetEnv("x"), "alice", "--data", dir); code != 1 || !strings.Contains(errOut, "sudo -u nobody serverdock admin reset-login alice") {
			t.Error(code, errOut)
		}
	}
	key := filepath.Join(cfg.Data, "keys", "master.key")
	b, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data); code != 1 || out != "" || !strings.Contains(errOut, "admin reset") {
		t.Error(code, out, errOut)
	}
	if err := os.WriteFile(key, b, 0o600); err != nil {
		t.Fatal(err)
	}
	unchanged("a lost key")
}

func TestResetLoginWithTheServerStopped(t *testing.T) {
	cfg, name := stoppedServer(t)
	hash := query[string](t, cfg.Data, `SELECT password_hash FROM users`)
	code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data)
	if code != 0 || !strings.Contains(out, "Done. The old login of "+name) || !strings.Contains(out, "ServerDock is stopped") || !strings.Contains(out, "No notification channel") {
		t.Fatal(code, out, errOut)
	}
	secret := codeIn(t, out)
	if query[string](t, cfg.Data, `SELECT password_hash FROM users`) == hash {
		t.Error("the old password is left")
	}
	// The audit has both rows, as the system, without the code or its hash; the alert waits.
	if n := query[int](t, cfg.Data, `SELECT count(*) FROM audit_log WHERE action = 'auth.login_reset' AND actor_kind = 'system' AND target = ? AND args_json LIKE '%redacted%'`, name); n != 2 {
		t.Error("audit rows:", n)
	}
	if n := query[int](t, cfg.Data, `SELECT count(*) FROM alerts WHERE kind = 'login_reset' AND send_state IS NULL`); n != 1 {
		t.Error("alerts waiting:", n)
	}
	if strings.Contains(files(t, cfg.Data), strings.TrimPrefix(secret, auth.ResetCodePrefix)) || strings.Contains(errOut, secret) {
		t.Error("the code was written somewhere")
	}
	// At the next start the alert is sent.
	addrs, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	waitFor(t, "the alert", func() bool {
		var n int
		return addrs.db.R.QueryRow(`SELECT count(*) FROM alerts WHERE kind = 'login_reset' AND send_state IS NOT NULL`).Scan(&n) == nil && n == 1
	})
}

// Plan 0055 R3: after a kill the database has a log that only a writer merges.
func TestResetLoginAfterAKill(t *testing.T) {
	cfg, name := stoppedServer(t)
	stor, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stor.W.Exec(`UPDATE users SET totp_fail_since_login = 1`); err != nil {
		t.Fatal(err)
	}
	// What a killed server leaves: the database and its log, and nobody holding the lock.
	killed := t.TempDir()
	// The files with their modes; sockets are no part of what is needed.
	if err := filepath.WalkDir(cfg.Data, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		to := filepath.Join(killed, strings.TrimPrefix(p, cfg.Data))
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(to, info.Mode().Perm())
		case d.Type().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(to, b, info.Mode().Perm())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = stor.Close()
	if err := os.Chmod(killed, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenReadOnly(killed, store.ReadOnlyOptions{}); !store.IsUnmergedWAL(err) {
		t.Fatal("this is not what a kill leaves:", err)
	}
	code, out, errOut := resetLogin(resetEnv(name), name, "--data", killed)
	if code != 0 || !strings.Contains(out, "Done.") {
		t.Fatal(code, out, errOut)
	}
}

func TestResetLoginBesideARunningServer(t *testing.T) {
	cfg := baseCfg(t)
	cfg.ControlSocket = "" // DATA/run/cp.sock, where the command looks
	cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	a := newAdminSession(t, addrs.HTTPS, cfg.Data)
	// An open terminal of the person ends with the reset.
	var session string
	var user int64
	if err := addrs.db.R.QueryRow(`SELECT public_id, user_id FROM sessions`).Scan(&session, &user); err != nil {
		t.Fatal(err)
	}
	var ended atomic.Int32
	t.Cleanup(addrs.terminals.Add(terminal.Info{ID: "t1", Session: session, User: user}, func(terminal.Reason) { ended.Add(1) }))
	var name string
	if err := addrs.db.R.QueryRow(`SELECT username FROM users`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data)
	if code != 0 || !strings.Contains(out, "Done. The old login of "+name) || strings.Contains(out, "stopped") {
		t.Fatal(code, out, errOut)
	}
	secret := codeIn(t, out)
	if ended.Load() != 1 {
		t.Error("the person's terminal is still open")
	}
	if status, _ := a.post("/api/v1/actions/tokens.list", map[string]any{}); status != 401 {
		t.Error("the old session still works:", status)
	}
	if status, _ := a.post("/api/v1/actions/"+auth.LoginResetAction, map[string]any{}); status != 401 {
		t.Error("the action over HTTP:", status)
	}
	if n, err := os.ReadDir(filepath.Join(cfg.Data, auth.LoginResetDir)); err != nil || len(n) != 0 {
		t.Error("request files left:", n, err)
	}
	var rows int
	if err := addrs.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'auth.login_reset' AND args_json LIKE '%redacted%'`).Scan(&rows); err != nil || rows != 2 {
		t.Error("audit rows:", rows, err)
	}
	if strings.Contains(files(t, cfg.Data), strings.TrimPrefix(secret, auth.ResetCodePrefix)) {
		t.Error("the code was written somewhere")
	}
}

// A custom --control-socket: the command cannot wake the server, and says so. The server
// carries the request out at the next reset attempt.
func TestResetLoginWithAnotherControlSocket(t *testing.T) {
	cfg := baseCfg(t)
	cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	_ = newAdminSession(t, addrs.HTTPS, cfg.Data)
	var name, before string
	if err := addrs.db.R.QueryRow(`SELECT username, password_hash FROM users`).Scan(&name, &before); err != nil {
		t.Fatal(err)
	}
	env := resetEnv(name)
	env.wait = 1500 * time.Millisecond
	code, out, errOut := resetLogin(env, name, "--data", cfg.Data)
	if code != 0 || !strings.Contains(out, "NOT DONE YET") || strings.Contains(out, "Done.") {
		t.Fatal(code, out, errOut)
	}
	secret := codeIn(t, out)
	var after string
	if err := addrs.db.R.QueryRow(`SELECT password_hash FROM users`).Scan(&after); err != nil || after != before {
		t.Fatal("changed without the server being asked", err)
	}
	client := controlClient(cfg.ControlSocket)
	pokeReset(context.Background(), client)
	if err := addrs.db.R.QueryRow(`SELECT password_hash FROM users`).Scan(&after); err != nil || after == before {
		t.Fatal("not carried out at the next attempt", err)
	}
	_ = secret
}

// With the audit refusing, nothing changes and no code is shown.
func TestResetLoginWithoutAnAudit(t *testing.T) {
	cfg, name := stoppedServer(t)
	stor, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	hash := ""
	if err := stor.R.QueryRow(`SELECT password_hash FROM users`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if _, err := stor.W.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	_ = stor.Close()
	code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data)
	if code != 1 || strings.Contains(out, auth.ResetCodePrefix) || !strings.Contains(errOut, "nothing was changed") {
		t.Fatal(code, out, errOut)
	}
	if query[string](t, cfg.Data, `SELECT password_hash FROM users`) != hash {
		t.Error("changed without an audit")
	}
}

// The reset of one login is listed as an unattended destructive action.
func TestLoginResetIsListedAsAnUnattendedDestructiveAction(t *testing.T) {
	st, err := store.Open(context.Background(), newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rr := actions.New(newAuditLog(t, st), quietLog())
	auth.RegisterLoginReset(rr, auth.NewStore(st, nil, nil, auth.Options{}), auth.LoginResetHooks{})
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "security-unattended.md"))
	if err != nil {
		t.Fatal(err)
	}
	if list := rr.List(); len(list) != 1 || !list[0].ConsoleOnly || list[0].Risk != actions.RiskDestructive {
		t.Fatal(list)
	}
	if m := actions.UnlistedUnattendedDestructive(rr.List(), string(doc)); len(m) != 0 {
		t.Error("not listed in docs/security-unattended.md:", m)
	}
}

func TestInServerDockTerminal(t *testing.T) {
	proc := t.TempDir()
	add := func(pid, ppid int, cmdline string) {
		d := filepath.Join(proc, strconv.Itoa(pid))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.ReplaceAll(cmdline, " ", "\x00")+"\x00"), 0o644)
		os.WriteFile(filepath.Join(d, "stat"), []byte(strconv.Itoa(pid)+" (a ) name) S "+strconv.Itoa(ppid)+" 1 1"), 0o644)
	}
	add(10, 1, "/usr/local/bin/serverdock host-shell-session")
	add(11, 10, "-bash")
	add(12, 11, "sudo -u serverdock serverdock admin reset-login x")
	add(20, 1, "sshd: ops")
	add(21, 20, "-bash")
	if !inServerDockTerminal("", proc, 12) || inServerDockTerminal("", proc, 21) || !inServerDockTerminal("1", proc, 21) {
		t.Error("terminal detection")
	}
}

// A master key change between `reset/begin` and `reset/complete` keeps the waiting seed.
func TestRekeyKeepsAWaitingResetSeed(t *testing.T) {
	cfg, name := stoppedServer(t)
	code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data)
	if code != 0 {
		t.Fatal(out, errOut)
	}
	secret := codeIn(t, out)
	open := func() (*auth.Store, func()) {
		stor, err := store.Open(context.Background(), cfg.Data)
		if err != nil {
			t.Fatal(err)
		}
		box, _, err := secretbox.LoadOrCreate(context.Background(), cfg.Data, secretbox.SQLMeta{R: stor.R, W: stor.W}, func() (bool, error) { return true, nil })
		if err != nil {
			t.Fatal(err)
		}
		return auth.NewStore(stor, box, auth.NewHasher(), auth.Options{}), func() { _ = stor.Close() }
	}
	as, shut := open()
	_, en, err := as.ResetBegin(context.Background(), secret)
	if err != nil {
		t.Fatal(err)
	}
	shut()
	var o, e syncBuf
	if c := adminRekey([]string{"--data", cfg.Data, "--yes"}, strings.NewReader(""), false, os.Geteuid(), &o, &e); c != 0 {
		t.Fatal(o.String(), e.String())
	}
	as, shut = open()
	defer shut()
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(en.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.ResetComplete(context.Background(), auth.ResetComplete{Code: secret, EnrollmentID: en.EnrollmentID,
		Password: "another long battery staple", TOTP: auth.TOTPCode(seed, auth.TOTPCounter(time.Now()))}); err != nil {
		t.Fatal(err)
	}
}

// With the server stopped during an update trial, a rollback would put back the database from
// before the reset, the old login with it (as for `admin rekey-master`).
func TestResetLoginRefusedDuringAnUpdateTrial(t *testing.T) {
	cfg, name := stoppedServer(t)
	hash := query[string](t, cfg.Data, `SELECT password_hash FROM users`)
	for _, phase := range []string{update.PhaseTrial, update.PhaseRollingBack} {
		if err := update.Write(cfg.Data, &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: phase, StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data)
		if code != 1 || strings.Contains(out, auth.ResetCodePrefix) || !strings.Contains(errOut, "0.2.0") || !strings.Contains(errOut, "roll") {
			t.Error(phase, code, out, errOut)
		}
		if query[string](t, cfg.Data, `SELECT password_hash FROM users`) != hash {
			t.Error(phase, "changed the password")
		}
	}
}

// atPrompt answers the name question, after doing something while the command waits for it.
type atPrompt struct {
	do     func()
	answer *strings.Reader
}

func (p *atPrompt) Read(b []byte) (int, error) {
	if p.do != nil {
		p.do()
		p.do = nil
	}
	return p.answer.Read(b)
}

// The command must not hold the data lock while a person reads: a server that restarts then
// would fail until systemd gives up.
func TestResetLoginHoldsNoLockAtThePrompt(t *testing.T) {
	cfg, name := stoppedServer(t)
	env := resetEnv(name)
	env.in = &atPrompt{answer: strings.NewReader(name + "\n"), do: func() {
		stor, err := store.Open(context.Background(), cfg.Data)
		if err != nil {
			t.Error("the data directory is locked at the prompt:", err)
			return
		}
		_ = stor.Close()
	}}
	if code, out, errOut := resetLogin(env, name, "--data", cfg.Data); code != 0 || !strings.Contains(out, "Done.") {
		t.Fatal(code, out, errOut)
	}
}

func TestResetLoginWhenTheServerStartsDuringThePrompt(t *testing.T) {
	cfg, name := stoppedServer(t)
	cfg.ControlSocket = "" // DATA/run/cp.sock, where the command looks
	var stop func() error
	var sessions int
	env := resetEnv(name)
	env.in = &atPrompt{answer: strings.NewReader(name + "\n"), do: func() {
		addrs, s := startServer(t, cfg)
		stop = s
		_ = addrs.db.R.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	}}
	code, out, errOut := resetLogin(env, name, "--data", cfg.Data)
	if stop != nil {
		defer func() { _ = stop() }()
	}
	if code != 0 || !strings.Contains(out, "Done.") || strings.Contains(out, "is stopped") {
		t.Fatal(code, out, errOut)
	}
}

// An update that begins while the command waits for the name refuses it too.
func TestResetLoginChecksTheUpdateAgainAfterThePrompt(t *testing.T) {
	cfg, name := stoppedServer(t)
	env := resetEnv(name)
	env.in = &atPrompt{answer: strings.NewReader(name + "\n"), do: func() {
		if err := update.Write(cfg.Data, &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: update.PhaseTrial, StartedAt: time.Now().UTC()}); err != nil {
			t.Error(err)
		}
	}}
	if code, out, errOut := resetLogin(env, name, "--data", cfg.Data); code != 1 || strings.Contains(out, auth.ResetCodePrefix) || !strings.Contains(errOut, "trial") {
		t.Fatal(code, out, errOut)
	}
}

// The lock is held and the table is not there: a server that is starting, or an old one.
func TestResetLoginWhileTheServerStarts(t *testing.T) {
	cfg, name := stoppedServer(t)
	stor, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stor.Close() }()
	if _, err := stor.W.Exec(`DROP TABLE login_resets`); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := resetLogin(resetEnv(name), name, "--data", cfg.Data); code != 1 || !strings.Contains(errOut, "is starting, or older than this program") {
		t.Fatal(code, errOut)
	}
}

// A request left while no server ran is applied at the start.
func TestServerAppliesAResetLeftWhileItWasStopped(t *testing.T) {
	cfg, name := stoppedServer(t)
	_, hash, err := auth.NewResetCode()
	if err != nil {
		t.Fatal(err)
	}
	f, err := auth.WriteLoginRequest(cfg.Data, auth.LoginResetArgs{Username: name, CodeHash: hash, RequestedAt: time.Now().UnixNano()})
	if err != nil {
		t.Fatal(err)
	}
	_, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	waitFor(t, "the request left at the start", func() bool { return !f.Waiting() })
}

// The 10-minute look applies what waits, and the wired applier does nothing while writes are
// closed (an update trial).
func TestResetRequestTriggersAndClosedWrites(t *testing.T) {
	data := newData(t)
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	reg := actions.New(newAuditLog(t, st), quietLog())
	as := auth.NewStore(st, nil, nil, auth.Options{})
	auth.RegisterLoginReset(reg, as, auth.LoginResetHooks{})
	closed := true
	ap := newLoginApplier(data, as, reg.SystemInvoker(), func() bool { return closed }, quietLog())
	_, hash, err := auth.NewResetCode()
	if err != nil {
		t.Fatal(err)
	}
	// Nobody has this name: the request is refused and removed, which shows that it was looked at.
	f, err := auth.WriteLoginRequest(data, auth.LoginResetArgs{Username: "nobody", CodeHash: hash, RequestedAt: time.Now().UnixNano()})
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	look := withLoginResets(func(context.Context, []metrics.Average) { next++ }, ap)
	look(context.Background(), nil)
	if !f.Waiting() || next != 1 {
		t.Fatal("applied while writes are closed, or the next in line was not called", next)
	}
	closed = false
	look(context.Background(), nil)
	if f.Waiting() {
		t.Error("the 10-minute look did not apply the request")
	}
	// And the server is wired so: the look, the trial's write gate and the start.
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"withLoginResets(", "newLoginApplier(cfg.Data, authStore, inv, gate.Closed, log)", "resets.Apply(ctx)"} {
		if !strings.Contains(string(src), want) {
			t.Error("server.go lacks", want)
		}
	}
}

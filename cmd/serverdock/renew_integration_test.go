//go:build integration

package main

// Certificate renewal with real processes (plan 0046 E1 to E4, which finish plan 0033's integration
// tests): the rig of the M10b tests, with a stable time of 15 s through a test hook.

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// renewStableForTest is the hub's stable time in these tests.
const renewStableForTest = 10 * time.Second

// relayFrom is where the relay's connections to the hub start: the hub compares IP addresses only, so
// this is a second machine as far as it can tell. TLS passes through unchanged.
const relayFrom = "127.0.0.2"

type relay struct {
	ln     net.Listener
	frozen atomic.Bool
	done   chan struct{}
	wg     sync.WaitGroup
	mu     sync.Mutex
	conns  []net.Conn
}

func startRelay(t *testing.T, target string) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &relay{ln: ln, done: make(chan struct{})}
	t.Cleanup(p.close)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(relayFrom)}, Timeout: 5 * time.Second}
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := d.Dial("tcp", target)
			if err != nil {
				select {
				case <-p.done:
				default:
					t.Logf("relay: dialling the hub from %s: %v", relayFrom, err)
				}
				in.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			p.wg.Add(2)
			go p.copy(out, in)
			go p.copy(in, out)
		}
	}()
	return p
}

// copy moves bytes one way. Once frozen it forwards nothing and closes nothing, whatever either side
// does: the other end sees a connection that stopped answering.
func (p *relay) copy(dst, src net.Conn) {
	defer p.wg.Done()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if p.frozen.Load() {
			<-p.done
			return
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil && err == nil {
				err = werr
			}
		}
		if err != nil {
			dst.Close()
			src.Close()
			return
		}
	}
}

func (p *relay) url() string { return "wss://" + p.ln.Addr().String() + agent.ConnectPath }

func (p *relay) freeze() { p.frozen.Store(true) }

func (p *relay) close() {
	select {
	case <-p.done:
		return
	default:
	}
	close(p.done)
	p.ln.Close()
	p.mu.Lock()
	for _, c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

// ---- helpers ----

func newRenewRig(t *testing.T, armed bool) *remoteRig {
	t.Helper()
	return newRemoteRig(t, rigOpts{armed: armed, renewStable: renewStableForTest})
}

// copyData copies an agent's data directory, modes kept, and runs a second agent on it under name,
// through the relay.
func (r *remoteRig) copyData(from, to string) {
	r.t.Helper()
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(dst, fi.Mode().Perm())
		case !d.Type().IsRegular():
			return nil // a socket
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fi.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		r.t.Fatalf("copying %s: %v", from, err)
	}
}

// renewNow is servers.renew, which must install a certificate.
func (r *remoteRig) renewNow(name string) {
	r.t.Helper()
	code, d := r.admin.action("servers.renew", map[string]any{"name": name})
	if installed, _ := d["installed"].(bool); code != 200 || !installed {
		r.t.Fatalf("servers.renew %s: HTTP %d: %v (installed %v)", name, code, d["error_message"], d["installed"])
	}
}

// refusedRenew wants a 409 from servers.renew whose message holds want.
func (r *remoteRig) refusedRenew(name, want string) {
	r.t.Helper()
	code, d := r.admin.action("servers.renew", map[string]any{"name": name})
	msg, _ := d["error_message"].(string)
	if code != 409 || !strings.Contains(msg, want) {
		r.t.Fatalf("servers.renew %s: HTTP %d %q, want 409 with %q", name, code, msg, want)
	}
}

// waitStable waits until the server is synced and its session is old enough to renew.
func (r *remoteRig) waitStable(name string) {
	r.t.Helper()
	r.waitSynced(name, 60*time.Second)
	time.Sleep(renewStableForTest)
}

type certRow struct{ Serial, Next, RenewedAt string }

func (r *remoteRig) certRow(name string) certRow {
	r.t.Helper()
	var serial, next, renewed sql.NullString
	if !r.scan(`SELECT cert_serial, next_serial, renewed_at FROM servers WHERE name = ?`, []any{name}, &serial, &next, &renewed) {
		r.t.Fatalf("no row for server %s", name)
	}
	return certRow{serial.String, next.String, renewed.String}
}

func identityPath(a *rigAgent, file string) string { return filepath.Join(a.data, "identity", file) }

// diskSerial is the serial of the certificate in one of the agent's identity files.
func (r *remoteRig) diskSerial(a *rigAgent, file string) string {
	r.t.Helper()
	b, err := os.ReadFile(identityPath(a, file))
	if err != nil {
		r.t.Fatal(err)
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		r.t.Fatalf("%s is not PEM", file)
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		r.t.Fatalf("%s: %v", file, err)
	}
	return pki.SerialOf(c)
}

// noNextFiles wants no renewal pair on the agent's disk.
func (r *remoteRig) noNextFiles(a *rigAgent) {
	r.t.Helper()
	for _, f := range []string{"agent.key.next", "agent.crt.next"} {
		if _, err := os.Lstat(identityPath(a, f)); !os.IsNotExist(err) {
			r.t.Errorf("%s of %s is still there (%v)", f, a.name, err)
		}
	}
}

func (r *remoteRig) waitLog(a *rigAgent, want string) {
	r.t.Helper()
	if err := a.proc.WaitLog(want, 60*time.Second); err != nil {
		r.t.Fatalf("the log of %s does not say %q:\n%s", a.name, want, r.redact(a.proc.Logs()))
	}
}

func (r *remoteRig) alertCount(key string) int {
	r.t.Helper()
	n := -1
	if !r.scan(`SELECT count(*) FROM alerts WHERE key = ?`, []any{key}, &n) {
		r.t.Fatal("the alerts could not be read")
	}
	return n
}

// renewal is servers.get's renewal state and reason, and whether the server is connected.
func (r *remoteRig) renewal(name string) (state, reason string, connected bool) {
	r.t.Helper()
	d := r.serverGet(name)
	rn, _ := d["renewal"].(map[string]any)
	state, _ = rn["state"].(string)
	reason, _ = rn["reason"].(string)
	connected, _ = d["connected"].(bool)
	return state, reason, connected
}

func (r *remoteRig) execDB(db *sql.DB, q string, args ...any) {
	r.t.Helper()
	res, err := db.Exec(q, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		r.t.Fatalf("%s changed %d rows", q, n)
	}
}

// eventually polls cond.
func eventually(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !cond(); time.Sleep(250 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, limit)
		}
	}
}

// ---- E1 ----

// TestIntegrationAgentRenews: Renew now and the daily run replace a certificate on a real agent, and the
// replaced one is refused.
func TestIntegrationAgentRenews(t *testing.T) {
	r := newRenewRig(t, false)
	a := r.addAgent("web-1", false)
	r.waitSynced("web-1", 60*time.Second)
	saved := filepath.Join(r.dir, "saved-web-1")
	r.copyData(a.data, saved)
	before := r.certRow("web-1")

	r.refusedRenew("web-1", "wait until it has been connected")
	time.Sleep(renewStableForTest)
	r.renewNow("web-1")

	r.waitLog(a, "the renewed certificate is in use")
	r.waitSynced("web-1", 60*time.Second)
	after := r.certRow("web-1")
	if after.Serial == before.Serial || after.Next != "" || after.RenewedAt == "" {
		t.Errorf("the row after the renewal: serial changed %v, next %q, renewed_at %q", after.Serial != before.Serial, after.Next, after.RenewedAt)
	}
	if got := r.diskSerial(a, "agent.crt"); got != after.Serial {
		t.Errorf("agent.crt has serial %s, the row %s", got, after.Serial)
	}
	r.noNextFiles(a)

	// The replaced certificate, from another address: refused, and within 15 minutes not yet a signal.
	rl := startRelay(t, r.agentListen)
	old := &rigAgent{name: "web-1-copy", data: saved, url: rl.url()}
	r.agents = append(r.agents, old)
	r.startAgent(old)
	r.waitLog(old, "refused this server's certificate")
	const alert = "server_old_cert_in_use:web-1"
	if n := r.alertCount(alert); n != 0 {
		t.Fatalf("an alert for a certificate replaced just now (%d)", n)
	}
	// An agent waits 10 minutes after a refusal, so each try is a new process.
	r.killAgent(old)
	r.withHubDB(func(db *sql.DB) {
		r.execDB(db, `UPDATE servers SET replaced_at = ? WHERE name = 'web-1'`, time.Now().Add(-20*time.Minute).UTC().Format(time.RFC3339))
	})
	r.startAgent(old)
	r.waitLog(old, "refused this server's certificate")
	eventually(t, 30*time.Second, "the alert", func() bool { return r.alertCount(alert) == 1 })
	var detail string
	if !r.scan(`SELECT detail FROM alerts WHERE key = ?`, []any{alert}, &detail) || !strings.Contains(detail, "from "+relayFrom+" ") {
		t.Errorf("the hub did not see the copy at %s: %q", relayFrom, detail)
	}
	r.killAgent(old)
	r.waitSynced("web-1", 90*time.Second)
	if state, reason, _ := r.renewal("web-1"); state != "paused" {
		t.Errorf("renewal is %q (%s), want paused", state, reason)
	}
	r.refusedRenew("web-1", "replaced certificate of web-1")

	// The daily run renews a certificate that is due.
	b := r.addAgent("web-2", false)
	r.waitSynced("web-2", 60*time.Second)
	due := r.certRow("web-2").Serial
	r.withHubDB(func(db *sql.DB) {
		r.execDB(db, `UPDATE servers SET cert_not_after = ? WHERE name = 'web-2'`, time.Now().Add(100*24*time.Hour).UTC().Format(time.RFC3339))
	})
	r.waitStable("web-2")
	r.admin.must("housekeeping.run_now", map[string]any{}) // other parts of the run may fail without internet
	eventually(t, 3*time.Minute, "the daily run's renewal", func() bool {
		row := r.certRow("web-2")
		return row.Serial != due && row.Next == ""
	})
	r.waitSynced("web-2", 60*time.Second)
	if got, want := r.diskSerial(b, "agent.crt"), r.certRow("web-2").Serial; got != want {
		t.Errorf("web-2's agent.crt has serial %s, the row %s", got, want)
	}
	r.noNextFiles(b)
}

// ---- E2 ----

// pauseRenewal starts Renew now and returns once the hub stands between the install and the use of
// the new certificate. The returned function releases the hub and waits for the call to end; its
// answer is not looked at, because the test takes the agent away meanwhile.
func (r *remoteRig) pauseRenewal(a *rigAgent) (release func()) {
	r.t.Helper()
	const point = "renew:installed"
	r.arm(point)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.admin.action("servers.renew", map[string]any{"name": a.name})
	}()
	r.waitPaused(point, 60*time.Second)
	for _, f := range []string{"agent.key.next", "agent.crt.next"} {
		if _, err := os.Stat(identityPath(a, f)); err != nil {
			r.t.Fatalf("at the pause: %v", err)
		}
	}
	return func() {
		r.t.Helper()
		r.release(point)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			r.t.Fatal("servers.renew did not return after the release")
		}
	}
}

// TestIntegrationRenewKillNine: an agent killed in the middle of a renewal ends with the new
// certificate in place.
func TestIntegrationRenewKillNine(t *testing.T) {
	r := newRenewRig(t, true)
	a := r.addAgent("web-1", false)

	// After the new certificate is on disk, before it is used.
	r.waitStable("web-1")
	before := r.certRow("web-1").Serial
	release := r.pauseRenewal(a)
	next := r.diskSerial(a, "agent.crt.next")
	r.killAgent(a)
	release()
	r.startAgent(a)
	r.waitLog(a, "the renewed certificate is in use")
	r.waitSynced("web-1", 60*time.Second)
	if row := r.certRow("web-1"); row.Serial != next || row.Serial == before || row.Next != "" {
		t.Errorf("the row was not promoted: serial %s (before %s, next %s), next %q", row.Serial, before, next, row.Next)
	}
	if got := r.diskSerial(a, "agent.crt"); got != next {
		t.Errorf("agent.crt has serial %s, want %s", got, next)
	}
	r.noNextFiles(a)

	// Between the two renames: the key has moved, the certificate has not. Made by hand.
	r.waitStable("web-1")
	old, err := os.ReadFile(identityPath(a, "agent.crt"))
	if err != nil {
		t.Fatal(err)
	}
	r.renewNow("web-1")
	eventually(t, 60*time.Second, "the second renewal in use", func() bool {
		return strings.Count(a.proc.Logs(), "the renewed certificate is in use") == 2
	})
	r.waitSynced("web-1", 60*time.Second)
	want := r.certRow("web-1").Serial
	r.killAgent(a)
	r.waitDisconnected("web-1")
	if err := os.Rename(identityPath(a, "agent.crt"), identityPath(a, "agent.crt.next")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identityPath(a, "agent.crt"), old, 0o644); err != nil {
		t.Fatal(err)
	}
	r.startAgent(a)
	r.waitSynced("web-1", 60*time.Second)
	if got := r.diskSerial(a, "agent.crt"); got != want {
		t.Errorf("agent.crt has serial %s, want %s", got, want)
	}
	r.noNextFiles(a)
}

// ---- E3 ----

// hubDBCopy stops the hub, takes a copy of its database as one file (a stopped hub may leave part of it
// in the write-ahead log) and starts it again.
func (r *remoteRig) hubDBCopy() []byte {
	r.t.Helper()
	r.stopHub()
	st, err := store.Open(context.Background(), r.hubData)
	if err != nil {
		r.t.Fatal(err)
	}
	out := filepath.Join(r.t.TempDir(), "serverdock.db")
	err = st.Snapshot(context.Background(), out)
	st.Close()
	if err != nil {
		r.t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		r.t.Fatal(err)
	}
	r.startHub()
	return b
}

// restoreHubDB puts a copy back under a stopped hub.
func (r *remoteRig) restoreHubDB(b []byte) {
	r.t.Helper()
	db := filepath.Join(r.hubData, "serverdock.db")
	for _, f := range []string{db + "-wal", db + "-shm"} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			r.t.Fatal(err)
		}
	}
	if err := os.WriteFile(db, b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// identityFiles is the names and contents of the agent's identity directory.
func (r *remoteRig) identityFiles(a *rigAgent) map[string]string {
	r.t.Helper()
	ents, err := os.ReadDir(identityPath(a, ""))
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range ents {
		b, err := os.ReadFile(identityPath(a, e.Name()))
		if err != nil {
			r.t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		out[e.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

// TestIntegrationRenewHubRestored: the hub's database goes back to before a renewal. An agent that had
// not switched goes on with its old certificate; one that had must be enrolled again.
func TestIntegrationRenewHubRestored(t *testing.T) {
	r := newRenewRig(t, true)
	a := r.addAgent("web-1", false)
	r.waitSynced("web-1", 60*time.Second)

	// Not switched yet. This covers 0033's "the next pair is deleted only after the current
	// certificate was accepted".
	copyA := r.hubDBCopy()
	r.waitStable("web-1")
	old := r.certRow("web-1").Serial
	release := r.pauseRenewal(a)
	r.killAgent(a)
	release()
	r.stopHub()
	r.restoreHubDB(copyA)
	r.startHub()
	r.startAgent(a)
	r.waitLog(a, "the hub did not know the renewed certificate")
	r.waitSynced("web-1", 60*time.Second)
	if got := r.diskSerial(a, "agent.crt"); got != old {
		t.Errorf("agent.crt has serial %s, want the old %s", got, old)
	}
	r.noNextFiles(a)

	// Switched: the restored hub knows only the certificate from before.
	copyB := r.hubDBCopy()
	r.waitStable("web-1")
	r.renewNow("web-1")
	eventually(t, 60*time.Second, "the renewal in use", func() bool { return r.diskSerial(a, "agent.crt") != old })
	r.waitSynced("web-1", 60*time.Second)
	r.noNextFiles(a)
	files := r.identityFiles(a)
	r.stopHub()
	r.restoreHubDB(copyB)
	r.startHub()
	// A new process: the old one's log already holds a refusal, from the first half.
	r.killAgent(a)
	r.startAgent(a)
	r.waitLog(a, "agent enroll --force")
	if code, d := r.admin.action("servers.get", map[string]any{"name": "web-1"}); code != 200 || d["connected"] != false {
		t.Errorf("servers.get: HTTP %d, connected %v, want refused", code, d["connected"])
	}
	if got := r.identityFiles(a); !maps.Equal(got, files) {
		t.Errorf("the refused agent changed its identity files: %v, were %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(files)))
	}

	// A new token with that command brings it back.
	r.killAgent(a)
	r.admin.reauth()
	tok, _ := r.admin.must("servers.add", map[string]any{"name": "web-1", "reenroll": true})["token"].(string)
	if tok == "" {
		t.Fatal("no token")
	}
	r.addSecret("re-enrollment token", tok)
	tokFile := filepath.Join(r.dir, "token-again")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	res := testbin.Run(t, testbin.Options{Args: []string{"agent", "enroll", "--force", "--data", a.data, "--server", r.agentURL(), "--ca-fingerprint", r.fp, "--enroll-token-file", tokFile}})
	if err := os.Remove(tokFile); err != nil {
		t.Fatal(err)
	}
	if res.Code != 0 {
		t.Fatalf("agent enroll --force exited %d:\n%s%s", res.Code, r.redact(res.Stdout), r.redact(res.Stderr))
	}
	r.startAgent(a)
	r.waitSynced("web-1", 60*time.Second)
}

// ---- E4 ----

// TestIntegrationTwoAgentsOneIdentity: a copy of the key that is live beside the real agent is named and
// pauses renewal; one agent that only changes its address is not.
func TestIntegrationTwoAgentsOneIdentity(t *testing.T) {
	const takeover, oldCert = "server_session_takeover:web-1", "server_old_cert_in_use:web-1"

	t.Run("a copy of the key", func(t *testing.T) {
		r := newRenewRig(t, false)
		a := r.addAgent("web-1", false)
		r.waitSynced("web-1", 60*time.Second)
		saved := filepath.Join(r.dir, "saved-web-1")
		r.copyData(a.data, saved)
		rl := startRelay(t, r.agentListen)
		c := &rigAgent{name: "web-1-copy", data: saved, url: rl.url()}
		r.agents = append(r.agents, c)
		r.startAgent(c)

		eventually(t, 60*time.Second, "the takeover alert", func() bool { return r.alertCount(takeover) == 1 })
		if state, reason, _ := r.renewal("web-1"); state != "paused" {
			t.Errorf("renewal is %q (%s), want paused", state, reason)
		}
		r.killAgent(c)
		// The real agent may be waiting out its back-off after the copy took its place.
		r.waitSynced("web-1", 3*time.Minute)
		r.refusedRenew("web-1", "a second connection for web-1")
		if n := r.alertCount(takeover); n != 1 {
			t.Errorf("%d takeover alerts, want 1", n)
		}
	})

	t.Run("one agent that changes its address", func(t *testing.T) {
		r := newRenewRig(t, false)
		rl := startRelay(t, r.agentListen)
		r.via = rl.url()
		a := r.addAgent("web-1", false)
		r.waitSynced("web-1", 60*time.Second)
		if at, _ := r.serverGet("web-1")["address_changed_at"].(string); at != "" {
			t.Fatalf("address_changed_at is already set: %s", at)
		}

		rl.freeze() // the hub's side stays open and nothing answers on it
		r.killAgent(a)
		a.url = ""
		start := time.Now()
		r.startAgent(a)
		if err := r.hub.WaitLog("the old one did not answer", 30*time.Second); err != nil {
			t.Fatalf("the hub did not find the old connection dead:\n%s", r.redact(r.hub.Logs()))
		}
		r.waitSynced("web-1", max(time.Until(start.Add(30*time.Second)), time.Second))
		d := r.serverGet("web-1")
		if at, _ := d["address_changed_at"].(string); at == "" {
			t.Error("address_changed_at is not set")
		}
		if n := r.alertCount(takeover) + r.alertCount(oldCert); n != 0 {
			t.Errorf("%d alerts for a changed address, want none", n)
		}
		if state, reason, _ := r.renewal("web-1"); state != "none" {
			t.Errorf("renewal is %q (%s), want none", state, reason)
		}
	})
}

package hub

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// renewAgent is a real agent (the dial loop of internal/agent) with the renewal wiring that
// internal/agentcmd gives it, against a real hub and registry.
type renewAgent struct {
	e      *enrollEnv
	name   string
	data   string
	dir    string
	r      *agent.Renewer
	stop   func()
	sleeps atomic.Int32
	waits  chan time.Duration
}

func newRenewAgent(t *testing.T, e *enrollEnv, name string) *renewAgent {
	t.Helper()
	a := &renewAgent{e: e, name: name, data: t.TempDir(), waits: make(chan time.Duration, 64)}
	if _, err := e.enroll(t, e.add(t, name, false), a.data, false); err != nil {
		t.Fatal(err)
	}
	a.dir = filepath.Join(a.data, agent.IdentityDir)
	a.r = &agent.Renewer{Data: a.data, Euid: os.Geteuid(), CAFingerprint: e.fp}
	return a
}

// exchange does what renewIfDue does over the wire, without the wire: the agent makes the key and
// the request, the registry issues, the agent installs.
func (a *renewAgent) exchange(t *testing.T) servers.Server {
	t.Helper()
	// Certificates carry whole seconds; a renewal is always months later than the certificate it
	// replaces, and the agent insists on a later expiry.
	time.Sleep(1100 * time.Millisecond)
	csr, err := a.r.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode([]byte(csr))
	cur, err := a.e.reg.Get(context.Background(), a.name)
	if err != nil {
		t.Fatal(err)
	}
	is, err := a.e.reg.IssueNext(context.Background(), a.name, blk.Bytes, cur.CertSerial, "system", "system")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.r.Install(string(pemCert(is.Cert.DER)), string(a.e.pki.CAPEM())); err != nil {
		t.Fatal(err)
	}
	a.e.reg.FinishRenew(context.Background(), a.name, "system", "system", is.Intent, nil)
	row, _ := a.e.reg.Get(context.Background(), a.name)
	return row
}

func pemCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func (a *renewAgent) start(t *testing.T) {
	t.Helper()
	cert, name, err := agent.LoadIdentity(a.data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a.stop = startAgent(t, a.e.url, name, newFakeLogs(), func(c *agent.ClientConfig) {
		c.CAFingerprint, c.Cert = a.e.fp, cert
		c.CertRefusedWait = 10 * time.Minute
		c.Sleep = func(ctx context.Context, d time.Duration) error {
			a.sleeps.Add(1)
			select {
			case a.waits <- d:
			default:
			}
			t := time.NewTimer(min(d, 50*time.Millisecond))
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
		c.Reload = func() (*tls.Certificate, string, error) { return agent.LoadIdentity(a.data, os.Geteuid(), time.Now()) }
		c.ReloadNext = func() *tls.Certificate { return agent.LoadNext(a.data, os.Geteuid(), time.Now(), name) }
		c.PromoteNext = func() error { return agent.PromoteNext(a.data, os.Geteuid()) }
		c.DropNext = func() { agent.DropNext(a.data, os.Geteuid()) }
	})
}

func (a *renewAgent) has(name string) bool {
	_, err := os.Lstat(filepath.Join(a.dir, name))
	return err == nil
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 600; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

// The agent dials with the renewal pair first; the hub promotes it before hello; the agent moves
// its files into place on hello; afterwards the replaced serial is refused.
func TestNextPreferredThenPromotedOnHello(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	old, _ := e.reg.Get(context.Background(), "web1")
	row := a.exchange(t)
	if row.NextSerial == "" || row.NextSerial == old.CertSerial {
		t.Fatalf("no next issued: %+v", row)
	}
	a.start(t)
	s := waitSession(t, e.hub, "web1", 0)
	if s.Serial() != row.NextSerial {
		t.Fatalf("the agent dialled with %s, want the next certificate %s", s.Serial(), row.NextSerial)
	}
	eventually(t, "the files to move into place", func() bool { return !a.has("agent.key.next") && !a.has("agent.crt.next") })
	now, _ := e.reg.Get(context.Background(), "web1")
	if now.CertSerial != row.NextSerial || now.ReplacedSerial != old.CertSerial || now.RenewedAt == "" || now.NextSerial != "" {
		t.Fatalf("registry after promotion: %+v", now)
	}
	if _, _, err := agent.LoadIdentity(a.data, os.Geteuid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	// The replaced certificate is refused now.
	if _, ok, _ := e.reg.Authenticate(context.Background(), "web1", old.CertSerial, old.CertSHA256); ok {
		t.Fatal("the replaced certificate still authenticates")
	}
}

// A hub that does not know the renewal (restored from an older backup) answers 401: the agent dials
// at once with its current certificate, the back-off starts over, and the pair is deleted only
// after the current one was accepted.
func TestRefusedNextFallsBackImmediately(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	a.exchange(t)
	if _, err := e.reg.ExpireNext(context.Background()); err != nil { // not yet expired: nothing
		t.Fatal(err)
	}
	// The hub forgets the renewal (an older backup): clear the next columns.
	st := e.reg.DB
	if _, err := st.W.Exec(`UPDATE servers SET next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL`); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	s := waitSession(t, e.hub, "web1", 0)
	old, _ := e.reg.Get(context.Background(), "web1")
	if s.Serial() != old.CertSerial {
		t.Fatalf("the session is on %s, want the current %s", s.Serial(), old.CertSerial)
	}
	if n := a.sleeps.Load(); n != 0 {
		t.Fatalf("the agent slept %d times between the refused renewal and the current certificate", n)
	}
	eventually(t, "the renewal pair to be deleted", func() bool { return !a.has("agent.key.next") && !a.has("agent.crt.next") })
}

// A busy or failing hub (503) is not a refusal: the pair is kept and used again.
func TestNextKeptOn503AndNetworkError(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	row := a.exchange(t)
	e.flaky.fail.Store(true)
	a.start(t)
	time.Sleep(400 * time.Millisecond)
	if !a.has("agent.key.next") || !a.has("agent.crt.next") {
		t.Fatal("the renewal pair was deleted although the hub only answered 503")
	}
	e.flaky.fail.Store(false)
	s := waitSession(t, e.hub, "web1", 0)
	if s.Serial() != row.NextSerial {
		t.Fatalf("after the hub came back the agent used %s, want %s", s.Serial(), row.NextSerial)
	}
	eventually(t, "the promotion", func() bool { return !a.has("agent.key.next") })
}

// Both refused: both kept, the agent waits the M10a back-off, and nothing is deleted.
func TestBothRefusedAlternates(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	a.exchange(t)
	a.start(t)
	waitSession(t, e.hub, "web1", 0)
	eventually(t, "promotion", func() bool { return !a.has("agent.key.next") })
	a.stop()
	// A second renewal, then the server is revoked: both certificates are refused.
	a.exchange(t)
	if _, err := e.reg.Revoke(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	select {
	case d := <-a.waits:
		if d != 10*time.Minute {
			t.Fatalf("waited %v, want the M10a refused-certificate wait of 10 minutes", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the agent never settled into the refused state")
	}
	if !a.has("agent.key.next") || !a.has("agent.crt.next") || !a.has("agent.key") {
		t.Fatal("a refused renewal pair or the current identity was deleted")
	}
}

// PromoteNext keeps failing (a file that cannot be replaced) and the old agent.crt expires: the
// dial loop goes on with the renewal pair, which is the hub's current certificate, instead of
// ending the client.
func TestExpiredCurrentFilesDoNotEndTheClientWhileANextPairIsValid(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	row := a.exchange(t)
	cert, name, err := agent.LoadIdentity(a.data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var promoteTried atomic.Int32
	a.stop = startAgent(t, e.url, name, newFakeLogs(), func(c *agent.ClientConfig) {
		c.CAFingerprint, c.Cert = e.fp, cert
		c.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(min(d, 50*time.Millisecond))
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
		// The files on disk have expired, as far as the dial loop can tell.
		c.Reload = func() (*tls.Certificate, string, error) {
			return nil, "", fmt.Errorf("%w on 2020-01-01: re-enroll", agent.ErrCertExpired)
		}
		c.ReloadNext = func() *tls.Certificate { return agent.LoadNext(a.data, os.Geteuid(), time.Now(), name) }
		c.PromoteNext = func() error { promoteTried.Add(1); return errors.New("operation not permitted") }
		c.DropNext = func() { agent.DropNext(a.data, os.Geteuid()) }
	})
	s := waitSession(t, e.hub, "web1", 0)
	if s.Serial() != row.NextSerial {
		t.Fatalf("the agent dialled with %s, want the renewal pair %s", s.Serial(), row.NextSerial)
	}
	eventually(t, "the move to be tried", func() bool { return promoteTried.Load() > 0 })
	if !a.has("agent.crt.next") {
		t.Fatal("the pair in use was deleted")
	}
}

// A session does not outlive its certificate: the check before every op reads the expiry too
// (ADR 0032 decision 6 allows no grace).
func TestOpenSessionEndsWithItsCertificate(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	a.start(t)
	s := waitSession(t, e.hub, "web1", 0)
	if err := readLine(t, s); err != nil {
		t.Fatalf("an op while the certificate is valid: %v", err)
	}
	e.clock.Store(int64(400 * 24 * time.Hour))
	if err := readLine(t, s); !errors.Is(err, ErrRevoked) {
		t.Fatalf("an op after the certificate expired: %v", err)
	}
	select {
	case <-s.ys.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("the session with the expired certificate was not closed")
	}
}

// A hub whose clock was ahead while a server renewed, and was corrected afterwards, still accepts
// the certificate it issued then: the old one is replaced, so a refusal would lock the server out.
func TestHubClockAheadDuringRenewalDoesNotLockOut(t *testing.T) {
	e := newEnrollEnv(t)
	a := newRenewAgent(t, e, "web1")
	e.clock.Store(int64(6 * time.Hour))
	row := a.exchange(t)
	a.start(t)
	s := waitSession(t, e.hub, "web1", 0)
	if s.Serial() != row.NextSerial {
		t.Fatalf("the agent dialled with %s, want the next certificate %s", s.Serial(), row.NextSerial)
	}
	eventually(t, "the files to move into place", func() bool { return !a.has("agent.key.next") && !a.has("agent.crt.next") })
	e.clock.Store(0)
	e.hub.Disconnect("web1")
	s2 := waitSession(t, e.hub, "web1", s.Seq)
	if s2.Serial() != row.NextSerial {
		t.Fatalf("after the clock was corrected the agent is on %s, want %s", s2.Serial(), row.NextSerial)
	}
}

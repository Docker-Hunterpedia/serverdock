package servers

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type fixture struct {
	reg *Registry
	st  *store.Store
	clk *clock
	ca  *pki.Manager
	dir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenIn(t, dir)
	clk := &clock{t: time.Now().UTC().Truncate(time.Second)}
	ca, err := pki.Open(pki.Options{Dir: filepath.Join(dir, "pki"), SANs: []string{"hub.example"}, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	al, err := audit.New(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{reg: &Registry{DB: st, Now: clk.Now, Audit: al, Signer: ca}, st: st, clk: clk, ca: ca, dir: dir}
}

func csr(t *testing.T) []byte {
	t.Helper()
	_, _, der, err := pki.NewAgentKey("x")
	if err != nil {
		t.Fatal(err)
	}
	return der
}

var ctx = context.Background()

func TestTokenFormat(t *testing.T) {
	tok, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidTokenFormat(tok) || len(tok) != 47 {
		t.Fatalf("generated token %d chars, valid=%v", len(tok), ValidTokenFormat(tok))
	}
	for _, bad := range []string{"", "sde_", tok[:46], tok + "a", "sdx_" + tok[4:], strings.Replace(tok, tok[10:11], "+", 1)} {
		if ValidTokenFormat(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestEnrollTokenSingleUse(t *testing.T) {
	f := newFixture(t)
	a, err := f.reg.Add(ctx, "web-1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	e, err := f.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.5")
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "web-1" {
		t.Fatalf("name %q", e.Name)
	}
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.5"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("second use: %v", err)
	}
	name, ok, err := f.reg.Authenticate(ctx, "WEB-1", e.Cert.Serial, e.Cert.SHA256)
	if err != nil || !ok || name != "web-1" {
		t.Fatalf("authenticate: %q %v %v", name, ok, err)
	}
	if _, ok, _ := f.reg.Authenticate(ctx, "web-1", e.Cert.Serial, "sha256:00"); ok {
		t.Fatal("a wrong fingerprint authenticated")
	}
}

func TestEnrollTokenExpires(t *testing.T) {
	f := newFixture(t)
	a, err := f.reg.Add(ctx, "web-1", 10*time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}
	f.clk.Add(10 * time.Minute)
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "x"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("expired token: %v", err)
	}
	for _, ttl := range []time.Duration{time.Minute, 25 * time.Hour} {
		if _, err := f.reg.Add(ctx, "web-2", ttl, false); !errors.Is(err, ErrBadTTL) {
			t.Fatalf("ttl %v: %v", ttl, err)
		}
	}
}

func TestBadCSRDoesNotSpendTheToken(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	if _, err := f.reg.Enroll(ctx, a.Token, []byte("junk"), "x"); !errors.Is(err, pki.ErrBadCSR) {
		t.Fatalf("bad csr: %v", err)
	}
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatalf("token spent by a bad CSR: %v", err)
	}
}

func TestEnrollConcurrentOneWinner(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range n {
		der := csr(t)
		wg.Go(func() {
			if _, err := f.reg.Enroll(ctx, a.Token, der, "x"); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
}

func TestReenrollNeedsTheFlagAndReplacesSerial(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	first, _ := f.reg.Enroll(ctx, a.Token, csr(t), "x")
	if _, err := f.reg.Add(ctx, "WEB-1", 0, false); !errors.Is(err, ErrEnrolled) {
		t.Fatalf("add on an enrolled name: %v", err)
	}
	b, err := f.reg.Add(ctx, "WEB-1", 0, true)
	if err != nil || !b.Reenroll || b.Name != "web-1" {
		t.Fatalf("reenroll: %+v %v", b, err)
	}
	if _, ok, _ := f.reg.Authenticate(ctx, "web-1", first.Cert.Serial, first.Cert.SHA256); !ok {
		t.Fatal("the old certificate stopped before the new enrollment completed")
	}
	second, err := f.reg.Enroll(ctx, b.Token, csr(t), "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.reg.Authenticate(ctx, "web-1", first.Cert.Serial, first.Cert.SHA256); ok {
		t.Fatal("the old certificate still works after re-enroll")
	}
	if _, ok, _ := f.reg.Authenticate(ctx, "web-1", second.Cert.Serial, second.Cert.SHA256); !ok {
		t.Fatal("the new certificate does not work")
	}
}

func TestRevoke(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	e, _ := f.reg.Enroll(ctx, a.Token, csr(t), "x")
	pending, _ := f.reg.Add(ctx, "web-2", 0, false)
	for _, n := range []string{"Web-1", "web-2"} {
		if _, err := f.reg.Revoke(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, _ := f.reg.Authenticate(ctx, "web-1", e.Cert.Serial, e.Cert.SHA256); ok {
		t.Fatal("revoked certificate authenticated")
	}
	if _, err := f.reg.Enroll(ctx, pending.Token, csr(t), "x"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("revoked token: %v", err)
	}
	if known, _ := f.reg.Known(ctx, "WEB-1"); !known {
		t.Fatal("a revoked name is no longer known (the shared token could claim it)")
	}
	if _, err := f.reg.Revoke(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke unknown: %v", err)
	}
	// A revoked server can be added again (back to pending).
	if _, err := f.reg.Add(ctx, "web-1", 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestBadAndReservedNames(t *testing.T) {
	f := newFixture(t)
	for _, n := range []string{"", "local", "Local", "-a", "a b", "a/b", strings.Repeat("a", 65)} {
		if _, err := f.reg.Add(ctx, n, 0, false); !errors.Is(err, ErrBadName) {
			t.Fatalf("%q: %v", n, err)
		}
	}
	if _, err := f.st.W.ExecContext(ctx, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('LOCAL', 'pending', 'x', 'x')`); err == nil {
		t.Fatal("the schema accepted the reserved name")
	}
}

func TestEnrollTokenNeverStoredOrAudited(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	b, _ := f.reg.Add(ctx, "web-2", 0, false)
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a.String(), a.Token) {
		t.Fatal("String prints the token")
	}
	if _, err := f.st.W.ExecContext(ctx, `PRAGMA wal_checkpoint(FULL)`); err != nil {
		t.Fatal(err)
	}
	var rows int
	_ = f.st.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'servers.enroll'`).Scan(&rows)
	if rows != 2 {
		t.Fatalf("%d audit rows for the enrollment, want intent + outcome", rows)
	}
	err := filepath.Walk(f.dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, tok := range []string{a.Token, b.Token, strings.TrimPrefix(a.Token, TokenPrefix), strings.TrimPrefix(b.Token, TokenPrefix)} {
			if bytes.Contains(data, []byte(tok)) {
				t.Errorf("a token is in %s", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestListShowsNoTokenHash(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	l, err := f.reg.List(ctx)
	if err != nil || len(l) != 1 || l[0].State != StatePending || l[0].TokenExpiresAt == "" {
		t.Fatalf("%+v %v", l, err)
	}
	if strings.Contains(strings.ToLower(fmtAll(l)), strings.ToLower(a.Token)) {
		t.Fatal("list shows the token")
	}
}

func fmtAll(l []Server) string {
	var b strings.Builder
	for _, s := range l {
		b.WriteString(s.Name + s.State + s.TokenExpiresAt + s.CertSerial)
	}
	return b.String()
}

func TestEnrollWithoutCARefused(t *testing.T) {
	f := newFixture(t)
	f.reg.Signer = nil
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "x"); !errors.Is(err, ErrNoAuthority) {
		t.Fatal(err)
	}
}

// A new machine under an old name is not asked to remove what deleted apps left on the old one.
func TestEnrollDropsWhatDeletedAppsLeft(t *testing.T) {
	f := newFixture(t)
	a, _ := f.reg.Add(ctx, "web-1", 0, false)
	if err := f.st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES
			('built_gone:7', '{"server":"WEB-1","below":3}'), ('built_gone:8', '{"server":"web-2","below":3}'), ('other', 'not JSON'),
			('build.server.amd64', 'Web-1'), ('build.server.arm64', 'web-2')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := f.st.R.QueryRow(`SELECT group_concat(key) FROM meta WHERE key IN ('built_gone:7', 'built_gone:8', 'other')`).Scan(&left); err != nil || left != "built_gone:8,other" && left != "other,built_gone:8" {
		t.Fatalf("%q %v", left, err)
	}
	// The builder chosen under that name was the old machine: it is chosen anew.
	var chosen string
	if err := f.st.R.QueryRow(`SELECT group_concat(key) FROM meta WHERE key LIKE 'build.server.%'`).Scan(&chosen); err != nil || chosen != "build.server.arm64" {
		t.Fatal(chosen, err)
	}
}

package agentops

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	fmtpkg "fmt"
	"log/slog"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

type pemPair struct{ chain, key string }

func newPair(t *testing.T, names ...string) pemPair {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: names}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	return pemPair{
		chain: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		key:   string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})),
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func certRig(t *testing.T) (*rig, *lockedBuf) {
	t.Helper()
	var logs lockedBuf
	lg := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, h := range proxy.ListCertificates() {
		proxy.DropCertificate(h.Host)
	}
	t.Cleanup(func() {
		for _, h := range proxy.ListCertificates() {
			proxy.DropCertificate(h.Host)
		}
	})
	return newRig(t, func(d *Deps) { d.Proxy = &fakeApplier{}; d.Log = lg }), &logs
}

func TestCertOpsPutListStatusDrop(t *testing.T) {
	rg, _ := certRig(t)
	p := newPair(t, "up.example.com")
	sha, err := rg.cl.CertPut(ctx5(t), "up.example.com", p.chain, p.key)
	if err != nil || len(sha) != 64 {
		t.Fatalf("%q %v", sha, err)
	}
	list, err := rg.cl.CertList(ctx5(t))
	if err != nil || len(list) != 1 || list[0].Host != "up.example.com" || list[0].SHA256 != sha {
		t.Fatalf("%+v %v", list, err)
	}
	st, err := rg.cl.CertStatus(ctx5(t), []string{"up.example.com", "none.example.com"})
	if err != nil || len(st) != 2 || st[0].Source != proxy.SourceUpload || !st[0].Present || st[0].SHA256 != sha || st[1].Source != proxy.SourceNone {
		t.Fatalf("%+v %v", st, err)
	}
	if err := rg.cl.CertDrop(ctx5(t), "up.example.com"); err != nil {
		t.Fatal(err)
	}
	if list, _ := rg.cl.CertList(ctx5(t)); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	// Bad requests.
	if err := rg.cl.CertDrop(ctx5(t), "{env.X}"); !IsCode(err, agent.CodeInvalid) {
		t.Errorf("%v", err)
	}
	if _, err := rg.cl.CertStatus(ctx5(t), []string{"bad host"}); !IsCode(err, agent.CodeInvalid) {
		t.Errorf("%v", err)
	}
	if _, err := rg.rawCall(agent.OpTLSCertPut, map[string]any{"host": "up.example.com", "chain_pem": p.chain, "key_pem": p.key, "extra": 1}); !IsCode(err, agent.CodeInvalid) {
		t.Errorf("an unknown field: %v", err)
	}
	// With no proxy (--proxy off) none of them work.
	rg2 := newRig(t)
	if _, err := rg2.cl.CertPut(ctx5(t), "up.example.com", p.chain, p.key); !IsCode(err, agent.CodeConflict) {
		t.Errorf("%v", err)
	}
}

// The key never appears in an error, a log line or a reply (a refusal included).
func TestCertPutKeyNeverInLogsOrErrors(t *testing.T) {
	rg, logs := certRig(t)
	good, other := newPair(t, "up.example.com"), newPair(t, "up.example.com")
	body := func(pemText string) string {
		lines := strings.Split(strings.TrimSpace(pemText), "\n")
		return strings.Join(lines[1:len(lines)-1], "")
	}
	secret := body(other.key)
	var all strings.Builder
	record := func(err error) {
		if err != nil {
			all.WriteString(err.Error())
		}
	}
	// A mismatched key, a key with junk, a truncated key, and a good put.
	_, err := rg.cl.CertPut(ctx5(t), "up.example.com", good.chain, other.key)
	if !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("%v", err)
	}
	record(err)
	_, err = rg.cl.CertPut(ctx5(t), "up.example.com", good.chain, "junk\n"+other.key)
	record(err)
	_, err = rg.cl.CertPut(ctx5(t), "up.example.com", good.chain, other.key[:len(other.key)/2])
	record(err)
	_, err = rg.cl.CertPut(ctx5(t), "up.example.com", other.chain, other.key)
	if err != nil {
		t.Fatal(err)
	}
	// Even an op that fails to decode must not echo the key.
	_, err = rg.rawCall(agent.OpTLSCertPut, map[string]any{"host": "up.example.com", "chain_pem": other.chain, "key_pem": other.key, "bogus": other.key})
	record(err)
	st, _ := json.Marshal(mustStatus(t, rg))
	all.Write(st)
	all.WriteString(logs.String())
	for _, frag := range []string{secret[:60], secret[len(secret)-60:], "PRIVATE KEY"} {
		if strings.Contains(all.String(), frag) {
			t.Errorf("the key text %q... appears in an error, a log line or a reply", frag[:10])
		}
	}
	// The arguments print without the key.
	a := CertPutArgs{Host: "up.example.com", ChainPEM: other.chain, KeyPEM: other.key}
	for _, f := range []string{a.String(), a.GoString()} {
		if strings.Contains(f, secret[:30]) {
			t.Error("CertPutArgs prints its key")
		}
	}
	if s := strings.TrimSpace(stringf("%v %+v %#v %s", a, a, a, a)); strings.Contains(s, secret[:30]) {
		t.Error("CertPutArgs prints its key under a fmt verb")
	}
}

func mustStatus(t *testing.T, rg *rig) any {
	st, err := rg.cl.CertStatus(ctx5(t), []string{"up.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// The worst canonical upload (32 KiB of chain, 16 KiB of key, in 64-column PEM) fits
// the request line with room to spare.
func TestWorstCaseCertPutFitsTheRequestLine(t *testing.T) {
	line := func(n int) string { // a canonical PEM body of about n bytes
		var sb strings.Builder
		for sb.Len() < n {
			sb.WriteString(strings.Repeat("A", 64) + "\n")
		}
		return sb.String()[:n]
	}
	a := CertPutArgs{Host: strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 55) + ".com",
		ChainPEM: line(32 << 10), KeyPEM: line(16 << 10)}
	b, err := agent.MarshalRequest(agent.OpTLSCertPut, a, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(b)-1 > agent.MaxRequestLine {
		t.Fatalf("a worst-case put is %d bytes, the line limit is %d", len(b)-1, agent.MaxRequestLine)
	}
	t.Logf("worst case: %d of %d bytes", len(b)-1, agent.MaxRequestLine)
}

// The certificate ops (and so the private key) are served by no remote agent.
func TestRemoteAgentServesNoCertificateOp(t *testing.T) {
	remote := map[string]bool{}
	for _, s := range agent.Specs() {
		if s.RemoteOK {
			remote[s.Name] = true
		}
	}
	if len(remote) != 2 || !remote[agent.OpLogs] || !remote[agent.OpHello] {
		t.Fatalf("remote ops: %v", remote)
	}
	ops := []string{agent.OpTLSCertPut, agent.OpTLSCertDrop, agent.OpTLSCertList, agent.OpCertStatus}
	for _, op := range append([]string{agent.OpProxyApply}, ops...) {
		if s, ok := agent.SpecFor(op); !ok || s.RemoteOK || s.Timeout <= 0 {
			t.Errorf("%s: %+v %v", op, s, ok)
		}
	}
	r, _ := certRig(t)
	remoteMode := attachAgentAs(t, r.deps.Docker, r.deps, hub.LocalID, agent.ModeRemote)
	remoteID := attachAgentAs(t, r.deps.Docker, r.deps, "remote1", agent.ModeLocal)
	p := newPair(t, "up.example.com")
	args := map[string]any{
		agent.OpTLSCertPut:  CertPutArgs{Host: "up.example.com", ChainPEM: p.chain, KeyPEM: p.key},
		agent.OpTLSCertDrop: CertDropArgs{Host: "up.example.com"},
		agent.OpTLSCertList: Empty{},
		agent.OpCertStatus:  CertStatusArgs{Hosts: []string{"up.example.com"}},
	}
	for _, op := range ops {
		if _, err := remoteMode.Call(context.Background(), op, args[op], nil); err == nil {
			t.Errorf("%s: a remote-mode agent served it", op)
		}
		if _, err := remoteID.Call(context.Background(), op, args[op], nil); !errors.Is(err, hub.ErrLocalOnly) {
			t.Errorf("%s on a remote session: %v", op, err)
		}
	}
	if len(proxy.ListCertificates()) != 0 {
		t.Error("a certificate was stored through a remote path")
	}
}

func stringf(f string, a ...any) string { return fmtpkg.Sprintf(f, a...) }

// 200 names of 253 characters fit the result caps of tls_cert_list and cert_status
// with room to spare (review fix 14): the issuer text is restricted to a set JSON never
// escapes, so the caps hold whatever a certificate says.
func TestWorstCaseCertStatusAndListFitTheirCaps(t *testing.T) {
	host := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 58) + ".co"
	if len(host) != 253 {
		t.Fatalf("host is %d bytes", len(host))
	}
	sha := strings.Repeat("f", 64)
	var list CertListResult
	var st CertStatusResult
	for i := 0; i < MaxDomains; i++ {
		list.Certs = append(list.Certs, CertListed{Host: host, SHA256: sha})
		st.Hosts = append(st.Hosts, HostCertStatus{Host: host, Source: proxy.SourceManaged, Present: true, Trusted: true,
			NotBefore: "2026-12-02T10:00:00Z", NotAfter: "2027-12-02T10:00:00Z", Issuer: strings.Repeat("'", 128), SHA256: sha, FailCode: domains.CodeIdentifierPause, FailedAt: "2026-12-02T10:00:00Z"})
	}
	for op, v := range map[string]any{agent.OpTLSCertList: list, agent.OpCertStatus: st} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		sp, _ := agent.SpecFor(op)
		if len(b) > sp.MaxResult-64 {
			t.Errorf("%s: %d bytes of %d", op, len(b), sp.MaxResult)
		}
		t.Logf("%s: %d of %d bytes", op, len(b), sp.MaxResult)
	}
}

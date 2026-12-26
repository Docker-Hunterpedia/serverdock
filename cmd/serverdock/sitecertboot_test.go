package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Plan 0046 D: an enrolled agent that starts without the panel serves a certificate it
// holds: its files are read and its saved routes, with the uploaded name, are applied by the
// real edge proxy.
func TestAnAgentServesItsOwnCertificateWithoutThePanel(t *testing.T) {
	data, cert, env := enrolledAgentData(t, "web1")
	const host = "own.example.com"
	proxy.RegisterCertCheck() // as main does; without it this test passes only after another one
	certs := proxy.OpenSiteCerts(data, slog.New(slog.DiscardHandler))
	csrPEM, err := certs.Request(host)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Company CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	b, _ := pem.Decode([]byte(csrPEM))
	req, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(77), DNSNames: req.DNSNames, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}, ca, req.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := certs.Install(host, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))); err != nil {
		t.Fatal(err)
	}
	state := `{"v":3,"applied_at":"2026-12-13T10:00:00Z","args":{"domains":[{"host":"own.example.com","page":"not_running"}],"uploaded":["own.example.com"]}}`
	if err := os.WriteFile(filepath.Join(data, agentops.ProxyStateFile), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	httpAddr, httpsAddr := freeLocalAddr(t), freeLocalAddr(t)
	var logs lockedBuf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- fullAgent().Run(ctx, agentcmd.Config{Server: "wss://127.0.0.1:1/agent/connect", CAFingerprint: env.FP, ID: "web1", Cert: cert,
			DockerSocket: "/nonexistent", Data: data, Proxy: true, HTTPListen: httpAddr, HTTPSListen: httpsAddr}, slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the agent did not stop")
		}
	}()
	for i := 0; i < 100 && !strings.Contains(logs.String(), "applied the saved proxy routes"); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", httpsAddr, &tls.Config{ServerName: host, InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("%v (logs: %s)", err, logs.String())
	}
	defer func() { _ = conn.Close() }()
	if got := conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64(); got != 77 {
		t.Fatalf("serial %d", got)
	}
}

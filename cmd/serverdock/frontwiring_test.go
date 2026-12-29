package main

import (
	"context"
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

func TestApplyFrontSaysGuest(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		mode  front.Mode // "" writes no file
		guest bool
	}{{"", false}, {front.Front, false}, {front.Guest, true}} {
		cfg := serverConfig{Data: t.TempDir()}
		if c.mode != "" {
			if err := front.Write(cfg.Data, c.mode); err != nil {
				t.Fatal(err)
			}
		}
		cfg.applyFront(log)
		if cfg.Guest != c.guest {
			t.Errorf("%q: guest=%v", c.mode, cfg.Guest)
		}
	}
}

// 80, 443 and 8443 are never given to an app, whatever this machine listens on now; the
// agent's own list stays with what it listens on.
func TestAppReservedPorts(t *testing.T) {
	c := serverConfig{Listen: ":80", HTTPSListen: ":443", AgentListen: ":7443"}
	if got := c.appReservedPorts(); !slices.Equal(got, []int{80, 443, 7443, 8443}) {
		t.Errorf("%v", got)
	}
	if got := c.reservedPorts(); slices.Contains(got, 8443) {
		t.Errorf("the agent's list holds 8443 on a server that does not listen there: %v", got)
	}
}

// Each flag wins for its own listener only: with one of the two given, the other still comes
// from DATA/front and never falls back to :443 or :80 (plan 0056 D2).
func TestGuestListenersWithOneFlag(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		args        []string
		http, https string
	}{
		{nil, "", ":8443"},
		{[]string{"--listen=:8080"}, ":8080", ":8443"},
		{[]string{"--https-listen=:9443"}, "", ":9443"},
		{[]string{"--https-listen=", "--listen="}, "", ":8443"},
		{[]string{"--listen=:8080", "--https-listen=:9443"}, ":8080", ":9443"},
	} {
		cfg, err := parseServerFlags(append([]string{"--data", t.TempDir()}, c.args...), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if err := front.Write(cfg.Data, front.Guest); err != nil {
			t.Fatal(err)
		}
		if err := cfg.withDefaults(); err != nil {
			t.Fatal(err)
		}
		cfg.applyFront(log)
		if err := cfg.validate(); err != nil {
			t.Fatalf("%q: %v", c.args, err)
		}
		if got := cfg.listeners(); got.HTTP != c.http || got.HTTPS != c.https {
			t.Errorf("%q: %+v", c.args, got)
		}
	}
}

// Without DATA/front = guest nothing changes.
func TestFrontListenersAreTheFlags(t *testing.T) {
	cfg, err := parseServerFlags([]string{"--data", t.TempDir()}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.withDefaults(); err != nil {
		t.Fatal(err)
	}
	cfg.applyFront(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got := cfg.listeners(); got.HTTP != ":80" || got.HTTPS != ":443" {
		t.Errorf("%+v", got)
	}
}

// A change of the current listeners, as the finish of a move makes it, is seen by what was
// built before it.
func TestListenersAreReadWhenUsed(t *testing.T) {
	cfg := serverConfig{Data: t.TempDir(), Listen: ":80", HTTPSListen: ":443"}
	cfg.applyFront(slog.New(slog.NewTextHandler(io.Discard, nil)))
	addrs := panelAddrs(cfg.httpsAddr)
	leaf := servedLeaf(cfg.httpsAddr)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	cfg.live.Store(&listenAddrs{HTTPS: "127.0.0.1:" + port})

	if got := addrs(); len(got) != 1 || got[0] != netip.MustParseAddr("127.0.0.1") {
		t.Errorf("panel addresses %v", got)
	}
	cert, err := leaf(context.Background(), "example.com")
	if err != nil || !cert.Equal(srv.Certificate()) {
		t.Errorf("leaf %v %v", cert != (*x509.Certificate)(nil), err)
	}
	if got := cfg.reservedPorts(); len(got) != 1 {
		t.Errorf("reserved %v", got)
	}
}

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// Start-up timing (plan 0009 D7, D8). The unit sets TimeoutStartSec=120s.
const (
	// defaultMigrationCap is how long migrations may run before the server rolls
	// them back and exits 78: an outage bound, since every app is offline while
	// the database migrates.
	defaultMigrationCap = 10 * time.Minute
	// heartbeatInterval and heartbeatWindow: every 20 s the server asks systemd for
	// 60 s more. systemd applies the later of TimeoutStartSec from the start and
	// the last extension plus its value, so an extension never shortens the wait.
	heartbeatInterval = 20 * time.Second
	heartbeatWindow   = 60 * time.Second
	// heartbeatTail is the grace after the cap: the heartbeat ends by itself at cap
	// + tail even if the migration runner ignores its cancellation.
	heartbeatTail = 30 * time.Second
	// healthDeadline is how long the health request is retried before READY is
	// given up (time to READY was 0.16 to 0.19 s in the step 1 spike).
	healthDeadline = 30 * time.Second
	healthPause    = 100 * time.Millisecond
	healthTimeout  = 5 * time.Second
	// diskRetry is how long a start waits for space on a full disk before it exits, and
	// diskPause the wait between two tries. It is longer than the window of the unit's start
	// limit (StartLimitIntervalSec), so the start after a wait begins a new window, however
	// many quick starts came before.
	diskRetry = 10*time.Minute + 10*time.Second
	diskPause = 5 * time.Second
	// diskFull is the free space below which a start that failed counts as failed for the
	// full disk, whatever the error says (SQLite reports it as an I/O error of its own).
	diskFull = 1 << 20
)

// startTuning holds the start-up durations; tests shorten them.
type startTuning struct {
	MigrationCap, Interval, Window, Tail, HealthDeadline, DiskRetry, DiskPause time.Duration
}

func (t startTuning) withDefaults() startTuning {
	def := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&t.MigrationCap, defaultMigrationCap)
	def(&t.Interval, heartbeatInterval)
	def(&t.Window, heartbeatWindow)
	def(&t.Tail, heartbeatTail)
	def(&t.HealthDeadline, healthDeadline)
	def(&t.DiskRetry, diskRetry)
	def(&t.DiskPause, diskPause)
	return t
}

// startHooks let a test see the order of the start-up steps or fail one; all nil in production.
type startHooks struct {
	// Event is told each step as it finishes: "migrated", "resolved", "panel-up",
	// "db-ping", "health-ok".
	Event func(string)
	// Health replaces the real health request.
	Health func(context.Context) error
	// Trial is told the M7b trial's steps: "trial-ready", "scheduler-start",
	// "buildkit-sweep", "reconciler-start" (the last three also outside a trial).
	Trial func(string)
	// MarkDone replaces update.MarkDone (a write of update.json that fails).
	MarkDone func(string, *update.State) error
	// Registry is handed the action registry once it is built (tests).
	Registry func(*actions.Registry)
}

func (h startHooks) trial(s string) {
	if h.Trial != nil {
		h.Trial(s)
	}
}

func (h startHooks) event(s string) {
	if h.Event != nil {
		h.Event(s)
	}
}

// loopbackDial is the address the health request dials for a listen address:
// the host part when it names one address, otherwise the IPv4 loopback.
func loopbackDial(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), nil
}

// healthChecker builds the one request D7 sends: with the proxy, GET /healthz on the
// loopback HTTPS listener with Host 127.0.0.1 and the panel leaf as the only
// trusted root; without it, the control socket with Host 127.0.0.1 and one
// X-Forwarded-For, as our own proxy would send. Keep-alives are off and idle
// connections are closed after the check, so nothing stays open after READY.
func healthChecker(cfg serverConfig, panel *pki.Panel) (check func(context.Context) error, closeIdle func(), err error) {
	var tr *http.Transport
	var url func() (string, error)
	var xff bool
	if cfg.Proxy && panel != nil {
		if _, err := loopbackDial(cfg.httpsAddr()); err != nil {
			return nil, nil, fmt.Errorf("--https-listen %q: %w", cfg.httpsAddr(), err)
		}
		pemBytes, err := os.ReadFile(panel.CertFile)
		if err != nil {
			return nil, nil, fmt.Errorf("reading the panel certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, nil, errors.New("the panel certificate file holds no certificate")
		}
		tr = &http.Transport{
			DisableKeepAlives: true,
			// localhost is one of the leaf's names; the request itself says Host 127.0.0.1.
			TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS13},
		}
		url = func() (string, error) {
			dial, err := loopbackDial(cfg.httpsAddr())
			return "https://" + dial + "/healthz", err
		}
	} else {
		sock := cfg.ControlSocket
		tr = &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}
		url = func() (string, error) { return "http://127.0.0.1/healthz", nil }
		xff = true
	}
	client := &http.Client{
		Transport: tr, Timeout: healthTimeout,
		// A redirect is an answer from something other than the health handler.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	check = func(ctx context.Context) error {
		u, err := url()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Host = "127.0.0.1"
		if xff {
			req.Header.Set("X-Forwarded-For", "127.0.0.1")
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the health request answered %s", resp.Status)
		}
		return nil
	}
	return check, tr.CloseIdleConnections, nil
}

// waitHealthy calls check until it succeeds, ctx ends, or deadline passes (a
// time-based deadline, not a count). It sleeps on one timer and starts nothing in the background.
func waitHealthy(ctx context.Context, deadline time.Duration, pause time.Duration, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	var last error
	for {
		err := check(ctx)
		if err == nil {
			return nil
		}
		// An attempt cut off by our own deadline says nothing new: keep what failed before.
		if last == nil || ctx.Err() == nil {
			last = err
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("the panel did not answer a health request within %s: %w", deadline, last)
		case <-t.C:
		}
	}
}

// signalReady runs the last steps before READY=1 (D7): the database ping and one
// health request through the real path. Interrupted jobs, migrations and the panel
// load happened before it. On success it sends READY=1.
func signalReady(ctx context.Context, n *sdnotify.Notifier, tune startTuning, hooks startHooks, ping func(context.Context) error, check func(context.Context) error) error {
	_ = n.Status("checking the panel")
	if err := ping(ctx); err != nil {
		return fmt.Errorf("database ping: %w", err)
	}
	hooks.event("db-ping")
	if hooks.Health != nil {
		check = hooks.Health
	}
	if err := waitHealthy(ctx, tune.HealthDeadline, healthPause, check); err != nil {
		return err
	}
	hooks.event("health-ok")
	if err := n.Ready(); err != nil {
		return err
	}
	_ = n.Status("ready")
	return nil
}

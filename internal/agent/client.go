package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// ConnectPath is the WebSocket endpoint the hub serves and agents dial.
const ConnectPath = "/agent/connect"

// ClientConfig configures the dial-out client of a remote agent.
type ClientConfig struct {
	// URL is wss://host:port/agent/connect, or ws:// for loopback literals only.
	URL string
	// CAFingerprint is "sha256:<hex>" of the hub CA; required for wss.
	CAFingerprint string
	// Cert is the enrolled server's client certificate (plan 0028): sent in the TLS
	// handshake. The hub reads the name from it. It is required: the shared agent token
	// was removed (plan 0031 D13).
	Cert *tls.Certificate
	// Reload, when set with Cert, reads the identity from disk again before each
	// dial, so an `agent enroll --force` on this server takes effect without a
	// restart. An error stops the client (for example an expired certificate).
	Reload func() (*tls.Certificate, string, error)
	// ReloadNext, PromoteNext and DropNext are the renewal's side of the dial loop (plan 0033 D3).
	// ReloadNext returns the complete renewal pair (nil: none); the client dials with it first.
	// PromoteNext moves it into place once `hello` has shown that the hub promoted it, and DropNext
	// deletes it, only after the hub refused it with a 401 and accepted the current certificate.
	ReloadNext  func() *tls.Certificate
	PromoteNext func() error
	DropNext    func()
	// CertRefusedWait is how long to wait after the hub refused this server's
	// certificate (revoked or replaced): retrying sooner cannot help.
	CertRefusedWait time.Duration
	// ID names this agent in log lines; with Reload it must match the certificate's name.
	ID   string
	Logs LogSource
	// Ops are the handlers of the EnrolledOK ops this agent serves (plan 0031 D2).
	// They are served only with Cert set (ModeEnrolled).
	Ops map[string]Handler
	// Version is the agent build version reported by `hello`.
	Version string
	Log     *slog.Logger

	Backoff     Backoff
	DialTimeout time.Duration // handshake only
	KeepAlive   time.Duration
	// ResetAfter: backoff resets when a connection lasted at least this long.
	ResetAfter time.Duration

	// Now and Sleep are injectable for tests.
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	httpClient *http.Client
	cert       *atomic.Pointer[tls.Certificate] // set by RunClient

	// OnHello is Config.OnHello for this client's sessions.
	OnHello func()

	// OnConnect, if set, is called after each successful handshake.
	OnConnect func()
}

// ValidateURL checks the dial URL: wss:// with any host, or ws:// only for a
// loopback IP literal (127.0.0.0/8, ::1). "localhost" is not accepted: it is a
// name, resolved by whoever controls /etc/hosts or DNS.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		return fmt.Errorf("agent url must be ws:// or wss:// with a host")
	}
	if u.Scheme == "ws" && !loopbackHost(u.Hostname()) {
		return fmt.Errorf("ws:// is only allowed for loopback addresses; use wss:// with --ca-fingerprint")
	}
	return nil
}

func loopbackHost(h string) bool {
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Validate checks the URL and, for wss, the CA fingerprint.
func (c *ClientConfig) Validate() error {
	if err := ValidateURL(c.URL); err != nil {
		return err
	}
	if u, _ := url.Parse(c.URL); u.Scheme == "wss" {
		if c.CAFingerprint == "" {
			return errors.New("wss:// requires --ca-fingerprint sha256:<hex> (printed by the server at startup)")
		}
		if _, err := pki.ParseFingerprint(c.CAFingerprint); err != nil {
			return fmt.Errorf("--ca-fingerprint: %w", err)
		}
	}
	return nil
}

func (c *ClientConfig) defaults() {
	if c.Backoff.Min == 0 {
		c.Backoff = DefaultBackoff()
	}
	if c.DialTimeout == 0 {
		c.DialTimeout = 15 * time.Second
	}
	if c.KeepAlive == 0 {
		c.KeepAlive = DefaultKeepAlive
	}
	if c.ResetAfter == 0 {
		c.ResetAfter = 60 * time.Second
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = sleepCtx
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if c.CertRefusedWait == 0 {
		c.CertRefusedWait = 10 * time.Minute
	}
}

// ErrCertRefused: the hub answered 401 or 403 to this server's certificate.
var ErrCertRefused = errors.New("certificate refused")

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// RunClient connects, serves streams, and reconnects with backoff until ctx is
// cancelled. It returns nil on cancellation.
func RunClient(ctx context.Context, cfg ClientConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.Cert == nil {
		return errors.New("this server is not enrolled: run serverdock agent enroll")
	}
	cfg.defaults()
	cfg.cert = new(atomic.Pointer[tls.Certificate])
	if cfg.Cert != nil {
		cfg.cert.Store(cfg.Cert)
	}
	hc, err := httpClient(&cfg)
	if err != nil {
		return err
	}
	defer hc.CloseIdleConnections()
	cfg.httpClient = hc
	var st dialState
	for ctx.Err() == nil {
		// The roll-forward of a half-finished enrollment or renewal runs inside Reload, at the start
		// of every dial attempt.
		if cfg.Cert != nil && cfg.Reload != nil {
			cert, name, err := cfg.Reload()
			switch {
			case err != nil && errors.Is(err, ErrCertExpired) && !st.nextRefused && cfg.ReloadNext != nil && cfg.ReloadNext() != nil:
				// The files on disk are the old ones (the renewal pair could not be moved into
				// place) but a valid pair exists, and it is the hub's current certificate: go on with it.
				// Once the hub has refused that pair, stop with the expiry error instead of looping.
				cfg.Log.Warn("agent: the certificate in agent.crt has expired; going on with the renewed certificate from its .next files", "err", err.Error())
			case err != nil:
				return err
			case !strings.EqualFold(name, cfg.ID):
				return fmt.Errorf("this server was enrolled again as %q (it was %q): restart the agent", name, cfg.ID)
			default:
				cfg.cert.Store(cert)
			}
		}
		var next *tls.Certificate
		if cfg.ReloadNext != nil {
			next = cfg.ReloadNext()
		}
		usingNext := st.choose(next != nil)
		if usingNext {
			cfg.cert.Store(next)
		}
		// The current certificate dialled after the renewal certificate was refused: if the hub
		// accepts it, the renewal pair is dead (runOnce deletes it as soon as the connection is up).
		dropNext := !usingNext && st.nextRefused && next != nil
		connectedAt, err := runOnce(ctx, &cfg, usingNext, dropNext)
		if ctx.Err() != nil {
			return nil
		}
		if !connectedAt.IsZero() && cfg.Now().Sub(connectedAt) >= cfg.ResetAfter {
			cfg.Backoff.Reset()
		}
		refused := errors.Is(err, ErrCertRefused)
		if dropNext && !connectedAt.IsZero() {
			st = dialState{}
		}
		d := cfg.Backoff.Next()
		switch {
		case usingNext && refused && !st.both:
			// An explicit 401 for the renewal certificate: dial at once with the current one, and
			// start the back-off over (a refusal is an answer, not a failure to reach the hub).
			st.nextRefused = true
			cfg.Backoff.Reset()
			cfg.Log.Warn("agent: the hub refused the renewed certificate; trying the current one", "err", errString(err))
			continue
		case refused:
			if st.nextRefused && next != nil {
				st.both = true // both were refused: keep both, alternate, back-off of M10a
			}
			d = cfg.CertRefusedWait // a refused certificate stays refused; check again after a while (or after enroll --force)
		}
		cfg.Log.Warn("agent disconnected; will retry", "after", d.String(), "err", errString(err))
		if err := cfg.Sleep(ctx, d); err != nil {
			return nil
		}
	}
	return nil
}

// dialState is the renewal's part of the dial loop: which certificate the next dial uses.
type dialState struct {
	nextRefused bool // the renewal certificate got a 401
	both        bool // the current one got a 401 too: alternate
	alt         bool // in that state, whether the next dial uses the renewal certificate
}

// choose says whether the next dial uses the renewal certificate (hasNext: a complete pair exists).
func (st *dialState) choose(hasNext bool) bool {
	if !hasNext {
		*st = dialState{}
		return false
	}
	switch {
	case !st.nextRefused:
		return true
	case st.both:
		st.alt = !st.alt
		return st.alt
	}
	return false
}

// LogConnected is the message the agent logs when it has connected to the hub. The installer
// looks for it in the journal; it is part of the install contract, so it must not change
// without the installer.
const LogConnected = "connected to hub"

func errString(err error) string {
	if err == nil {
		return "session ended"
	}
	return err.Error()
}

// runOnce makes one connection. connectedAt is zero if the handshake failed.
func runOnce(ctx context.Context, cfg *ClientConfig, usingNext, dropNext bool) (connectedAt time.Time, err error) {
	// The dial context only bounds the handshake.
	dctx, dcancel := context.WithTimeout(ctx, cfg.DialTimeout)
	c, resp, err := websocket.Dial(dctx, cfg.URL, &websocket.DialOptions{HTTPClient: cfg.httpClient})
	dcancel()
	if err != nil {
		return time.Time{}, explainDialError(err, resp, cfg.Cert != nil)
	}
	defer c.CloseNow()
	connectedAt = cfg.Now()
	if cfg.OnConnect != nil {
		cfg.OnConnect()
	}
	// The one line the installer waits for in the unit's journal (plan 0032 D3): the TLS and
	// WebSocket handshake with the hub succeeded for this server's certificate.
	cfg.Log.Info(LogConnected, "server", cfg.ID)
	if dropNext && cfg.DropNext != nil {
		// The hub refused the renewal certificate with a 401 and has now accepted the current one:
		// it was restored from an older backup, so the renewal pair is dead.
		cfg.DropNext()
		cfg.Log.Warn("the hub did not know the renewed certificate; it was dropped and this server went on with its current one")
	}
	// The session context lives until the connection ends; NetConn is bound to it.
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	nc := websocket.NetConn(sctx, c, websocket.MessageBinary)
	onHello := cfg.OnHello
	if usingNext && cfg.PromoteNext != nil {
		// `hello` arrives only after the hub has committed the promotion (plan 0033 D3), so the files
		// move now, key first, then the certificate.
		onHello = func() {
			if err := cfg.PromoteNext(); err != nil {
				cfg.Log.Error("the renewed certificate could not be moved into place; it is used from its .next files", "err", err.Error())
			} else {
				cfg.Log.Info("the renewed certificate is in use")
			}
			if cfg.OnHello != nil {
				cfg.OnHello()
			}
		}
	}
	return connectedAt, Serve(sctx, nc, Config{Logs: cfg.Logs, Version: cfg.Version, Mode: modeFor(cfg), Ops: cfg.Ops, OnHello: onHello}, cfg.KeepAlive, cfg.Log)
}

// modeFor chooses the serving mode from the identity: a dial-out agent with a
// certificate is enrolled (RemoteOK and EnrolledOK ops); without one it is
// remote (RemoteOK ops only). It is never local.
func modeFor(cfg *ClientConfig) Mode {
	if cfg.Cert != nil {
		return ModeEnrolled
	}
	return ModeRemote
}

// httpClient returns the client used for the WebSocket handshake. For wss it
// pins the hub CA; the system roots are never consulted.
func httpClient(cfg *ClientConfig) (*http.Client, error) {
	u, _ := url.Parse(cfg.URL)
	tr := &http.Transport{DisableKeepAlives: true}
	if u.Scheme == "wss" {
		tc, err := pki.ClientTLSConfig(u.Hostname(), cfg.CAFingerprint, cfg.Now)
		if err != nil {
			return nil, err
		}
		if cfg.Cert != nil {
			// Read per handshake, so a reloaded identity is used on the next dial.
			tc.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				if cfg.cert != nil {
					if c := cfg.cert.Load(); c != nil {
						return c, nil
					}
				}
				return cfg.Cert, nil
			}
		}
		tr.TLSClientConfig = tc
	} else if cfg.Cert != nil {
		return nil, errors.New("a client certificate needs wss://")
	}
	return &http.Client{
		Transport: tr,
		// The certificate must go only where the operator pointed the agent: a
		// redirect (even from a hub with a valid certificate) is refused.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the hub answered with a redirect; refusing to follow it")
		},
	}, nil
}

// explainDialError turns the two failures an operator can fix into one clear
// line each; anything else is returned unchanged.
func explainDialError(err error, resp *http.Response, enrolled bool) error {
	switch {
	case enrolled && resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden):
		return fmt.Errorf("%w: the hub refused this server's certificate (%d: %s): it was revoked, replaced or has expired; run serverdock agent enroll --force with a new token", ErrCertRefused, resp.StatusCode, hubReason(resp))
	case enrolled && resp != nil && resp.StatusCode == http.StatusServiceUnavailable:
		return fmt.Errorf("the hub could not take the connection (503: %s); retrying", hubReason(resp))
	case resp != nil && resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("the hub refused this agent id (403: %s)", hubReason(resp))
	case resp != nil && resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("the hub refused this connection (401: %s)", hubReason(resp))
	case resp != nil && resp.StatusCode == http.StatusTooManyRequests:
		return errors.New("the hub is rate limiting this address (429): too many failed attempts")
	case resp != nil && resp.StatusCode == http.StatusServiceUnavailable:
		return errors.New("the hub refused the connection (503): it is at its agent session limit or has remote agents disabled")
	case errors.Is(err, pki.ErrVerify):
		return fmt.Errorf("hub certificate not trusted: check --ca-fingerprint and that --server matches one of the hub's --agent-san names (%w)", err)
	}
	return err
}

// redact removes a secret (the enrollment token) from an error's text.
func redact(err error, token string) error {
	if token == "" || err == nil || !strings.Contains(err.Error(), token) {
		return err // nothing to hide: keep the error chain (errors.Is still works)
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "[redacted]"))
}

// hubReason is the first line of the hub's refusal text, cleaned and short (the
// hub never puts a credential in it).
func hubReason(resp *http.Response) string {
	if resp == nil || resp.Body == nil {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	line, _, _ := strings.Cut(string(b), "\n")
	return CleanText(line, 200)
}

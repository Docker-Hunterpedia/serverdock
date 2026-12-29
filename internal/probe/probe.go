// Package probe asks an address once, for an uptime check (plan 0063 D3): an HTTP GET or a
// TCP connect. The agent of the asking server runs it; the panel's server is one of them.
//
// It keeps nothing. Every connection is new, never through a proxy, and goes only where
// netpolicy.ProbeRule allows. An error leaves as one of a few fixed words, never as Go's
// text, which holds the whole address.
package probe

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Limits (plan 0063 D1, D3).
const (
	MaxChecks = 25 // in one call
	// Parallel is small on purpose: what a check holds in memory is held that many times.
	Parallel   = 2
	Timeout    = 10 * time.Second
	MaxAddress = 1024
	MaxWord    = 200
	maxBody    = 256 << 10
)

// Kinds of check.
const (
	KindHTTP = "http"
	KindTCP  = "tcp"
)

// Reasons. An answer's reason is "" (all is well) or one of these.
const (
	ReasonDNS              = "dns"
	ReasonRefused          = "refused"
	ReasonUnreachable      = "unreachable"
	ReasonTimeout          = "timeout"
	ReasonTLS              = "tls"
	ReasonCertificateEnded = "certificate_ended"
	ReasonStatus           = "status"
	ReasonWordMissing      = "word_missing"
	ReasonBadResponse      = "bad_response"
	// The next three mean that the address was not asked: the state is unknown, not down.
	ReasonAddressRefused  = "address_refused"
	ReasonOwnPort         = "address_own_port"
	ReasonNetworksUnknown = "networks_unknown"
)

// NotAsked reports whether a reason says that the address was not asked.
func NotAsked(reason string) bool {
	return reason == ReasonAddressRefused || reason == ReasonOwnPort || reason == ReasonNetworksUnknown
}

// KnownReason reports whether reason is one an answer may carry.
func KnownReason(reason string) bool {
	switch reason {
	case "", ReasonDNS, ReasonRefused, ReasonUnreachable, ReasonTimeout, ReasonTLS, ReasonCertificateEnded,
		ReasonStatus, ReasonWordMissing, ReasonBadResponse:
		return true
	}
	return NotAsked(reason)
}

// Request is one check to ask.
type Request struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Address   string `json:"address"`
	StatusMin int    `json:"status_min,omitempty"`
	StatusMax int    `json:"status_max,omitempty"`
	Word      string `json:"word,omitempty"`
	Private   bool   `json:"private,omitempty"`
}

// Result is the answer for one check.
type Result struct {
	ID     int64  `json:"id"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	MS     int    `json:"ms"`
	Status int    `json:"status,omitempty"`
	// CertDays is the whole days until the certificate ends (HTTPS only).
	CertDays *int `json:"cert_days,omitempty"`
}

// ErrAddress is the refusal of an address's shape. It never repeats the address.
var ErrAddress = errors.New("the address must be http://host/path or https://host/path for a web check, or host:port for a TCP check, with no user name, password or #")

// ParseAddress accepts an address of the kind. For TCP the returned URL has Host only.
func ParseAddress(kind, raw string) (*url.URL, error) {
	if raw == "" || len(raw) > MaxAddress {
		return nil, ErrAddress
	}
	for _, r := range raw {
		if r <= 0x20 || r >= 0x7f || r == '\\' {
			return nil, ErrAddress
		}
	}
	switch kind {
	case KindTCP:
		host, port, err := net.SplitHostPort(raw)
		if err != nil || !validHost(host) || !validPort(port) {
			return nil, ErrAddress
		}
		return &url.URL{Host: raw}, nil
	case KindHTTP:
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.User != nil ||
			u.Fragment != "" || strings.Contains(raw, "#") || !validHost(u.Hostname()) {
			return nil, ErrAddress
		}
		if p := u.Port(); p != "" && !validPort(p) || strings.HasSuffix(u.Host, ":") {
			return nil, ErrAddress
		}
		return u, nil
	}
	return nil, ErrAddress
}

func validPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == p
}

func validHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return !strings.Contains(h, "%")
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return true
}

// Validate checks one request at the boundary.
func (r Request) Validate() error {
	if r.Kind != KindHTTP && r.Kind != KindTCP {
		return errors.New("kind must be http or tcp")
	}
	if _, err := ParseAddress(r.Kind, r.Address); err != nil {
		return err
	}
	if len(r.Word) > MaxWord || (r.Kind == KindTCP && r.Word != "") {
		return errors.New("the word is at most 200 characters, for web checks only")
	}
	if r.Kind == KindHTTP && (r.StatusMin < 100 || r.StatusMax > 599 || r.StatusMin > r.StatusMax) {
		return errors.New("the expected status must be within 100 to 599")
	}
	return nil
}

// Prober asks. The zero value with a Rule works.
type Prober struct {
	// Rule gives this server's networks, read now. false: they cannot be read, and
	// nothing is asked.
	Rule func(ctx context.Context) (netpolicy.ProbeRule, bool)
	// Roots are the certificate authorities to trust; nil: the system's.
	Roots *x509.CertPool
	// Resolver is the DNS resolver; nil: the system's.
	Resolver *net.Resolver
	// Timeout of one check; 0: Timeout.
	Timeout time.Duration
}

// Run asks every request, at most Parallel at once, and answers in the same order.
func (p Prober) Run(ctx context.Context, reqs []Request) []Result {
	out := make([]Result, len(reqs))
	rule, known := p.Rule(ctx)
	if !known {
		for i, r := range reqs {
			out[i] = Result{ID: r.ID, Reason: ReasonNetworksUnknown}
		}
		return out
	}
	sem := make(chan struct{}, Parallel)
	var wg sync.WaitGroup
	for i, r := range reqs {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			out[i] = p.one(ctx, rule, r)
		}()
	}
	wg.Wait()
	return out
}

// guard is the dialer's Control of one check: it judges every address about to be
// connected to and remembers what it refused.
type guard struct {
	rule    netpolicy.ProbeRule
	private bool

	mu      sync.Mutex
	refused error
	allowed bool
}

func (g *guard) control(network, address string, _ syscall.RawConn) error {
	err := netpolicy.ErrProbeRefused
	if ap, perr := netip.ParseAddrPort(address); perr == nil && strings.HasPrefix(network, "tcp") {
		err = g.rule.Check(ap.Addr(), int(ap.Port()), g.private)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		g.refused = err
		return err
	}
	g.allowed = true
	return nil
}

// notAsked is the reason when no address of the name was allowed, or "".
func (g *guard) notAsked() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.allowed || g.refused == nil:
		return ""
	case errors.Is(g.refused, netpolicy.ErrProbeOwnPort):
		return ReasonOwnPort
	}
	return ReasonAddressRefused
}

func (p Prober) one(ctx context.Context, rule netpolicy.ProbeRule, r Request) Result {
	res := Result{ID: r.ID}
	if r.Validate() != nil {
		res.Reason = ReasonBadResponse
		return res
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	g := &guard{rule: rule, private: r.Private}
	d := &net.Dialer{Control: g.control, Resolver: p.Resolver}
	start := time.Now()
	defer func() { res.MS = int(time.Since(start) / time.Millisecond) }()
	fail := func(err error) Result {
		if why := g.notAsked(); why != "" {
			res.Reason = why
		} else {
			res.Reason = reason(err)
		}
		res.MS = int(time.Since(start) / time.Millisecond)
		return res
	}
	if r.Kind == KindTCP {
		conn, err := d.DialContext(ctx, "tcp", r.Address)
		if err != nil {
			return fail(err)
		}
		_ = conn.Close()
		res.OK, res.MS = true, int(time.Since(start)/time.Millisecond)
		return res
	}
	tr := &http.Transport{
		Proxy:                  nil, // never an environment proxy: the rule judges the real destination
		DialContext:            d.DialContext,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
		ReadBufferSize:         1 << 10, // a check reads one small answer and writes one request
		WriteBufferSize:        1 << 10,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.Roots},
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.Address, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", "ServerDock-Check")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := cl.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		days := int(math.Floor(time.Until(resp.TLS.PeerCertificates[0].NotAfter).Hours() / 24))
		res.CertDays = &days
	}
	switch {
	case resp.StatusCode < r.StatusMin || resp.StatusCode > r.StatusMax:
		res.Reason = ReasonStatus
	case r.Word != "":
		found, err := contains(io.LimitReader(resp.Body, maxBody), []byte(r.Word))
		switch {
		case found:
			res.OK = true
		case err != nil:
			return fail(err)
		default:
			res.Reason = ReasonWordMissing
		}
	default:
		res.OK = true
	}
	res.MS = int(time.Since(start) / time.Millisecond)
	return res
}

// contains looks for word in what src gives, through a small window: the page is never kept.
func contains(src io.Reader, word []byte) (bool, error) {
	buf := make([]byte, 4<<10+len(word))
	kept := 0 // the end of the window before, where a word may have started
	for {
		n, err := src.Read(buf[kept:])
		have := kept + n
		if bytes.Contains(buf[:have], word) {
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		kept = min(have, len(word)-1)
		copy(buf, buf[have-kept:have])
	}
}

// reason is the fixed word for a failed request.
func reason(err error) string {
	var dns *net.DNSError
	var cert x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var alert tls.AlertError
	var header tls.RecordHeaderError
	var ne net.Error
	switch {
	case errors.As(err, &cert) && cert.Reason == x509.Expired:
		return ReasonCertificateEnded
	case errors.As(err, &verify), errors.As(err, &alert), errors.As(err, &header):
		return ReasonTLS
	case errors.As(err, &dns):
		return ReasonDNS
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return ReasonTimeout
	case errors.Is(err, syscall.ECONNREFUSED):
		return ReasonRefused
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EADDRNOTAVAIL):
		return ReasonUnreachable
	}
	return ReasonBadResponse
}

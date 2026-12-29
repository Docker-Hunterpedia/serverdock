package movein

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Asking the old route itself (D7): GET / of a host without a login, over a connection to
// the old proxy on this machine.

const (
	askTimeout = 5 * time.Second
	askBytes   = 64 << 10
)

// Ask sends GET https://host/ to addr (the old proxy, on this machine; DNS is not asked):
// the host's name in TLS and in Host, no cookie, no login, no redirect followed. The
// certificate is not checked: only the status counts and nothing secret is sent. A host
// that is not a plain name, a failed handshake and no HTTP answer are all "not answered".
func Ask(ctx context.Context, addr, host string) Answer {
	if !PlainHost(host) {
		return Answer{}
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		TLSClientConfig:        &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, //nolint:gosec // only the status counts
		MaxResponseHeaderBytes: askBytes,
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/", nil)
	if err != nil {
		return Answer{}
	}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return Answer{}
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, askBytes))
	a := Answer{Answered: true, Status: res.StatusCode}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		if u, err := url.Parse(res.Header.Get("Location")); err != nil {
			a.RedirectHost = "?"
		} else if h := strings.ToLower(u.Hostname()); h != "" && h != strings.ToLower(host) {
			a.RedirectHost = "?"
			if PlainHost(h) {
				a.RedirectHost = h
			}
		}
	}
	return a
}

// PlainHost says that s is a host name of letters, digits, hyphens and dots.
func PlainHost(s string) bool {
	if s == "" || len(s) > 253 || s[0] == '.' || s[0] == '-' || strings.Contains(s, "..") {
		return false
	}
	for i := range len(s) {
		if s[i] == '_' || !hostByte(s[i]) {
			return false
		}
	}
	return true
}

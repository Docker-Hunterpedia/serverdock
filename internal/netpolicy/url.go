package netpolicy

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// This file is the URL half of rule 10 (plan 0002, plan 0007 step 1): what a
// user-supplied URL must look like before ServerDock (or BuildKit on its behalf)
// fetches it, and an HTTP client whose every connection, redirects included, goes
// through Policy.Control.

// ErrURL is the refusal of a URL's shape. Its text is fixed: it never echoes the URL,
// which can carry a credential.
var ErrURL = errors.New("netpolicy: the URL must be https://host/path with no user name, password, query or fragment")

// MaxURL bounds a URL ServerDock accepts.
const MaxURL = 512

// CheckHTTPSURL parses raw and accepts only an absolute https URL with a host, an
// optional port and a path: no user info (a credential never travels in a URL), no
// query, no fragment, no control characters, spaces or backslashes. A host that is an
// IP literal must be public by the registries (Public); a name is judged again, by
// address, when it is dialled. The returned URL is the parsed one.
func CheckHTTPSURL(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > MaxURL {
		return nil, ErrURL
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r == '\\' || r > 0x7e {
			return nil, ErrURL
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.Contains(raw, "#") || strings.Contains(raw, "?") {
		return nil, ErrURL
	}
	host := u.Hostname()
	if host == "" {
		return nil, ErrURL
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return nil, ErrURL
		}
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if !Public(a) {
			return nil, ErrNotPublic
		}
	} else if !validHostName(host) {
		return nil, ErrURL
	}
	return u, nil
}

// validHostName accepts a DNS name: labels of letters, digits and hyphens (not at
// either end), at most 63 bytes each and 253 in all, with at least one dot. A name
// with no dot (a bare "localhost" or a LAN short name) is refused: it can only be a
// local name.
func validHostName(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if len(h) == 0 || len(h) > 253 || !strings.Contains(h, ".") {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	switch {
	case h == "localhost" || strings.HasSuffix(h, ".localhost"), strings.HasSuffix(h, ".local"), strings.HasSuffix(h, ".internal"),
		strings.HasSuffix(h, ".invalid"), h == "metadata.google.internal":
		return false
	}
	return true
}

// CheckAll judges every address a name resolved to: there must be at least one, and
// every one must pass Check. A name with one public and one refused answer is refused
// (the fetcher may pick either).
func (p Policy) CheckAll(addrs []netip.Addr) error {
	if len(addrs) == 0 {
		return ErrNotPublic
	}
	for _, a := range addrs {
		if err := p.Check(a); err != nil {
			return err
		}
	}
	return nil
}

// HTTPClient returns a client that can only reach public addresses over https: its
// dialer runs Control on the address being dialled (so DNS rebinding and every
// redirect are judged on the real IP), it ignores proxy environment variables, it
// follows at most 3 redirects and only to https URLs that pass CheckHTTPSURL, and
// timeout bounds each whole request.
func (p Policy) HTTPClient(timeout time.Duration) *http.Client {
	d := p.Dialer(10 * time.Second)
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           d.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("netpolicy: too many redirects")
			}
			if _, err := CheckHTTPSURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}

// SplitHostPort is net.SplitHostPort for a URL host with an optional port: the host
// without brackets and the port ("" when none).
func SplitHostPort(hostport string) (host, port string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	return strings.Trim(hostport, "[]"), ""
}

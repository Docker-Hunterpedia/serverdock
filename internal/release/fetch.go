package release

import (
	"errors"
	"net/url"
	"strings"
	"time"
)

// The address rules of a download of a release, and its limits (plan 0032 D4): HTTPS only,
// plain http only for a loopback host. The download itself is release/httpfetch, apart, so
// that serverdock-host, which downloads with curl (plan 0062), links no HTTP client.

// DefaultBaseURL is GitHub's releases URL. A base URL has the same meaning as install.sh's
// --base-url: the paths of a release are added to it.
const DefaultBaseURL = "https://github.com/Docker-Hunterpedia/serverdock/releases"

const (
	// LimitFetchSmall bounds the manifest and signature downloads; LimitFetchBinary the binary.
	LimitFetchSmall  = 60 * time.Second
	LimitFetchBinary = 20 * time.Minute
)

// IsLoopbackHost reports whether h names this machine, the only host plain http may reach.
func IsLoopbackHost(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }

// ValidateBaseURL accepts https, and http only for localhost, 127.0.0.1 and [::1]. A URL with
// a user name or password, a query or a fragment is refused (and never echoed back). An empty
// s gives def.
func ValidateBaseURL(s, def string) (string, error) {
	if s == "" {
		return strings.TrimRight(def, "/"), nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("--base-url is not a URL with a host")
	}
	if u.User != nil {
		return "", errors.New("--base-url must not hold a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("--base-url must not hold a query or a fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !IsLoopbackHost(u.Hostname()) {
			return "", errors.New("--base-url may use http only for localhost, 127.0.0.1 or [::1]; use https")
		}
	default:
		return "", errors.New("--base-url must be an https URL")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// DownloadURL is base + /latest/download/NAME, or base + /download/vV/NAME (GitHub's layout).
func DownloadURL(base, version, name string) string {
	if version == "" {
		return base + "/latest/download/" + name
	}
	return base + "/download/v" + url.PathEscape(version) + "/" + name
}

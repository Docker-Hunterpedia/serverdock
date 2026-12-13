package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// The download code of a release, shared by `serverdock upgrade` and the agent's own upgrade
// (plan 0032 D4): HTTPS only (plain http only for a loopback host), no redirect from https
// to http, every read capped, and the hash computed while the bytes are written. It knows
// nothing of the command code that calls it.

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

// RedirectPolicy refuses a redirect from https to http (and any other scheme), and more than
// five redirects. A plain-http chain is allowed only between loopback hosts.
func RedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	switch req.URL.Scheme {
	case "https":
		return nil
	case "http":
		for _, v := range via {
			if v.URL.Scheme != "http" {
				return errors.New("refused a redirect from https to http")
			}
		}
		if IsLoopbackHost(req.URL.Hostname()) {
			return nil
		}
	}
	return errors.New("refused a redirect to an address that is not https")
}

// NewClient is the HTTP client of a release download.
func NewClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr, CheckRedirect: RedirectPolicy}
}

// DownloadURL is base + /latest/download/NAME, or base + /download/vV/NAME (GitHub's layout).
func DownloadURL(base, version, name string) string {
	if version == "" {
		return base + "/latest/download/" + name
	}
	return base + "/download/v" + url.PathEscape(version) + "/" + name
}

func lastPart(u string) string {
	if i := strings.LastIndex(u, "/"); i >= 0 {
		return u[i+1:]
	}
	return u
}

// Fetcher downloads release files. HTTP may be nil (NewClient is used); whatever it is, the
// redirect policy is forced, so https never goes to http.
type Fetcher struct {
	HTTP      *http.Client
	UserAgent string
}

func (f Fetcher) client() *http.Client {
	c := *NewClient()
	if f.HTTP != nil {
		c = *f.HTTP
	}
	c.CheckRedirect = RedirectPolicy
	return &c
}

// Get is a GET that returns the response only for a 200.
func (f Fetcher) Get(ctx context.Context, urlStr string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	ua := f.UserAgent
	if ua == "" {
		ua = "serverdock-upgrade"
	}
	req.Header.Set("User-Agent", ua)
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the server answered %d for %s", resp.StatusCode, lastPart(urlStr))
	}
	return resp, nil
}

// FetchSmall downloads at most limit bytes. It reads to limit + 1 and fails on the extra byte.
func (f Fetcher) FetchSmall(ctx context.Context, urlStr string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, LimitFetchSmall)
	defer cancel()
	resp, err := f.Get(ctx, urlStr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", lastPart(urlStr), limit)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%s could not be read: %v", lastPart(urlStr), err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", lastPart(urlStr), limit)
	}
	return b, nil
}

// FetchBinary downloads the program into path (mode 0700, never through a link), reading at
// most size + 1 bytes, and checks the size and the SHA-256 against the manifest.
func (f Fetcher) FetchBinary(ctx context.Context, urlStr, path string, bf File) error {
	ctx, cancel := context.WithTimeout(ctx, LimitFetchBinary)
	defer cancel()
	resp, err := f.Get(ctx, urlStr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength > bf.Size {
		return fmt.Errorf("the program is larger than the %d bytes the manifest lists", bf.Size)
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o700)
	if err != nil {
		return err
	}
	defer out.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, bf.Size+1))
	if err != nil {
		return fmt.Errorf("the program could not be downloaded: %v", err)
	}
	if n != bf.Size {
		if n > bf.Size {
			return fmt.Errorf("the program is larger than the %d bytes the manifest lists", bf.Size)
		}
		return fmt.Errorf("the program is %d bytes, the manifest lists %d (the download was cut off)", n, bf.Size)
	}
	if hex.EncodeToString(h.Sum(nil)) != bf.SHA256 {
		return errors.New("the downloaded program does not have the SHA-256 the signed manifest lists")
	}
	return out.Sync()
}

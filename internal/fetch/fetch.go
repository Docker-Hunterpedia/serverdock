// Package fetch downloads a published list from a fixed address (plan 0040, plan 0059 D2):
// status 200, no redirect, a size cap and a time limit, and error texts that never name
// an address. Nothing here runs at load.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Error is a fixed text that may be shown and stored.
type Error string

func (e Error) Error() string { return string(e) }

// What a source may answer besides the file.
var (
	ErrNotFound    error = Error("the source has not published it")
	ErrNotModified error = Error("not changed")
	ErrTooLarge    error = Error("refused: the file is too large")
)

// Client reaches public addresses only and follows no redirect.
func Client(p netpolicy.Policy, timeout time.Duration) *http.Client {
	c := p.HTTPClient(timeout)
	c.CheckRedirect = NoRedirect
	return c
}

// NoRedirect is a CheckRedirect that follows none.
func NoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Request is one download.
type Request struct {
	URL string
	// IfModifiedSince is a Last-Modified the same source gave before; a 304 is
	// ErrNotModified. No ETag is ever sent back: its value is chosen by the other side,
	// which could know a server by it.
	IfModifiedSince string
	// Max is the most bytes that are read; more are not seen (ask for one more than the
	// largest file that is accepted).
	Max int64
}

// Get hands the body to use and returns the answer's Last-Modified.
func Get(ctx context.Context, c *http.Client, r Request, use func(io.Reader) error) (lastModified string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return "", Error("the request could not be built")
	}
	req.Header.Set("User-Agent", "ServerDock")
	req.Header.Set("Accept-Encoding", "identity") // the cap counts what is read
	if r.IfModifiedSince != "" {
		req.Header.Set("If-Modified-Since", r.IfModifiedSince)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", Error("the source could not be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && r.IfModifiedSince != "":
		return r.IfModifiedSince, ErrNotModified
	case resp.StatusCode == http.StatusNotFound:
		return "", ErrNotFound
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return "", Error("refused: the source answered with a redirect")
	case resp.StatusCode != http.StatusOK:
		return "", Error(fmt.Sprintf("the source answered %d", resp.StatusCode))
	}
	body := &broken{r: io.LimitReader(resp.Body, r.Max)}
	err = use(body)
	if body.broke {
		return "", Error("the download broke off")
	}
	return resp.Header.Get("Last-Modified"), err
}

// broken notes a transport error, whose text names addresses and is never stored.
type broken struct {
	r     io.Reader
	broke bool
}

func (b *broken) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.broke = true
	}
	return n, err
}

// ToTemp downloads into a new file beside the data (0600, never into memory), of at most
// max bytes. The caller renames or removes it.
func ToTemp(ctx context.Context, c *http.Client, r Request, dir string, max int64) (path, lastModified string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", Error("the list could not be stored")
	}
	f, err := os.CreateTemp(dir, TempPattern)
	if err != nil {
		return "", "", Error("the list could not be stored")
	}
	r.Max = max + 1
	lastModified, err = Get(ctx, c, r, func(body io.Reader) error {
		w := &roomy{w: f, dir: dir}
		n, err := io.Copy(w, body)
		switch {
		case n > max:
			return ErrTooLarge
		case errors.Is(err, errFull):
			return errFull
		case err != nil:
			return Error("the list could not be stored")
		}
		return nil
	})
	if cerr := f.Close(); err == nil && cerr != nil {
		err = Error("the list could not be stored")
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", lastModified, err
	}
	return f.Name(), lastModified, nil
}

// TempPattern names the temporary files.
const TempPattern = "download-*.tmp"

// RemoveTemps removes what an ended process left in dir.
func RemoveTemps(dir string) {
	left, _ := filepath.Glob(filepath.Join(dir, TempPattern))
	for _, p := range left {
		_ = os.Remove(p)
	}
}

const (
	// reserve stays free for the apps and the logs.
	reserve   = 64 << 20
	lookEvery = 4 << 20
	errFull   = Error("too little free disk space")
)

// free is the space left for the panel in dir; known false when it cannot be asked.
var free = func(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true
}

// roomy writes while the reserve stays free.
type roomy struct {
	w    io.Writer
	dir  string
	next int // bytes until the disk is looked at again
}

func (r *roomy) Write(p []byte) (int, error) {
	if r.next <= 0 {
		if n, ok := free(r.dir); ok && n < reserve+lookEvery {
			return 0, errFull
		}
		r.next = lookEvery
	}
	r.next -= len(p)
	return r.w.Write(p)
}

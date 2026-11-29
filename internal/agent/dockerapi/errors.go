package dockerapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Typed errors for the statuses callers branch on. Match with errors.Is.
var (
	ErrNotFound    = errors.New("dockerapi: not found")
	ErrConflict    = errors.New("dockerapi: conflict")
	ErrNotModified = errors.New("dockerapi: not modified")
	// ErrDiskFull is a pull that failed because the daemon ran out of space.
	ErrDiskFull = errors.New("dockerapi: no space left on device")
	// ErrLineTooLong is a Docker JSON line over MaxJSONLine.
	ErrLineTooLong = errors.New("dockerapi: JSON line from Docker too long")
)

// maxErrMsg bounds the Docker message kept in an error.
const maxErrMsg = 256

// APIError is a non-success Engine API response. Msg is Docker's message,
// cleaned (it can contain text from a registry or an image) and capped.
type APIError struct {
	Op     string
	Status int
	Msg    string
}

func (e *APIError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("dockerapi: %s: status %d", e.Op, e.Status)
	}
	return fmt.Sprintf("dockerapi: %s: status %d: %s", e.Op, e.Status, e.Msg)
}

// Is maps 404, 409 and 304 to the sentinels, and a "no space left" message to
// ErrDiskFull.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrConflict:
		return e.Status == http.StatusConflict
	case ErrNotModified:
		return e.Status == http.StatusNotModified
	case ErrDiskFull:
		return isNoSpace(e.Msg)
	}
	return false
}

func isNoSpace(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "no space left on device")
}

// newAPIError builds an APIError from a status and the (small) response body;
// op is the request path, cut at the query.
func newAPIError(op string, status int, body []byte) *APIError {
	return newAPIErrorScrub(op, status, body, nil)
}

// newAPIErrorScrub is newAPIError with a scrub that runs on the decoded message
// before it is cleaned and cut: a secret must be removed while it is still
// whole, not after a cut or a clean has changed its bytes.
func newAPIErrorScrub(op string, status int, body []byte, scrub func(string) string) *APIError {
	op, _, _ = strings.Cut(op, "?")
	var m struct {
		Message string `json:"message"`
	}
	msg := ""
	if json.Unmarshal(body, &m) == nil {
		msg = m.Message
	} else {
		msg = string(body)
	}
	if scrub != nil {
		msg = scrub(msg)
	}
	return &APIError{Op: op, Status: status, Msg: agent.CleanText(msg, maxErrMsg)}
}

// statusErr returns nil when st is one of ok, otherwise an *APIError.
func statusErr(op string, st int, body []byte, ok ...int) error {
	for _, o := range ok {
		if st == o {
			return nil
		}
	}
	return newAPIError(op, st, body)
}

// PullError is a pull that Docker reported as failed in its progress stream
// (an `error` or `errorDetail` line, for example "manifest unknown" or "pull
// access denied"). Msg is the registry's text, cleaned and capped: it is what
// the user needs to see.
type PullError struct{ Msg string }

func (e *PullError) Error() string { return "dockerapi: pull: " + e.Msg }

// scrubError removes the secrets that scrub knows from err's text. Typed errors
// keep their type (an *APIError or *PullError is copied with a scrubbed Msg);
// any other error whose text changes becomes a plain error with the scrubbed
// text (callers that branch on a sentinel must scrub before wrapping it).
func scrubError(err error, scrub func(string) string) error {
	if err == nil {
		return nil
	}
	var ae *APIError
	if errors.As(err, &ae) {
		cp := *ae
		cp.Msg = scrub(cp.Msg)
		return &cp
	}
	var pe *PullError
	if errors.As(err, &pe) {
		return &PullError{Msg: scrub(pe.Msg)}
	}
	if msg := err.Error(); scrub(msg) != msg {
		return errors.New(scrub(msg))
	}
	return err
}

// secretForms expands each secret into the forms it can take in an error text:
// as is, cleaned the way CleanText would write it (a tab becomes a space), JSON
// escaped, %q escaped and URL escaped. Values under minScrubLen bytes are
// dropped: they cannot leave a fragment of that size, and removing "1" or "on"
// everywhere would only garble the message. The longest forms come first, so a
// form that contains another is removed whole.
func secretForms(vals []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if len(v) >= minScrubLen && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, v := range vals {
		if len(v) < minScrubLen {
			continue
		}
		add(v)
		add(agent.CleanText(v, len(v)))
		if j, err := json.Marshal(v); err == nil {
			add(string(j[1 : len(j)-1]))
		}
		q := fmt.Sprintf("%q", v)
		add(q[1 : len(q)-1])
		add(url.QueryEscape(v))
		add(url.PathEscape(v))
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// scrubberFor returns a function that removes every form of vals from a text.
func scrubberFor(vals []string) func(string) string {
	forms := secretForms(vals)
	if len(forms) == 0 {
		return func(s string) string { return s }
	}
	return func(s string) string {
		for _, f := range forms {
			s = strings.ReplaceAll(s, f, "[redacted]")
		}
		return s
	}
}

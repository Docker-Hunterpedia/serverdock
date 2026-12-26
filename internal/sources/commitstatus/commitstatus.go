// Package commitstatus posts a commit status to GitLab, Gitea (and Forgejo) or Bitbucket
// Cloud (plan 0038 D). GitHub's statuses go through its app (internal/sources/github).
//
// The token in a request is a secret with write access. It is sent only to the host
// given with it (Bitbucket's API host for bitbucket.org), no redirect is followed, only
// public addresses are dialled, and no error text carries the token or an answer's body.
package commitstatus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// The states a caller names; each host has its own words for them.
const (
	Pending = "pending"
	Running = "running"
	Success = "success"
	Failure = "failure"
	Error   = "error" // stopped before it could succeed or fail
)

const callTimeout = 15 * time.Second

// Status is one commit status. Repo is the path without its leading slash and ".git".
type Status struct {
	Provider, Host, Repo, SHA, Ref, Token string
	State, Description                    string
	URL                                   string // a link for the status; Bitbucket requires one
	Context                               string // the status's name; "" is ServerDock's for a build
}

// Client sends statuses.
type Client struct {
	// Policy builds rule 10's policy for each call (complete false: refused).
	Policy func(ctx context.Context) (netpolicy.Policy, bool, error)
	// HTTP, if set, is used instead of the policy client (tests). Redirects are still
	// not followed.
	HTTP *http.Client
}

var words = map[string]map[string]string{
	"gitlab":    {Pending: "pending", Running: "running", Success: "success", Failure: "failed", Error: "canceled"},
	"gitea":     {Pending: "pending", Running: "pending", Success: "success", Failure: "failure", Error: "error"},
	"bitbucket": {Pending: "INPROGRESS", Running: "INPROGRESS", Success: "SUCCESSFUL", Failure: "FAILED", Error: "STOPPED"},
}

// request is the call for a status: its address, the header that carries the token and
// the body.
func request(s Status) (address, header, value string, body map[string]string, err error) {
	word := words[s.Provider][s.State]
	if word == "" || s.Host == "" || s.Repo == "" || s.Token == "" {
		return "", "", "", nil, errors.New("commit status: not a status that can be sent")
	}
	if _, err := netpolicy.CheckHTTPSURL("https://" + s.Host + "/"); err != nil || strings.ContainsAny(s.Host, "/@?#") {
		return "", "", "", nil, errors.New("commit status: not an allowed host")
	}
	segments := strings.Split(s.Repo, "/")
	for i, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", "", nil, errors.New("commit status: bad repository")
		}
		segments[i] = url.PathEscape(seg)
	}
	sha := url.PathEscape(s.SHA)
	desc := agent.CleanText(s.Description, 140)
	switch s.Provider {
	case "gitlab":
		body = map[string]string{"state": word, "name": cmp.Or(s.Context, "ServerDock"), "description": desc, "ref": s.Ref}
		if s.URL != "" && len(s.URL) <= 255 {
			body["target_url"] = s.URL
		}
		return "https://" + s.Host + "/api/v4/projects/" + url.PathEscape(s.Repo) + "/statuses/" + sha, "PRIVATE-TOKEN", s.Token, body, nil
	case "gitea":
		if len(segments) != 2 {
			return "", "", "", nil, errors.New("commit status: bad repository")
		}
		body = map[string]string{"state": word, "context": cmp.Or(s.Context, "ServerDock"), "description": desc}
		if s.URL != "" {
			body["target_url"] = s.URL
		}
		return "https://" + s.Host + "/api/v1/repos/" + strings.Join(segments, "/") + "/statuses/" + sha, "Authorization", "token " + s.Token, body, nil
	}
	// Bitbucket Cloud: the repository is on bitbucket.org, the API on api.bitbucket.org.
	if s.Host != "bitbucket.org" || len(segments) != 2 || s.URL == "" {
		return "", "", "", nil, errors.New("commit status: Bitbucket needs a bitbucket.org repository and a link")
	}
	body = map[string]string{"state": word, "key": "ServerDock", "name": "ServerDock", "description": desc, "url": s.URL}
	return "https://api.bitbucket.org/2.0/repositories/" + strings.Join(segments, "/") + "/commit/" + sha + "/statuses/build", "Authorization", "Bearer " + s.Token, body, nil
}

func (c *Client) client(ctx context.Context) (*http.Client, error) {
	var hc http.Client
	if c.HTTP != nil {
		hc = *c.HTTP
	} else {
		if c.Policy == nil {
			return nil, errors.New("commit status: the outbound-address policy is not wired")
		}
		p, complete, err := c.Policy(ctx)
		if err != nil || !complete {
			return nil, errors.New("commit status: this server's networks could not be read, so the host's address could not be checked")
		}
		hc = *p.HTTPClient(callTimeout)
	}
	// A redirect would carry the token to an address nobody chose.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &hc, nil
}

// Send posts one status.
func (c *Client) Send(ctx context.Context, s Status) error {
	address, header, value, body, err := request(s)
	if err != nil {
		return err
	}
	hc, err := c.client(ctx)
	if err != nil {
		return err
	}
	defer hc.CloseIdleConnections()
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(raw))
	if err != nil {
		return errors.New("commit status: the request could not be made")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ServerDock")
	req.Header.Set(header, value)
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("commit status: %s did not answer", s.Host)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("commit status: %s answered %d", s.Host, resp.StatusCode)
	}
	return nil
}

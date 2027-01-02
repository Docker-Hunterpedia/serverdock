// Package gitrefs asks a Git host two things (plan 0066): the newest commit of some
// branches of a repository (the Git protocol, version 2, "ls-refs", over HTTPS) and the
// host's fixed id of that repository (its API).
//
// The token of a request is a secret. It goes only to the host it is stored for, no
// redirect is followed, and every failure is one of the errors below: no text of an
// answer, and no address, leaves this package.
package gitrefs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// The ways a question fails.
var (
	// ErrMoved: the host answered with a redirect. What it points at is not looked at.
	ErrMoved = errors.New("the repository has moved")
	// ErrNoAnswer: no connection, no answer in time, or a failure of the host.
	ErrNoAnswer = errors.New("no answer")
	// ErrBusy: the host asks to wait.
	ErrBusy = errors.New("the host asks to wait")
	// ErrRefused: 401 or 403, about this repository.
	ErrRefused = errors.New("the token was refused")
	// ErrNotFound: 404.
	ErrNotFound = errors.New("not found")
	// ErrBadAnswer: an answer that is cut, too long or not what was asked for.
	ErrBadAnswer = errors.New("the answer could not be read")
)

// HostDown reports an error after which the rest of the host is not asked.
func HostDown(err error) bool { return errors.Is(err, ErrNoAnswer) || errors.Is(err, ErrBusy) }

const (
	// Timeout bounds one request.
	Timeout = 10 * time.Second
	// maxAnswer bounds an answer after unpacking, headers and body together.
	maxAnswer = 1 << 20
)

// do sends one request and returns the body of a 200. The client follows no redirect.
func do(ctx context.Context, hc *http.Client, req *http.Request) ([]byte, error) {
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req.Header.Set("User-Agent", "git/2.0 ServerDock")
	resp, err := c.Do(req.WithContext(ctx))
	if err != nil {
		return nil, ErrNoAnswer
	}
	defer func() { _ = resp.Body.Close() }()
	switch code := resp.StatusCode; {
	case code == http.StatusOK:
	case code >= 300 && code < 400:
		return nil, ErrMoved
	case code == http.StatusTooManyRequests || code == http.StatusForbidden && resp.Header.Get("Retry-After") != "":
		return nil, ErrBusy
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return nil, ErrRefused
	case code == http.StatusNotFound || code == http.StatusGone:
		return nil, ErrNotFound
	case code >= 500:
		return nil, ErrNoAnswer
	default:
		return nil, ErrBadAnswer
	}
	left := maxAnswer
	for name, values := range resp.Header {
		for _, v := range values {
			left -= len(name) + len(v)
		}
	}
	if left <= 0 {
		return nil, ErrBadAnswer
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(left)+1))
	if err != nil || len(data) > left {
		return nil, ErrBadAnswer
	}
	return data, nil
}

// pkt is one line of the Git protocol: four hex digits of its length, itself included.
func pkt(b *bytes.Buffer, line string) {
	n := strconv.FormatInt(int64(len(line)+4), 16)
	b.WriteString("0000"[len(n):] + n + line)
}

// Refs asks for the newest commit of each branch of repo. user and token are the fetch
// credential, both empty for none. A branch that the answer does not name exists no
// longer. The address is repo.FetchURL(); a host that does not know that form, or
// redirects it, is asked once more under the saved one, and that answer counts. ErrMoved
// means that the FetchURL() form was redirected and the saved one did not answer.
func Refs(ctx context.Context, hc *http.Client, repo build.Repo, user, token string, branches []string) (map[string]string, error) {
	fetch, saved := repo.FetchURL(), strings.TrimSuffix(repo.URL, "/")
	out, err := lsRefs(ctx, hc, fetch, user, token, branches)
	if saved == fetch || !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrMoved) {
		return out, err
	}
	again, aerr := lsRefs(ctx, hc, saved, user, token, branches)
	switch {
	case aerr == nil:
		return again, nil
	case errors.Is(err, ErrMoved):
		return nil, ErrMoved
	}
	// A redirect of the saved form only adds ".git" again: that is not a move.
	return nil, err
}

func lsRefs(ctx context.Context, hc *http.Client, address, user, token string, branches []string) (map[string]string, error) {
	var body bytes.Buffer
	pkt(&body, "command=ls-refs\n")
	body.WriteString("0001") // the delimiter before the arguments
	wanted := map[string]string{}
	for _, b := range branches {
		if build.ValidBranch(b) != nil {
			continue
		}
		wanted["refs/heads/"+b] = b
		pkt(&body, "ref-prefix refs/heads/"+b+"\n")
	}
	body.WriteString("0000")
	if len(wanted) == 0 { // without a prefix the host would list every ref
		return map[string]string{}, nil
	}
	data, err := uploadPack(ctx, hc, address, user, token, body.Bytes())
	if err != nil {
		return nil, err
	}
	return parseRefs(data, wanted)
}

// uploadPack sends one command of the protocol's version 2.
func uploadPack(ctx context.Context, hc *http.Client, address, user, token string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(http.MethodPost, address+"/git-upload-pack", bytes.NewReader(body))
	if err != nil {
		return nil, ErrBadAnswer
	}
	req.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	req.Header.Set("Accept", "application/x-git-upload-pack-result")
	req.Header.Set("Git-Protocol", "version=2")
	if token != "" {
		req.SetBasicAuth(user, token)
	}
	return do(ctx, hc, req)
}

// parseRefs reads an ls-refs answer: lines "<commit> <ref>", then the end mark. Without
// the end mark it is no answer.
func parseRefs(data []byte, wanted map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for {
		if len(data) < 4 {
			return nil, ErrBadAnswer
		}
		n, err := strconv.ParseUint(string(data[:4]), 16, 16)
		if err != nil {
			return nil, ErrBadAnswer
		}
		if n == 0 {
			return out, nil
		}
		if n < 4 || int(n) > len(data) {
			return nil, ErrBadAnswer
		}
		line := strings.TrimSuffix(string(data[4:n]), "\n")
		data = data[n:]
		if strings.HasPrefix(line, "ERR ") {
			return nil, ErrBadAnswer
		}
		commit, rest, _ := strings.Cut(line, " ")
		ref, _, _ := strings.Cut(rest, " ")
		branch, ok := wanted[ref]
		if !ok {
			continue // another ref with the same beginning
		}
		if build.ValidCommit(commit) != nil {
			return nil, ErrBadAnswer
		}
		out[branch] = commit
	}
}

// Identity is what a host says a repository is: its fixed id and its path now.
type Identity struct {
	ID   string
	Path string // "owner/name"
}

// Lookup asks the API of a GitLab, Gitea or Bitbucket host for the repository's fixed id.
// token is the app's status token, "" for none.
func Lookup(ctx context.Context, hc *http.Client, provider string, repo build.Repo, token string) (Identity, error) {
	path := RepoPath(repo)
	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	host := repo.HostKey()
	var address, header, value string
	switch provider {
	case "gitlab":
		address, header, value = "https://"+host+"/api/v4/projects/"+url.PathEscape(path), "PRIVATE-TOKEN", token
	case "gitea":
		address, header, value = "https://"+host+"/api/v1/repos/"+strings.Join(segments, "/"), "Authorization", "token "+token
	case "bitbucket":
		// The one host whose API is under another name; its token is stored for bitbucket.org.
		if host != "bitbucket.org" {
			return Identity{}, ErrNotFound
		}
		address, header, value = "https://api.bitbucket.org/2.0/repositories/"+strings.Join(segments, "/"), "Authorization", "Bearer "+token
	default:
		return Identity{}, ErrNotFound
	}
	req, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return Identity{}, ErrBadAnswer
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set(header, value)
	}
	data, err := do(ctx, hc, req)
	if err != nil {
		return Identity{}, err
	}
	var a struct {
		ID       int64  `json:"id"`
		UUID     string `json:"uuid"`
		FullName string `json:"full_name"`
		PathNS   string `json:"path_with_namespace"`
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return Identity{}, ErrBadAnswer
	}
	out := Identity{Path: a.FullName}
	switch provider {
	case "bitbucket":
		out.ID = a.UUID
	case "gitlab":
		out.Path = a.PathNS
		fallthrough
	default:
		if a.ID > 0 {
			out.ID = strconv.FormatInt(a.ID, 10)
		}
	}
	if out.ID == "" || len(out.ID) > 64 || out.Path == "" {
		return Identity{}, ErrBadAnswer
	}
	return out, nil
}

// RepoPath is a repository's path as hosts name it: "owner/name".
func RepoPath(repo build.Repo) string {
	return strings.TrimSuffix(strings.Trim(repo.Path, "/"), ".git")
}

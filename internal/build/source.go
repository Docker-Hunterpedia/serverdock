// Package build runs Dockerfile builds from git repositories on an on-demand,
// capped, rootless BuildKit container (plan 0007, ADR 0021). It is local-only by
// construction: it talks to this host's Docker through the typed client.
//
// Nothing here runs at package load or while no build runs: the BuildKit container
// is started by the first build, and one timer (the idle stop) exists only while it
// runs.
package build

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Errors of the input checks. Their texts are fixed and never echo the input.
var (
	ErrRepoURL    = errors.New("the repository URL must be https://host/owner/repo (no user name, token, query or fragment)")
	ErrBranch     = errors.New("the branch name is not valid (letters, digits, '.', '_', '-' and '/'; no '..', no leading '-' or '/')")
	ErrPath       = errors.New("the path must be relative inside the repository (letters, digits, '.', '_', '-' and '/'; no '..', no leading '-' or '/')")
	ErrCommit     = errors.New("the commit must be 40 lowercase hex characters")
	ErrGitHubRepo = errors.New("the GitHub repository must be owner/name")
)

// Repo is a checked repository URL.
type Repo struct {
	URL  string // the URL as given, checked
	Host string // lowercase host name or IP literal, no brackets
	Port string // "" for 443
	Path string // "/owner/repo(.git)"
}

// FetchURL is the URL BuildKit fetches: the checked URL with ".git" added when the
// user left it out. BuildKit only treats an https URL as a git repository when it ends
// in .git; without it, it downloads the URL as a plain file (GitHub's HTML page) and
// fails with "dockerfile line greater than max allowed size". URL keeps what the user
// typed, for display.
func (r Repo) FetchURL() string {
	u := strings.TrimSuffix(r.URL, "/")
	if !strings.HasSuffix(u, ".git") {
		u += ".git"
	}
	return u
}

// authority is the host of FetchURL exactly as BuildKit reads it, with its port and its
// spelling. BuildKit looks for the credential under this name and sends none when it differs.
func (r Repo) authority() string {
	u, err := url.Parse(r.URL)
	if err != nil {
		return r.Host
	}
	return u.Host
}

// HostKey is the host with its port as git credentials are keyed ("gitlab.example.com:8443").
func (r Repo) HostKey() string {
	if r.Port == "" || r.Port == "443" {
		return r.Host
	}
	return r.Host + ":" + r.Port
}

var (
	pathRe   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`) })
	branchRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`) })
	ghPartRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,99})$`) })
	commitRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{40}$`) })
	repoPath = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^/[A-Za-z0-9._~-]+(?:/[A-Za-z0-9._~-]+)*/?$`) })
)

// ParseRepoURL checks a repository URL: rule 10's URL shape (https, no user info,
// query or fragment; an IP literal must be public) and a path of plain segments
// with no "..". The check of the addresses the host resolves to happens just before
// each build, inside BuildKit's network namespace (Precheck).
func ParseRepoURL(raw string) (Repo, error) {
	u, err := netpolicy.CheckHTTPSURL(raw)
	if err != nil {
		return Repo{}, ErrRepoURL
	}
	return repoFrom(u)
}

func repoFrom(u *url.URL) (Repo, error) {
	p := u.EscapedPath()
	if p != u.Path || !repoPath().MatchString(p) || strings.Count(p, "/") < 2 {
		return Repo{}, ErrRepoURL
	}
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if seg == "." || seg == ".." || strings.HasPrefix(seg, "-") {
			return Repo{}, ErrRepoURL
		}
	}
	return Repo{URL: u.String(), Host: strings.ToLower(u.Hostname()), Port: u.Port(), Path: p}, nil
}

// ValidBranch checks a branch name: a safe subset of git's ref rules. It can never
// start with '-' (an option) and never holds ':' or '#' (BuildKit's git URL
// fragment syntax uses both).
func ValidBranch(b string) error {
	if !branchRe().MatchString(b) || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.HasSuffix(b, ".") || strings.HasSuffix(b, ".lock") || strings.Contains(b, "..") || strings.Contains(b, "//") ||
		strings.Contains(b, "/.") || strings.HasPrefix(b, ".") || b == "HEAD" || strings.HasPrefix(b, "refs/") {
		return ErrBranch
	}
	return nil
}

// ValidPath checks a Dockerfile path or context directory: relative, plain segments,
// no "..". empty is allowed only when allowEmpty (the repository root).
func ValidPath(p string, allowEmpty bool) error {
	if p == "" && allowEmpty {
		return nil
	}
	if !pathRe().MatchString(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") || strings.Contains(p, "//") {
		return ErrPath
	}
	for _, seg := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, "-") {
			return ErrPath
		}
	}
	return nil
}

// ValidCommit checks a full commit id.
func ValidCommit(c string) error {
	if !commitRe().MatchString(c) {
		return ErrCommit
	}
	return nil
}

// ValidGitHubRepo checks owner/name and returns it lowercase.
func ValidGitHubRepo(s string) (string, error) {
	owner, name, ok := strings.Cut(s, "/")
	if !ok || !ghPartRe().MatchString(owner) || !ghPartRe().MatchString(name) || strings.HasSuffix(name, ".git") || name == "." || name == ".." {
		return "", ErrGitHubRepo
	}
	return strings.ToLower(owner + "/" + name), nil
}

package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// GitLab, Gitea (and Forgejo) and Bitbucket Cloud deliveries (plan 0038 D). A webhook
// accepts one provider's deliveries only and reads that provider's headers only (Gitea
// also sends GitHub's and Gogs's). None of these proofs covers the delivery id, so the
// hash of the body is remembered beside the id.

// The providers of a webhook (webhooks.provider).
const (
	ProviderGeneric   = "generic"
	ProviderGitLab    = "gitlab"
	ProviderGitea     = "gitea"
	ProviderBitbucket = "bitbucket"
)

const (
	// ProviderReplayTTL is how long a provider delivery is remembered.
	ProviderReplayTTL = 72 * time.Hour
	// ProviderQuota is the rows of one provider webhook: two a delivery, so as many
	// deliveries as HookQuota.
	ProviderQuota = 2 * HookQuota
)

var skipRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?i)\[(skip ci|ci skip|no ci|skip deploy)\]`) })

// SkipsBuild reports whether a head commit's message asks for no build.
func SkipsBuild(message string) bool { return skipRe().MatchString(message) }

// proven checks a delivery's proof in constant time and returns its delivery id. Every
// provider does one HMAC over the body (GitLab's proof is not one, and its result is
// thrown away), so a refusal costs the same whichever hook was named.
func proven(provider string, secret []byte, h http.Header, body []byte) (delivery string, ok bool) {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	sum := hex.EncodeToString(m.Sum(nil))
	switch provider {
	case ProviderGitea:
		return h.Get("X-Gitea-Delivery"), hmac.Equal([]byte(sum), []byte(h.Get("X-Gitea-Signature")))
	case ProviderBitbucket:
		return h.Get("X-Request-UUID"), hmac.Equal([]byte("sha256="+sum), []byte(h.Get("X-Hub-Signature")))
	case ProviderGitLab:
		// The secret itself, compared through its hash so the length says nothing.
		want, got := sha256.Sum256(secret), sha256.Sum256([]byte(h.Get("X-Gitlab-Token")))
		delivery = h.Get("Idempotency-Key")
		if delivery == "" {
			delivery = h.Get("webhook-id")
		}
		return delivery, subtle.ConstantTimeCompare(want[:], got[:]) == 1
	}
	return "", false
}

// pushed is a push as the providers' payloads say it.
type pushed struct {
	repo    string // host[:port]/path of the repository, as repoKey writes it
	commit  string // the branch's new head; "" when there is nothing to build
	message string // the head commit's message
}

var commitRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{40}$`) })

const zeroCommit = "0000000000000000000000000000000000000000"

// repoKey is the host and path of a repository address, the form two of them are
// compared in: the scheme, a default port, a trailing slash and ".git" say nothing.
func repoKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.TrimSuffix(strings.TrimSuffix(u.Host, ":443"), ":80")
	path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if path == "" {
		return ""
	}
	return strings.ToLower(host + "/" + path)
}

// readPush reads a provider's push event of branch. ok false: not a push event, so
// nothing to read.
func readPush(provider, branch string, h http.Header, body []byte) (p pushed, ok bool, err error) {
	type commit struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	ref := "refs/heads/" + branch
	bad := errors.New("webhook: the push event could not be read")
	switch provider {
	case ProviderGitea:
		if h.Get("X-Gitea-Event") != "push" {
			return p, false, nil
		}
		var in struct {
			Ref   string   `json:"ref"`
			After string   `json:"after"`
			Head  commit   `json:"head_commit"`
			All   []commit `json:"commits"`
			Repo  struct {
				CloneURL string `json:"clone_url"`
				HTMLURL  string `json:"html_url"`
			} `json:"repository"`
		}
		if json.Unmarshal(body, &in) != nil {
			return p, false, bad
		}
		p.repo = repoKey(in.Repo.CloneURL)
		if p.repo == "" {
			p.repo = repoKey(in.Repo.HTMLURL)
		}
		if in.Ref == ref {
			p.commit, p.message = in.After, in.Head.Message
			for _, c := range in.All {
				if p.message == "" && c.ID == in.After {
					p.message = c.Message
				}
			}
		}
	case ProviderGitLab:
		if h.Get("X-Gitlab-Event") != "Push Hook" {
			return p, false, nil
		}
		var in struct {
			Kind    string   `json:"object_kind"`
			Ref     string   `json:"ref"`
			After   string   `json:"after"`
			All     []commit `json:"commits"`
			Project struct {
				GitURL string `json:"git_http_url"`
				WebURL string `json:"web_url"`
			} `json:"project"`
		}
		if json.Unmarshal(body, &in) != nil {
			return p, false, bad
		}
		p.repo = repoKey(in.Project.GitURL)
		if p.repo == "" {
			p.repo = repoKey(in.Project.WebURL)
		}
		if in.Kind == "push" && in.Ref == ref {
			p.commit = in.After
			for _, c := range in.All {
				if c.ID == in.After {
					p.message = c.Message
				}
			}
		}
	case ProviderBitbucket:
		if h.Get("X-Event-Key") != "repo:push" {
			return p, false, nil
		}
		var in struct {
			Push struct {
				Changes []struct {
					New *struct {
						Type   string `json:"type"`
						Name   string `json:"name"`
						Target struct {
							Hash    string `json:"hash"`
							Message string `json:"message"`
						} `json:"target"`
					} `json:"new"` // null: the branch was deleted
				} `json:"changes"`
			} `json:"push"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if json.Unmarshal(body, &in) != nil {
			return p, false, bad
		}
		p.repo = repoKey("https://bitbucket.org/" + in.Repo.FullName)
		for _, c := range in.Push.Changes {
			if c.New != nil && c.New.Type == "branch" && c.New.Name == branch {
				p.commit, p.message = c.New.Target.Hash, c.New.Target.Message
			}
		}
	default:
		return p, false, nil
	}
	if !commitRe().MatchString(p.commit) || p.commit == zeroCommit {
		p.commit = ""
	}
	return p, true, nil
}

// provider verifies a delivery of GitLab, Gitea or Bitbucket. A verified repeat, another
// event, repository or branch and a skipped commit all answer with no call.
func (r *Resolver) provider(ctx context.Context, publicID, provider string, secret []byte, known bool, project, service string, h http.Header, body []byte, now time.Time) ([]Call, error) {
	delivery, ok := proven(provider, secret, h, body)
	if !ok || !known || len(delivery) < 8 || len(delivery) > 64 {
		return nil, ErrUnauthorized
	}
	sum := sha256.Sum256(body)
	err := r.Cache.AddAll(ctx, "hook:"+publicID, []string{"body:" + hex.EncodeToString(sum[:]), "id:" + delivery}, ProviderReplayTTL, ProviderQuota, now)
	if errors.Is(err, ErrUnauthorized) {
		return nil, nil // a repeat of a verified delivery: GitLab switches a hook off after refusals
	}
	if err != nil {
		return nil, err
	}
	r.used(ctx, publicID, now)
	var repoURL, branch string
	err = r.DB.R.QueryRowContext(ctx, `SELECT g.repo_url, g.branch FROM webhooks w JOIN git_sources g ON g.service_id = w.service_id WHERE w.public_id = ?`, publicID).Scan(&repoURL, &branch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, ok, err := readPush(provider, branch, h, body)
	if err != nil || !ok || p.commit == "" || p.repo == "" || p.repo != repoKey(repoURL) || SkipsBuild(p.message) {
		return nil, err
	}
	return []Call{buildCall(publicID, project, service, p.commit)}, nil
}

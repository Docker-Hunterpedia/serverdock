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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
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

// Ignored says why a verified delivery starts nothing. Its text is one of the fixed
// reasons below, told only to a sender whose proof held.
type Ignored string

func (i Ignored) Error() string { return "webhook: " + string(i) }

// The reasons a verified delivery is ignored.
const (
	IgnoredRepeat     Ignored = "already received"
	IgnoredRepository Ignored = "another repository"
	IgnoredBranch     Ignored = "another branch"
	IgnoredSkipped    Ignored = "skipped by the commit message"
)

// pushed is a push as the providers' payloads say it.
type pushed struct {
	repo    string // host[:port]/path of the repository, as repoKey writes it
	commit  string // the branch's new head; "" when there is nothing to build
	other   bool   // the push is of another branch, or of a tag
	message string // the head commit's message
	// id is the host's fixed id of the repository (plan 0066), "" when the event has none.
	id string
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
				ID       int64  `json:"id"`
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
		p.id = numberID(in.Repo.ID)
		p.other = in.Ref != ref
		if !p.other {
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
				ID     int64  `json:"id"`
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
		p.id = numberID(in.Project.ID)
		p.other = in.Ref != ref
		if in.Kind == "push" && !p.other {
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
				UUID     string `json:"uuid"`
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if json.Unmarshal(body, &in) != nil {
			return p, false, bad
		}
		p.repo = repoKey("https://bitbucket.org/" + in.Repo.FullName)
		if len(in.Repo.UUID) <= 64 {
			p.id = in.Repo.UUID
		}
		mine := false
		for _, c := range in.Push.Changes {
			switch {
			case c.New == nil:
			case c.New.Type == "branch" && c.New.Name == branch:
				mine, p.commit, p.message = true, c.New.Target.Hash, c.New.Target.Message
			default:
				p.other = true
			}
		}
		p.other = p.other && !mine
	default:
		return p, false, nil
	}
	if !commitRe().MatchString(p.commit) || p.commit == zeroCommit {
		p.commit = ""
	}
	return p, true, nil
}

// numberID is a host's numeric id as it is kept.
func numberID(n int64) string {
	if n <= 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

// provider verifies a delivery of GitLab, Gitea or Bitbucket. A verified repeat, another
// repository or branch and a skipped commit answer with no call and an Ignored reason;
// another event or a deleted branch with neither.
func (r *Resolver) provider(ctx context.Context, publicID, provider string, secret []byte, known bool, project, service string, h http.Header, body []byte, now time.Time) ([]Call, error) {
	delivery, ok := proven(provider, secret, h, body)
	if !ok || !known || len(delivery) < 8 || len(delivery) > 64 {
		return nil, ErrUnauthorized
	}
	// Read before the delivery is remembered: a failure here leaves it to be sent again.
	var repoURL, branch string
	err := r.DB.R.QueryRowContext(ctx, `SELECT g.repo_url, g.branch FROM webhooks w JOIN git_sources g ON g.service_id = w.service_id WHERE w.public_id = ?`, publicID).Scan(&repoURL, &branch)
	noSource := errors.Is(err, sql.ErrNoRows)
	if err != nil && !noSource {
		return nil, err
	}
	sum := sha256.Sum256(body)
	source, ids := "hook:"+publicID, []string{"body:" + hex.EncodeToString(sum[:]), "id:" + delivery}
	err = r.Cache.AddAll(ctx, source, ids, ProviderReplayTTL, ProviderQuota, now)
	if errors.Is(err, ErrUnauthorized) {
		return nil, IgnoredRepeat // not a refusal: GitLab switches a hook off after those
	}
	if err != nil {
		return nil, err
	}
	r.used(ctx, publicID, now)
	if noSource {
		return nil, nil
	}
	p, ok, err := readPush(provider, branch, h, body)
	if err == nil && ok && p.repo != "" && p.repo == repoKey(repoURL) {
		if werr := r.learn(ctx, publicID, repoURL, branch, p, now); werr != nil {
			return nil, werr
		}
	}
	switch {
	case err != nil || !ok:
		return nil, err
	case p.repo == "" || p.repo != repoKey(repoURL):
		return nil, IgnoredRepository
	case p.other:
		return nil, IgnoredBranch
	case p.commit == "":
		return nil, nil
	case SkipsBuild(p.message):
		return nil, IgnoredSkipped
	}
	call := buildCall(publicID, project, service, p.commit)
	call.Forget = refusedDelivery(r.Cache, source, ids, now)
	return []Call{call}, nil
}

// learn writes what a verified push of this repository says (plan 0066), also one that
// starts nothing: the repository's fixed id, and for a commit of the branch that pushes
// reach the app (E1). A commit that asks for no build is handled: no later start builds
// it. Written only while the app still has that address and branch.
func (r *Resolver) learn(ctx context.Context, publicID, repoURL, branch string, p pushed, now time.Time) error {
	return r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		const app = ` WHERE service_id = (SELECT service_id FROM webhooks WHERE public_id = ?1) AND repo_url = ?2`
		if p.id != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE git_sources SET repo_id = ?3, repo_warning = NULL, repo_warning_at = NULL`+app+
				` AND (repo_id IS NOT ?3 OR repo_warning IS NOT NULL)`, publicID, repoURL, p.id); err != nil {
				return err
			}
		}
		if p.other || p.commit == "" {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE git_sources SET push_proven_at = ?3, seen_sha = CASE WHEN ?4 THEN ?5 ELSE seen_sha END`+app+` AND branch = ?6`,
			publicID, repoURL, jobs.FormatTime(now), SkipsBuild(p.message), p.commit, branch)
		return err
	})
}

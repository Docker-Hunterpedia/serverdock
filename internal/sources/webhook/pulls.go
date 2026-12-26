package webhook

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Pull request events (plan 0045, A2). The readers turn a provider's payload into the few
// facts previews.event needs, and nothing later reads the payload again. Proof first: a
// reader is called only after it.

// The actions of a pull request that count. Every other one is not read further.
const (
	PullOpened   = "opened"
	PullReopened = "reopened"
	PullUpdated  = "updated" // a new commit
	PullClosed   = "closed"  // closed or merged
)

// PullTimeLayout is how PullInput.UpdatedAt and previews.event_at are written (0004), so
// two of them compare as text.
const PullTimeLayout = "2006-01-02T15:04:05.000Z"

// PullAction is the action a verified delivery asks for.
const PullAction = "previews.event"

// maxPullNumber is the largest number previews.number holds.
const maxPullNumber = 999999999

// PullInput is the input of previews.event.
type PullInput struct {
	Project  string `json:"project"`
	Provider string `json:"provider"`
	Number   int    `json:"number"`
	Action   string `json:"action"`
	// Fork: the branch is in another repository, or the author is a bot.
	Fork    bool   `json:"fork"`
	HeadRef string `json:"head_ref"`
	HeadSHA string `json:"head_sha"`
	// UpdatedAt is the provider's own time of the pull request, in PullTimeLayout.
	UpdatedAt string `json:"updated_at"`
	// Repo says which repository the event is about: owner/name in lowercase for GitHub,
	// host/path for the others (RepoKey). previews.event compares it with the settings it
	// writes under, which may have changed since the proof.
	Repo         string `json:"repo"`
	Installation int64  `json:"installation,omitempty"` // GitHub only
	// Deliveries are what a repeat of this delivery would be recognised by.
	Deliveries []string `json:"deliveries"`
}

// Validate implements actions.Validator.
func (in PullInput) Validate() error {
	bad := errors.New("the pull request event is not valid")
	switch {
	case in.Project == "" || len(in.Project) > 30,
		in.Provider != "github" && in.Provider != ProviderGitLab && in.Provider != ProviderGitea,
		in.Number < 1 || in.Number > maxPullNumber,
		in.Repo == "" || len(in.Repo) > 512,
		in.Action != PullOpened && in.Action != PullReopened && in.Action != PullUpdated && in.Action != PullClosed,
		!commitRe().MatchString(in.HeadSHA) || in.HeadSHA == zeroCommit,
		len(in.HeadRef) > 255 || in.HeadRef != agent.CleanText(in.HeadRef, 255),
		!in.Fork && build.ValidBranch(in.HeadRef) != nil,
		len(in.Deliveries) < 1 || len(in.Deliveries) > 2:
		return bad
	}
	if t, err := time.Parse(PullTimeLayout, in.UpdatedAt); err != nil || t.UTC().Format(PullTimeLayout) != in.UpdatedAt {
		return bad
	}
	for _, d := range in.Deliveries {
		if len(d) < 8 || len(d) > 80 {
			return bad
		}
	}
	return nil
}

// Pull is what a reader takes from a payload.
type Pull struct {
	PullInput // all but Project, Provider and Deliveries
}

// RepoKey is the form two repository addresses are compared in.
func RepoKey(raw string) string { return repoKey(raw) }

// DeliveryIDs are what a repeat of a delivery is recognised by: its id, and the hash of
// its body, because no provider's proof covers the id.
func DeliveryIDs(delivery string, body []byte) []string {
	sum := sha256.Sum256(body)
	return []string{"id:" + delivery, "body:" + hex.EncodeToString(sum[:])}
}

var errPullEvent = errors.New("webhook: the pull request event could not be read")

// pullTime writes a provider's time in PullTimeLayout. GitLab writes it in more than one way.
func pullTime(s string) (string, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			// "MST" takes any abbreviation as UTC+0, so only UTC is taken in that form.
			if strings.HasSuffix(layout, "MST") && !strings.HasSuffix(s, " UTC") {
				return "", false
			}
			if t.Year() < 2000 || t.Year() > 9999 {
				return "", false
			}
			return t.UTC().Format(PullTimeLayout), true
		}
	}
	return "", false
}

// finish checks the facts a reader found and writes them in one form. A pull request with
// no usable commit, number or time is not read; nor is an own branch whose name git would
// not take, since nothing could be fetched.
func (p *Pull) finish(updatedAt string) error {
	at, ok := pullTime(updatedAt)
	if !ok || p.Number < 1 || p.Number > maxPullNumber || !commitRe().MatchString(p.HeadSHA) || p.HeadSHA == zeroCommit {
		return errPullEvent
	}
	p.UpdatedAt = at
	p.HeadRef = agent.CleanText(p.HeadRef, 255)
	if !p.Fork && build.ValidBranch(p.HeadRef) != nil {
		return errPullEvent
	}
	return nil
}

// botBranch and botName are how a bot is told from a person where the provider names no
// such field (GitLab, Gitea).
func botBranch(ref string) bool {
	return strings.HasPrefix(ref, "dependabot/") || strings.HasPrefix(ref, "renovate/")
}

// tokenBotRe is the name GitLab gives the user of a project's or group's access token,
// for example project_123_bot_4ffca233.
var tokenBotRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(project|group)_[0-9]+_bot`) })

func botName(names ...string) bool {
	for _, n := range names {
		if n = strings.ToLower(n); strings.HasSuffix(n, "bot") || tokenBotRe().MatchString(n) {
			return true
		}
	}
	return false
}

// ReadGitHubPull reads the body of a pull_request event. ok false: an action that does not
// count, so nothing is read further or written.
func ReadGitHubPull(body []byte) (p Pull, ok bool, err error) {
	type repo struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	}
	var in struct {
		Action string `json:"action"`
		PR     struct {
			Number    int    `json:"number"`
			UpdatedAt string `json:"updated_at"`
			User      struct {
				Type string `json:"type"`
			} `json:"user"`
			Head struct {
				Ref  string `json:"ref"`
				SHA  string `json:"sha"`
				Repo *repo  `json:"repo"` // null: the fork was deleted
			} `json:"head"`
			Base struct {
				Repo *repo `json:"repo"`
			} `json:"base"`
		} `json:"pull_request"`
		Repo         repo `json:"repository"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if json.Unmarshal(body, &in) != nil {
		return p, false, errPullEvent
	}
	switch in.Action {
	case "opened":
		p.Action = PullOpened
	case "reopened":
		p.Action = PullReopened
	case "synchronize":
		p.Action = PullUpdated
	case "closed":
		p.Action = PullClosed
	default:
		return p, false, nil
	}
	pr := in.PR
	if pr.Base.Repo == nil || pr.Base.Repo.ID == 0 || in.Installation.ID <= 0 || in.Repo.FullName == "" {
		return p, false, errPullEvent
	}
	p.Number, p.HeadRef, p.HeadSHA = pr.Number, pr.Head.Ref, pr.Head.SHA
	p.Fork = pr.Head.Repo == nil || pr.Head.Repo.ID != pr.Base.Repo.ID || pr.User.Type == "Bot"
	p.Repo, p.Installation = strings.ToLower(in.Repo.FullName), in.Installation.ID
	if err := p.finish(pr.UpdatedAt); err != nil {
		return p, false, err
	}
	return p, true, nil
}

// readGitLabPull reads a Merge Request Hook.
func readGitLabPull(body []byte) (p Pull, ok bool, err error) {
	var in struct {
		Kind string `json:"object_kind"`
		User struct {
			ID       int64  `json:"id"`
			Name     string `json:"name"`
			Username string `json:"username"`
		} `json:"user"`
		Project struct {
			GitURL string `json:"git_http_url"`
			WebURL string `json:"web_url"`
		} `json:"project"`
		MR struct {
			IID           int    `json:"iid"`
			Action        string `json:"action"`
			OldRev        string `json:"oldrev"`
			UpdatedAt     string `json:"updated_at"`
			AuthorID      int64  `json:"author_id"`
			SourceBranch  string `json:"source_branch"`
			SourceProject int64  `json:"source_project_id"`
			TargetProject int64  `json:"target_project_id"`
			LastCommit    struct {
				ID string `json:"id"`
			} `json:"last_commit"`
		} `json:"object_attributes"`
	}
	if json.Unmarshal(body, &in) != nil || in.Kind != "merge_request" {
		return p, false, errPullEvent
	}
	mr := in.MR
	switch {
	case mr.Action == "open":
		p.Action = PullOpened
	case mr.Action == "reopen":
		p.Action = PullReopened
	case mr.Action == "update" && mr.OldRev != "": // oldrev: the commits changed
		p.Action = PullUpdated
	case mr.Action == "close", mr.Action == "merge":
		p.Action = PullClosed
	default:
		return p, false, nil
	}
	if mr.TargetProject == 0 {
		return p, false, errPullEvent
	}
	p.Number, p.HeadRef, p.HeadSHA = mr.IID, mr.SourceBranch, mr.LastCommit.ID
	// The payload names who did this, not the author: the name counts when they are one.
	p.Fork = mr.SourceProject != mr.TargetProject || botBranch(mr.SourceBranch) ||
		in.User.ID == mr.AuthorID && botName(in.User.Username, in.User.Name)
	p.Repo = repoKey(in.Project.GitURL)
	if p.Repo == "" {
		p.Repo = repoKey(in.Project.WebURL)
	}
	if err := p.finish(mr.UpdatedAt); err != nil {
		return p, false, err
	}
	return p, true, nil
}

// readGiteaPull reads Gitea's (and Forgejo's) pull_request event.
func readGiteaPull(body []byte) (p Pull, ok bool, err error) {
	type repo struct {
		CloneURL string `json:"clone_url"`
		HTMLURL  string `json:"html_url"`
	}
	type branch struct {
		Ref    string `json:"ref"`
		SHA    string `json:"sha"`
		RepoID int64  `json:"repo_id"`
		Repo   *repo  `json:"repo"`
	}
	var in struct {
		Action string `json:"action"`
		PR     *struct {
			Number    int    `json:"number"`
			UpdatedAt string `json:"updated_at"`
			User      struct {
				Login    string `json:"login"`
				FullName string `json:"full_name"`
			} `json:"user"`
			Head *branch `json:"head"`
			Base *branch `json:"base"`
		} `json:"pull_request"`
		Repo repo `json:"repository"`
	}
	if json.Unmarshal(body, &in) != nil {
		return p, false, errPullEvent
	}
	switch in.Action {
	case "opened":
		p.Action = PullOpened
	case "reopened":
		p.Action = PullReopened
	case "synchronized":
		p.Action = PullUpdated
	case "closed":
		p.Action = PullClosed
	default:
		return p, false, nil
	}
	pr := in.PR
	if pr == nil || pr.Head == nil || pr.Base == nil || pr.Base.RepoID == 0 {
		return p, false, errPullEvent
	}
	p.Number, p.HeadRef, p.HeadSHA = pr.Number, pr.Head.Ref, pr.Head.SHA
	p.Fork = pr.Head.Repo == nil || pr.Head.RepoID != pr.Base.RepoID || botBranch(pr.Head.Ref) ||
		botName(pr.User.Login, pr.User.FullName)
	p.Repo = repoKey(in.Repo.CloneURL)
	if p.Repo == "" {
		p.Repo = repoKey(in.Repo.HTMLURL)
	}
	if err := p.finish(pr.UpdatedAt); err != nil {
		return p, false, err
	}
	return p, true, nil
}

// PreviewHooks answers the preview webhooks of GitLab, Gitea and Forgejo projects. Its
// Lookup is Resolver.Pulls. It writes nothing: previews.event records the delivery in the
// transaction that writes the preview's row.
type PreviewHooks struct {
	DB  *store.Store
	Box *secretbox.Box
	Now func() time.Time // for tests; nil is time.Now
}

const (
	// PullTTL is how long a pull request delivery is remembered; PullQuota is the rows of
	// one source, two a delivery: 5,000 deliveries in that time. Pushes have their own.
	PullTTL   = 72 * time.Hour
	PullQuota = 2 * 5000
)

// PullSource is where a project's pull request deliveries are remembered. Forks have their
// own, so that a stranger cannot use up the quota of the project's own branches.
func PullSource(project int64, fork bool) string {
	s := "pulls:" + strconv.FormatInt(project, 10)
	if fork {
		s += ":fork"
	}
	return s
}

// IgnoredPreviews: previews are switched off for this pull request.
const IgnoredPreviews Ignored = "previews are off for this pull request"

// PullRefused answers why an event could only be refused by previews.event, before a call
// is made of it: a call writes to the audit log, and whoever opens a pull request must not
// be able to fill it. previews.event asks everything again in its own transaction.
func PullRefused(ctx context.Context, db *sql.DB, project string, p Pull, deliveries []string, now time.Time) error {
	var id int64
	var enabled, forks bool
	var rowFork sql.NullBool
	err := db.QueryRowContext(ctx, `SELECT x.project_id, x.enabled, x.forks, v.fork FROM preview_settings x
		JOIN projects j ON j.id = x.project_id LEFT JOIN previews v ON v.base_project = j.name AND v.number = ? WHERE j.name = ?`, p.Number, project).
		Scan(&id, &enabled, &forks, &rowFork)
	if errors.Is(err, sql.ErrNoRows) {
		return IgnoredPreviews
	}
	if err != nil {
		return err
	}
	off := !enabled
	if rowFork.Valid {
		off = off || rowFork.Bool && !forks || p.Fork && !rowFork.Bool
	} else {
		off = off || p.Fork && !forks
	}
	// A close still ends the preview that is there.
	if off && (p.Action != PullClosed || !rowFork.Valid) {
		return IgnoredPreviews
	}
	source, ts := PullSource(id, p.Fork), now.UTC().Format(PullTimeLayout)
	for _, d := range deliveries {
		var seen bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhook_deliveries WHERE source = ? AND delivery = ? AND expires_at > ?)`, source, d, ts).Scan(&seen); err != nil {
			return err
		}
		if seen {
			return IgnoredRepeat
		}
	}
	var held int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE source = ? AND expires_at > ?`, source, ts).Scan(&held); err != nil {
		return err
	}
	if held+len(deliveries) > PullQuota {
		return ErrBusy
	}
	return nil
}

// PreviewHookSecretAAD is the AAD of a preview webhook's sealed secret.
func PreviewHookSecretAAD(publicID string) string {
	return "preview_settings/" + publicID + "/hook_secret"
}

// Lookup implements Lookup for the preview webhooks.
func (p PreviewHooks) Lookup(ctx context.Context, publicID string, h http.Header, body []byte) ([]Call, bool, error) {
	var project, provider, repoURL string
	var ct []byte
	err := p.DB.R.QueryRowContext(ctx, `SELECT j.name, x.provider, x.repo_url, x.hook_secret FROM preview_settings x
		JOIN projects j ON j.id = x.project_id WHERE x.hook_public_id = ?`, publicID).Scan(&project, &provider, &repoURL, &ct)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	secret, known := dummySecret, false
	if ct != nil && p.Box != nil {
		if pt, oerr := p.Box.Open(PreviewHookSecretAAD(publicID), ct); oerr == nil {
			secret, known = pt, true
		}
	}
	delivery, ok := proven(provider, secret, h, body)
	if !ok || !known || len(delivery) < 8 || len(delivery) > 64 {
		return nil, true, ErrUnauthorized
	}
	var pull Pull
	var counts bool
	switch {
	case provider == ProviderGitLab && h.Get("X-Gitlab-Event") == "Merge Request Hook":
		pull, counts, err = readGitLabPull(body)
	case provider == ProviderGitea && h.Get("X-Gitea-Event") == "pull_request":
		pull, counts, err = readGiteaPull(body)
	}
	if err != nil || !counts {
		return nil, true, err
	}
	if pull.Repo == "" || pull.Repo != repoKey(repoURL) {
		return nil, true, IgnoredRepository
	}
	ids, now := DeliveryIDs(delivery, body), time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	if err := PullRefused(ctx, p.DB.R, project, pull, ids, now); err != nil {
		return nil, true, err
	}
	call, err := PullCall("hook:"+publicID, project, provider, pull, ids)
	if err != nil {
		return nil, true, err
	}
	return []Call{call}, true, nil
}

// PullCall is the previews.event call for one project.
func PullCall(actorID, project, provider string, p Pull, deliveries []string) (Call, error) {
	in := p.PullInput
	in.Project, in.Provider, in.Deliveries = project, provider, deliveries
	raw, err := json.Marshal(in)
	if err != nil {
		return Call{}, err
	}
	return Call{ActorID: actorID, Target: project, Action: PullAction, Input: raw}, nil
}

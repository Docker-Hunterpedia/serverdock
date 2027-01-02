package deploy

// Pushes that arrived while ServerDock was down (plan 0066): after a start, one bounded
// round asks each Git host for the newest commit of the watched branches. Where pushes are
// known to reach the app it builds and deploys that commit (catchup.go); else services.get
// shows what it found, with the Deploy button.
//
// A name is no proof of a repository, so its fixed id, learned from a verified push, is
// compared where the host shows it.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/gitrefs"
)

// MissedPushesReason is the written reason missed_pushes.run may run unattended
// (docs/security-unattended.md).
const MissedPushesReason = "missed pushes: after a start, ask the Git hosts for the newest commit of the watched branches, and build and deploy it where a push was shown to do that; else only note it"

// Bounds of one round.
const (
	missedPause  = time.Second
	missedRunFor = 4 * time.Minute
	// secondRound is when a start's one further look runs, for what could not be judged.
	secondRound = 5 * time.Minute
	// maxGitHeaders bounds an answer's headers as they are read (Go's default is 10 MiB).
	maxGitHeaders = 256 << 10
)

// What the last check of an app found (git_sources.check_result). The first four come
// with the branch's commit, the others say why there is none.
const (
	checkCurrent   = "current"    // nothing new
	checkSame      = "same"       // new, and the repository's id is the known one
	checkUnknownID = "unknown_id" // new, and no id is known yet
	checkHiddenID  = "hidden_id"  // new, and the host did not show the id
	checkNoAnswer  = "no_answer"
	checkBusy      = "busy"
	checkRefused   = "refused"
	checkNotFound  = "not_found"
	checkBadAnswer = "bad_answer"
	checkNoBranch  = "no_branch"
	checkNotAsked  = "not_reached"
	checkMoved     = "moved"
)

// The warnings about a repository (git_sources.repo_warning).
const (
	warnOther = "other"
	warnMoved = "moved"
	// keepWarning and clearWarning say what a check does with the one that stands.
	keepWarning  = "keep"
	clearWarning = "clear"
)

// watched is which apps are asked about (D1), over g (git_sources), s (services) and w
// (webhooks). It is applied when the hosts are asked and when the result is read.
const watched = `g.auto_deploy = 1 AND s.active_deploy_id IS NOT NULL
	AND (g.kind = 'github' OR w.provider IN ('gitlab', 'gitea', 'bitbucket'))
	AND NOT EXISTS (SELECT 1 FROM previews v WHERE v.project_id = s.project_id)`

// repoTokener is *github.App: a token together with what GitHub says the repository is.
type repoTokener interface {
	TokenRepo(ctx context.Context, installation int64, repo string) (token string, id int64, fullName string, err error)
}

// MissedPushesOut is the output of missed_pushes.run: numbers only.
type MissedPushesOut struct {
	Asked    int `json:"asked" doc:"apps that were asked about"`
	Newer    int `json:"newer" doc:"apps whose branch has a commit that was not built here"`
	Failed   int `json:"failed" doc:"apps that could not be checked"`
	CaughtUp int `json:"caught_up" doc:"apps whose newer commit a build was started for"`
}

// RegisterMissedPushes registers missed_pushes.run.
func RegisterMissedPushes(r *actions.Registry, e *BuildEngine) {
	actions.Register(r, actions.Def[actions.None, MissedPushesOut]{
		Name: "missed_pushes.run", Summary: "System only (the job queued after each start): ask the Git hosts for the newest commit of the watched branches. Where a push was shown to deploy the app and nothing speaks against it, build and deploy that commit; else note it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: MissedPushesReason,
		Target: func(actions.None) string { return "missed pushes" },
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (MissedPushesOut, error) {
			return e.checkMissedPushes(ctx, c.RequestID)
		},
	})
}

type watchedApp struct {
	service                               int64
	kind, repoURL, branch                 string
	credential, installation, statusCred  sql.NullInt64
	githubRepo, repoID, warning, provider sql.NullString
	// Of plan 0066 Part 2, read before the host is asked.
	seen, provenAt, hook sql.NullString
	ref                  string // <project>/<service>
}

// question is what one request answers: a repository read with one credential.
func (a watchedApp) question() string {
	if a.kind == "github" {
		return fmt.Sprintf("github %d %s", a.installation.Int64, a.githubRepo.String)
	}
	return fmt.Sprintf("git %d %s", a.credential.Int64, a.repoURL)
}

func (e *BuildEngine) watchedApps(ctx context.Context) ([]watchedApp, error) {
	rows, err := e.DB.R.QueryContext(ctx, `SELECT g.service_id, g.kind, g.repo_url, g.branch, g.credential_id, g.github_installation,
		CASE WHEN g.status_provider IS NOT NULL THEN g.status_credential_id END, g.github_repo, g.repo_id, g.repo_warning, w.provider,
		g.seen_sha, g.push_proven_at, w.public_id, pr.name || '/' || s.name
		FROM git_sources g JOIN services s ON s.id = g.service_id JOIN projects pr ON pr.id = s.project_id LEFT JOIN webhooks w ON w.service_id = g.service_id
		WHERE `+watched+` ORDER BY g.check_result IS NOT 'not_reached', COALESCE(g.check_at, ''), g.service_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []watchedApp
	for rows.Next() {
		var a watchedApp
		if err := rows.Scan(&a.service, &a.kind, &a.repoURL, &a.branch, &a.credential, &a.installation, &a.statusCred, &a.githubRepo, &a.repoID, &a.warning, &a.provider, &a.seen, &a.provenAt, &a.hook, &a.ref); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// gitClient is the HTTP client of one round: public addresses and this server's policy.
func (e *BuildEngine) gitClient(ctx context.Context) (*http.Client, error) {
	if e.GitHTTP != nil {
		return e.GitHTTP, nil
	}
	if e.Policy == nil {
		return nil, errors.New("the outbound-address policy is not wired")
	}
	p, complete, err := e.Policy(ctx)
	if err != nil || !complete {
		return nil, errors.New("this server's networks could not be read, so no Git host's address could be checked")
	}
	hc := p.HTTPClient(gitrefs.Timeout)
	if tr, ok := hc.Transport.(*http.Transport); ok {
		tr.MaxResponseHeaderBytes = maxGitHeaders
	}
	return hc, nil
}

// repoAnswer is what one question got.
type repoAnswer struct {
	refs map[string]string
	err  error
	// GitHub names the repository with its token.
	id, path string
	// What the branch was asked with: a secret, held for this round only.
	user, token string
	// at is when the host was asked: a push after it is newer than the answer.
	at string
}

func (e *BuildEngine) checkMissedPushes(ctx context.Context, requestID string) (MissedPushesOut, error) {
	var out MissedPushesOut
	apps, err := e.watchedApps(ctx)
	if err != nil {
		return out, errors.New("the apps could not be read")
	}
	if len(apps) == 0 {
		return out, nil
	}
	// Without a client nothing is asked, and every app says that it was not checked.
	hc, unusable := e.gitClient(ctx)
	if unusable == nil {
		defer hc.CloseIdleConnections()
	}
	var order []string
	groups := map[string][]watchedApp{}
	for _, a := range apps {
		q := a.question()
		if groups[q] == nil {
			order = append(order, q)
		}
		groups[q] = append(groups[q], a)
	}
	run, cancel := context.WithTimeout(ctx, cmp.Or(e.CheckFor, missedRunFor))
	defer cancel()
	down := map[string]error{} // hosts that gave no answer in this round
	again := false
	for i, q := range order {
		group := groups[q]
		repo, rerr := build.ParseRepoURL(group[0].repoURL)
		var ans repoAnswer
		switch {
		case unusable != nil:
			ans.err = errNotAsked
		case rerr != nil:
			ans.err = gitrefs.ErrBadAnswer
		case down[repo.HostKey()] != nil:
			ans.err = down[repo.HostKey()]
		case run.Err() != nil:
			ans.err = errNotAsked
		default:
			if i > 0 {
				select {
				case <-time.After(e.pause()):
				case <-run.Done():
				}
			}
			at := e.stamp()
			ans = e.askRepo(run, hc, repo, group)
			ans.at = at
			// What the round's time cut off says nothing about the host.
			if run.Err() != nil && ans.err != nil {
				ans = repoAnswer{err: errNotAsked}
			}
			if gitrefs.HostDown(ans.err) {
				down[repo.HostKey()] = ans.err
			}
		}
		for _, a := range group {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			result, err := e.judge(run, hc, repo, a, ans, down)
			if err != nil {
				return out, err
			}
			out.Asked++
			again = again || result == checkNoAnswer || result == checkBusy || result == checkNotAsked
			if result == checkSame {
				queued, later, err := e.catchUp(run, hc, repo, a, ans, ans.refs[a.branch], requestID)
				again = again || later
				if err != nil {
					return out, errors.New("a missed push could not be judged")
				}
				if queued {
					out.CaughtUp++
				}
			}
			switch result {
			case checkSame, checkUnknownID, checkHiddenID:
				out.Newer++
			case checkCurrent:
			default:
				out.Failed++
			}
		}
	}
	// One further round a start, for the "try again" answers: a build under way, a server
	// or a host that did not answer. It asks every app again.
	if (again || unusable != nil) && e.Again != nil && !e.askedAgain.Swap(true) {
		if err := e.Again(context.WithoutCancel(ctx), e.now().Add(secondRound)); err != nil {
			e.Log.Warn("the second look for missed pushes could not be queued", "err", err.Error())
		}
	}
	return out, unusable
}

var errNotAsked = errors.New("not reached in this round")

func (e *BuildEngine) pause() time.Duration {
	if e.CheckPause > 0 {
		return e.CheckPause
	}
	return missedPause
}

// askRepo asks for the branches of one group, with the credential its builds use. A
// credential that is lost or refused never falls back to asking without one.
func (e *BuildEngine) askRepo(ctx context.Context, hc *http.Client, repo build.Repo, group []watchedApp) (ans repoAnswer) {
	a := group[0]
	var user, token string
	switch {
	case a.kind == "github":
		if e.GitHub == nil || !e.GitHub.Connected(ctx) {
			return repoAnswer{err: gitrefs.ErrRefused}
		}
		var err error
		if t, ok := e.GitHub.(repoTokener); ok {
			var id int64
			if token, id, ans.path, err = t.TokenRepo(ctx, a.installation.Int64, a.githubRepo.String); err == nil && id > 0 {
				ans.id = strconv.FormatInt(id, 10)
			}
		} else {
			token, err = e.GitHub.Token(ctx, a.installation.Int64, a.githubRepo.String)
		}
		if err != nil {
			if gitrefs.HostDown(err) {
				return repoAnswer{err: err}
			}
			return repoAnswer{err: gitrefs.ErrRefused}
		}
		user = "x-access-token"
	case a.credential.Valid:
		var err error
		if user, token, err = e.hostToken(ctx, a.credential.Int64, repo); err != nil {
			return repoAnswer{err: gitrefs.ErrRefused}
		}
	}
	branches := make([]string, 0, len(group))
	for _, g := range group {
		branches = append(branches, g.branch)
	}
	ans.user, ans.token = user, token
	ans.refs, ans.err = gitrefs.Refs(ctx, hc, repo, user, token, branches)
	return ans
}

// hostToken is a stored git token, only for the host it is stored for.
func (e *BuildEngine) hostToken(ctx context.Context, id int64, repo build.Repo) (user, token string, err error) {
	var host string
	if err := e.DB.R.QueryRowContext(ctx, `SELECT host FROM git_credentials WHERE id = ?`, id).Scan(&host); err != nil || host != repo.HostKey() {
		return "", "", errors.New("the token is for another host")
	}
	return e.gitToken(ctx, id)
}

// judge writes what the round found about one app and returns the result.
func (e *BuildEngine) judge(ctx context.Context, hc *http.Client, repo build.Repo, a watchedApp, ans repoAnswer, down map[string]error) (string, error) {
	result, commit, warning := checkCurrent, "", keepWarning
	switch sha, there := ans.refs[a.branch]; {
	case errors.Is(ans.err, gitrefs.ErrMoved):
		result, warning = checkMoved, warnMoved
	case errors.Is(ans.err, gitrefs.ErrBusy):
		result = checkBusy
	case errors.Is(ans.err, gitrefs.ErrNoAnswer):
		result = checkNoAnswer
	case errors.Is(ans.err, gitrefs.ErrRefused):
		result = checkRefused
	case errors.Is(ans.err, gitrefs.ErrNotFound):
		result = checkNotFound
	case errors.Is(ans.err, errNotAsked):
		result = checkNotAsked
	case ans.err != nil:
		result = checkBadAnswer
	case !there:
		result = checkNoBranch
	default:
		commit = sha
		// Built here, or live: a promoted version names its commit and has no build here.
		var built bool
		if err := e.DB.R.QueryRowContext(context.WithoutCancel(ctx), `SELECT EXISTS (SELECT 1 FROM builds WHERE service_id = ?1 AND commit_sha = ?2)
			OR EXISTS (SELECT 1 FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?1 AND json_extract(d.snapshot_json, '$.commit') = ?2)`, a.service, sha).Scan(&built); err != nil {
			return "", errors.New("the builds could not be read")
		}
		// Handled before (E2): skipped, refused or queued once.
		built = built || a.seen.Valid && a.seen.String == sha
		if built && !a.warning.Valid {
			break
		}
		identity := checkUnknownID
		if a.repoID.Valid {
			identity, warning = e.identify(ctx, hc, repo, a, ans, down)
		}
		if !built {
			result = identity
		}
		if identity == "" { // another repository: no commit is offered
			result, commit = checkCurrent, ""
		}
	}
	now := cmp.Or(ans.at, e.stamp())
	wctx := context.WithoutCancel(ctx)
	err := e.DB.WriteTx(wctx, func(tx *sql.Tx) error {
		// Only while the app still has the address and branch that were asked about.
		_, err := tx.ExecContext(wctx, `UPDATE git_sources SET check_at = ?1, check_commit = NULLIF(?2, ''), check_result = ?3,
			repo_warning = CASE ?4 WHEN 'keep' THEN repo_warning WHEN 'clear' THEN NULL ELSE ?4 END,
			repo_warning_at = CASE ?4 WHEN 'keep' THEN repo_warning_at WHEN 'clear' THEN NULL ELSE ?1 END
			WHERE service_id = ?5 AND repo_url = ?6 AND branch = ?7 AND repo_id IS ?8`,
			now, commit, result, warning, a.service, a.repoURL, a.branch, a.repoID)
		return err
	})
	if err != nil {
		return "", errors.New("the result could not be written")
	}
	if warning == warnOther {
		return checkMoved, nil // counted as not checked
	}
	return result, nil
}

// identify compares the repository's id and path with the known ones. It returns the
// result ("" for another repository) and what becomes of the warning.
func (e *BuildEngine) identify(ctx context.Context, hc *http.Client, repo build.Repo, a watchedApp, ans repoAnswer, down map[string]error) (string, string) {
	got, path := gitrefs.Identity{ID: ans.id, Path: ans.path}, a.githubRepo.String
	if a.kind != "github" {
		path = gitrefs.RepoPath(repo)
		var token string
		if a.statusCred.Valid {
			var err error
			if _, token, err = e.hostToken(ctx, a.statusCred.Int64, repo); err != nil {
				return checkHiddenID, keepWarning
			}
		}
		if down[repo.HostKey()] != nil {
			return checkHiddenID, keepWarning
		}
		var err error
		got, err = gitrefs.Lookup(ctx, hc, a.provider.String, repo, token)
		switch {
		case errors.Is(err, gitrefs.ErrMoved):
			return "", warnOther
		case err != nil:
			if gitrefs.HostDown(err) {
				down[repo.HostKey()] = err
			}
			return checkHiddenID, keepWarning
		}
	}
	switch {
	case got.ID == "":
		return checkHiddenID, keepWarning
	case got.ID != a.repoID.String || !strings.EqualFold(got.Path, path):
		return "", warnOther
	}
	return checkSame, clearWarning
}

// PushCheckOut is what the look after the last start found for an app (plan 0066).
type PushCheckOut struct {
	CheckedAt string `json:"checked_at" doc:"when the Git host was asked"`
	Host      string `json:"host" doc:"the Git host"`
	Branch    string `json:"branch"`
	Commit    string `json:"commit,omitempty" doc:"a newer commit of the branch that was not built here"`
	Problem   string `json:"problem,omitempty" doc:"why the branch could not be checked: no_answer, busy, refused, not_found, bad_answer, no_branch or not_reached"`
	Identity  string `json:"identity,omitempty" doc:"unknown_id or hidden_id: the commit is offered, but that this is still the same repository could not be checked"`
	Warning   string `json:"warning,omitempty" doc:"other or moved: the address may lead to another repository now; no commit is offered"`
	WarningAt string `json:"warning_at,omitempty"`
	// What runs now, set with Commit: the question before a deploy names it.
	Running       string `json:"running,omitempty" doc:"the commit of the live version, when it is known"`
	RolledBack    bool   `json:"rolled_back,omitempty" doc:"the live version is one that was rolled back to"`
	NotFromBranch bool   `json:"not_from_branch,omitempty" doc:"the live version was not built from this branch: an image, a promoted version or an uploaded folder"`
}

// pushChecks is what there is to show, by service id: one query. Who is shown a commit or
// a problem is decided again here, so a change since the check counts; a warning about the
// repository is shown to whoever can still build from it.
func (e *BuildEngine) pushChecks(ctx context.Context) (map[int64]*PushCheckOut, error) {
	since := jobs.FormatTime(e.Started)
	res, err := e.DB.R.QueryContext(ctx, `SELECT g.service_id, g.repo_url, g.branch, g.check_at, g.check_commit, g.check_result, g.repo_warning, g.repo_warning_at,
		EXISTS (SELECT 1 FROM builds b WHERE b.service_id = s.id AND b.commit_sha = g.check_commit),
		EXISTS (SELECT 1 FROM builds b WHERE b.service_id = s.id AND (b.status IN ('queued', 'running') OR b.created_at > g.check_at)),
		s.refused_push_at IS NOT NULL AND s.refused_push_commit IS g.check_commit,
		COALESCE(d.kind, ''), COALESCE(json_extract(d.snapshot_json, '$.image_ref'), ''), COALESCE(json_extract(d.snapshot_json, '$.commit'), ''),
		EXISTS (SELECT 1 FROM builds u WHERE u.service_id = s.id AND u.image_tag = json_extract(d.snapshot_json, '$.image_ref') AND (u.source = 'upload' OR u.ref <> g.branch)),
		COALESCE(`+watched+`, 0)
		FROM git_sources g JOIN services s ON s.id = g.service_id LEFT JOIN webhooks w ON w.service_id = g.service_id
		LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE (g.check_at IS NOT NULL OR g.repo_warning IS NOT NULL)
		-- The old app of a move is only kept for the way back: nothing is built from it.
		AND NOT EXISTS (SELECT 1 FROM app_moves m WHERE m.from_service_id = s.id AND m.state IN `+appWaits+`)`)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	found := map[int64]*PushCheckOut{}
	for res.Next() {
		var id int64
		var repoURL, branch string
		var at, commit, result, warning, warningAt sql.NullString
		var built, newer, refused, elsewhere, asked bool
		var kind, image, running string
		if err := res.Scan(&id, &repoURL, &branch, &at, &commit, &result, &warning, &warningAt, &built, &newer, &refused, &kind, &image, &running, &elsewhere, &asked); err != nil {
			return nil, err
		}
		out := PushCheckOut{Branch: branch, Warning: warning.String, WarningAt: warningAt.String}
		if repo, err := build.ParseRepoURL(repoURL); err == nil {
			out.Host = repo.HostKey()
		}
		// A result of an earlier start says nothing about now.
		if asked && at.Valid && at.String >= since {
			out.CheckedAt = at.String
			switch result.String {
			case checkSame, checkUnknownID, checkHiddenID:
				// A refused push of the same commit is shown instead.
				if commit.Valid && commit.String != running && !built && !newer && !refused && !warning.Valid {
					out.Commit, out.Running, out.RolledBack = commit.String, running, kind == "rollback"
					out.NotFromBranch = elsewhere || image != "" && !strings.HasPrefix(image, build.ImageHost+"/")
					if result.String != checkSame {
						out.Identity = result.String
					}
				}
			case checkNoAnswer, checkBusy, checkRefused, checkNotFound, checkBadAnswer, checkNoBranch, checkNotAsked:
				if !newer {
					out.Problem = result.String
				}
			}
		}
		if out.Commit != "" || out.Problem != "" || out.Warning != "" {
			found[id] = &out
		}
	}
	return found, res.Err()
}

// fillPushChecks sets PushCheck on the outputs (services.get and services.list).
func (d *svcDeps) fillPushChecks(ctx context.Context, rows []svcRow, outs []*ServiceOut) error {
	if d.Builds == nil || len(rows) == 0 {
		return nil
	}
	found, err := d.Builds.pushChecks(ctx)
	if err != nil {
		return err
	}
	for i, r := range rows {
		outs[i].PushCheck = found[r.id]
	}
	return nil
}

// MissedNotice counts, of this start's check, the apps with a newer commit and those that
// could not be checked (the Overview's notice). No name and no address.
func (e *BuildEngine) MissedNotice(ctx context.Context) (newer, failed int, err error) {
	found, err := e.pushChecks(ctx)
	for _, c := range found {
		switch {
		case c.CheckedAt == "":
		case c.Commit != "":
			newer++
		default:
			failed++
		}
	}
	return newer, failed, err
}

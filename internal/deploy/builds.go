package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Git sources and builds (plan 0007): services.set_git_source, builds.start,
// builds.list, builds.get, builds.log, builds.cancel, builds.settings_get and
// builds.settings_set, builds.set_builders, and the JobOnly jobs.run_build the build job invokes. A
// successful build queues a normal deploy pinned to the built image id, so the M3a
// engine runs it unchanged (plan 0007 D1).

// BuildQueue is the scheduler's build side: *jobs.Scheduler.
type BuildQueue interface {
	EnqueueBuild(ctx context.Context, n jobs.NewBuild) (jobs.BuildEnqueued, error)
	Cancel(ctx context.Context, id int64, reason string) error
}

// BuildRunner runs one build: *build.Builder.
type BuildRunner interface {
	Run(ctx context.Context, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error)
	// ClearCache empties ServerDock's BuildKit cache (builds.clear_cache).
	ClearCache(ctx context.Context) (removed bool, err error)
}

// GitHubApp is what builds need of the connected GitHub App (internal/sources/github).
type GitHubApp interface {
	// Connected reports whether an app is set up.
	Connected(ctx context.Context) bool
	// InstallationFor finds the installation of the app that can read owner/name.
	InstallationFor(ctx context.Context, repo string) (int64, error)
	// Token returns a short-lived installation token (a secret: never logged or kept).
	Token(ctx context.Context, installation int64, repo string) (string, error)
	// SetStatus sends a commit status (pending, success, failure, error).
	SetStatus(ctx context.Context, installation int64, repo, sha, state, description, targetURL string) error
	// SetNamedStatus is SetStatus under another name than a build's.
	SetNamedStatus(ctx context.Context, installation int64, repo, sha, name, state, description, targetURL string) error
}

// CommitStatuses is *commitstatus.Client.
type CommitStatuses interface {
	Send(ctx context.Context, s commitstatus.Status) error
}

// BuildEngine is the build feature's state: set it on ServiceDeps.Builds.
type BuildEngine struct {
	// Preview is asked before a build runs (plan 0045).
	Preview *PreviewHooks
	DB      *store.Store
	Box     *secretbox.Box
	Jobs    BuildQueue
	Builder BuildRunner
	GitHub  GitHubApp // nil: no GitHub App support
	// Uploads gives a build of an uploaded folder its files (plan 0044; nil: no uploads).
	Uploads UploadSources
	// Statuses sends commit statuses to GitLab, Gitea and Bitbucket (nil: none), with a
	// link to PanelDomain's panel when one is set.
	Statuses    CommitStatuses
	PanelDomain func() string
	// Policy is rule 10's policy for the questions about missed pushes (plan 0066);
	// GitHTTP replaces its client and CheckPause the pause between two questions (tests).
	Policy func(ctx context.Context) (netpolicy.Policy, bool, error)
	// NoCatchUp is set for a start that could not judge how long it was away (plan 0066 E1).
	NoCatchUp bool
	// Again queues the second look for missed pushes (nil: none); askedAgain says that
	// this start has used it.
	Again      func(ctx context.Context, at time.Time) error
	askedAgain atomic.Bool
	GitHTTP    *http.Client
	CheckPause time.Duration
	// CheckFor replaces the longest one look for missed pushes takes (tests).
	CheckFor time.Duration
	// Started is when this ServerDock started: an older check is not shown.
	Started time.Time
	Inv     *actions.SystemInvoker
	Refresh ActorRefresher
	Log     *slog.Logger
	Now     func() time.Time
	// Disk, if set, has its cached answer dropped when the build cache is emptied, and
	// says how big the cache was (from its cached answer, never a new read).
	Disk *DiskUse

	// Servers reaches the enrolled server an app runs on (nil: none).
	Servers ServerLeases

	svc  *svcDeps
	live sync.Map // build id -> *build.LogBuffer, while it runs

	// FollowUps queue what follows a good build instead of its deploy, by BuildNext kind.
	FollowUps map[string]FollowUp
	// BeforeBuild is asked, by the same kind, before such a build sends the app's source or
	// variables to a builder or an image to its server.
	BeforeBuild map[string]func(ctx context.Context, next jobs.BuildNext) error

	sendSilence  time.Duration // tests; 0: the default
	targetWait   time.Duration // tests; 0: the default
	targetEvery  time.Duration // tests
	builderLimit time.Duration // tests; 0: the build's time limit and builderMargin

	lateMu sync.Mutex
	late   map[string]time.Time // server name: no image goes there before this

	statusMu   sync.Mutex
	statusTail map[int64]chan struct{} // build id -> closed when its last queued status is sent
}

// UploadSources opens the files of an upload that a queued build names.
type UploadSources interface {
	Source(ctx context.Context, service int64, id, sha256 string, size int64) (build.Source, error)
}

// KeepBuildLogs is how many build logs are kept per service; KeepBuilds is how many
// build records.
const (
	KeepBuildLogs = 10
	KeepBuilds    = 50
)

// placeholderImage is the image_ref of a git service before its first build: a
// .invalid name that can never be pulled.
const placeholderImage = build.ImageHost + "/pending:none"

// ---- inputs and outputs ----

// GitSourceIn is a service's git source.
type GitSourceIn struct {
	RepoURL    string `json:"repo_url" doc:"https://host/owner/repo; no user name, token, query or fragment"`
	Branch     string `json:"branch" doc:"the branch to build"`
	Method     string `json:"method,omitempty" enum:"dockerfile,railpack" doc:"how it is built: dockerfile, or railpack (no Dockerfile needed; the variable PORT is added with the service's port unless there is one). Left out: unchanged, dockerfile for a new source"`
	Dockerfile string `json:"dockerfile,omitempty" doc:"the Dockerfile's path inside the context (default Dockerfile)"`
	ContextDir string `json:"context_dir,omitempty" doc:"a subdirectory of the repository to build in (default: the root)"`
	Credential string `json:"credential,omitempty" doc:"the name of a stored git token (git_tokens.set) for a private repository; not with github"`
	GitHub     bool   `json:"github,omitempty" doc:"build through the connected GitHub App: a push to the branch builds and deploys, and commit statuses are sent. The repository must be on github.com and the app installed on it"`
	AutoDeploy *bool  `json:"auto_deploy,omitempty" doc:"whether a push (GitHub) or a webhook call builds and deploys; default true"`
	// StatusProvider and StatusCredential are where commit statuses of a GitLab, Gitea or
	// Bitbucket repository go, with a token of their own: it needs write access, and a
	// Dockerfile can read the fetch token (G18).
	StatusProvider   *string `json:"status_provider,omitempty" doc:"send commit statuses to gitlab, gitea (also Forgejo) or bitbucket; empty: send none. Left out: unchanged, unless the repository changes. Not with github"`
	StatusCredential string  `json:"status_credential,omitempty" doc:"the stored git token (with write access to commit statuses) that sends them; with status_provider"`
}

func (g GitSourceIn) statusProvider() string {
	if g.StatusProvider == nil {
		return ""
	}
	return *g.StatusProvider
}

// checkStatus checks the commit status settings against the repository.
func (g GitSourceIn) checkStatus(repo build.Repo) error {
	p := g.statusProvider()
	if p == "" {
		if g.StatusCredential != "" {
			return errors.New("status_credential: choose a status_provider too")
		}
		return nil
	}
	segments := strings.Count(strings.TrimSuffix(strings.Trim(repo.Path, "/"), ".git"), "/") + 1
	switch {
	case p != webhook.ProviderGitLab && p != webhook.ProviderGitea && p != webhook.ProviderBitbucket:
		return errors.New("status_provider: gitlab, gitea or bitbucket")
	case g.GitHub:
		return errors.New("status_provider: a GitHub App source sends its statuses through the app")
	case g.StatusCredential == "" || !okText(g.StatusCredential, 64):
		return errors.New("status_credential: name the stored git token that sends the statuses")
	case p == webhook.ProviderBitbucket && repo.HostKey() != "bitbucket.org":
		return errors.New("status_provider: bitbucket is for repositories on bitbucket.org")
	case p != webhook.ProviderGitLab && segments != 2:
		return errors.New("status_provider: the repository address must be https://host/owner/repo")
	}
	return nil
}

func (g GitSourceIn) normalised() GitSourceIn {
	if g.Dockerfile == "" {
		g.Dockerfile = "Dockerfile"
	}
	g.ContextDir = strings.TrimSuffix(g.ContextDir, "/")
	return g
}

// Validate implements the static checks.
func (g GitSourceIn) Validate() error {
	g = g.normalised()
	switch build.Method(g.Method) {
	case "", build.MethodDockerfile, build.MethodRailpack:
	default:
		return errors.New("method: dockerfile or railpack")
	}
	repo, err := build.ParseRepoURL(g.RepoURL)
	if err != nil {
		return fmt.Errorf("repo_url: %w", err)
	}
	if err := build.ValidBranch(g.Branch); err != nil {
		return fmt.Errorf("branch: %w", err)
	}
	if err := build.ValidPath(g.Dockerfile, false); err != nil {
		return fmt.Errorf("dockerfile: %w", err)
	}
	if err := build.ValidPath(g.ContextDir, true); err != nil {
		return fmt.Errorf("context_dir: %w", err)
	}
	if g.GitHub {
		if g.Credential != "" {
			return errors.New("credential: a GitHub App source uses the app's own token")
		}
		if repo.Host != "github.com" || repo.Port != "" {
			return errors.New("repo_url: a GitHub App source must be a github.com repository")
		}
		if _, err := githubRepoOf(repo); err != nil {
			return err
		}
	}
	if g.Credential != "" && !okText(g.Credential, 64) {
		return errors.New("credential: not a valid name")
	}
	return g.checkStatus(repo)
}

func githubRepoOf(r build.Repo) (string, error) {
	p := strings.TrimSuffix(strings.Trim(r.Path, "/"), ".git")
	return build.ValidGitHubRepo(p)
}

// GitSourceOut is a service's git source as services.get shows it. No token.
type GitSourceOut struct {
	Kind             string `json:"kind" doc:"git (any https repository) or github (through the GitHub App)"`
	RepoURL          string `json:"repo_url"`
	Branch           string `json:"branch"`
	Dockerfile       string `json:"dockerfile"`
	Method           string `json:"method" enum:"dockerfile,railpack" doc:"how it is built"`
	ContextDir       string `json:"context_dir,omitempty"`
	Credential       string `json:"credential,omitempty" doc:"the name of the git token used, if any"`
	GitHubRepo       string `json:"github_repo,omitempty"`
	AutoDeploy       bool   `json:"auto_deploy"`
	StatusProvider   string `json:"status_provider,omitempty" doc:"where commit statuses are sent: gitlab, gitea or bitbucket"`
	StatusCredential string `json:"status_credential,omitempty" doc:"the name of the git token that sends them"`
	// StatusTokenLost: no status is sent until that token is saved again.
	StatusTokenLost bool `json:"status_token_lost,omitempty"`
	// TokenLost: the stored token was lost with the master key; builds fail until it is saved again.
	TokenLost bool `json:"token_lost,omitempty"`
}

// SetGitSourceIn is the input of services.set_git_source.
type SetGitSourceIn struct {
	Service string      `json:"service" doc:"<project>/<service>"`
	Git     GitSourceIn `json:"git"`
}

// Validate implements actions.Validator.
func (in SetGitSourceIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return in.Git.Validate()
}

// BuildStartIn is the input of builds.start.
type BuildStartIn struct {
	Start   bool   `json:"start,omitempty" doc:"of a stopped service: also start it. An API token has to say true; what an administrator stopped needs an administrator"`
	Service string `json:"service" doc:"<project>/<service>"`
	Commit  string `json:"commit,omitempty" doc:"a full 40-character commit id to build; default: the branch's newest commit"`
}

// Validate implements actions.Validator.
func (in BuildStartIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Commit != "" {
		return build.ValidCommit(in.Commit)
	}
	return nil
}

// BuildStartOut is the output of builds.start.
type BuildStartOut struct {
	Service string `json:"service"`
	Build   int    `json:"build" doc:"the build's number within the service"`
	Job     int64  `json:"job,omitempty"`
	Status  string `json:"status" doc:"queued; or duplicate when that commit was already built or queued"`
	// Superseded is how many queued builds of this service this one replaced.
	Superseded int `json:"superseded,omitempty"`
}

// BuildOut is one build.
type BuildOut struct {
	Number      int    `json:"number"`
	Status      string `json:"status" doc:"queued, running, succeeded (the image was built and its deploy queued), failed, cancelled or superseded"`
	Stage       string `json:"stage,omitempty" doc:"builder, precheck, build, load or deploy"`
	ReasonCode  string `json:"reason_code,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Trigger     string `json:"trigger" doc:"user, webhook or github"`
	TriggeredBy string `json:"triggered_by" doc:"user, token, webhook or system"`
	Ref         string `json:"ref"`
	Commit      string `json:"commit,omitempty"`
	ImageTag    string `json:"image_tag,omitempty"`
	Source      string `json:"source" doc:"git, or upload for a folder sent with serverdock up"`
	Deploy      *int   `json:"deploy,omitempty" doc:"the number of the deploy this build queued"`
	CreatedAt   string `json:"created_at"`
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	Builder     string `json:"builder,omitempty" doc:"the builder server it was built on; absent: the panel's server"`
	Method      string `json:"method,omitempty" enum:"dockerfile,railpack" doc:"how it was built; absent until the build has started"`
	CaughtUp    bool   `json:"caught_up,omitempty" doc:"ServerDock started it by itself after a restart: no delivery was received"`
}

// BuildsListOut is the output of builds.list.
type BuildsListOut struct {
	Builds []BuildOut `json:"builds"`
}

// BuildRefIn names one build.
type BuildRefIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Number  int    `json:"number"`
}

// Validate implements actions.Validator.
func (in BuildRefIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Number < 1 {
		return errors.New("number must be 1 or more")
	}
	return nil
}

// BuildGetOut is the output of builds.get.
type BuildGetOut struct {
	Build       BuildOut    `json:"build"`
	Cancellable bool        `json:"cancellable"`
	Ahead       *BuildAhead `json:"waits_for_build,omitempty" doc:"while queued: the build that is running and has to end first"`
}

// BuildAhead names the running build a queued job waits for. A build can take hours and be
// cancelled, so whoever waits is told which one.
type BuildAhead struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Build   int    `json:"build"`
}

// buildAhead is the running build that the queued job of a build (table "builds": any build
// waits for it) or of a deploy (table "deploys": one of the same app) waits for; nil: none.
func buildAhead(ctx context.Context, q jobs.RowQuerier, table string, id int64) (*BuildAhead, error) {
	on := "1"
	if table == "deploys" {
		on = "r.lock_key = w.lock_key"
	}
	var a BuildAhead
	err := q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name, b.number FROM `+table+` me
		JOIN jobs w ON w.id = me.job_id AND w.state = 'queued'
		JOIN jobs r ON r.state = 'running' AND r.kind = ? AND `+on+`
		JOIN builds b ON b.job_id = r.id JOIN services s ON s.id = b.service_id JOIN projects p ON p.id = s.project_id
		WHERE me.id = ? LIMIT 1`, jobs.KindBuild, id).Scan(&a.Service, &a.Build)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

// BuildLogIn is the input of builds.log.
type BuildLogIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Number  int    `json:"number"`
	After   int64  `json:"after,omitempty" doc:"the next value of the previous answer: only newer output is returned"`
}

// Validate implements actions.Validator.
func (in BuildLogIn) Validate() error {
	if err := (BuildRefIn{Service: in.Service, Number: in.Number}).Validate(); err != nil {
		return err
	}
	if in.After < 0 {
		return errors.New("after must be 0 or more")
	}
	return nil
}

// BuildLogOut is the output of builds.log.
type BuildLogOut struct {
	Text      string `json:"text" doc:"build output, redacted (tokens, credentials in URLs, Authorization values) and cleaned; at most 256 KiB in all"`
	Next      int64  `json:"next" doc:"pass as after to get only newer output"`
	Truncated bool   `json:"truncated" doc:"earlier output was dropped (only the newest 256 KiB are kept)"`
	Live      bool   `json:"live" doc:"the build is still running: ask again for more"`
	Kept      bool   `json:"kept" doc:"false when no log is kept for this build (older than the newest 10)"`
}

// BuildCancelOut is the output of builds.cancel.
type BuildCancelOut struct {
	Service string `json:"service"`
	Number  int    `json:"number"`
	Status  string `json:"status" doc:"cancelled (it was queued) or cancelling (it stops at once)"`
}

// BuildSettingsOut is the output of builds.settings_get, builds.settings_set and builds.set_builders.
type BuildSettingsOut struct {
	Settings    build.Settings `json:"settings"`
	Image       string         `json:"image" doc:"the pinned BuildKit image"`
	ServerAMD64 string         `json:"server_amd64" doc:"the builder server for amd64; empty: none chosen"`
	ServerARM64 string         `json:"server_arm64" doc:"the builder server for arm64; empty: none chosen"`
}

// BuildSettingsIn is the input of builds.settings_set (the complete set).
type BuildSettingsIn struct {
	build.Settings
}

// Validate implements actions.Validator.
func (in BuildSettingsIn) Validate() error { return in.Settings.Validate() }

// SetBuildersIn is the input of builds.set_builders.
type SetBuildersIn struct {
	ServerAMD64 *string `json:"server_amd64,omitempty" doc:"the builder server that builds for amd64; empty: none. Left out: unchanged"`
	ServerARM64 *string `json:"server_arm64,omitempty" doc:"the builder server that builds for arm64; empty: none. Left out: unchanged"`
}

// Validate implements actions.Validator: the names are judged against the registry when saved.
func (SetBuildersIn) Validate() error { return nil }

// ---- the engine ----

func (e *BuildEngine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *BuildEngine) stamp() string { return jobs.FormatTime(e.now()) }

// gitRow is a git_sources row.
type gitRow struct {
	kind, repoURL, branch, dockerfile, contextDir string
	credentialID                                  sql.NullInt64
	credentialName                                sql.NullString
	tokenLost                                     bool
	installation                                  sql.NullInt64
	githubRepo                                    sql.NullString
	autoDeploy                                    bool
	statusProvider, statusName, statusHost        sql.NullString
	statusLost                                    bool
	folder                                        string         // a static site's folder of the repository, built without a Dockerfile
	configPath                                    sql.NullString // where serverdock.toml is read; NULL: not read
	method                                        build.Method
}

func loadGit(ctx context.Context, q rowQuerier, service int64) (gitRow, bool, error) {
	var g gitRow
	err := q.QueryRowContext(ctx, `SELECT g.kind, g.repo_url, g.branch, g.dockerfile, g.context_dir, g.credential_id, c.name, c.id IS NOT NULL AND c.token IS NULL,
		g.github_installation, g.github_repo, g.auto_deploy, g.status_provider, sc.name, sc.host, sc.id IS NOT NULL AND sc.token IS NULL,
		CASE WHEN g.static_folder THEN COALESCE((SELECT json_extract(static_json, '$.dir') FROM services WHERE id = g.service_id), '') ELSE '' END, g.config_path, g.method
		FROM git_sources g LEFT JOIN git_credentials c ON c.id = g.credential_id LEFT JOIN git_credentials sc ON sc.id = g.status_credential_id WHERE g.service_id = ?`, service).
		Scan(&g.kind, &g.repoURL, &g.branch, &g.dockerfile, &g.contextDir, &g.credentialID, &g.credentialName, &g.tokenLost, &g.installation, &g.githubRepo, &g.autoDeploy,
			&g.statusProvider, &g.statusName, &g.statusHost, &g.statusLost, &g.folder, &g.configPath, &g.method)
	if errors.Is(err, sql.ErrNoRows) {
		return gitRow{}, false, nil
	}
	return g, err == nil, err
}

func (g gitRow) out() *GitSourceOut {
	return &GitSourceOut{Kind: g.kind, RepoURL: g.repoURL, Branch: g.branch, Dockerfile: g.dockerfile, ContextDir: g.contextDir, Method: string(g.method),
		Credential: g.credentialName.String, GitHubRepo: g.githubRepo.String, AutoDeploy: g.autoDeploy, TokenLost: g.tokenLost,
		StatusProvider: g.statusProvider.String, StatusCredential: g.statusName.String, StatusTokenLost: g.statusLost}
}

// hasGit reports whether a service builds from git.
func hasGit(ctx context.Context, q rowQuerier, service int64) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM git_sources WHERE service_id = ?`, service).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// gitServiceMessage is why a plain deploy or image change is refused on a git service.
const gitServiceMessage = "this service builds from a git repository: start a build (builds.start) to deploy it, or set an image (services.set_source) to stop building from git"

// saveGit writes a service's git source in tx (resolving the credential and, for
// GitHub, the installation, which the caller looked up before the transaction).
func (e *BuildEngine) saveGit(ctx context.Context, tx *sql.Tx, service int64, g GitSourceIn, installation int64, now string) (toRailpack bool, _ error) {
	g = g.normalised()
	repo, err := build.ParseRepoURL(g.RepoURL)
	if err != nil {
		return false, actions.InvalidInput("repo_url: %v", err)
	}
	var had string
	if err := tx.QueryRowContext(ctx, `SELECT method FROM git_sources WHERE service_id = ?`, service).Scan(&had); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	method := cmp.Or(g.Method, had, string(build.MethodDockerfile))
	if method == string(build.MethodRailpack) && g.Dockerfile != "Dockerfile" {
		return false, actions.InvalidInput("dockerfile: a Railpack build uses no Dockerfile: leave it out")
	}
	// A folder of ready files is built without them; the default is what such a source shows.
	if g.Dockerfile != "Dockerfile" || g.ContextDir != "" {
		var folder bool
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT substr(json_extract(static_json, '$.dir'), 1, 1) <> '/' FROM services WHERE id = ?), 0)`, service).Scan(&folder); err != nil {
			return false, err
		}
		if folder {
			return false, actions.InvalidInput("%s", staticNoDockerfileMessage)
		}
	}
	kind := "git"
	var cred, inst, ghRepo any
	if g.GitHub {
		kind = "github"
		r, err := githubRepoOf(repo)
		if err != nil {
			return false, actions.InvalidInput("%v", err)
		}
		inst, ghRepo = installation, r
	}
	if g.Credential != "" {
		var id int64
		var host string
		err := tx.QueryRowContext(ctx, `SELECT id, host FROM git_credentials WHERE name = ?`, g.Credential).Scan(&id, &host)
		if errors.Is(err, sql.ErrNoRows) {
			return false, actions.InvalidInput("credential: no git token named %q (git_tokens.set)", g.Credential)
		}
		if err != nil {
			return false, err
		}
		if host != repo.HostKey() {
			return false, actions.InvalidInput("credential: that token is for another host; a token is only ever sent to its own host")
		}
		cred = id
	}
	var statusProvider, statusCred any
	if g.StatusProvider == nil && g.StatusCredential == "" && !g.GitHub {
		// Left out: kept, but only for the same repository. A token must not follow an
		// edited address to another one.
		var oldURL string
		var p sql.NullString
		var c sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT repo_url, status_provider, status_credential_id FROM git_sources WHERE service_id = ?`, service).Scan(&oldURL, &p, &c)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if old, perr := build.ParseRepoURL(oldURL); err == nil && perr == nil && p.Valid && c.Valid && sameRepo(old, repo) {
			statusProvider, statusCred = p.String, c.Int64
		}
	}
	if g.statusProvider() != "" {
		var id int64
		var host string
		err := tx.QueryRowContext(ctx, `SELECT id, host FROM git_credentials WHERE name = ?`, g.StatusCredential).Scan(&id, &host)
		if errors.Is(err, sql.ErrNoRows) {
			return false, actions.InvalidInput("status_credential: no git token named %q (git_tokens.set)", g.StatusCredential)
		}
		if err != nil {
			return false, err
		}
		if host != repo.HostKey() {
			return false, actions.InvalidInput("status_credential: that token is for another host; a token is only ever sent to its own host")
		}
		statusProvider, statusCred = g.statusProvider(), id
	}
	if err := separateTokens(ctx, tx, cred, statusCred); err != nil {
		return false, err
	}
	// A new Git source reads serverdock.toml (config_path ''), unless the service had it
	// switched off; a change keeps the switch.
	auto := g.AutoDeploy == nil || *g.AutoDeploy
	_, err = tx.ExecContext(ctx, `INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, auto_deploy, status_provider, status_credential_id, created_at, updated_at, config_path, method)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT CASE WHEN config_file_off THEN NULL ELSE '' END FROM services WHERE id = ?), ?)
		ON CONFLICT(service_id) DO UPDATE SET kind = excluded.kind, repo_url = excluded.repo_url, branch = excluded.branch, dockerfile = excluded.dockerfile,
			context_dir = excluded.context_dir, credential_id = excluded.credential_id, github_installation = excluded.github_installation,
			github_repo = excluded.github_repo, auto_deploy = excluded.auto_deploy, status_provider = excluded.status_provider,
			status_credential_id = excluded.status_credential_id, updated_at = excluded.updated_at, method = excluded.method,
			-- Plan 0066: what was learned about one address or branch says nothing about another.
			repo_id = CASE WHEN repo_url = excluded.repo_url THEN repo_id END,
			repo_warning = CASE WHEN repo_url = excluded.repo_url THEN repo_warning END,
			repo_warning_at = CASE WHEN repo_url = excluded.repo_url THEN repo_warning_at END,
			check_at = CASE WHEN repo_url = excluded.repo_url AND branch = excluded.branch THEN check_at END,
			check_commit = CASE WHEN repo_url = excluded.repo_url AND branch = excluded.branch THEN check_commit END,
			check_result = CASE WHEN repo_url = excluded.repo_url AND branch = excluded.branch THEN check_result END`,
		service, kind, repo.URL, g.Branch, g.Dockerfile, g.ContextDir, cred, inst, ghRepo, auto, statusProvider, statusCred, now, now, service, method)
	if err != nil {
		return false, err
	}
	if err := markStaticFolder(ctx, tx, service); err != nil {
		return false, err
	}
	return method == string(build.MethodRailpack) && had != method, nil
}

// separateTokens keeps the fetch tokens and the status tokens apart, over every
// source and the previews' settings: a Dockerfile can read the fetch token (G18), so it
// must never be one that writes statuses. Each argument is a token's id, or nil.
func separateTokens(ctx context.Context, tx *sql.Tx, fetch, status any) error {
	var shared bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM git_sources WHERE status_credential_id = ?1 OR credential_id = ?2)
		OR EXISTS (SELECT 1 FROM preview_settings WHERE status_credential_id = ?1 OR credential_id = ?2)`,
		fetch, status).Scan(&shared); err != nil {
		return err
	}
	if shared || (fetch != nil && fetch == status) {
		return actions.InvalidInput("a Dockerfile can read the token a build fetches with; store the status token separately")
	}
	return nil
}

// sameRepo compares two repository addresses by host and path.
func sameRepo(a, b build.Repo) bool {
	path := func(r build.Repo) string { return strings.TrimSuffix(strings.Trim(r.Path, "/"), ".git") }
	return a.HostKey() == b.HostKey() && path(a) == path(b)
}

// githubInstallation looks up the installation for a GitHub source (outside any
// transaction: it is a network call).
func (e *BuildEngine) githubInstallation(ctx context.Context, g GitSourceIn) (int64, error) {
	if !g.GitHub {
		return 0, nil
	}
	if e.GitHub == nil || !e.GitHub.Connected(ctx) {
		return 0, actions.Conflict("no GitHub App is connected: connect one in Settings › Builds first")
	}
	repo, _ := build.ParseRepoURL(g.RepoURL)
	r, err := githubRepoOf(repo)
	if err != nil {
		return 0, actions.InvalidInput("%v", err)
	}
	inst, err := e.GitHub.InstallationFor(ctx, r)
	if err != nil {
		return 0, actions.Conflict("the GitHub App is not installed on %s (or GitHub did not answer): install it on that repository, then try again", r)
	}
	return inst, nil
}

func (e *BuildEngine) setGitSource(ctx context.Context, c actions.Call, d *svcDeps, in SetGitSourceIn) (ServiceChangeOut, error) {
	inst, err := e.githubInstallation(ctx, in.Git)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	var id int64
	var before savedSettings
	var port int
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		now := d.stamp()
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		toRailpack, err := e.saveGit(ctx, tx, cur.id, in.Git, inst, now)
		if err != nil {
			return err
		}
		if toRailpack {
			if port, err = addPort(ctx, tx, d.Box, cur.id, c.Actor, now); err != nil {
				return err
			}
		}
		// A service that deployed an image keeps that image_ref until its first build
		// replaces it; a plain deploy is refused from now on (gitServiceMessage).
		_, err = tx.ExecContext(ctx, `UPDATE services SET updated_at = ? WHERE id = ?`, now, cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, err := d.out(ctx, row)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	notice := "saved: the next build uses this source"
	if port != 0 {
		notice += fmt.Sprintf(". The variable PORT=%d was added: Railpack's images listen where it says", port)
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: d.savedNotice(ctx, id, before, notice)}, nil
}

// MemberCommitMessage is why a member cannot name the commit to build.
const MemberCommitMessage = "needs an administrator to name a commit; a member builds the branch's newest one"

// start queues a build of a service as c.Actor.
func (e *BuildEngine) start(ctx context.Context, c actions.Call, d *svcDeps, in BuildStartIn, trigger string) (BuildStartOut, error) {
	if e.Jobs == nil || e.Builder == nil {
		return BuildStartOut{}, actions.Unavailable("builds are not available on this server")
	}
	// A commit id is not checked against the branch and can be a fork's, whose code would get
	// the app's secrets: a member builds the branch's newest commit.
	if in.Commit != "" && c.Actor.Role() == actions.RoleMember {
		return BuildStartOut{}, &actions.DeniedError{Reason: MemberCommitMessage}
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return BuildStartOut{}, err
	}
	// The build's deploy changes what runs beside a bind mount. A webhook builds as before.
	if c.Actor.Kind() != actions.KindWebhook {
		if err := d.bindGate(ctx, d.DB.R, c, r.id); err != nil {
			return BuildStartOut{}, err
		}
	}
	g, ok, err := loadGit(ctx, d.DB.R, r.id)
	if err != nil {
		return BuildStartOut{}, err
	}
	if !ok {
		return BuildStartOut{}, actions.InvalidInput("this service deploys an image, not a git repository: set a git source first (services.set_git_source)")
	}
	if trigger != jobs.TriggerUser && !g.autoDeploy {
		return BuildStartOut{}, actions.Conflict("automatic builds are off for this service")
	}
	if trigger != jobs.TriggerUser {
		err = mayRunUnattended(ctx, d.DB.R, d.Hooks, r.id, 0) // a push waits while a restore holds the app (plan 0046)
	} else {
		err = mayRun(ctx, d.DB.R, d.Hooks, r.id, 0, &c.Actor)
	}
	if err == nil {
		// The build ends in a deploy (plan 0052).
		err = mayStart(ctx, d.DB.R, r.id, c.Actor, saidStart(ctx))
	}
	if err != nil {
		return BuildStartOut{}, err
	}
	set, err := build.LoadSettings(ctx, d.DB.R)
	if err != nil {
		return BuildStartOut{}, err
	}
	nb := jobs.NewBuild{ServiceID: r.id, Ref: g.branch, Commit: in.Commit, Trigger: trigger, Actor: jobs.ActorOf(c.Actor),
		TimeoutS: BuildJobTimeout(set), SkipSeenCommit: trigger != jobs.TriggerUser}
	if trigger == jobs.TriggerGitHub && g.kind == "github" && in.Commit != "" {
		nb.StatusRepo, nb.StatusInstallation = g.githubRepo.String, g.installation.Int64
	}
	if trigger == jobs.TriggerGitHub && nb.StatusRepo == "" {
		nb.Trigger = jobs.TriggerWebhook
	}
	// The other hosts' statuses, for any build of the source (GitHub's stay the app's own).
	if g.kind == "git" && g.statusProvider.Valid && nb.Trigger != jobs.TriggerGitHub {
		if repo, err := build.ParseRepoURL(g.repoURL); err == nil && repo.HostKey() == g.statusHost.String {
			nb.StatusProvider, nb.StatusHost = g.statusProvider.String, repo.HostKey()
			nb.StatusRepo = strings.TrimSuffix(strings.Trim(repo.Path, "/"), ".git")
		}
	}
	// A push names the branch's head. A generic webhook (a CI job) may name any commit.
	if in.Commit != "" && strings.HasPrefix(c.Actor.ID(), GenericActorPrefix) {
		if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhooks WHERE service_id = ? AND provider = 'generic')`, r.id).Scan(&nb.CommitNamed); err != nil {
			return BuildStartOut{}, err
		}
	}
	// Asked again with the write: a Stop may have come in since, and the deploy this build
	// ends in takes start: true as judged here.
	said := saidStart(ctx)
	// A build that ServerDock catches up is guarded by what it was judged on, and goes
	// after what a person or a push asks for (plan 0066 E3).
	guard := catchUpOf(ctx)
	nb.Low = guard != nil
	nb.InTx = func(ctx context.Context, tx *sql.Tx) error {
		if err := mayStart(ctx, tx, r.id, c.Actor, said); err != nil || guard == nil {
			return err
		}
		return guard.claim(ctx, tx, r.id)
	}
	q, err := e.Jobs.EnqueueBuild(ctx, nb)
	switch {
	case errors.Is(err, jobs.ErrHeld):
		return BuildStartOut{}, actions.Conflict("%s", err.Error())
	case errors.Is(err, jobs.ErrDataSwitching):
		return BuildStartOut{}, actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrServiceDeleting):
		return BuildStartOut{}, actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrActorSessionGone):
		return BuildStartOut{}, &actions.DeniedError{Reason: SessionGoneMessage}
	case errors.Is(err, jobs.ErrInvalid):
		return BuildStartOut{}, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	case err != nil:
		return BuildStartOut{}, err
	}
	out := BuildStartOut{Service: r.project + "/" + r.name, Build: q.Number, Job: q.JobID, Status: jobs.StateQueued, Superseded: len(q.Superseded) + len(q.CancelRunning)}
	if q.Duplicate {
		out.Status = "duplicate"
	}
	if nb.StatusRepo != "" && !q.Duplicate {
		if nb.StatusProvider != "" {
			e.sendProviderStatus(q.BuildID, commitstatus.Pending, "Queued on ServerDock")
		} else {
			e.sendStatus(q.BuildID, nb.StatusInstallation, nb.StatusRepo, in.Commit, "pending", "Queued on ServerDock")
		}
	}
	return out, nil
}

// ---- reads ----

const buildCols = `b.number, b.status, COALESCE(b.stage, ''), COALESCE(b.reason_code, ''), COALESCE(b.reason, ''), b.trigger, b.actor_kind, b.ref,
	COALESCE(b.commit_sha, ''), COALESCE(b.image_tag, ''), b.source, dd.number, b.created_at, COALESCE(b.started_at, ''), COALESCE(b.finished_at, ''), COALESCE(b.builder_name, ''), CASE WHEN b.started_at IS NULL THEN '' ELSE b.method END, b.caught_up`

func scanBuild(sc interface{ Scan(...any) error }) (BuildOut, error) {
	var b BuildOut
	var actorKind string
	var dep sql.NullInt64
	err := sc.Scan(&b.Number, &b.Status, &b.Stage, &b.ReasonCode, &b.Reason, &b.Trigger, &actorKind, &b.Ref, &b.Commit, &b.ImageTag, &b.Source, &dep, &b.CreatedAt, &b.StartedAt, &b.FinishedAt, &b.Builder, &b.Method, &b.CaughtUp)
	if dep.Valid {
		n := int(dep.Int64)
		b.Deploy = &n
	}
	b.TriggeredBy = triggeredBy(actorKind)
	return b, err
}

func triggeredBy(kind string) string {
	switch kind {
	case string(actions.KindUser), string(actions.KindToken), string(actions.KindWebhook):
		return kind
	}
	return "system"
}

func (e *BuildEngine) list(ctx context.Context, d *svcDeps, in ServiceRefIn) (BuildsListOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return BuildsListOut{}, err
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT `+buildCols+` FROM builds b LEFT JOIN deploys dd ON dd.id = b.deploy_id
		WHERE b.service_id = ? ORDER BY b.number DESC LIMIT 20`, r.id)
	if err != nil {
		return BuildsListOut{}, err
	}
	defer rows.Close()
	out := BuildsListOut{Builds: []BuildOut{}}
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			return BuildsListOut{}, err
		}
		out.Builds = append(out.Builds, b)
	}
	return out, rows.Err()
}

func (e *BuildEngine) one(ctx context.Context, d *svcDeps, service string, number int) (BuildOut, int64, sql.NullInt64, error) {
	project, name, err := splitRef(service)
	if err != nil {
		return BuildOut{}, 0, sql.NullInt64{}, actions.InvalidInput("%v", err)
	}
	var id int64
	var job sql.NullInt64
	row := d.DB.R.QueryRowContext(ctx, `SELECT `+buildCols+`, b.id, b.job_id FROM builds b LEFT JOIN deploys dd ON dd.id = b.deploy_id
		JOIN services s ON s.id = b.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ? AND b.number = ?`, project, name, number)
	var b BuildOut
	var actorKind string
	var dep sql.NullInt64
	err = row.Scan(&b.Number, &b.Status, &b.Stage, &b.ReasonCode, &b.Reason, &b.Trigger, &actorKind, &b.Ref, &b.Commit, &b.ImageTag, &b.Source, &dep, &b.CreatedAt, &b.StartedAt, &b.FinishedAt, &b.Builder, &b.Method, &b.CaughtUp, &id, &job)
	if errors.Is(err, sql.ErrNoRows) {
		return BuildOut{}, 0, job, actions.NotFound("no build #%d of %s/%s", number, project, name)
	}
	if err != nil {
		return BuildOut{}, 0, job, err
	}
	if dep.Valid {
		n := int(dep.Int64)
		b.Deploy = &n
	}
	b.TriggeredBy = triggeredBy(actorKind)
	return b, id, job, nil
}

func (e *BuildEngine) get(ctx context.Context, d *svcDeps, in BuildRefIn) (BuildGetOut, error) {
	b, id, _, err := e.one(ctx, d, in.Service, in.Number)
	if err != nil {
		return BuildGetOut{}, err
	}
	out := BuildGetOut{Build: b, Cancellable: b.Status == "queued" || b.Status == "running"}
	out.Ahead, err = buildAhead(ctx, e.DB.R, "builds", id)
	return out, err
}

func (e *BuildEngine) log(ctx context.Context, d *svcDeps, in BuildLogIn) (BuildLogOut, error) {
	b, id, _, err := e.one(ctx, d, in.Service, in.Number)
	if err != nil {
		return BuildLogOut{}, err
	}
	if v, ok := e.live.Load(id); ok {
		text, next, tr := v.(*build.LogBuffer).Since(in.After)
		return BuildLogOut{Text: text, Next: next, Truncated: tr, Live: true, Kept: true}, nil
	}
	var text string
	var tr bool
	err = d.DB.R.QueryRowContext(ctx, `SELECT log, truncated FROM build_logs WHERE build_id = ?`, id).Scan(&text, &tr)
	if errors.Is(err, sql.ErrNoRows) {
		live := b.Status == "queued" || b.Status == "running"
		return BuildLogOut{Live: live, Kept: live}, nil
	}
	if err != nil {
		return BuildLogOut{}, err
	}
	after := min(max(in.After, 0), int64(len(text)))
	return BuildLogOut{Text: text[after:], Next: int64(len(text)), Truncated: tr, Kept: true}, nil
}

func (e *BuildEngine) cancel(ctx context.Context, d *svcDeps, by actions.Actor, in BuildRefIn) (BuildCancelOut, error) {
	b, _, job, err := e.one(ctx, d, in.Service, in.Number)
	if err != nil {
		return BuildCancelOut{}, err
	}
	if b.Status != "queued" && b.Status != "running" {
		return BuildCancelOut{}, actions.Conflict("build #%d has already finished (%s)", in.Number, b.Status)
	}
	if !job.Valid || e.Jobs == nil {
		return BuildCancelOut{}, actions.Conflict("build #%d has no job to cancel", in.Number)
	}
	// Cancelling a move is an administrator's: its build ends it too. Its deploy is a data
	// deploy, which deploys.cancel already keeps to one.
	if !by.Admin() {
		var moving bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves m JOIN jobs j ON j.lock_key = 'service:' || m.to_service_id
			WHERE j.id = ? AND m.state IN ('preparing', 'running'))`, job.Int64).Scan(&moving); err != nil {
			return BuildCancelOut{}, err
		}
		if moving {
			return BuildCancelOut{}, &actions.DeniedError{Reason: "only an administrator can cancel the build of a move"}
		}
	}
	if err := e.Jobs.Cancel(ctx, job.Int64, "cancelled"); err != nil {
		if errors.Is(err, jobs.ErrNotCancellable) {
			return BuildCancelOut{}, actions.Conflict("build #%d has already finished", in.Number)
		}
		return BuildCancelOut{}, err
	}
	e.sweepUploads() // a queued build ends here, and no job of it ever runs
	out := BuildCancelOut{Service: in.Service, Number: in.Number, Status: "cancelling"}
	if b.Status == "queued" {
		out.Status = "cancelled"
		e.cancelled(ctx, job.Int64)
		d.settleCancelled(ctx, job.Int64)
	}
	return out, nil
}

func (e *BuildEngine) settingsSet(ctx context.Context, in BuildSettingsIn) (BuildSettingsOut, error) {
	if err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error { return build.SaveSettings(ctx, tx, in.Settings) }); err != nil {
		return BuildSettingsOut{}, err
	}
	return e.settingsOut(ctx)
}

// setBuilders chooses where apps are built. A builder is given their source, Git token and
// build variables and makes the images that run, so this is its own action.
func (e *BuildEngine) setBuilders(ctx context.Context, in SetBuildersIn) (BuildSettingsOut, error) {
	chosen := map[string]string{}
	for arch, name := range map[string]*string{"amd64": in.ServerAMD64, "arm64": in.ServerARM64} {
		if name == nil {
			continue
		}
		// What is saved already is left alone: a builder that is away must not stop the
		// other choice from being saved.
		if saved, err := build.DefaultBuilder(ctx, e.DB.R, arch); err != nil {
			return BuildSettingsOut{}, err
		} else if *name != "" && strings.EqualFold(*name, saved) {
			continue
		}
		stored, err := e.chooseBuilder(ctx, arch, *name)
		if err != nil {
			return BuildSettingsOut{}, err
		}
		chosen[arch] = stored
	}
	if err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for arch, name := range chosen {
			// Asked again with the write: the server may have been kept for forks meanwhile.
			if kept, err := ForkServer(ctx, tx, name); name == "" {
				// none: nothing to ask
			} else if err != nil {
				return err
			} else if kept {
				return actions.Conflict("%s is kept for the previews of forks, so it cannot be the builder for anything else", name)
			}
			if err := build.SaveDefaultBuilder(ctx, tx, arch, name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return BuildSettingsOut{}, err
	}
	return e.settingsOut(ctx)
}

// chooseBuilder checks a server named as the default builder for arch and returns the
// registry's spelling of its name.
func (e *BuildEngine) chooseBuilder(ctx context.Context, arch, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	var stored string
	err := e.DB.R.QueryRowContext(ctx, `SELECT name FROM servers WHERE name = ? COLLATE NOCASE AND state = 'enrolled'`, name).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", actions.Conflict("there is no enrolled server of that name")
	} else if err != nil {
		return "", err
	}
	got, err := e.builderArch(ctx, RemoteServer(stored))
	if err != nil {
		return "", actions.Conflict("%s cannot be the builder now: %s. Turn it on there with: serverdock-agent builder on", stored, agent.CleanText(err.Error(), 200))
	}
	if got != arch {
		return "", actions.Conflict("%s is %s, so it cannot build for %s", stored, agent.CleanText(got, 16), arch)
	}
	return stored, nil
}

func (e *BuildEngine) settingsOut(ctx context.Context) (BuildSettingsOut, error) {
	out := BuildSettingsOut{Image: build.BuildKitImage}
	var err error
	if out.Settings, err = build.LoadSettings(ctx, e.DB.R); err != nil {
		return out, err
	}
	if out.ServerAMD64, err = build.DefaultBuilder(ctx, e.DB.R, "amd64"); err != nil {
		return out, err
	}
	out.ServerARM64, err = build.DefaultBuilder(ctx, e.DB.R, "arm64")
	return out, err
}

// ---- registration ----

func registerBuildActions(r *actions.Registry, d *svcDeps, e *BuildEngine) {
	e.svc = d
	if e.Log == nil {
		e.Log = slog.New(slog.DiscardHandler)
	}
	actions.Register(r, actions.Def[SetGitSourceIn, ServiceChangeOut]{
		Name: "services.set_git_source", Summary: "Build a service from a git repository (https), with its Dockerfile or with Railpack, or change its repository, branch, method, Dockerfile, context or token. Takes effect at the next build. A plain deploy is refused afterwards; services.set_source switches back to an image. The repository's Dockerfile can read the git token used to fetch it; commit statuses to GitLab, Gitea or Bitbucket use a token of their own that the build never gets. A new source reads serverdock.toml from the repository: whoever can push can then change the port, the command and more (services.set_config_file switches it off). Needs a signed-in session; API tokens cannot run it.",
		// Sensitive (a signed-in session, no API tokens): it decides which
		// repository a stored git token is sent to, and that repository's Dockerfile can
		// read the token (ADR 0021, G18).
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in SetGitSourceIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SetGitSourceIn) (ServiceChangeOut, error) {
			return e.setGitSource(ctx, c, d, in)
		},
	})
	actions.Register(r, actions.Def[BuildStartIn, BuildStartOut]{
		Name: "builds.start", Summary: "Build a git service's branch (or one commit) on this server and, when the build succeeds, deploy it. A newer build replaces older queued ones. Webhooks bound to the service may run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, WebhookAllowed: true, Target: func(in BuildStartIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in BuildStartIn) (BuildStartOut, error) {
			trigger := jobs.TriggerUser
			if c.Actor.Kind() == actions.KindWebhook {
				trigger = jobs.TriggerWebhook
				if strings.HasPrefix(c.Actor.ID(), GitHubActorPrefix) {
					trigger = jobs.TriggerGitHub
				}
			}
			return e.start(withStart(ctx, in.Start), c, d, in, trigger)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, BuildsListOut]{
		Name: "builds.list", Summary: "A service's newest 20 builds: status, stage, reason, commit and the deploy each queued.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (BuildsListOut, error) {
			return e.list(ctx, d, in)
		},
	})
	actions.Register(r, actions.Def[BuildRefIn, BuildGetOut]{
		Name: "builds.get", Summary: "One build: its status, stage and reason, and whether it can be cancelled.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in BuildRefIn) (BuildGetOut, error) {
			return e.get(ctx, d, in)
		},
	})
	actions.Register(r, actions.Def[BuildLogIn, BuildLogOut]{
		Name: "builds.log", Summary: "A build's output, live while it runs (ask again with after=next). Tokens, credentials in URLs and Authorization values are removed first; builds never receive the app's secrets. Build output comes from the repository, so an API token needs write scope; MCP never gets it.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in BuildLogIn) (BuildLogOut, error) {
			return e.log(ctx, d, in)
		},
	})
	actions.Register(r, actions.Def[BuildRefIn, BuildCancelOut]{
		Name: "builds.cancel", Summary: "Cancel a queued build, or stop a running one.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in BuildRefIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in BuildRefIn) (BuildCancelOut, error) {
			return e.cancel(ctx, d, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[actions.None, BuildSettingsOut]{
		Name: "builds.settings_get", Summary: "The build limits: memory and CPU of the build container, the build cache's size cap, how many builds run at once, and the longest a build may take; and the builder server chosen for each processor. A builder server has limits of its own.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (BuildSettingsOut, error) {
			return e.settingsOut(ctx)
		},
	})
	actions.Register(r, actions.Def[BuildSettingsIn, BuildSettingsOut]{
		Name: "builds.settings_set", Summary: "Set the build limits (the complete set). Memory and CPU apply from the next build (the build container is recreated); the cache cap is enforced after each build.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(BuildSettingsIn) string { return "builds" },
		Execute: func(ctx context.Context, _ actions.Call, in BuildSettingsIn) (BuildSettingsOut, error) {
			return e.settingsSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[SetBuildersIn, BuildSettingsOut]{
		Name: "builds.set_builders", Summary: "Choose the builder server for each processor. From the next build on, apps for that processor are fetched and built there: root on that server can read their source, Git tokens and variables, and controls every image it builds. Needs a signed-in session; API tokens cannot run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: func(SetBuildersIn) string { return "builds" },
		Execute: func(ctx context.Context, _ actions.Call, in SetBuildersIn) (BuildSettingsOut, error) {
			return e.setBuilders(ctx, in)
		},
	})
	actions.Register(r, actions.Def[actions.None, ClearCacheOut]{
		Name: "builds.clear_cache", Summary: "Empty ServerDock's own BuildKit cache (the volume git builds use): the next git build downloads and builds everything again, so it takes longer. Nothing else changes. Refused while a build runs, and when Docker says a container still uses the volume. It never touches Docker's own build cache.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(actions.None) string { return "builds" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ClearCacheOut, error) {
			return e.clearCache(ctx)
		},
	})
	actions.Register(r, actions.Def[RunBuildIn, RunBuildOut]{
		Name: "jobs.run_build", Summary: "Run a queued build (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, JobOnly: true, WebhookAllowed: true,
		Target: func(in RunBuildIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RunBuildIn) (RunBuildOut, error) {
			return e.runBuild(ctx, c, in)
		},
	})
}

// GitHubActorPrefix starts the id of the webhook actor of GitHub push events
// ("github:<app id>"); a generic webhook's id is "hook:<public id>".
const (
	GitHubActorPrefix  = "github:"
	GenericActorPrefix = "hook:"
)

// formatID is a short helper for job-related text.
func formatID(n int64) string { return strconv.FormatInt(n, 10) }

// ClearCacheOut is the output of builds.clear_cache.
type ClearCacheOut struct {
	Removed  bool   `json:"removed" doc:"the cache volume was removed (false: there was none)"`
	WasBytes *int64 `json:"was_bytes,omitempty" doc:"how big the cache was, from the last disk-use answer (absent when none was kept)"`
	Summary  string `json:"summary"`
}

// clearCache empties the BuildKit cache. The disk-use answer is dropped afterwards,
// whatever the outcome.
func (e *BuildEngine) clearCache(ctx context.Context) (ClearCacheOut, error) {
	if e.Builder == nil {
		return ClearCacheOut{}, actions.Unavailable("builds are not available on this server")
	}
	var was *int64
	if r, ok := e.Disk.CachedRow(RowBuildCache); ok && r.Bytes != nil {
		was = r.Bytes
	}
	defer e.Disk.Invalidate()
	removed, err := e.Builder.ClearCache(ctx)
	var ce *build.CacheError
	switch {
	case errors.Is(err, build.ErrBuildActive):
		return ClearCacheOut{}, actions.Conflict("%s", err.Error())
	case errors.As(err, &ce) && ce.Conflict:
		return ClearCacheOut{}, actions.Conflict("%s", ce.Msg)
	case errors.As(err, &ce):
		return ClearCacheOut{}, actions.Unavailable("%s", ce.Msg)
	case err != nil:
		return ClearCacheOut{}, err
	}
	out := ClearCacheOut{Removed: removed, Summary: "There was no build cache to empty."}
	if removed {
		out.WasBytes = was
		out.Summary = "The build cache is emptied: the next git build starts from nothing."
		if was != nil {
			out.Summary = "The build cache is emptied (about " + sizeText(*was) + " freed): the next git build starts from nothing."
		}
	}
	return out, nil
}

// BuildJobTimeout bounds a build's job: the build, the load, the wait for a server that is
// away, the transfer and a margin. Where the build runs and where the image goes are known
// only when the job runs, so every job has all of it; the inner limits end a stuck one.
func BuildJobTimeout(set build.Settings) int {
	return set.TimeoutS + int((build.LoadMargin+targetWait+build.LoadMaxTime)/time.Second) + 120
}

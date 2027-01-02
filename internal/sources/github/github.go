// Package github is ServerDock's GitHub App (plan 0007): created with GitHub's
// manifest flow, it receives push events, hands out short-lived installation
// tokens for builds and sends commit statuses. One app per install.
//
// Every call to GitHub goes through rule 10's client (netpolicy: https only, public
// addresses only, judged on the dialled IP), with a timeout and capped bodies. The
// app's private key, webhook secret and client secret are sealed with the master key
// and never returned; nothing is cached (each use opens them and drops them).
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/gitrefs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Defaults of the endpoints (tests point them at a local server).
const (
	APIBase = "https://api.github.com"
	WebBase = "https://github.com"
	// maxBody caps every answer read from GitHub.
	maxBody = 1 << 20
	// callTimeout bounds one call.
	callTimeout = 15 * time.Second
	// stateTTL is how long a manifest flow may take.
	stateTTL = 10 * time.Minute
)

// ErrNotConnected is "no app is set up".
var ErrNotConnected = errors.New("github: no GitHub App is connected")

// App is the GitHub App of this install.
type App struct {
	DB    *store.Store
	Box   *secretbox.Box
	Cache webhook.Replay
	// Policy builds rule 10's policy for each call (complete false: refused).
	Policy func(ctx context.Context) (netpolicy.Policy, bool, error)
	Log    *slog.Logger
	Now    func() time.Time

	// Test hooks: a client and base URLs used instead of the policy client.
	client           *http.Client
	apiBase, webBase string
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *App) api() string {
	if a.apiBase != "" {
		return a.apiBase
	}
	return APIBase
}

func (a *App) web() string {
	if a.webBase != "" {
		return a.webBase
	}
	return WebBase
}

func (a *App) httpClient(ctx context.Context) (*http.Client, error) {
	if a.client != nil {
		return a.client, nil
	}
	if a.Policy == nil {
		return nil, errors.New("github: the outbound-address policy is not wired")
	}
	p, complete, err := a.Policy(ctx)
	if err != nil || !complete {
		return nil, errors.New("github: this server's networks could not be read, so GitHub's address could not be checked")
	}
	return p.HTTPClient(callTimeout), nil
}

// creds is the app's sealed material, opened for one use.
type creds struct {
	appID         int64
	slug, htmlURL string
	key           *rsa.PrivateKey
	webhookSecret []byte
}

func aad(appID int64, what string) string {
	return "github_app/" + strconv.FormatInt(appID, 10) + "/" + what
}

func (a *App) load(ctx context.Context, withKey bool) (creds, error) {
	var c creds
	var pk, ws []byte
	err := a.DB.R.QueryRowContext(ctx, `SELECT app_id, slug, html_url, private_key, webhook_secret FROM github_app WHERE id = 1`).Scan(&c.appID, &c.slug, &c.htmlURL, &pk, &ws)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotConnected
	}
	if err != nil {
		return c, err
	}
	if a.Box == nil {
		return c, errors.New("github: the master key is not loaded")
	}
	if c.webhookSecret, err = a.Box.Open(aad(c.appID, "webhook_secret"), ws); err != nil {
		return c, errors.New("github: the app's secrets cannot be decrypted with this master key")
	}
	if withKey {
		raw, err := a.Box.Open(aad(c.appID, "private_key"), pk)
		if err != nil {
			return c, errors.New("github: the app's key cannot be decrypted with this master key")
		}
		if c.key, err = parseKey(raw); err != nil {
			return c, err
		}
	}
	return c, nil
}

func parseKey(raw []byte) (*rsa.PrivateKey, error) {
	blk, _ := pem.Decode(raw)
	if blk == nil {
		return nil, errors.New("github: the app key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, errors.New("github: the app key cannot be read")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github: the app key is not RSA")
	}
	return rk, nil
}

// JWT is the app's RS256 token (plan 0007 D10): iat 60 s in the past (clock skew),
// exp 9 minutes ahead (GitHub allows 10), iss the app id.
func JWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	h := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{now.Add(-60 * time.Second).Unix(), now.Add(9 * time.Minute).Unix(), strconv.FormatInt(appID, 10)})
	signing := h + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// do sends one request to GitHub's API and decodes a JSON answer into out. auth is
// "Bearer <jwt>" or "token <installation token>" ("" for none). Error texts never
// carry the body of a request or a credential.
func (a *App) do(ctx context.Context, method, path, auth string, body any, want int, out any) error {
	hc, err := a.httpClient(ctx)
	if err != nil {
		return err
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, method, a.api()+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ServerDock")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("github: %s %w", path, gitrefs.ErrNoAnswer)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("github: reading the answer: %w", err)
	}
	if resp.StatusCode != want {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		err := fmt.Errorf("github: %s answered %d: %s", strings.SplitN(path, "?", 2)[0], resp.StatusCode, agent.CleanText(e.Message, 160))
		// Failing or limiting is not a refusal (plan 0066): callers can tell them apart.
		limited := resp.StatusCode == http.StatusForbidden && (resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0")
		switch {
		case resp.StatusCode == http.StatusTooManyRequests || limited:
			return fmt.Errorf("%w: %w", err, gitrefs.ErrBusy)
		case resp.StatusCode >= http.StatusInternalServerError:
			return fmt.Errorf("%w: %w", err, gitrefs.ErrNoAnswer)
		}
		return err
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("github: the answer is not what was expected")
		}
	}
	return nil
}

// Connected reports whether an app row exists.
func (a *App) Connected(ctx context.Context) bool {
	var one int
	return a.DB.R.QueryRowContext(ctx, `SELECT 1 FROM github_app WHERE id = 1`).Scan(&one) == nil
}

func (a *App) bearer(ctx context.Context) (string, int64, error) {
	c, err := a.load(ctx, true)
	if err != nil {
		return "", 0, err
	}
	j, err := JWT(c.appID, c.key, a.now())
	if err != nil {
		return "", 0, err
	}
	return "Bearer " + j, c.appID, nil
}

func splitRepo(repo string) (string, string, error) {
	r, err := build.ValidGitHubRepo(repo)
	if err != nil {
		return "", "", err
	}
	o, n, _ := strings.Cut(r, "/")
	return o, n, nil
}

// InstallationFor finds the app's installation on owner/name.
func (a *App) InstallationFor(ctx context.Context, repo string) (int64, error) {
	o, n, err := splitRepo(repo)
	if err != nil {
		return 0, err
	}
	auth, _, err := a.bearer(ctx)
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := a.do(ctx, http.MethodGet, "/repos/"+url.PathEscape(o)+"/"+url.PathEscape(n)+"/installation", auth, nil, http.StatusOK, &out); err != nil {
		return 0, err
	}
	if out.ID <= 0 {
		return 0, errors.New("github: no installation")
	}
	return out.ID, nil
}

// installToken asks for an installation token limited to perms and to the one
// repository named (owner/name): a build of one repository never holds read access to
// the other repositories the app is installed on.
func (a *App) installToken(ctx context.Context, installation int64, repo string, perms map[string]string) (string, error) {
	out, err := a.accessToken(ctx, installation, repo, perms)
	return out.Token, err
}

type accessToken struct {
	Token        string `json:"token"`
	Repositories []struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repositories"`
}

func (a *App) accessToken(ctx context.Context, installation int64, repo string, perms map[string]string) (accessToken, error) {
	var none, out accessToken
	_, name, err := splitRepo(repo)
	if err != nil {
		return none, err
	}
	if installation <= 0 {
		return none, errors.New("github: no installation")
	}
	auth, _, err := a.bearer(ctx)
	if err != nil {
		return none, err
	}
	if err := a.do(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(installation, 10)+"/access_tokens", auth,
		map[string]any{"repositories": []string{name}, "permissions": perms}, http.StatusCreated, &out); err != nil {
		return none, err
	}
	if len(out.Token) < 8 || strings.ContainsAny(out.Token, "\r\n ") {
		return none, errors.New("github: the token in the answer is not valid")
	}
	return out, nil
}

// TokenRepo is Token together with the id and name GitHub gives the repository the token
// is for (plan 0066); id 0 when the answer does not say.
func (a *App) TokenRepo(ctx context.Context, installation int64, repo string) (string, int64, string, error) {
	out, err := a.accessToken(ctx, installation, repo, map[string]string{"contents": "read"})
	if err != nil {
		return "", 0, "", err
	}
	if len(out.Repositories) == 1 {
		return out.Token, out.Repositories[0].ID, out.Repositories[0].FullName, nil
	}
	// The token answer did not name it: ask once. What cannot be read stays unknown.
	var r struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	}
	owner, name, err := splitRepo(repo)
	if err != nil || a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+name, "Bearer "+out.Token, nil, http.StatusOK, &r) != nil {
		return out.Token, 0, "", nil
	}
	return out.Token, r.ID, r.FullName, nil
}

// Token is a read-only installation token for a build of repo (contents: read, that
// repository only). It is a secret, valid for an hour; the caller keeps it only for
// the build. The repository's Dockerfile can read it (ADR 0021, G18).
func (a *App) Token(ctx context.Context, installation int64, repo string) (string, error) {
	return a.installToken(ctx, installation, repo, map[string]string{"contents": "read"})
}

// SetStatus sends a commit status. Only statuses:write is asked for.
func (a *App) SetStatus(ctx context.Context, installation int64, repo, sha, state, description, targetURL string) error {
	return a.SetNamedStatus(ctx, installation, repo, sha, "ServerDock", state, description, targetURL)
}

// SetNamedStatus is SetStatus under another name than a build's.
func (a *App) SetNamedStatus(ctx context.Context, installation int64, repo, sha, name, state, description, targetURL string) error {
	o, n, err := splitRepo(repo)
	if err != nil {
		return err
	}
	if build.ValidCommit(sha) != nil {
		return errors.New("github: bad commit")
	}
	switch state {
	case "pending", "success", "failure", "error":
	default:
		return errors.New("github: bad state")
	}
	tok, err := a.installToken(ctx, installation, repo, map[string]string{"statuses": "write"})
	if err != nil {
		return err
	}
	body := map[string]string{"state": state, "description": agent.CleanText(description, 140), "context": name}
	if targetURL != "" {
		body["target_url"] = targetURL
	}
	return a.do(ctx, http.MethodPost, "/repos/"+url.PathEscape(o)+"/"+url.PathEscape(n)+"/statuses/"+sha, "token "+tok, body, http.StatusCreated, nil)
}

// ---- the manifest flow ----

// Manifest is what the panel posts to GitHub to create the app.
type Manifest struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	HookAttributes     map[string]any    `json:"hook_attributes"`
	RedirectURL        string            `json:"redirect_url"`
	Public             bool              `json:"public"`
	DefaultPermissions map[string]string `json:"default_permissions"`
	DefaultEvents      []string          `json:"default_events"`
}

// NewManifest builds the manifest for a panel reached at https://host. The app asks
// for the least it needs: read the code and the pull requests, write commit statuses,
// receive pushes and pull requests (previews, plan 0045).
func NewManifest(host, suffix string) Manifest {
	base := "https://" + host
	return Manifest{
		Name: "ServerDock " + suffix, URL: base,
		HookAttributes:     map[string]any{"url": base + "/api/v1/hooks/github", "active": true},
		RedirectURL:        base + "/settings/builds",
		Public:             false,
		DefaultPermissions: map[string]string{"contents": "read", "statuses": "write", "metadata": "read", "pull_requests": "read"},
		DefaultEvents:      []string{"push", "pull_request"},
	}
}

// BeginManifest stores a new one-time state (its hash) and returns it.
func (a *App) BeginManifest(ctx context.Context) (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	state := hex.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(state))
	exp := a.now().Add(stateTTL).UTC().Format(time.RFC3339)
	err := a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO github_manifest_state(id, state_hash, expires_at) VALUES (1, ?, ?)
			ON CONFLICT(id) DO UPDATE SET state_hash = excluded.state_hash, expires_at = excluded.expires_at`, hex.EncodeToString(sum[:]), exp)
		return err
	})
	return state, err
}

// Complete exchanges the code GitHub returned for the app's credentials, after the
// state matched (constant time, once, within ten minutes), and seals them.
func (a *App) Complete(ctx context.Context, code, state string) (Status, error) {
	if len(code) < 8 || len(code) > 128 || strings.ContainsAny(code, "/?#% ") || len(state) != 48 {
		return Status{}, errors.New("the code or state from GitHub is not valid")
	}
	if a.Connected(ctx) {
		return Status{}, errors.New("a GitHub App is already connected: disconnect it first")
	}
	var hash, exp string
	err := a.DB.R.QueryRowContext(ctx, `SELECT state_hash, expires_at FROM github_manifest_state WHERE id = 1`).Scan(&hash, &exp)
	if err != nil {
		return Status{}, errors.New("no GitHub App creation was started here, or it expired: start again")
	}
	sum := sha256.Sum256([]byte(state))
	t, terr := time.Parse(time.RFC3339, exp)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(hash)) != 1 || terr != nil || a.now().After(t) {
		return Status{}, errors.New("the state from GitHub does not match or has expired: start again")
	}
	_ = a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM github_manifest_state WHERE id = 1`)
		return err
	})
	var conv struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		HTMLURL       string `json:"html_url"`
		ClientID      string `json:"client_id"`
		ClientSecret  string `json:"client_secret"`
		WebhookSecret string `json:"webhook_secret"`
		PEM           string `json:"pem"`
	}
	if err := a.do(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, http.StatusCreated, &conv); err != nil {
		return Status{}, err
	}
	if conv.ID <= 0 || conv.WebhookSecret == "" || conv.PEM == "" || !strings.HasPrefix(conv.HTMLURL, a.web()+"/") {
		return Status{}, errors.New("GitHub's answer is missing the app's id, key or webhook secret")
	}
	if _, err := parseKey([]byte(conv.PEM)); err != nil {
		return Status{}, err
	}
	if a.Box == nil {
		return Status{}, errors.New("the master key is not loaded")
	}
	pk, err1 := a.Box.Seal(aad(conv.ID, "private_key"), []byte(conv.PEM))
	ws, err2 := a.Box.Seal(aad(conv.ID, "webhook_secret"), []byte(conv.WebhookSecret))
	cs, err3 := a.Box.Seal(aad(conv.ID, "client_secret"), []byte(conv.ClientSecret))
	if err := errors.Join(err1, err2, err3); err != nil {
		return Status{}, err
	}
	err = a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO github_app(id, app_id, slug, html_url, client_id, private_key, webhook_secret, client_secret, created_at)
			VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?)`, conv.ID, agent.CleanText(conv.Slug, 64), agent.CleanText(conv.HTMLURL, 256), agent.CleanText(conv.ClientID, 64),
			pk, ws, cs, a.now().UTC().Format("2006-01-02T15:04:05.000Z"))
		return err
	})
	if err != nil {
		return Status{}, err
	}
	return a.Status(ctx)
}

// Status is what the panel shows of the app.
type Status struct {
	Connected  bool   `json:"connected"`
	AppID      int64  `json:"app_id,omitempty"`
	Slug       string `json:"slug,omitempty"`
	HTMLURL    string `json:"html_url,omitempty" doc:"the app's page on GitHub"`
	InstallURL string `json:"install_url,omitempty" doc:"where to install the app on repositories"`
	CreatedAt  string `json:"created_at,omitempty"`
}

// Status reads the app's public facts.
func (a *App) Status(ctx context.Context) (Status, error) {
	var s Status
	err := a.DB.R.QueryRowContext(ctx, `SELECT app_id, slug, html_url, created_at FROM github_app WHERE id = 1`).Scan(&s.AppID, &s.Slug, &s.HTMLURL, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Status{}, nil
	}
	if err != nil {
		return Status{}, err
	}
	s.Connected = true
	if strings.HasPrefix(s.HTMLURL, a.web()+"/") {
		s.InstallURL = s.HTMLURL + "/installations/new"
	}
	return s, nil
}

// Disconnect forgets the app (its keys). The app itself stays on GitHub until the
// owner deletes it there. No push can arrive through it any more, so what its pushes
// proved and showed ends with it (plan 0066 E1).
func (a *App) Disconnect(ctx context.Context) error {
	return a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM github_app WHERE id = 1`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE git_sources SET push_proven_at = NULL, seen_sha = NULL WHERE kind = 'github'`)
		return err
	})
}

// ---- push events ----

var dummySecret = []byte("serverdock-github-dummy-secret-00000000000000000")

const zeroSHA = "0000000000000000000000000000000000000000"

// Push verifies a delivery to /api/v1/hooks/github (signature first, then the
// replay cache, then the body) and returns the builds it asks for: one per service
// that builds this repository's pushed branch from GitHub with automatic builds on.
// Only push events act; ping and everything else is accepted and ignored. No pull
// request event is subscribed, so a fork can never trigger a build.
func (a *App) Push(ctx context.Context, h http.Header, body []byte) ([]webhook.Call, error) {
	c, err := a.load(ctx, false)
	secret := c.webhookSecret
	if err != nil {
		secret = dummySecret
	}
	verr := webhook.VerifyGitHub(secret, h.Get("X-Hub-Signature-256"), body)
	if err != nil || verr != nil {
		return nil, webhook.ErrUnauthorized
	}
	delivery := h.Get("X-GitHub-Delivery")
	if len(delivery) < 8 || len(delivery) > 64 {
		return nil, webhook.ErrUnauthorized
	}
	// Pull requests have their own way, before the quota of pushes is touched (plan 0045).
	if h.Get("X-GitHub-Event") == "pull_request" {
		return a.pull(ctx, "github:"+strconv.FormatInt(c.appID, 10), delivery, body)
	}
	// The signature does not cover the delivery id, so the body is remembered too.
	if err := a.Cache.AddAll(ctx, "github", webhook.DeliveryIDs(delivery, body), webhook.GitHubReplayTTL, webhook.GitHubQuota, a.now()); err != nil {
		return nil, err
	}
	if h.Get("X-GitHub-Event") != "push" {
		return nil, nil
	}
	var p struct {
		Ref     string `json:"ref"`
		After   string `json:"after"`
		Deleted bool   `json:"deleted"`
		Head    struct {
			Message string `json:"message"`
		} `json:"head_commit"`
		Repo struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repository"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, errors.New("github: the push event could not be read")
	}
	// Plan 0066: a verified push names the repository's fixed id, also one that starts nothing.
	if repo, err := build.ValidGitHubRepo(p.Repo.FullName); err == nil && p.Repo.ID > 0 {
		if err := a.learnRepo(ctx, repo, p.Installation.ID, strconv.FormatInt(p.Repo.ID, 10)); err != nil {
			return nil, err
		}
	}
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if !ok || p.Deleted || p.After == zeroSHA || build.ValidBranch(branch) != nil || build.ValidCommit(p.After) != nil {
		return nil, nil // a tag, a deleted branch, or an odd name: nothing to build
	}
	repo, err := build.ValidGitHubRepo(p.Repo.FullName)
	if err != nil {
		return nil, nil
	}
	skip := webhook.SkipsBuild(p.Head.Message)
	// Plan 0066 E1: pushes of this branch reach these apps, also one that starts nothing.
	if err := a.provePushes(ctx, repo, branch, p.Installation.ID, p.After, skip); err != nil {
		return nil, err
	}
	if skip {
		return nil, nil // the commit asks for no build
	}
	rows, err := a.DB.R.QueryContext(ctx, `SELECT pr.name, s.name FROM git_sources g JOIN services s ON s.id = g.service_id JOIN projects pr ON pr.id = s.project_id
		WHERE g.kind = 'github' AND g.github_repo = ? AND g.branch = ? AND g.auto_deploy = 1 AND g.github_installation = ? ORDER BY s.id`,
		repo, branch, p.Installation.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []webhook.Call
	leftOut := 0
	for rows.Next() {
		var project, name string
		if err := rows.Scan(&project, &name); err != nil {
			return nil, err
		}
		if len(calls) == maxAppsPerPush {
			leftOut++
			continue
		}
		in, _ := json.Marshal(struct {
			Service string `json:"service"`
			Commit  string `json:"commit"`
		}{project + "/" + name, p.After})
		calls = append(calls, webhook.Call{ActorID: "github:" + strconv.FormatInt(c.appID, 10), Target: project + "/" + name, Action: "builds.start", Input: in})
	}
	if leftOut > 0 {
		calls[0].LeftOut = leftOut
		if a.Log != nil {
			a.Log.Warn("a push names more apps than one delivery builds: the others were left out", "repository", repo, "branch", branch, "built", len(calls), "left_out", leftOut)
		}
	}
	return calls, rows.Err()
}

// learnRepo keeps the repository's id for the apps of that repository and ends a warning
// about it: the delivery that names it was verified. It writes only what changes.
func (a *App) learnRepo(ctx context.Context, repo string, installation int64, id string) error {
	return a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE git_sources SET repo_id = ?1, repo_warning = NULL, repo_warning_at = NULL
			WHERE kind = 'github' AND github_repo = ?2 AND github_installation = ?3 AND (repo_id IS NOT ?1 OR repo_warning IS NOT NULL)`, id, repo, installation)
		return err
	})
}

// provePushes writes that a verified push of the branch arrived, for the apps that a push
// builds: the first maxAppsPerPush with automatic builds on, in Push's order. A commit that
// asks for no build is also handled, for every app of the branch: no later start builds it.
func (a *App) provePushes(ctx context.Context, repo, branch string, installation int64, commit string, skipped bool) error {
	return a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE git_sources SET seen_sha = CASE WHEN ?2 THEN ?3 ELSE seen_sha END,
			push_proven_at = CASE WHEN service_id IN (SELECT service_id FROM git_sources
				WHERE kind = 'github' AND github_repo = ?4 AND branch = ?5 AND auto_deploy = 1 AND github_installation = ?6 ORDER BY service_id LIMIT ?7) THEN ?1 END
			WHERE kind = 'github' AND github_repo = ?4 AND branch = ?5 AND github_installation = ?6`,
			jobs.FormatTime(a.now()), skipped, commit, repo, branch, installation, maxAppsPerPush)
		return err
	})
}

// maxAppsPerPush bounds the builds that one push starts.
const maxAppsPerPush = 20

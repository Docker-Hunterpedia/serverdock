package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Git tokens (plan 0007 D7): git_tokens.list, git_tokens.set and git_tokens.delete.
// A token is sealed with the master key (AAD "git_credentials/<id>/token"), sent
// only to its own host and never returned, like a registry password (M3b). A fetch
// token goes only into a build's exec environment; a status token (plan 0038 D) is
// used by the control plane alone, and no token is both.

const (
	// MinGitToken and MaxGitToken bound a token (a short one would blank ordinary
	// text in every build log it is scrubbed from).
	MinGitToken = 8
	MaxGitToken = 2048
)

// GitTokenOut is one stored token as git_tokens.list shows it: never the token.
type GitTokenOut struct {
	Name      string `json:"name"`
	Host      string `json:"host" doc:"the only host the token is ever sent to"`
	Username  string `json:"username"`
	HasToken  bool   `json:"has_token" doc:"false after the master key was lost (admin reset --forget-app-secrets): save it again"`
	UsedBy    int    `json:"used_by" doc:"how many services use it, to build or to send commit statuses"`
	UpdatedAt string `json:"updated_at"`
}

// GitTokensOut is the output of git_tokens.list.
type GitTokensOut struct {
	Tokens []GitTokenOut `json:"tokens"`
}

// GitTokenSetIn is the input of git_tokens.set.
type GitTokenSetIn struct {
	Name      string `json:"name" doc:"a label of your choice (1 to 64 characters)"`
	Host      string `json:"host" doc:"the git host, with its port when not 443 (github.com, gitlab.example.com:8443)"`
	Username  string `json:"username" doc:"x-access-token for GitHub tokens, oauth2 for GitLab personal tokens, or the deploy token's user name"`
	Token     string `json:"token,omitempty" sd:"secret" doc:"the token (8 to 2048 bytes); sealed with the master key and never returned. Use a read-only token limited to the repositories you build. A token for commit statuses needs write access: store it under another name"`
	KeepToken bool   `json:"keep_token,omitempty" doc:"keep the stored token (change only the user name)"`
}

// Validate implements actions.Validator. It never echoes the token.
func (in GitTokenSetIn) Validate() error {
	if !okText(in.Name, 64) {
		return errors.New("name: 1 to 64 printable characters")
	}
	if _, err := gitHostKey(in.Host); err != nil {
		return err
	}
	if !okText(in.Username, 128) || strings.ContainsAny(in.Username, ": ") {
		return errors.New("username: 1 to 128 characters, no ':' or spaces")
	}
	switch {
	case in.KeepToken && in.Token != "":
		return errors.New("keep_token and a new token together: choose one")
	case !in.KeepToken && (len(in.Token) < MinGitToken || len(in.Token) > MaxGitToken):
		return errors.New("token: 8 to 2048 bytes")
	case strings.ContainsAny(in.Token, "\r\n\x00"):
		return errors.New("token: one line")
	}
	return nil
}

// gitHostKey normalises a host[:port] the way build.Repo.HostKey does.
func gitHostKey(h string) (string, error) {
	r, err := build.ParseRepoURL("https://" + strings.TrimSpace(h) + "/x/y")
	if err != nil || strings.ContainsAny(h, "/@") {
		return "", errors.New("host: a host name with an optional port, like github.com or gitlab.example.com:8443")
	}
	if _, err := netpolicy.CheckHTTPSURL("https://" + h + "/"); err != nil {
		return "", errors.New("host: not an allowed host")
	}
	return r.HostKey(), nil
}

// GitTokenNameIn names a token.
type GitTokenNameIn struct {
	Name string `json:"name"`
}

// Validate implements actions.Validator.
func (in GitTokenNameIn) Validate() error {
	if !okText(in.Name, 64) {
		return errors.New("name: 1 to 64 printable characters")
	}
	return nil
}

func (e *BuildEngine) gitTokens(ctx context.Context) (GitTokensOut, error) {
	rows, err := e.DB.R.QueryContext(ctx, `SELECT c.name, c.host, c.username, c.token IS NOT NULL, (SELECT COUNT(*) FROM git_sources g WHERE g.credential_id = c.id OR g.status_credential_id = c.id), c.updated_at
		FROM git_credentials c ORDER BY c.name`)
	if err != nil {
		return GitTokensOut{}, err
	}
	defer rows.Close()
	out := GitTokensOut{Tokens: []GitTokenOut{}}
	for rows.Next() {
		var t GitTokenOut
		if err := rows.Scan(&t.Name, &t.Host, &t.Username, &t.HasToken, &t.UsedBy, &t.UpdatedAt); err != nil {
			return GitTokensOut{}, err
		}
		out.Tokens = append(out.Tokens, t)
	}
	return out, rows.Err()
}

func (e *BuildEngine) gitTokenSet(ctx context.Context, in GitTokenSetIn) (GitTokenOut, error) {
	if e.Box == nil {
		return GitTokenOut{}, actions.Unavailable("the master key is not loaded, so a token cannot be sealed")
	}
	host, _ := gitHostKey(in.Host)
	now := e.stamp()
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		var curHost string
		err := tx.QueryRowContext(ctx, `SELECT id, host FROM git_credentials WHERE name = ?`, in.Name).Scan(&id, &curHost)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if in.KeepToken {
				return actions.NotFound("no git token named %q to keep", in.Name)
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO git_credentials(name, host, username, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, in.Name, host, in.Username, now, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if curHost != host {
				// The services using it would send it to another host: refuse; a new name is a new token.
				return actions.Conflict("that token is stored for another host; delete it or choose another name")
			}
			if _, err := tx.ExecContext(ctx, `UPDATE git_credentials SET username = ?, updated_at = ? WHERE id = ?`, in.Username, now, id); err != nil {
				return err
			}
		}
		if in.KeepToken {
			return nil
		}
		ct, err := e.Box.Seal(gitTokenAAD(id), []byte(in.Token))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE git_credentials SET token = ? WHERE id = ?`, ct, id)
		return err
	})
	if err != nil {
		return GitTokenOut{}, err
	}
	list, err := e.gitTokens(ctx)
	if err != nil {
		return GitTokenOut{}, err
	}
	for _, t := range list.Tokens {
		if strings.EqualFold(t.Name, in.Name) {
			return t, nil
		}
	}
	return GitTokenOut{}, errors.New("the token was saved but could not be read back")
}

func gitTokenAAD(id int64) string { return "git_credentials/" + formatID(id) + "/token" }

func (e *BuildEngine) gitTokenDelete(ctx context.Context, in GitTokenNameIn) (GitTokenNameIn, error) {
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM git_credentials WHERE name = ?`, in.Name).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("no git token named %q", in.Name)
			}
			return err
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM git_sources WHERE credential_id = ? OR status_credential_id = ?`, id, id).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return actions.Conflict("%d service(s) use this token: change their git source first", used)
		}
		var project string
		switch err := tx.QueryRowContext(ctx, `SELECT p.name FROM preview_settings v JOIN projects p ON p.id = v.project_id
			WHERE v.credential_id = ? OR v.status_credential_id = ? LIMIT 1`, id, id).Scan(&project); {
		case err == nil:
			return actions.Conflict("the previews of %s use this token: change their settings first", project)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM git_credentials WHERE id = ?`, id)
		return err
	})
	return in, err
}

// gitToken opens a stored token for one build. The token is a secret: the caller
// keeps it only for the build.
func (e *BuildEngine) gitToken(ctx context.Context, id int64) (username, token string, err error) {
	var ct []byte
	if err := e.DB.R.QueryRowContext(ctx, `SELECT username, token FROM git_credentials WHERE id = ?`, id).Scan(&username, &ct); err != nil {
		return "", "", err
	}
	if ct == nil {
		return "", "", actions.Conflict("the git token was lost with the master key: save it again (Settings › Builds)")
	}
	if e.Box == nil {
		return "", "", actions.Unavailable("the master key is not loaded")
	}
	pt, err := e.Box.Open(gitTokenAAD(id), ct)
	if err != nil {
		return "", "", actions.Conflict("the git token cannot be decrypted with this master key: save it again")
	}
	return username, string(pt), nil
}

func registerGitTokenActions(r *actions.Registry, e *BuildEngine) {
	actions.Register(r, actions.Def[actions.None, GitTokensOut]{
		Name: "git_tokens.list", Summary: "The stored git tokens: name, host, user name and how many services use each. Tokens are never returned, nor their length.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (GitTokensOut, error) {
			return e.gitTokens(ctx)
		},
	})
	actions.Register(r, actions.Def[GitTokenSetIn, GitTokenOut]{
		Name: "git_tokens.set", Summary: "Store or replace a git token for private repositories. It is sealed with the master key, sent only to its own host (to fetch, inside a build; for commit statuses, by ServerDock itself), and never returned. A token that fetches cannot also send statuses.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in GitTokenSetIn) string { return "git_token:" + in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in GitTokenSetIn) (GitTokenOut, error) {
			return e.gitTokenSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[GitTokenNameIn, GitTokenNameIn]{
		Name: "git_tokens.delete", Summary: "Delete a stored git token that no service uses.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in GitTokenNameIn) string { return "git_token:" + in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in GitTokenNameIn) (GitTokenNameIn, error) {
			return e.gitTokenDelete(ctx, in)
		},
	})
}

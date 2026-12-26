package previews

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// The preview webhook of a GitLab, Gitea or Forgejo project: its own address and secret,
// beside the webhooks for pushes. Deliveries are read by webhook.PreviewHooks.

const hookPathPrefix = "/api/v1/hooks/"

// newHook makes a secret, and the address when publicID is "". It answers the secret once.
func (d Deps) newHook(publicID string) (id, secret string, sealed []byte, err error) {
	var idb [12]byte
	var sb [32]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return "", "", nil, err
	}
	if _, err := rand.Read(sb[:]); err != nil {
		return "", "", nil, err
	}
	if id = publicID; id == "" {
		id = hex.EncodeToString(idb[:])
	}
	secret = "sdwh_" + hex.EncodeToString(sb[:])
	sealed, err = d.Box.Seal(webhook.PreviewHookSecretAAD(id), []byte(secret))
	return id, secret, sealed, err
}

// HookResetIn is the input of previews.hook_reset.
type HookResetIn struct {
	Project string `json:"project"`
}

// Validate implements actions.Validator.
func (in HookResetIn) Validate() error { return validProject(in.Project) }

// HookResetOut holds the new secret, shown this once.
type HookResetOut struct {
	Project string `json:"project"`
	Path    string `json:"path"`
	Secret  string `json:"secret" sd:"secret"`
}

// hookReset replaces the secret. The address stays; the old secret stops working at once.
func (d Deps) hookReset(ctx context.Context, in HookResetIn) (HookResetOut, error) {
	var out HookResetOut
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var project int64
		var provider string
		var public sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT x.project_id, x.provider, x.hook_public_id, j.name FROM preview_settings x
			JOIN projects j ON j.id = x.project_id WHERE j.name = ?`, in.Project).Scan(&project, &provider, &public, &out.Project)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("previews are not set up for %s", in.Project)
		}
		if err != nil {
			return err
		}
		if provider == "github" {
			return actions.Conflict("a GitHub project has no preview webhook: its events come to the GitHub App")
		}
		id, secret, sealed, err := d.newHook(public.String)
		if err != nil {
			return err
		}
		out.Path, out.Secret = hookPathPrefix+id, secret
		_, err = tx.ExecContext(ctx, `UPDATE preview_settings SET hook_public_id = ?, hook_secret = ?, hook_last_used_at = NULL, updated_at = ? WHERE project_id = ?`,
			id, sealed, d.stamp(), project)
		return err
	})
	if err != nil {
		return HookResetOut{}, err
	}
	return out, nil
}

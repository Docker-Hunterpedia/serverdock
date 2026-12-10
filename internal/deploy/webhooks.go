package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// A service's generic webhook (plan 0007): webhooks.get, webhooks.create (also a
// rotation) and webhooks.delete. The secret is sealed with the master key and is
// shown once, by webhooks.create, which needs fresh two-factor confirmation
// (Sensitive): the same reveal rule as a secret variable (M3b).

// WebhookOut is a service's webhook, without its secret.
type WebhookOut struct {
	Service    string `json:"service"`
	Exists     bool   `json:"exists"`
	Path       string `json:"path,omitempty" doc:"POST here (on the panel's address) to build and deploy the service"`
	CreatedAt  string `json:"created_at,omitempty"`
	LastUsedAt string `json:"last_used_at,omitempty"`
}

// WebhookCreateOut is the output of webhooks.create: the only time the secret is shown.
type WebhookCreateOut struct {
	WebhookOut
	Secret string `json:"secret" doc:"the signing secret, shown only now: store it in the sender. Sign each request: X-ServerDock-Timestamp (unix seconds), X-ServerDock-Delivery (8 to 64 characters, unique), X-ServerDock-Signature: sha256=hex(HMAC-SHA256(secret, timestamp + '.' + delivery + '.' + body))"`
}

const hookPathPrefix = "/api/v1/hooks/"

func (e *BuildEngine) webhookGet(ctx context.Context, d *svcDeps, in ServiceRefIn) (WebhookOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return WebhookOut{}, err
	}
	out := WebhookOut{Service: r.project + "/" + r.name}
	var pub string
	var last sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT public_id, created_at, last_used_at FROM webhooks WHERE service_id = ?`, r.id).Scan(&pub, &out.CreatedAt, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return WebhookOut{}, err
	}
	out.Exists, out.Path, out.LastUsedAt = true, hookPathPrefix+pub, last.String
	return out, nil
}

func (e *BuildEngine) webhookCreate(ctx context.Context, d *svcDeps, in ServiceRefIn) (WebhookCreateOut, error) {
	if e.Box == nil {
		return WebhookCreateOut{}, actions.Unavailable("the master key is not loaded, so a secret cannot be sealed")
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return WebhookCreateOut{}, err
	}
	if ok, err := hasGit(ctx, d.DB.R, r.id); err != nil {
		return WebhookCreateOut{}, err
	} else if !ok {
		return WebhookCreateOut{}, actions.InvalidInput("a webhook builds a git service: set a git source first")
	}
	var idb [12]byte
	var sb [32]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return WebhookCreateOut{}, err
	}
	if _, err := rand.Read(sb[:]); err != nil {
		return WebhookCreateOut{}, err
	}
	pub, secret := hex.EncodeToString(idb[:]), "sdwh_"+hex.EncodeToString(sb[:])
	ct, err := e.Box.Seal(webhook.SecretAAD(pub), []byte(secret))
	if err != nil {
		return WebhookCreateOut{}, err
	}
	now := e.stamp()
	if err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// A new id and secret each time: the old URL stops working at once.
		if _, err := tx.ExecContext(ctx, `DELETE FROM webhooks WHERE service_id = ?`, r.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES (?, ?, ?, ?)`, pub, r.id, ct, now)
		return err
	}); err != nil {
		return WebhookCreateOut{}, err
	}
	return WebhookCreateOut{WebhookOut: WebhookOut{Service: r.project + "/" + r.name, Exists: true, Path: hookPathPrefix + pub, CreatedAt: now}, Secret: secret}, nil
}

func (e *BuildEngine) webhookDelete(ctx context.Context, d *svcDeps, in ServiceRefIn) (WebhookOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return WebhookOut{}, err
	}
	if err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM webhooks WHERE service_id = ?`, r.id)
		return err
	}); err != nil {
		return WebhookOut{}, err
	}
	return WebhookOut{Service: r.project + "/" + r.name}, nil
}

func registerWebhookActions(r *actions.Registry, d *svcDeps, e *BuildEngine) {
	ref := func(in ServiceRefIn) string { return in.Service }
	actions.Register(r, actions.Def[ServiceRefIn, WebhookOut]{
		Name: "webhooks.get", Summary: "A service's build webhook: whether it exists, its path and when it was last used. The secret is never returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (WebhookOut, error) {
			return e.webhookGet(ctx, d, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, WebhookCreateOut]{
		Name: "webhooks.create", Summary: "Create (or replace) a service's build webhook and show its signing secret once. Replacing it stops the old URL and secret at once. Needs fresh two-factor confirmation; API tokens cannot run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: ref,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (WebhookCreateOut, error) {
			return e.webhookCreate(ctx, d, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, WebhookOut]{
		Name: "webhooks.delete", Summary: "Delete a service's build webhook: its URL stops working at once.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: ref,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (WebhookOut, error) {
			return e.webhookDelete(ctx, d, in)
		},
	})
}

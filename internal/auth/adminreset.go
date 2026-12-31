package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// ResetArgs are the input of auth.admin_reset.
type ResetArgs struct {
	// ForgetAppSecrets allows the reset to delete app environment variables, config files,
	// registry credentials and stored certificate keys whose master key is lost. It does nothing when the key
	// is present and matches: app secrets are then never touched.
	ForgetAppSecrets bool `json:"forget_app_secrets,omitempty"`
}

// Validate implements actions.Validator.
func (ResetArgs) Validate() error { return nil }

// ErrAppSecretsAtRisk is returned when app ciphertexts exist and the master key is
// missing or does not match, and --forget-app-secrets was not given.
var ErrAppSecretsAtRisk = errors.New("app environment variables, config files, registry credentials, stored certificate keys, build credentials, the backup target secret, notification channel secrets, database explorer passwords or push keys exist, but the master key is missing or is not the one they were sealed with; a reset would orphan them. Restore the key from a backup, or run `serverdock admin reset --forget-app-secrets` to list and delete them")

// ErrKeyUnusable is returned when app ciphertexts exist and the key file is
// damaged, the wrong size or too open: nothing is changed.
var ErrKeyUnusable = errors.New("app environment variables, config files, registry credentials, stored certificate keys, build credentials, the backup target secret or notification channel secrets exist and the master key file cannot be used (damaged, wrong size or readable by others); fix it or move it aside, then run the reset again")

// LostService is one service whose environment or config file versions the master key protected.
type LostService struct {
	Project  string `json:"project"`
	Service  string `json:"service"`
	Versions int    `json:"versions"`
	// FileVersions counts the versions of its config files (plan 0038).
	FileVersions int `json:"file_versions,omitempty"`
}

// AppSecretsReport says whether app ciphertexts exist, whether the key on disk can
// open them, and what would be lost. It holds names and counts only.
type AppSecretsReport struct {
	Exist      bool
	Key        secretbox.KeyState
	Services   []LostService
	Registries []string // hosts that hold a credential
	// Certificates are the domains that hold an uploaded certificate (plan 0006): its
	// private key is sealed under the master key too.
	Certificates []string
	// BackupTarget: the S3 backup target holds a secret key sealed under the master key (plan 0008).
	BackupTarget bool
	// Targets are the backup targets whose credentials are sealed under the master key
	// (plan 0042).
	Targets []string
	// Channels are the notification channels whose secret (webhook URL and key, bot
	// token, SMTP password) the master key protects (plan 0011).
	Channels []string
	// DNSZones hold a Cloudflare token, and Tunnels a tunnel secret, sealed under the master
	// key (plan 0041).
	DNSZones []string
	Tunnels  []string
	// Lookups are the zones with a token for Cloudflare lookups (plan 0040).
	Lookups []string
	// Previews are the projects whose preview variables, webhook secret or read Compose
	// file are sealed, and ImageHooks the services with a CI deploy hook (plan 0045).
	Previews   []string
	ImageHooks []string
	// InternalCAs are the internal CAs whose issuer key is sealed (plan 0046).
	InternalCAs []string
}

// AtRisk reports whether app ciphertexts exist and the key cannot be trusted with them.
func (r AppSecretsReport) AtRisk() bool { return r.Exist && r.Key != secretbox.KeyOK }

// AppSecrets inspects the app ciphertexts and the key. It changes nothing.
func (s *Store) AppSecrets(ctx context.Context) (AppSecretsReport, error) {
	var rep AppSecretsReport
	var err error
	if rep.Exist, err = secretbox.CiphertextsExist(ctx, s.st.R, secretbox.AppColumns()); err != nil {
		return rep, err
	}
	if rep.Key, err = secretbox.CheckKey(ctx, s.st.Dir, secretbox.SQLMeta{R: s.st.R, W: s.st.W}); err != nil {
		return rep, err
	}
	if !rep.Exist {
		return rep, nil
	}
	rows, err := s.st.R.QueryContext(ctx, `SELECT p.name, s.name, (SELECT count(*) FROM service_env_versions WHERE service_id = s.id) AS envs,
		(SELECT count(*) FROM service_file_versions WHERE service_id = s.id) AS files
		FROM services s JOIN projects p ON p.id = s.project_id WHERE envs + files > 0 ORDER BY p.name, s.name`)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var l LostService
		if err := rows.Scan(&l.Project, &l.Service, &l.Versions, &l.FileVersions); err != nil {
			rows.Close()
			return rep, err
		}
		rep.Services = append(rep.Services, l)
	}
	if err := rows.Close(); err != nil {
		return rep, err
	}
	hr, err := s.st.R.QueryContext(ctx, `SELECT host FROM registries WHERE secret IS NOT NULL ORDER BY host`)
	if err != nil {
		return rep, err
	}
	defer hr.Close()
	for hr.Next() {
		var h string
		if err := hr.Scan(&h); err != nil {
			return rep, err
		}
		rep.Registries = append(rep.Registries, h)
	}
	if err := hr.Err(); err != nil {
		return rep, err
	}
	cr, err := s.st.R.QueryContext(ctx, `SELECT name FROM (SELECT name FROM certificates UNION SELECT d.name FROM domain_certificates c JOIN domains d ON d.id = c.domain_id) ORDER BY name`)
	if err != nil {
		return rep, err
	}
	defer cr.Close()
	for cr.Next() {
		var n string
		if err := cr.Scan(&n); err != nil {
			return rep, err
		}
		rep.Certificates = append(rep.Certificates, n)
	}
	if err := cr.Err(); err != nil {
		return rep, err
	}
	var targets int
	if err := s.st.R.QueryRowContext(ctx, `SELECT count(*) FROM backup_target`).Scan(&targets); err != nil {
		return rep, err
	}
	rep.BackupTarget = targets > 0
	if rep.Targets, err = textColumn(ctx, s.st.R, `SELECT name FROM backup_targets WHERE secret IS NOT NULL ORDER BY name`); err != nil {
		return rep, err
	}
	nr, err := s.st.R.QueryContext(ctx, `SELECT name FROM notify_channels WHERE secret IS NOT NULL ORDER BY name`)
	if err != nil {
		return rep, err
	}
	defer nr.Close()
	for nr.Next() {
		var n string
		if err := nr.Scan(&n); err != nil {
			return rep, err
		}
		rep.Channels = append(rep.Channels, n)
	}
	if err := nr.Err(); err != nil {
		return rep, err
	}
	if rep.DNSZones, err = textColumn(ctx, s.st.R, `SELECT name FROM dns_zones WHERE token IS NOT NULL ORDER BY name`); err != nil {
		return rep, err
	}
	rep.Tunnels, err = textColumn(ctx, s.st.R, `SELECT name FROM tunnels WHERE secret IS NOT NULL ORDER BY name`)
	if err != nil {
		return rep, err
	}
	if rep.Lookups, err = textColumn(ctx, s.st.R, `SELECT label FROM cf_analytics WHERE token IS NOT NULL ORDER BY label`); err != nil {
		return rep, err
	}
	if rep.Previews, err = textColumn(ctx, s.st.R, `SELECT p.name FROM preview_settings x JOIN projects p ON p.id = x.project_id WHERE x.env IS NOT NULL OR x.hook_secret IS NOT NULL
		UNION SELECT base_project FROM previews WHERE compose_file IS NOT NULL ORDER BY 1`); err != nil {
		return rep, err
	}
	rep.ImageHooks, err = textColumn(ctx, s.st.R, `SELECT p.name || '/' || s.name FROM image_hooks h JOIN services s ON s.id = h.service_id JOIN projects p ON p.id = s.project_id ORDER BY 1`)
	if err != nil {
		return rep, err
	}
	rep.InternalCAs, err = textColumn(ctx, s.st.R, `SELECT name FROM internal_ca WHERE issuer_key IS NOT NULL ORDER BY name`)
	return rep, err
}

// textColumn reads the one text column of q.
func textColumn(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string) ([]string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RemovedPerson is somebody a reset removes.
type RemovedPerson struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

// ResetPeople lists who a reset removes: everyone who can sign in.
func (s *Store) ResetPeople(ctx context.Context) ([]RemovedPerson, error) {
	return resetPeople(ctx, s.st.R)
}

func resetPeople(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]RemovedPerson, error) {
	rows, err := q.QueryContext(ctx, `SELECT username, scope FROM users WHERE removed_at IS NULL AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemovedPerson
	for rows.Next() {
		var p RemovedPerson
		var scope string
		if err := rows.Scan(&p.Username, &scope); err != nil {
			return nil, err
		}
		p.Role = RoleName(RoleOf(scope))
		out = append(out, p)
	}
	return out, rows.Err()
}

// ResetResult says what `serverdock admin reset` changed (counts and names, never a secret).
type ResetResult struct {
	SessionsDeleted int64 `json:"sessions_deleted"`
	PendingDeleted  int64 `json:"pending_deleted"`
	TokensRevoked   int64 `json:"tokens_revoked"`
	// PasskeysDeleted: every passkey goes with the reset (plan 0013).
	PasskeysDeleted int64 `json:"passkeys_deleted"`
	KeyCreated      bool  `json:"key_created"`
	// PeopleRemoved: everyone is removed and has to be invited again (plan 0039).
	PeopleRemoved []RemovedPerson `json:"people_removed,omitempty"`
	// AppSecretsKept: app ciphertexts exist and the key matched, so they were not touched.
	AppSecretsKept bool `json:"app_secrets_kept,omitempty"`
	// The next three are set only by --forget-app-secrets with a lost key.
	EnvVersionsDeleted int64 `json:"env_versions_deleted,omitempty"`
	ServicesFlagged    int64 `json:"services_flagged,omitempty"`
	RegistriesCleared  int64 `json:"registries_cleared,omitempty"`
	// Config files (plan 0038): versions deleted, and the services flagged files_lost.
	FileVersionsDeleted int64 `json:"file_versions_deleted,omitempty"`
	FilesFlagged        int64 `json:"files_flagged,omitempty"`
	// Uploaded certificates (plan 0006): rows deleted, and the domains flagged cert_key_lost.
	CertificatesDeleted int64 `json:"certificates_deleted,omitempty"`
	DomainsFlagged      int64 `json:"domains_flagged,omitempty"`
	// Builds (plan 0007): git tokens cleared, webhooks deleted, the GitHub App forgotten.
	GitTokensCleared int64 `json:"git_tokens_cleared,omitempty"`
	WebhooksDeleted  int64 `json:"webhooks_deleted,omitempty"`
	GitHubAppDeleted int64 `json:"github_app_deleted,omitempty"`
	// Backups (plan 0008): the S3 target deleted (its secret key is sealed); it is set again in Settings.
	BackupTargetDeleted int64 `json:"backup_target_deleted,omitempty"`
	// Plan 0042: targets whose sealed credentials were cleared. The row stays, so that a copy
	// still says where it is; the credentials are entered again.
	BackupTargetsCleared int64 `json:"backup_targets_cleared,omitempty"`
	// Notification channels (plan 0011) whose sealed secret was cleared; they are disabled.
	ChannelsCleared int64 `json:"channels_cleared,omitempty"`
	// Cloudflare (plan 0041): zone tokens cleared, and the tunnels whose secret is gone, by
	// name, so the operator can delete them at Cloudflare.
	DNSTokensCleared int64    `json:"dns_tokens_cleared,omitempty"`
	TunnelsLost      []string `json:"tunnels_lost,omitempty"`
	// Plan 0047: terminals ended, phones that get no more messages, and (only with a lost
	// key) the explorer accounts forgotten.
	TerminalsEnded         int64 `json:"terminals_ended,omitempty"`
	PushDevicesDeleted     int64 `json:"push_devices_deleted,omitempty"`
	DatabaseReadersDeleted int64 `json:"database_readers_deleted,omitempty"`
	// LookupTokensCleared counts the lookup tokens cleared (plan 0040).
	LookupTokensCleared int64 `json:"lookup_tokens_cleared,omitempty"`
	// Plan 0045: projects whose previews were switched off with their variables and webhook
	// secret deleted, and CI deploy hooks deleted.
	PreviewsCleared   int64 `json:"previews_cleared,omitempty"`
	ImageHooksDeleted int64 `json:"image_hooks_deleted,omitempty"`
	// Plan 0046: the internal CA whose issuer key is gone. It signs nothing any more.
	InternalCAsLost int64 `json:"internal_cas_lost,omitempty"`
}

// AdminResetSystemReason is the written reason the console recovery action may run
// as the system actor (and why it is listed under "Unattended destructive actions").
const AdminResetSystemReason = "console recovery: the operator ran `serverdock admin reset` as the data owner, with the server stopped"

// RegisterAdminReset registers auth.admin_reset. It must be called ONLY by the
// `admin reset` process: the server's registry never has it (a test checks both
// the registry and the source of the server command), so no HTTP request, token
// or MCP client can reach it.
func RegisterAdminReset(r *actions.Registry, s *Store) {
	actions.Register(r, actions.Def[ResetArgs, ResetResult]{
		Name: "auth.admin_reset", Summary: "Remove everyone (passwords, two-factor, recovery codes and invitations), end every session and revoke every API token.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: AdminResetSystemReason,
		Target: func(ResetArgs) string { return "admin" },
		Execute: func(ctx context.Context, _ actions.Call, in ResetArgs) (ResetResult, error) {
			return s.AdminReset(ctx, in.ForgetAppSecrets)
		},
	})
}

// AdminReset removes everyone, in ONE transaction: every password, TOTP seed, confirmed
// time, pending enrolment, last accepted counter and failure counters; the rows stay, marked
// removed, so that no id in a record ever means somebody else (setup then makes a new row);
// every invitation, recovery code, session, pending sign-in and known IP; the
// setup state (so a pending seed is gone and the next start writes a new token);
// every API token (revoked, not deleted); and meta.secretbox_key_id, which belongs
// with the ciphertexts it describes. Afterwards it creates the master key if the
// file is absent (the checks that refuse a start without it now pass). It keeps the
// panel leaf, the hub CA, the agent token and an existing key.
//
// App secrets (env versions, config files, registry credentials, stored certificate keys): with the right key present
// they are never touched. With app ciphertexts and a missing or wrong key the reset
// is refused (ErrAppSecretsAtRisk), unless forgetApp is set; then, in the same
// transaction, every service loses its env version pointer and is flagged
// env_lost = 1 (needs_attention is not touched), the env versions are deleted, the config files
// go the same way (files_lost = 1) and every registry
// loses its username and secret; every domain with an uploaded certificate gets
// cert_key_lost = 1 and the certificate row (chain and sealed key) is deleted, so the
// domain serves the fallback leaf until a new upload or a switch to automatic. A key file
// that is unusable is refused either way.
func (s *Store) AdminReset(ctx context.Context, forgetApp bool) (ResetResult, error) {
	var res ResetResult
	rep, err := s.AppSecrets(ctx)
	if err != nil {
		return res, err
	}
	forget := false
	switch {
	case rep.Exist && rep.Key == secretbox.KeyUnusable:
		return res, ErrKeyUnusable
	case rep.AtRisk() && !forgetApp:
		return res, ErrAppSecretsAtRisk
	case rep.AtRisk():
		forget = true
	case rep.Exist:
		res.AppSecretsKept = true
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		var err error
		if res.PeopleRemoved, err = resetPeople(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = NULL, totp_seed = NULL, totp_confirmed_at = NULL,
			totp_pending_seed = NULL, totp_pending_expires_at = NULL, totp_pending_enrollment_hash = NULL, totp_pending_tries = 0,
			totp_last_counter = 0, totp_fail_since_login = 0, totp_fail_last_at = NULL, totp_fail_last_ip = NULL`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET removed_at = ?, removed_name = username, username = 'removed:' || id WHERE removed_at IS NULL`, now); err != nil {
			return err
		}
		del := func(table string, out *int64) error {
			r, err := tx.ExecContext(ctx, `DELETE FROM `+table)
			if err != nil {
				return err
			}
			if out != nil {
				*out, _ = r.RowsAffected()
			}
			return nil
		}
		for _, t := range []struct {
			name string
			out  *int64
		}{{"recovery_codes", nil}, {"sessions", &res.SessionsDeleted}, {"auth_pending", &res.PendingDeleted}, {"auth_known_ips", nil}, {"setup_state", nil}, {"member_invites", nil}, {"login_resets", nil}, {"passkeys", &res.PasskeysDeleted}} {
			if err := del(t.name, t.out); err != nil {
				return err
			}
		}
		r, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE revoked_at IS NULL`, now)
		if err != nil {
			return err
		}
		res.TokensRevoked, _ = r.RowsAffected()
		// Plan 0047: open terminals end, and no phone of a removed person gets another
		// message. A shell that was open may still run: the next start looks.
		if r, err = tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = 'signed_out',
			may_still_run = (kind = 'container' AND state = 'open') WHERE state <> 'ended'`, now); err != nil {
			return err
		}
		res.TerminalsEnded, _ = r.RowsAffected()
		if err := del("push_subscriptions", &res.PushDevicesDeleted); err != nil {
			return err
		}
		if err := del("push_keys", nil); err != nil {
			return err
		}
		if forget {
			// Pointers first: services.env_version_id is ON DELETE RESTRICT.
			// services.env_lost is its own column and needs_attention is never
			// touched: it holds safety flags (versions_kept, previous_version_down)
			// and a hint every enqueue clears.
			// Deploy, redeploy and rollback read services.env_lost and refuse
			// ("environment variables were lost", internal/deploy/snapfreeze.go), and the
			// runner reads it again at the check stage, so a queued deploy whose
			// snapshot's env_version_id was deleted here fails closed; the version is
			// read WHERE id = ? AND service_id = ?. A new env version clears the flag.
			r, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = NULL, env_lost = 1
				WHERE env_version_id IS NOT NULL OR id IN (SELECT service_id FROM service_env_versions)`)
			if err != nil {
				return err
			}
			res.ServicesFlagged, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `DELETE FROM service_env_versions`); err != nil {
				return err
			}
			res.EnvVersionsDeleted, _ = r.RowsAffected()
			// Shared variables (plan 0051): a deploy that names a variable that is gone
			// fails and says which, so no flag is needed.
			if _, err = tx.ExecContext(ctx, `DELETE FROM shared_env_versions`); err != nil {
				return err
			}
			// Config files (plan 0038): the same, with their own flag and the same refusals.
			if r, err = tx.ExecContext(ctx, `UPDATE services SET file_version_id = NULL, files_lost = 1
				WHERE file_version_id IS NOT NULL OR id IN (SELECT service_id FROM service_file_versions)`); err != nil {
				return err
			}
			res.FilesFlagged, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `DELETE FROM service_file_versions`); err != nil {
				return err
			}
			res.FileVersionsDeleted, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `UPDATE registries SET username = NULL, secret = NULL, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE secret IS NOT NULL`); err != nil {
				return err
			}
			res.RegistriesCleared, _ = r.RowsAffected()
			// Stored certificates (plan 0027, D6) and the leftover rows of the old table: flag
			// the domains first (they are found through the rows), detach them, then delete
			// both tables (the foreign key is RESTRICT, so the detach comes first).
			if r, err = tx.ExecContext(ctx, `UPDATE domains SET cert_key_lost = 1, cert_put_refused = 0, certificate_id = NULL
				WHERE cert_source = 'upload' AND (certificate_id IS NOT NULL OR id IN (SELECT domain_id FROM domain_certificates))`); err != nil {
				return err
			}
			res.DomainsFlagged, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `DELETE FROM certificates`); err != nil {
				return err
			}
			res.CertificatesDeleted, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `DELETE FROM domain_certificates`); err != nil {
				return err
			}
			n, _ := r.RowsAffected()
			res.CertificatesDeleted += n
			// Builds (plan 0007): a cleared token makes its builds fail with "the token
			// was lost" until it is saved again; a webhook or the GitHub App is created again.
			if r, err = tx.ExecContext(ctx, `UPDATE git_credentials SET token = NULL, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE token IS NOT NULL`); err != nil {
				return err
			}
			res.GitTokensCleared, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `DELETE FROM webhooks`); err != nil {
				return err
			}
			res.WebhooksDeleted, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `DELETE FROM github_app`); err != nil {
				return err
			}
			res.GitHubAppDeleted, _ = r.RowsAffected()
			// Backups (plan 0008): the target's secret key column is NOT NULL, so the row
			// goes; the backup history stays (its objects need the data keys, which the
			// lost master key protected too). Schedules stay and fail until a target is set.
			if r, err = tx.ExecContext(ctx, `DELETE FROM backup_target`); err != nil {
				return err
			}
			res.BackupTargetDeleted, _ = r.RowsAffected()
			if r, err = tx.ExecContext(ctx, `UPDATE backup_targets SET secret = NULL, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE secret IS NOT NULL`); err != nil {
				return err
			}
			res.BackupTargetsCleared, _ = r.RowsAffected()
			// Notification channels: the secret goes and the channel is disabled until saved again.
			if r, err = tx.ExecContext(ctx, `UPDATE notify_channels SET secret = NULL, enabled = 0 WHERE secret IS NOT NULL`); err != nil {
				return err
			}
			res.ChannelsCleared, _ = r.RowsAffected()
			// Plan 0041: each table has a CHECK that ties the missing secret to its state.
			if r, err = tx.ExecContext(ctx, `UPDATE dns_zones SET token = NULL, state = 'refused', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE token IS NOT NULL`); err != nil {
				return err
			}
			res.DNSTokensCleared, _ = r.RowsAffected()
			if res.TunnelsLost, err = textColumn(ctx, tx, `SELECT name FROM tunnels WHERE secret IS NOT NULL ORDER BY name`); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE tunnels SET secret = NULL, state = 'lost', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE secret IS NOT NULL`); err != nil {
				return err
			}
			// Plan 0040: this table keeps times in unix seconds.
			if r, err = tx.ExecContext(ctx, `UPDATE cf_analytics SET token = NULL, updated_at = CAST(strftime('%s', 'now') AS INTEGER) WHERE token IS NOT NULL`); err != nil {
				return err
			}
			res.LookupTokensCleared, _ = r.RowsAffected()
			// Plan 0056: what was read of another panel is read again.
			if _, err = tx.ExecContext(ctx, `UPDATE movein SET report_json = CASE WHEN json_valid(report_json) THEN json_remove(report_json, '$.records', '$.answers') ELSE '{}' END,
				sealed = NULL, records_at = NULL,
				cleanup = 'unknown' WHERE sealed IS NOT NULL`); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE movein_groups SET sealed_choices = NULL, choices_json = NULL,
				state = CASE state WHEN 'chosen' THEN 'found' ELSE state END WHERE sealed_choices IS NOT NULL`); err != nil {
				return err
			}
			// Plan 0047: the explorer is off until it is turned on again.
			if err := del("database_readers", &res.DatabaseReadersDeleted); err != nil {
				return err
			}
			// Plan 0044: a deploy that needs a lost file is refused ("build again"), and an
			// unknown base makes the next apply of a stack ask.
			if _, err = tx.ExecContext(ctx, `UPDATE service_config_files SET body = NULL`); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE compose_stacks SET applied = NULL`); err != nil {
				return err
			}
			// Plan 0045: previews stay off until somebody saves them again, a read Compose file is
			// read again, and a CI deploy hook is made again.
			if r, err = tx.ExecContext(ctx, `UPDATE preview_settings SET env = NULL, hook_secret = NULL, enabled = 0, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`); err != nil {
				return err
			}
			res.PreviewsCleared, _ = r.RowsAffected()
			if _, err = tx.ExecContext(ctx, `UPDATE previews SET compose_file = NULL, read_sha = NULL WHERE compose_file IS NOT NULL`); err != nil {
				return err
			}
			if r, err = tx.ExecContext(ctx, `DELETE FROM image_hooks`); err != nil {
				return err
			}
			res.ImageHooksDeleted, _ = r.RowsAffected()
			// Plan 0046: the CHECK ties the missing key to the state. The certificates it signed
			// stay where they are until they end.
			if r, err = tx.ExecContext(ctx, `UPDATE internal_ca SET issuer_key = NULL, state = 'lost' WHERE issuer_key IS NOT NULL`); err != nil {
				return err
			}
			res.InternalCAsLost, _ = r.RowsAffected()
		}
		if rep.Key == secretbox.KeyOK {
			// The key is not changing, so the recorded id stays valid.
			return nil
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, secretbox.KeyIDMetaKey)
		return err
	})
	if err != nil {
		return res, err
	}
	_, created, err := secretbox.LoadOrCreate(ctx, s.st.Dir, secretbox.SQLMeta{R: s.st.R, W: s.st.W}, func() (bool, error) {
		return secretbox.CiphertextsExist(ctx, s.st.R, secretbox.Columns())
	})
	if err != nil {
		return res, fmt.Errorf("the encrypted admin data was cleared, but the master key could not be set up: %w", err)
	}
	res.KeyCreated = created
	return res, nil
}

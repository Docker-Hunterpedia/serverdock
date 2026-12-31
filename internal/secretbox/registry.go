package secretbox

import (
	"errors"
	"strings"
	"sync"
)

// ErrUnregisteredClass is returned by Seal for an AAD that no registered column describes: the
// class (the part before its first "/") is not in the registry below, or the AAD has the class but
// not the shape of any of its columns. A sealed value that is not registered would be missed by a
// master key re-key (plan 0033 D8), so a new seal site fails its own tests until its column is
// listed.
var ErrUnregisteredClass = errors.New("secretbox: the AAD class is not registered (add its column to secretbox.AppColumns)")

// Column names a database column that holds secretbox ciphertext, and says how its AAD is built
// so that a re-key can open and re-seal every value under the same AAD.
type Column struct {
	Table, Column string
	// Class is the first segment of the AAD ("users" in "users/7/totp_seed").
	Class string
	// Key lists SQL expressions (evaluated in the column's row, read as text) that give the AAD's
	// row parts, in order. AAD builds the AAD from them.
	Key []string
	AAD func(key []string) string
	// Where limits the rows (a key/value table such as meta); empty: every row.
	Where string
	// Base64 marks a value stored as base64 text instead of a BLOB.
	Base64 bool
	// Match says whether an AAD has the shape of this column's AAD (class, one key part, the
	// column's suffix). Seal accepts only an AAD that some registered column matches.
	Match func(aad string) bool
	// Guard names a BEFORE UPDATE trigger that forbids changing the row. A re-key drops it for its
	// transaction and creates it again from its stored definition.
	Guard string
}

func joinAAD(parts ...string) func(k []string) string {
	return func(k []string) string {
		var b strings.Builder
		for i, p := range parts {
			b.WriteString(p)
			if i < len(k) {
				b.WriteString(k[i])
			}
		}
		return b.String()
	}
}

// shape matches class + "/" + one non-empty key part + suffix.
func shape(class, suffix string) func(string) bool {
	return func(aad string) bool {
		pre := class + "/"
		return len(aad) > len(pre)+len(suffix) && strings.HasPrefix(aad, pre) && strings.HasSuffix(aad, suffix)
	}
}

// exact matches one AAD with no key part.
func exact(want string) func(string) bool { return func(aad string) bool { return aad == want } }

// AdminColumns lists the ciphertext columns of the admin's sign-in data. `admin
// reset` clears them.
func AdminColumns() []Column {
	return []Column{
		{Table: "users", Column: "totp_seed", Class: "users", Key: []string{"id"}, AAD: joinAAD("users/", "/totp_seed"), Match: shape("users", "/totp_seed")},
		{Table: "login_resets", Column: "pending_seed", Class: "users", Key: []string{"user_id"}, AAD: joinAAD("login_resets/", "/pending_seed"), Match: shape("login_resets", "/pending_seed")},
		{Table: "users", Column: "totp_pending_seed", Class: "users", Key: []string{"id"}, AAD: joinAAD("users/", "/totp_pending_seed"), Match: shape("users", "/totp_pending_seed")},
		{Table: "setup_state", Column: "pending_seed", Class: "setup_state", Key: []string{"id"}, AAD: joinAAD("setup_state/", "/pending_seed"), Match: shape("setup_state", "/pending_seed")},
		{Table: "member_invites", Column: "pending_seed", Class: "member_invites", Key: []string{"id"}, AAD: joinAAD("member_invites/", "/pending_seed"), Match: shape("member_invites", "/pending_seed")}, // plan 0039
	}
}

// versioned is a table of immutable versions of a service, sealed as
// <table>/<service id>/v<version>.
func versioned(table string) Column {
	return Column{Table: table, Column: "ciphertext", Class: table, Key: []string{"service_id", "version"},
		AAD: func(k []string) string { return table + "/" + k[0] + "/v" + k[1] }, Guard: table + "_immutable",
		Match: func(aad string) bool {
			rest, ok := strings.CutPrefix(aad, table+"/")
			i := strings.Index(rest, "/v")
			return ok && i > 0 && len(rest) > i+2
		}}
}

// AppColumns lists the ciphertext columns of app data (environment variables, config files,
// registry credentials and the private keys of stored certificates). `admin reset`
// never touches them unless the operator passes --forget-app-secrets and the master
// key is lost. Every column here counts for the start and `admin reset` refusal.
func AppColumns() []Column {
	gh := func(what string) func([]string) string { return joinAAD("github_app/", "/"+what) }
	return []Column{
		versioned("service_env_versions"),
		versioned("service_file_versions"), // plan 0038: config files
		// Plan 0051: shared variables, known by their id. The AAD does not name the project, so
		// a name swap can move a row without sealing it again.
		{Table: "shared_env_versions", Column: "ciphertext", Class: "shared_env_versions", Key: []string{"id", "scope"},
			AAD: func(k []string) string { return "shared_env_versions/" + k[0] + "/" + k[1] }, Guard: "shared_env_versions_immutable",
			Match: func(aad string) bool {
				rest, ok := strings.CutPrefix(aad, "shared_env_versions/")
				id, scope, _ := strings.Cut(rest, "/")
				return ok && id != "" && scope != "" && !strings.Contains(scope, "/")
			}},
		// Moving in (plan 0056): the password hashes and schedules' commands of another panel.
		{Table: "movein", Column: "sealed", Class: "movein", Key: []string{"id"}, AAD: joinAAD("movein/", "/sealed"), Match: shape("movein", "/sealed")},
		{Table: "movein_groups", Column: "sealed_choices", Class: "movein_groups", Key: []string{"id"}, AAD: joinAAD("movein_groups/", "/sealed_choices"), Match: shape("movein_groups", "/sealed_choices")},
		{Table: "registries", Column: "secret", Class: "registries", Key: []string{"host"}, AAD: joinAAD("registries/", "/secret"), Match: shape("registries", "/secret")},
		// Stored certificates (plan 0027). The old table keeps its entry until the next minor
		// release drops it, so the start check and `admin reset` see both.
		{Table: "certificates", Column: "key_ciphertext", Class: "certificates", Key: []string{"id"}, AAD: joinAAD("certificates/", "/key"), Match: shape("certificates", "/key")},
		{Table: "domain_certificates", Column: "key_ciphertext", Class: "domain_certificates",
			Key: []string{"(SELECT name FROM domains WHERE domains.id = domain_certificates.domain_id)"}, AAD: joinAAD("domain_certificates/", "/key"), Match: shape("domain_certificates", "/key")},
		// M5 (plan 0007): git tokens, webhook secrets and the GitHub App's keys.
		{Table: "git_credentials", Column: "token", Class: "git_credentials", Key: []string{"id"}, AAD: joinAAD("git_credentials/", "/token"), Match: shape("git_credentials", "/token")},
		{Table: "webhooks", Column: "secret", Class: "webhooks", Key: []string{"public_id"}, AAD: joinAAD("webhooks/", "/secret"), Match: shape("webhooks", "/secret")},
		{Table: "github_app", Column: "private_key", Class: "github_app", Key: []string{"app_id"}, AAD: gh("private_key"), Match: shape("github_app", "/private_key")},
		{Table: "github_app", Column: "webhook_secret", Class: "github_app", Key: []string{"app_id"}, AAD: gh("webhook_secret"), Match: shape("github_app", "/webhook_secret")},
		{Table: "github_app", Column: "client_secret", Class: "github_app", Key: []string{"app_id"}, AAD: gh("client_secret"), Match: shape("github_app", "/client_secret")},
		{Table: "backup_target", Column: "secret", Class: "backup_target", AAD: func([]string) string { return "backup_target/secret" }, Match: exact("backup_target/secret")},
		// Plan 0042: one per backup target; NULL once the target is removed or its secret forgotten.
		{Table: "backup_targets", Column: "secret", Class: "backup_targets", Key: []string{"id"}, AAD: joinAAD("backup_targets/", "/secret"), Match: shape("backup_targets", "/secret")},
		{Table: "notify_channels", Column: "secret", Class: "notify_channels", Key: []string{"name"}, AAD: joinAAD("notify_channels/", ""), Match: shape("notify_channels", "")}, // plan 0011 (M8): webhook URL and key, bot token, SMTP password
		// Plan 0041: a Cloudflare zone's token and a tunnel's own secret.
		{Table: "dns_zones", Column: "token", Class: "dns_zones", Key: []string{"id"}, AAD: joinAAD("dns_zones/", "/token"), Match: shape("dns_zones", "/token")},
		{Table: "tunnels", Column: "secret", Class: "tunnels", Key: []string{"id"}, AAD: joinAAD("tunnels/", "/secret"), Match: shape("tunnels", "/secret")},
		// Plan 0040: the read-only analytics token of a Cloudflare zone, apart from 0041's.
		{Table: "cf_analytics", Column: "token", Class: "cf_analytics", Key: []string{"id"}, AAD: joinAAD("cf_analytics/", "/token"), Match: shape("cf_analytics", "/token")},
		// Plan 0044: the config file of a repository as builds read it, and what a Compose
		// file said when its stack was last applied.
		{Table: "service_config_files", Column: "body", Class: "service_config_files", Key: []string{"service_id", "sha256"},
			AAD: func(k []string) string { return "service_config_files/" + k[0] + "/" + k[1] + "/body" }, Match: shape("service_config_files", "/body")},
		{Table: "compose_stacks", Column: "applied", Class: "compose_stacks", Key: []string{"project_id"}, AAD: joinAAD("compose_stacks/", "/applied"), Match: shape("compose_stacks", "/applied")},
		// Plan 0045: the variables of previews and their webhook's secret, the Compose file read
		// at a commit, and the key of a CI deploy hook.
		{Table: "preview_settings", Column: "env", Class: "preview_settings", Key: []string{"project_id"}, AAD: joinAAD("preview_settings/", "/env"), Match: shape("preview_settings", "/env")},
		{Table: "preview_settings", Column: "hook_secret", Class: "preview_settings", Key: []string{"hook_public_id"}, AAD: joinAAD("preview_settings/", "/hook_secret"), Match: shape("preview_settings", "/hook_secret")},
		{Table: "previews", Column: "compose_file", Class: "previews", Key: []string{"id"}, AAD: joinAAD("previews/", "/compose_file"), Match: shape("previews", "/compose_file")},
		{Table: "image_hooks", Column: "secret", Class: "image_hooks", Key: []string{"public_id"}, AAD: joinAAD("image_hooks/", "/secret"), Match: shape("image_hooks", "/secret")},
		// Plan 0046: the key of the internal CA's issuer. The root's key is never stored.
		{Table: "internal_ca", Column: "issuer_key", Class: "internal_ca", Key: []string{"id"}, AAD: joinAAD("internal_ca/", "/issuer_key"), Match: shape("internal_ca", "/issuer_key")},
		// Plan 0047: the explorer's read-only password, the panel's push identity and what a
		// browser gave for push messages.
		{Table: "database_readers", Column: "password_enc", Class: "database_readers", Key: []string{"service_id"}, AAD: joinAAD("database_readers/", "/password_enc"), Match: shape("database_readers", "/password_enc")},
		{Table: "push_keys", Column: "private_enc", Class: "push_keys", Key: []string{"id"}, AAD: joinAAD("push_keys/", "/private_enc"), Match: shape("push_keys", "/private_enc")},
		{Table: "push_subscriptions", Column: "sub_enc", Class: "push_subscriptions", Key: []string{"public_id"}, AAD: joinAAD("push_subscriptions/", "/sub_enc"), Match: shape("push_subscriptions", "/sub_enc")},
	}
}

// Columns lists every column that holds ciphertext as a BLOB. Later milestones add theirs
// here, so the "missing key but encrypted data exists" check covers them.
func Columns() []Column { return append(AdminColumns(), AppColumns()...) }

// SealedValues is every database value sealed with the master key: Columns() and the state
// archives' authentication key in meta (base64 text), which is not part of the start check.
func SealedValues() []Column {
	return append(Columns(), Column{Table: "meta", Column: "value", Class: "meta", Where: "key = 'state_backup_mac'", Base64: true,
		AAD: func([]string) string { return "meta/state_backup_mac" }, Match: exact("meta/state_backup_mac")})
}

// notInDatabase are AAD classes whose sealed values are not in the database, so a re-key does not
// touch them: the S3 backups' wrapped data keys carry the key id of the key that sealed them, and
// a restore opens them with a retired key (plan 0033 D8).
var notInDatabase = []string{"backups"}

var (
	extraMu sync.RWMutex
	extra   = map[string]bool{}
)

// Register adds a class for tests and for sealed values a package keeps outside the database. A
// class is the first segment of an AAD.
func Register(class string) {
	extraMu.Lock()
	extra[class] = true
	extraMu.Unlock()
}

// NotInDatabase reports whether class is sealed with the master key but stored outside the database.
func NotInDatabase(class string) bool {
	for _, c := range notInDatabase {
		if c == class {
			return true
		}
	}
	return false
}

func aadClass(aad string) string {
	if i := strings.IndexByte(aad, '/'); i >= 0 {
		return aad[:i]
	}
	return aad
}

// MatchColumn returns the registered column whose AAD shape aad has. Seal sites' own tests use it
// to prove that the AAD they build is one a re-key will find.
func MatchColumn(aad string) (Column, bool) {
	for _, col := range SealedValues() {
		if col.Match != nil && col.Match(aad) {
			return col, true
		}
	}
	return Column{}, false
}

func classRegistered(aad string) bool {
	c := aadClass(aad)
	if NotInDatabase(c) {
		return true
	}
	if _, ok := MatchColumn(aad); ok {
		return true
	}
	extraMu.RLock()
	defer extraMu.RUnlock()
	return extra[c]
}

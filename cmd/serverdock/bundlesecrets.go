package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	notifych "github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"go.yaml.in/yaml/v3"
)

// bundleDecoder turns one opened value into the texts to look for. An error never holds a value.
type bundleDecoder func(pt []byte) ([]string, error)

// bundleDecoders says, for every column of secretbox.SealedValues ("table.column"), what its
// plaintext is. A test holds the two lists together, and a column without an entry leaves the
// journal out.
func bundleDecoders() map[string]bundleDecoder {
	text := func(pt []byte) ([]string, error) { return []string{string(pt)}, nil }
	// A key in PEM shows up one line at a time in a journal.
	pem := func(pt []byte) ([]string, error) {
		return append([]string{string(pt)}, redact.FileLines(string(pt))...), nil
	}
	// A TOTP seed is binary; what can be written down is its base32 form.
	seed := func(pt []byte) ([]string, error) { return []string{auth.TOTPSecret(pt), hex.EncodeToString(pt)}, nil }
	return map[string]bundleDecoder{
		"users.totp_seed":                    seed,
		"users.totp_pending_seed":            seed,
		"setup_state.pending_seed":           seed,
		"member_invites.pending_seed":        seed,
		"login_resets.pending_seed":          seed,
		"service_env_versions.ciphertext":    envSecrets,
		"shared_env_versions.ciphertext":     sharedSecrets,
		"service_file_versions.ciphertext":   fileSecrets,
		"registries.secret":                  text,
		"certificates.key_ciphertext":        pem,
		"domain_certificates.key_ciphertext": pem,
		"git_credentials.token":              text,
		"webhooks.secret":                    text,
		"github_app.private_key":             pem,
		"github_app.webhook_secret":          text,
		"github_app.client_secret":           text,
		"backup_target.secret":               text,
		"backup_targets.secret":              targetSecrets,
		"notify_channels.secret":             channelSecrets,
		"dns_zones.token":                    text,
		"tunnels.secret":                     text,
		"cf_analytics.token":                 text,
		// The text of a serverdock.toml: it should hold no secret, and nothing says it does not.
		"service_config_files.body": configFileSecrets,
		"compose_stacks.applied":    stackSecrets,
		// Plan 0045.
		"preview_settings.env":         previewEnvSecrets,
		"preview_settings.hook_secret": text,
		"previews.compose_file":        composeFileSecrets,
		"image_hooks.secret":           text,
		"internal_ca.issuer_key":       pem, // plan 0046
		// Plan 0047: the explorer's account, the panel's push key and a browser's subscription.
		"database_readers.password_enc": text,
		"push_keys.private_enc": func(pt []byte) ([]string, error) { // raw or PEM
			out, err := pem(pt)
			return append(out, encodings(pt)...), err
		},
		"push_subscriptions.sub_enc":   jsonStrings,
		"movein.sealed":                moveSecrets, // plan 0056
		"movein_groups.sealed_choices": choiceSecrets,
		"meta.value": func(pt []byte) ([]string, error) { // the state archives' MAC key
			return encodings(pt), nil
		},
	}
}

// encodings are the ways a binary value can be written down.
func encodings(pt []byte) []string {
	return []string{base64.StdEncoding.EncodeToString(pt), base64.RawURLEncoding.EncodeToString(pt), hex.EncodeToString(pt)}
}

// jsonStrings is every string value of a sealed JSON object: a push subscription's address and keys.
func jsonStrings(pt []byte) ([]string, error) {
	var doc map[string]any
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed push subscription was not understood")
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(doc)
	return out, nil
}

// moveSecrets are the password hashes and the schedules' commands of another panel.
func moveSecrets(pt []byte) ([]string, error) {
	var doc struct {
		Logins    []struct{ Hash string }
		Schedules []struct{ Command string }
	}
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed record of another panel was not understood")
	}
	var out []string
	for _, l := range doc.Logins {
		if l.Hash != "" {
			out = append(out, l.Hash)
		}
	}
	for _, c := range doc.Schedules {
		if c.Command != "" {
			out = append(out, c.Command)
		}
	}
	return out, nil
}

// choiceSecrets are the values a person typed for a move, and the hashes of new logins.
func choiceSecrets(pt []byte) ([]string, error) {
	var doc struct {
		Apps map[string]struct {
			Values     map[string]string `json:"values"`
			TestValues map[string]string `json:"test_values"`
			LoginHash  string            `json:"login_hash"`
		} `json:"apps"`
	}
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed choice of a move was not understood")
	}
	var out []string
	for _, a := range doc.Apps {
		for _, m := range []map[string]string{a.Values, a.TestValues} {
			for _, v := range m {
				if v != "" {
					out = append(out, v)
				}
			}
		}
		if a.LoginHash != "" {
			out = append(out, a.LoginHash)
		}
	}
	return out, nil
}

func envSecrets(pt []byte) ([]string, error) {
	var doc struct {
		Vars []struct {
			Value  string `json:"value"`
			Secret bool   `json:"secret"`
		} `json:"vars"`
	}
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed environment document was not understood")
	}
	var out []string
	for _, v := range doc.Vars {
		if v.Secret && v.Value != "" {
			out = append(out, v.Value)
		}
	}
	return out, nil
}

// sharedSecrets leaves out a short shared value, which may be saved and is not searched for
// (ADR 0065).
func sharedSecrets(pt []byte) ([]string, error) {
	out, err := envSecrets(pt)
	return slices.DeleteFunc(out, func(v string) bool { return len(v) < policy.MinSecretLen }), err
}

func fileSecrets(pt []byte) ([]string, error) {
	var doc struct {
		Files []struct {
			Content string `json:"content"`
			Secret  bool   `json:"secret"`
		} `json:"files"`
	}
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed config file document was not understood")
	}
	var out []string
	for _, f := range doc.Files {
		if f.Secret {
			out = append(out, redact.FileLines(f.Content)...)
		}
	}
	return out, nil
}

// stackSecrets are every text of what a Compose file said when it was applied: which of them
// are secret is not written there, so all are looked for.
func stackSecrets(pt []byte) ([]string, error) {
	texts, err := compose.RecordTexts(pt)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range texts {
		out = append(out, redact.FileLines(t)...)
	}
	return out, nil
}

// configFileSecrets are the lines of a serverdock.toml and every string it holds: a journal
// shows a value alone, without its key and quotes.
func configFileSecrets(pt []byte) ([]string, error) {
	var doc map[string]any
	if _, err := toml.Decode(string(pt), &doc); err != nil {
		return nil, errors.New("a sealed serverdock.toml was not understood")
	}
	return append(redact.FileLines(string(pt)), stringsIn(doc)...), nil
}

// previewEnvSecrets are the secret values of the preview variables, by service.
func previewEnvSecrets(pt []byte) ([]string, error) {
	var doc map[string][]struct {
		Value  string `json:"value"`
		Secret bool   `json:"secret"`
	}
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed preview variable document was not understood")
	}
	var out []string
	for _, vars := range doc {
		for _, v := range vars {
			if v.Secret && v.Value != "" {
				out = append(out, v.Value)
			}
		}
	}
	return out, nil
}

// composeFileSecrets are the lines and every string of a Compose file as read from a
// repository. A file that is not YAML is still looked for line by line.
func composeFileSecrets(pt []byte) ([]string, error) {
	out := redact.FileLines(string(pt))
	// The nodes, not the decoded document: an alias stays an alias, so a file that repeats a
	// long text a million times costs what its own bytes cost.
	var doc yaml.Node
	if yaml.Unmarshal(pt, &doc) == nil {
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n.Kind == yaml.ScalarNode {
				out = append(out, redact.FileLines(n.Value)...)
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(&doc)
	}
	return out, nil
}

// stringsIn are the texts to look for in every string of a decoded document.
func stringsIn(doc any) []string {
	var out []string
	switch v := doc.(type) {
	case string:
		return redact.FileLines(v)
	case []any:
		for _, e := range v {
			out = append(out, stringsIn(e)...)
		}
	case []map[string]any: // TOML's array of tables
		for _, e := range v {
			out = append(out, stringsIn(e)...)
		}
	case map[string]any:
		for _, e := range v {
			out = append(out, stringsIn(e)...)
		}
	}
	return out
}

func targetSecrets(pt []byte) ([]string, error) {
	var doc agentops.TargetSecret
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed backup target secret was not understood")
	}
	out := redact.FileLines(doc.PrivateKey.Get())
	for _, v := range []string{doc.SecretKey.Get(), doc.Password.Get()} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

func channelSecrets(pt []byte) ([]string, error) {
	var doc notifych.Secret
	if json.Unmarshal(pt, &doc) != nil {
		return nil, errors.New("a sealed notification secret was not understood")
	}
	return doc.Values(), nil
}

// bundleSkip leaves out rows of a column: nothing from them can be served or logged. A domain
// flagged cert_key_lost (the start-up move found its old key unreadable) has a damaged
// ciphertext that would otherwise make every bundle leave the journal out.
var bundleSkip = map[string]string{
	"domain_certificates.key_ciphertext": `(SELECT cert_key_lost FROM domains WHERE domains.id = domain_certificates.domain_id) = 0`,
}

// appSecretValues decrypts everything the database keeps sealed with the master key
// (secretbox.SealedValues), so the support bundle can look for those exact values in the
// journal. It uses the read-only database handle and the master key file, never writes, and
// never returns an error that holds a value. An error means "the known secrets could not be
// read", and the bundle then leaves the journal out.
func appSecretValues(data string) ([]string, error) {
	ro, err := store.OpenReadOnly(data, readOnlyOptions(data))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // no database yet: no secrets
		}
		if store.IsUnmergedWAL(err) {
			return nil, errors.New("the database cannot be read until the next start")
		}
		return nil, errors.New("the database could not be opened read-only")
	}
	defer ro.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return sealedSecretValues(ctx, ro.DB, data)
}

// sealedSecretValues is appSecretValues on a database that is open already: the running
// server hides these values in the journal it shows.
func sealedSecretValues(ctx context.Context, db *sql.DB, data string) ([]string, error) {
	type sealed struct {
		column, aad string
		blob        []byte
	}
	var found []sealed
	collect := func(col secretbox.Column) error {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, col.Table, col.Column).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil // the schema has not reached this column: nothing is sealed in it
		}
		name := col.Table + "." + col.Column
		cols := []string{col.Column}
		for _, k := range col.Key {
			cols = append(cols, "CAST("+k+" AS TEXT)")
		}
		q := "SELECT " + strings.Join(cols, ", ") + " FROM " + col.Table + " WHERE " + col.Column + " IS NOT NULL"
		for _, w := range []string{col.Where, bundleSkip[name]} {
			if w != "" {
				q += " AND " + w
			}
		}
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(found) >= 20000 {
				return errors.New("more sealed values than the bundle looks at")
			}
			var blob []byte
			key := make([]string, len(col.Key))
			dst := []any{&blob}
			for i := range key {
				dst = append(dst, &key[i])
			}
			if err := rows.Scan(dst...); err != nil {
				return err
			}
			if col.Base64 {
				if blob, err = base64.StdEncoding.DecodeString(string(blob)); err != nil {
					return err
				}
			}
			found = append(found, sealed{name, col.AAD(key), blob})
		}
		return rows.Err()
	}
	for _, col := range secretbox.SealedValues() {
		if err := collect(col); err != nil {
			return nil, fmt.Errorf("the sealed values of %s.%s could not be listed", col.Table, col.Column)
		}
	}
	if len(found) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(data)
	if err != nil {
		return nil, errors.New("DATA could not be opened")
	}
	defer root.Close()
	key, err := readSecretFile(root, filepath.Join("keys", "master.key"))
	if err != nil {
		return nil, errors.New("the master key could not be read, so sealed values cannot be checked for")
	}
	box, err := secretbox.New(key)
	if err != nil {
		return nil, errors.New("the master key is not usable")
	}
	decoders := bundleDecoders()
	var out []string
	for _, s := range found {
		decode := decoders[s.column]
		if decode == nil {
			return nil, fmt.Errorf("the bundle does not know how to read %s", s.column)
		}
		pt, err := box.Open(s.aad, s.blob)
		if err != nil {
			return nil, fmt.Errorf("a sealed value in %s could not be opened with the master key", s.column)
		}
		values, err := decode(pt)
		if err != nil {
			return nil, err
		}
		out = append(out, values...)
	}
	// A second pass for what only joining gives: values filled in from shared variables and
	// the literal pieces beside a reference (plan 0051 D8).
	composed, err := composedValues(ctx, db, box)
	if err != nil {
		return nil, errors.New("the values filled in from shared variables could not be gathered")
	}
	out = append(out, composed...)
	slices.Sort(out)
	return slices.Compact(out), nil
}

func composedValues(ctx context.Context, db *sql.DB, box *secretbox.Box) ([]string, error) {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'shared_env_versions'`).Scan(&n); err != nil || n == 0 {
		return nil, err // the schema has not reached shared variables: there are none
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM services`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var services []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		services = append(services, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, id := range services {
		pieces, exact, err := deploy.Composed(ctx, db, box, id)
		if err != nil {
			return nil, err
		}
		out = append(out, pieces...)
		out = append(out, exact...)
	}
	return out, nil
}

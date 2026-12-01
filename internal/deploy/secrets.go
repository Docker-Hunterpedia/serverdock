package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// secretsFor (plan 0005 step 5, "The secret redactor"): the values to hide from
// everything that is recorded about ONE deploy: its reasons and details, its kept
// log and what deploys.log returns. It is scoped to the deploy, not global:
//   - the secret variables of the env version the deploy's snapshot names;
//   - the secret variables of the service's CURRENT version (a rollback or a
//     redeploy runs an old or a new version, and a log can be read later);
//   - the registry password of the image's host.
//
// Plain variables are not secrets and are not redacted. Nothing is cached: the
// values are decrypted for the call and become garbage with the Redactor.

// ErrSecretsUnavailable means the secrets of a deploy could not be gathered. Every
// caller fails closed: no log is kept, no log is shown, a reason falls back to a
// fixed text.
var ErrSecretsUnavailable = errors.New("secrets unavailable")

// SecretsFunc returns the Redactor of one deploy.
type SecretsFunc func(ctx context.Context, deploy int64) (*redact.Redactor, error)

// Secrets gathers the secrets of a deploy.
type Secrets struct {
	DB  *store.Store
	Box *secretbox.Box
}

// For is the SecretsFunc of this store.
func (s *Secrets) For(ctx context.Context, deploy int64) (*redact.Redactor, error) {
	vals, err := s.values(ctx, deploy)
	if err != nil {
		return nil, ErrSecretsUnavailable // the cause (a key, a row) is never part of the error
	}
	return redact.ForSecrets(vals...), nil
}

// hubAliases are the names under which Docker Hub's registry credential may be
// stored; the secret of any of them is hidden for an image with no host.
var hubAliases = []string{"docker.io", "index.docker.io", "registry-1.docker.io"}

func (s *Secrets) values(ctx context.Context, deploy int64) ([]string, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("no database")
	}
	var service int64
	var snapJSON string
	var current sql.NullInt64
	err := s.DB.R.QueryRowContext(ctx, `SELECT d.service_id, d.snapshot_json, s.env_version_id
		FROM deploys d JOIN services s ON s.id = d.service_id WHERE d.id = ?`, deploy).Scan(&service, &snapJSON, &current)
	if err != nil {
		return nil, err
	}
	snap, err := ParseSnapshot(snapJSON)
	if err != nil {
		return nil, err
	}
	ids := map[int64]bool{}
	if snap.EnvVersionID != 0 {
		ids[snap.EnvVersionID] = true
	}
	if current.Valid {
		ids[current.Int64] = true
	}
	var out []string
	for id := range ids {
		_, doc, err := openEnvVersion(ctx, s.DB.R, s.Box, service, id)
		if errors.Is(err, errEnvGone) {
			continue // pruned, or deleted with a lost key: there is nothing left to hide
		}
		if err != nil {
			return nil, err
		}
		for _, v := range doc.Vars {
			if v.Secret {
				out = append(out, v.Value)
			}
		}
	}
	pw, err := s.registryPasswords(ctx, snap.ImageRef)
	if err != nil {
		return nil, err
	}
	return append(out, pw...), nil
}

// registryPasswords returns the passwords stored for the image's registry host.
func (s *Secrets) registryPasswords(ctx context.Context, imageRef string) ([]string, error) {
	ref, err := policy.ParseRef(imageRef)
	if err != nil {
		return nil, err
	}
	hosts := []string{strings.ToLower(ref.Host)}
	if ref.Host == "" || contains(hubAliases, strings.ToLower(ref.Host)) {
		hosts = hubAliases
	}
	var out []string
	for _, h := range hosts {
		var ct []byte
		err := s.DB.R.QueryRowContext(ctx, `SELECT secret FROM registries WHERE host = ? AND secret IS NOT NULL`, h).Scan(&ct)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if s.Box == nil {
			return nil, errEnvUnreadable()
		}
		pt, err := s.Box.Open("registries/"+h+"/secret", ct)
		if err != nil {
			return nil, err
		}
		out = append(out, string(pt))
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

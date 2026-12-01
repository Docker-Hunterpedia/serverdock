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
	// The snapshot is read for two fields only, with json_extract and not ParseSnapshot:
	// what to hide must not depend on the rest of the snapshot passing every check (a
	// version this build does not know, a row an older build wrote). A value that is not
	// JSON at all is an error (fail closed).
	var service int64
	var snapEnv, current sql.NullInt64
	var snapImage sql.NullString
	var image string
	err := s.DB.R.QueryRowContext(ctx, `SELECT d.service_id, json_extract(d.snapshot_json, '$.env_version_id'), json_extract(d.snapshot_json, '$.image_ref'),
		s.env_version_id, s.image_ref FROM deploys d JOIN services s ON s.id = d.service_id WHERE d.id = ?`, deploy).Scan(&service, &snapEnv, &snapImage, &current, &image)
	if err != nil {
		return nil, err
	}
	ids := map[int64]bool{}
	if snapEnv.Valid && snapEnv.Int64 != 0 {
		ids[snapEnv.Int64] = true
	}
	if current.Valid {
		ids[current.Int64] = true
	}
	if snapImage.Valid { // the image this deploy ran; the service's own only when the snapshot names none
		image = snapImage.String
	}
	return s.gather(ctx, service, ids, image)
}

// ServiceSecretsFunc returns the Redactor of one service, for the work that has no
// deploy of its own (a restart, a delete, the reconciler's container actions).
type ServiceSecretsFunc func(ctx context.Context, service int64) (*redact.Redactor, error)

// ForService is the SecretsFunc of a service: the secret variables of its current
// env version and of its live deploy's, and the registry passwords of the host of
// its image and of the live deploy's image. The same fail-closed rule as For.
func (s *Secrets) ForService(ctx context.Context, service int64) (*redact.Redactor, error) {
	vals, err := s.serviceValues(ctx, service)
	if err != nil {
		return nil, ErrSecretsUnavailable
	}
	return redact.ForSecrets(vals...), nil
}

func (s *Secrets) serviceValues(ctx context.Context, service int64) ([]string, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("no database")
	}
	var image string
	var current, liveEnv sql.NullInt64
	var liveImage sql.NullString
	err := s.DB.R.QueryRowContext(ctx, `SELECT s.image_ref, s.env_version_id, json_extract(d.snapshot_json, '$.env_version_id'), json_extract(d.snapshot_json, '$.image_ref')
		FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&image, &current, &liveEnv, &liveImage)
	if err != nil {
		return nil, err
	}
	ids := map[int64]bool{}
	if current.Valid {
		ids[current.Int64] = true
	}
	if liveEnv.Valid && liveEnv.Int64 != 0 {
		ids[liveEnv.Int64] = true
	}
	images := []string{image}
	if liveImage.Valid {
		images = append(images, liveImage.String)
	}
	return s.gather(ctx, service, ids, images...)
}

// gather decrypts the secret variables of the env versions ids (of service) and the
// registry passwords of the images' hosts.
func (s *Secrets) gather(ctx context.Context, service int64, ids map[int64]bool, images ...string) ([]string, error) {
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
	for _, img := range images {
		pw, err := s.registryPasswords(ctx, img)
		if err != nil {
			return nil, err
		}
		out = append(out, pw...)
	}
	return out, nil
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

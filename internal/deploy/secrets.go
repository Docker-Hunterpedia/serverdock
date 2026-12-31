package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"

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
//   - the lines of the secret config files of the same two versions and of the live one;
//   - the registry password of the image's host.
//
// Plain variables are not secrets and are not redacted. Nothing is cached: the
// values are decrypted for the call and become garbage with the Redactor.

// ErrSecretsUnavailable means the secrets of a deploy could not be gathered. Every
// caller fails closed: no log is kept, no log is shown, a reason falls back to a
// fixed text.
var ErrSecretsUnavailable = errors.New("secrets unavailable")

// ErrTooManySecrets means a project has more secret values and forms of them than one read
// may check. No line is given.
var ErrTooManySecrets = errors.New("too many secret values")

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
	var service int64
	if err := s.DB.R.QueryRowContext(ctx, `SELECT service_id FROM deploys WHERE id = ?`, deploy).Scan(&service); err != nil {
		return nil, ErrSecretsUnavailable
	}
	return s.redactor(ctx, service, vals)
}

// redactor hides vals and what the service's shared variables add to them.
func (s *Secrets) redactor(ctx context.Context, service int64, vals []string) (*redact.Redactor, error) {
	pieces, exact, err := Composed(ctx, s.DB.R, s.Box, service)
	if err != nil {
		return nil, ErrSecretsUnavailable
	}
	return redact.ForSecrets(append(vals, pieces...)...).Plus(exact...), nil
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
	var snapEnv, current, snapFile, curFile, liveFile sql.NullInt64
	var snapImage sql.NullString
	var image string
	err := s.DB.R.QueryRowContext(ctx, `SELECT d.service_id, json_extract(d.snapshot_json, '$.env_version_id'), json_extract(d.snapshot_json, '$.image_ref'),
		s.env_version_id, s.image_ref, json_extract(d.snapshot_json, '$.file_version_id'), s.file_version_id,
		(SELECT json_extract(l.snapshot_json, '$.file_version_id') FROM deploys l WHERE l.id = s.active_deploy_id)
		FROM deploys d JOIN services s ON s.id = d.service_id WHERE d.id = ?`, deploy).Scan(&service, &snapEnv, &snapImage, &current, &image, &snapFile, &curFile, &liveFile)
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
	return s.gather(ctx, service, ids, []sql.NullInt64{snapFile, curFile, liveFile}, image)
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
	return s.redactor(ctx, service, vals)
}

func (s *Secrets) serviceValues(ctx context.Context, service int64) ([]string, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("no database")
	}
	var image string
	var current, liveEnv, curFile, liveFile sql.NullInt64
	var liveImage sql.NullString
	err := s.DB.R.QueryRowContext(ctx, `SELECT s.image_ref, s.env_version_id, json_extract(d.snapshot_json, '$.env_version_id'), json_extract(d.snapshot_json, '$.image_ref'),
		s.file_version_id, json_extract(d.snapshot_json, '$.file_version_id')
		FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&image, &current, &liveEnv, &liveImage, &curFile, &liveFile)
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
	// An app that has had no image yet has no registry whose password could show.
	var images []string
	for _, i := range []string{image, liveImage.String} {
		if i != "" {
			images = append(images, i)
		}
	}
	return s.gather(ctx, service, ids, []sql.NullInt64{curFile, liveFile}, images...)
}

// ForProject hides the secret values of every app of a project in text that leaves the
// server (plan 0047): the values of every KEPT version of the variables and secret files, so
// that a value from before a change is hidden too, the registry and database reader
// passwords, and the parts and encodings of all of these (redact.ForOutside). One app whose
// secrets cannot be read fails the whole project: its values could be in the output of
// another.
func (s *Secrets) ForProject(ctx context.Context, project string) (*redact.Redactor, error) {
	values, files, err := s.projectValues(ctx, project)
	if err != nil {
		return nil, ErrSecretsUnavailable
	}
	var services []int64
	err = queryEach(ctx, s.DB.R, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, []any{project}, func(rows *sql.Rows) error {
		var id int64
		err := rows.Scan(&id)
		services = append(services, id)
		return err
	})
	if err != nil {
		return nil, ErrSecretsUnavailable
	}
	var exact []string
	for _, id := range services {
		pieces, filled, err := Composed(ctx, s.DB.R, s.Box, id)
		if err != nil {
			return nil, ErrSecretsUnavailable
		}
		values, exact = append(values, pieces...), append(exact, filled...)
	}
	rd, ok := redact.ForOutside(values, files)
	if !ok {
		return nil, ErrTooManySecrets
	}
	return rd.Plus(exact...), nil
}

func (s *Secrets) projectValues(ctx context.Context, project string) (values, files []string, err error) {
	if s == nil || s.DB == nil || s.Box == nil {
		return nil, nil, errors.New("no database or key")
	}
	var services []int64
	readers := map[int64][]byte{}
	err = queryEach(ctx, s.DB.R, `SELECT s.id, r.password_enc FROM services s JOIN projects p ON p.id = s.project_id
		LEFT JOIN database_readers r ON r.service_id = s.id WHERE p.name = ?`, []any{project}, func(rows *sql.Rows) error {
		var id int64
		var sealed []byte
		if err := rows.Scan(&id, &sealed); err != nil {
			return err
		}
		services = append(services, id)
		if sealed != nil {
			readers[id] = sealed
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, id := range services {
		v, f, err := s.keptValues(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		values, files = append(values, v...), append(files, f...)
		if sealed := readers[id]; sealed != nil {
			pw, err := s.Box.Open("database_readers/"+strconv.FormatInt(id, 10)+"/password_enc", sealed)
			if err != nil {
				return nil, nil, err
			}
			values = append(values, string(pw))
		}
	}
	return values, files, nil
}

// keptValues are the secrets of every kept version of one service, and the registry
// passwords of its image and its live deploy's. A version the service or its live deploy
// names that is not there is an error: what it holds is not known.
func (s *Secrets) keptValues(ctx context.Context, service int64) (values, files []string, err error) {
	var image string
	var liveImage sql.NullString
	var named [4]sql.NullInt64 // env: current, live; files: current, live
	err = s.DB.R.QueryRowContext(ctx, `SELECT s.image_ref, json_extract(d.snapshot_json, '$.image_ref'),
		s.env_version_id, json_extract(d.snapshot_json, '$.env_version_id'), s.file_version_id, json_extract(d.snapshot_json, '$.file_version_id')
		FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&image, &liveImage, &named[0], &named[1], &named[2], &named[3])
	if err != nil {
		return nil, nil, err
	}
	ids := map[int64]bool{}
	var fileIDs []sql.NullInt64
	err = queryEach(ctx, s.DB.R, `SELECT 0, id FROM service_env_versions WHERE service_id = ?1 UNION ALL SELECT 1, id FROM service_file_versions WHERE service_id = ?1`,
		[]any{service}, func(rows *sql.Rows) error {
			var isFile bool
			var id int64
			if err := rows.Scan(&isFile, &id); err != nil {
				return err
			}
			if isFile {
				fileIDs = append(fileIDs, sql.NullInt64{Int64: id, Valid: true})
			} else {
				ids[id] = true
			}
			return nil
		})
	if err != nil {
		return nil, nil, err
	}
	for i, n := range named {
		kept := n.Int64 == 0 || (i < 2 && ids[n.Int64]) || (i >= 2 && slices.Contains(fileIDs, n))
		if !kept {
			return nil, nil, errors.New("a version in use is gone")
		}
	}
	var images []string
	for _, i := range []string{image, liveImage.String} {
		if i != "" {
			images = append(images, i)
		}
	}
	return s.read(ctx, service, ids, fileIDs, images...)
}

// gather is read with the lines of the secret files among the values.
func (s *Secrets) gather(ctx context.Context, service int64, ids map[int64]bool, files []sql.NullInt64, images ...string) ([]string, error) {
	out, contents, err := s.read(ctx, service, ids, files, images...)
	for _, c := range contents {
		out = append(out, redact.FileLines(c)...)
	}
	return out, err
}

// read decrypts the secret variables of the env versions ids and the secret files of the
// file versions (both of service), and the registry passwords of the images' hosts.
func (s *Secrets) read(ctx context.Context, service int64, ids map[int64]bool, files []sql.NullInt64, images ...string) (out, contents []string, err error) {
	for i, id := range files {
		if id.Int64 == 0 || slices.Contains(files[:i], id) {
			continue
		}
		_, doc, err := openFileVersion(ctx, s.DB.R, s.Box, service, id.Int64)
		if errors.Is(err, errFilesGone) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		for _, f := range doc {
			if f.Secret {
				contents = append(contents, f.Content)
			}
		}
	}
	for id := range ids {
		_, doc, err := openEnvVersion(ctx, s.DB.R, s.Box, service, id)
		if errors.Is(err, errEnvGone) {
			continue // pruned, or deleted with a lost key: there is nothing left to hide
		}
		if err != nil {
			return nil, nil, err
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
			return nil, nil, err
		}
		out = append(out, pw...)
	}
	return out, contents, nil
}

// registryPasswords returns the passwords stored for the image's registry host.
func (s *Secrets) registryPasswords(ctx context.Context, imageRef string) ([]string, error) {
	ref, err := policy.ParseRef(imageRef)
	if err != nil {
		return nil, err
	}
	// The key of the reference's registry; a Docker Hub image also reads the legacy
	// names a row could have been stored under.
	key := policy.RegistryKeyOfRef(ref)
	hosts := []string{key}
	if key == policy.HubKey {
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

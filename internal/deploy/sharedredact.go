package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// What shared variables add to what is hidden in logs, AI requests and the support bundle
// (plan 0051 D8).

// Composed are the values to hide for one service beside its secret variables: every shared
// value its kept deploys and the current sets name, the literal pieces of its values that
// refer to them (with a URL's password), and those values filled in. exact are the filled in
// ones: their parts are in pieces, so they need no other written forms.
//
// It is bounded: each (env version, shared versions) pair of a kept deploy and the current
// one is filled in once, and filling stops at the size limit of the variables.
func Composed(ctx context.Context, q queryer, box *secretbox.Box, service int64) (pieces, exact []string, err error) {
	type pair struct {
		env int64
		ids sharedIDs
	}
	var pairs []pair
	seenPair := map[pair]bool{}
	add := func(p pair) {
		if !seenPair[p] {
			seenPair[p] = true
			pairs = append(pairs, p)
		}
	}
	var current sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT env_version_id FROM services WHERE id = ?`, service).Scan(&current); err != nil {
		return nil, nil, err
	}
	now, _, err := currentSharedIDs(ctx, q, service)
	if err != nil {
		return nil, nil, err
	}
	add(pair{current.Int64, now})
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT COALESCE(json_extract(snapshot_json, '$.env_version_id'), 0),
		COALESCE(json_extract(snapshot_json, '$.shared_project_id'), 0), COALESCE(json_extract(snapshot_json, '$.shared_environment_id'), 0)
		FROM deploys WHERE service_id = ? AND json_valid(snapshot_json)`, service)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.env, &p.ids.project, &p.ids.environment); err != nil {
			return nil, nil, err
		}
		add(p)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	// The versions that what runs, or is about to run, was filled in from.
	inUse := map[int64]bool{}
	err = queryEach(ctx, q, `SELECT COALESCE(json_extract(d.snapshot_json, '$.shared_project_id'), 0), COALESCE(json_extract(d.snapshot_json, '$.shared_environment_id'), 0)
		FROM deploys d JOIN services s ON s.id = d.service_id
		WHERE d.service_id = ? AND json_valid(d.snapshot_json) AND (d.id = s.active_deploy_id OR d.status IN ('queued', 'running'))`, []any{service}, func(rows *sql.Rows) error {
		var ids sharedIDs
		err := rows.Scan(&ids.project, &ids.environment)
		inUse[ids.project], inUse[ids.environment] = true, true
		return err
	})
	if err != nil {
		return nil, nil, err
	}

	seen := map[string]bool{}
	piece := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			pieces = append(pieces, s)
		}
	}
	versions := map[int64]bool{}
	docs := map[int64][]envDocVar{}
	for _, p := range pairs {
		for _, v := range []struct {
			id    int64
			scope string
		}{{p.ids.project, policy.ScopeProject}, {p.ids.environment, policy.ScopeEnvironment}} {
			if v.id == 0 || versions[v.id] {
				continue
			}
			versions[v.id] = true
			set, err := sharedByID(ctx, q, box, v.id, v.scope)
			// Gone and in use: what it holds may still be printed and is not known.
			if errors.As(err, new(sharedGone)) && !inUse[v.id] {
				continue // pruned: nothing left to hide
			}
			if err != nil {
				return nil, nil, err
			}
			for _, value := range set {
				// A short one is not searched for, as the page says (ADR 0065): it would
				// blank ordinary text and so tell what it is.
				if len(value) >= policy.MinSecretLen {
					piece(value)
				}
			}
		}
		if p.env == 0 {
			continue
		}
		vars, ok := docs[p.env]
		if !ok {
			_, doc, err := openEnvVersion(ctx, q, box, service, p.env)
			if err != nil && !errors.Is(err, errEnvGone) {
				return nil, nil, err
			}
			vars, docs[p.env] = doc.Vars, doc.Vars
		}
		if !hasRefs(vars) {
			continue
		}
		for _, v := range vars {
			if !v.Ref {
				continue
			}
			for _, part := range policy.ParseEnvRefs(v.Value) {
				if part.Name == "" && worthHiding(part.Text) {
					piece(part.Text)
				}
			}
		}
		// What cannot be filled in never ran, so there is nothing more of it to hide.
		filled, err := resolveShared(ctx, q, box, vars, false, p.ids)
		if errors.Is(err, actions.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		for i, v := range filled {
			if !vars[i].Ref {
				continue
			}
			if len(v.Value) >= policy.MinSecretLen && !seen[v.Value] {
				seen[v.Value] = true
				exact = append(exact, v.Value)
			}
			if u, err := url.Parse(v.Value); err == nil && u.User != nil {
				if pw, ok := u.User.Password(); ok && len(pw) >= policy.MinSecretLen {
					piece(pw)
				}
			}
		}
	}
	return pieces, exact, nil
}

// worthHiding says a literal piece beside a reference is long and particular enough: not a
// bare scheme, which would blank ordinary text.
func worthHiding(s string) bool {
	s = strings.Trim(s, " \t\r\n@:/?&=")
	if len(s) < policy.MinSecretLen {
		return false
	}
	return !strings.HasSuffix(s, ":/") && !strings.Contains(" postgresql mongodb+srv jdbc:postgresql rediss localhost ", " "+s+" ")
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// ct is one sealed value: how to read it, its AAD and the ciphertext.
type ct struct {
	kind, aad string
	blob      []byte
}

// bundleSource reads the sealed values of one column.
type bundleSource struct {
	table, column, query string
	row                  func(sc func(...any) error) (ct, error)
}

// bundleSources lists the columns the bundle looks for. A test holds it against
// secretbox.AppColumns, so that a new sealed column is not forgotten.
func bundleSources() []bundleSource {
	versioned := func(kind, table string) bundleSource {
		return bundleSource{table, "ciphertext", `SELECT service_id, version, ciphertext FROM ` + table, func(sc func(...any) error) (ct, error) {
			var svc int64
			var ver int
			var b []byte
			if err := sc(&svc, &ver, &b); err != nil {
				return ct{}, err
			}
			return ct{kind, fmt.Sprintf("%s/%d/v%d", table, svc, ver), b}, nil
		}}
	}
	byID := func(kind, table, column, part string) bundleSource {
		return bundleSource{table, column, `SELECT id, ` + column + ` FROM ` + table + ` WHERE ` + column + ` IS NOT NULL`, func(sc func(...any) error) (ct, error) {
			var id int64
			var b []byte
			if err := sc(&id, &b); err != nil {
				return ct{}, err
			}
			return ct{kind, fmt.Sprintf("%s/%d/%s", table, id, part), b}, nil
		}}
	}
	byName := func(kind, table, column, part, query string) bundleSource {
		return bundleSource{table, column, query, func(sc func(...any) error) (ct, error) {
			var name string
			var b []byte
			if err := sc(&name, &b); err != nil {
				return ct{}, err
			}
			return ct{kind, table + "/" + name + "/" + part, b}, nil
		}}
	}
	return []bundleSource{
		versioned("env", "service_env_versions"),
		versioned("files", "service_file_versions"),
		byName("registry", "registries", "secret", "secret", `SELECT host, secret FROM registries WHERE secret IS NOT NULL`),
		byID("cert", "certificates", "key_ciphertext", "key"),
		// A domain flagged cert_key_lost (the start-up move found its old key unreadable) is
		// skipped: nothing from that row can be served or logged, and its damaged ciphertext
		// would otherwise make every bundle leave the journal out. Any other failure stays closed.
		byName("cert", "domain_certificates", "key_ciphertext", "key",
			`SELECT d.name, c.key_ciphertext FROM domain_certificates c JOIN domains d ON d.id = c.domain_id WHERE c.key_ciphertext IS NOT NULL AND d.cert_key_lost = 0`),
		// Plan 0041.
		byID("value", "dns_zones", "token", "token"),
		byID("value", "tunnels", "secret", "secret"),
		byID("value", "cf_analytics", "token", "token"),      // plan 0040
		byID("target", "backup_targets", "secret", "secret"), // plan 0042: agentops.TargetSecret
	}
}

// appSecretValues decrypts what the apps and the panel keep sealed in the database, so
// the support bundle can look for those exact values in the journal: the secret
// environment variables and the lines of the secret config files (every version), the registry passwords and the private keys of
// uploaded certificates. It uses the read-only database handle and the master key file,
// never writes, and never returns an error that holds a value. An error means "the known
// secrets could not be read", and the bundle then leaves the journal out.
func appSecretValues(data string) ([]string, error) {
	ro, err := store.OpenReadOnly(data, readOnlyOptions(data))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // no database yet: no app secrets
		}
		if store.IsUnmergedWAL(err) {
			return nil, errors.New("the database cannot be read until the next start")
		}
		return nil, errors.New("the database could not be opened read-only")
	}
	defer ro.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var cts []ct
	collect := func(table, query string, mk func(sc func(...any) error) (ct, error)) error {
		var n int
		if err := ro.DB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil // the schema has not reached this table: nothing is sealed in it
		}
		rows, err := ro.DB.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(cts) >= 20000 {
				return errors.New("more sealed values than the bundle looks at")
			}
			c, err := mk(rows.Scan)
			if err != nil {
				return err
			}
			cts = append(cts, c)
		}
		return rows.Err()
	}
	for _, src := range bundleSources() {
		if err = collect(src.table, src.query, src.row); err != nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("the sealed values could not be listed")
	}
	if len(cts) == 0 {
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
	var out []string
	for _, c := range cts {
		pt, err := box.Open(c.aad, c.blob)
		if err != nil {
			return nil, errors.New("a sealed value could not be opened with the master key")
		}
		switch c.kind {
		case "env":
			var doc struct {
				Vars []struct {
					Value  string `json:"value"`
					Secret bool   `json:"secret"`
				} `json:"vars"`
			}
			if json.Unmarshal(pt, &doc) != nil {
				return nil, errors.New("a sealed environment document was not understood")
			}
			for _, v := range doc.Vars {
				if v.Secret && v.Value != "" {
					out = append(out, v.Value)
				}
			}
		case "files":
			var doc struct {
				Files []struct {
					Content string `json:"content"`
					Secret  bool   `json:"secret"`
				} `json:"files"`
			}
			if json.Unmarshal(pt, &doc) != nil {
				return nil, errors.New("a sealed config file document was not understood")
			}
			for _, f := range doc.Files {
				if f.Secret {
					out = append(out, redact.FileLines(f.Content)...)
				}
			}
		case "target":
			var doc agentops.TargetSecret
			if json.Unmarshal(pt, &doc) != nil {
				return nil, errors.New("a sealed backup target secret was not understood")
			}
			for _, v := range []string{doc.SecretKey, doc.Password} {
				if v != "" {
					out = append(out, v)
				}
			}
			out = append(out, redact.FileLines(doc.PrivateKey)...)
		default:
			out = append(out, string(pt))
		}
	}
	return out, nil
}

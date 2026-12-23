package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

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

	type ct struct {
		kind, aad string
		blob      []byte
	}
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
	err = collect("service_env_versions", `SELECT service_id, version, ciphertext FROM service_env_versions`, func(sc func(...any) error) (ct, error) {
		var svc int64
		var ver int
		var b []byte
		if err := sc(&svc, &ver, &b); err != nil {
			return ct{}, err
		}
		return ct{"env", fmt.Sprintf("service_env_versions/%d/v%d", svc, ver), b}, nil
	})
	if err == nil {
		err = collect("service_file_versions", `SELECT service_id, version, ciphertext FROM service_file_versions`, func(sc func(...any) error) (ct, error) {
			var svc int64
			var ver int
			var b []byte
			if err := sc(&svc, &ver, &b); err != nil {
				return ct{}, err
			}
			return ct{"files", fmt.Sprintf("service_file_versions/%d/v%d", svc, ver), b}, nil
		})
	}
	if err == nil {
		err = collect("registries", `SELECT host, secret FROM registries WHERE secret IS NOT NULL`, func(sc func(...any) error) (ct, error) {
			var host string
			var b []byte
			if err := sc(&host, &b); err != nil {
				return ct{}, err
			}
			return ct{"registry", "registries/" + host + "/secret", b}, nil
		})
	}
	if err == nil {
		err = collect("certificates", `SELECT id, key_ciphertext FROM certificates WHERE key_ciphertext IS NOT NULL`, func(sc func(...any) error) (ct, error) {
			var id int64
			var b []byte
			if err := sc(&id, &b); err != nil {
				return ct{}, err
			}
			return ct{"cert", fmt.Sprintf("certificates/%d/key", id), b}, nil
		})
	}
	if err == nil {
		// A domain flagged cert_key_lost (the start-up move found its old key unreadable) is
		// skipped: nothing from that row can be served or logged, and its damaged ciphertext
		// would otherwise make every bundle leave the journal out. Any other failure stays closed.
		err = collect("domain_certificates", `SELECT d.name, c.key_ciphertext FROM domain_certificates c JOIN domains d ON d.id = c.domain_id WHERE c.key_ciphertext IS NOT NULL AND d.cert_key_lost = 0`, func(sc func(...any) error) (ct, error) {
			var name string
			var b []byte
			if err := sc(&name, &b); err != nil {
				return ct{}, err
			}
			return ct{"cert", "domain_certificates/" + name + "/key", b}, nil
		})
	}
	// Plan 0041.
	for _, q := range []struct{ table, column string }{{"dns_zones", "token"}, {"tunnels", "secret"}, {"cf_analytics", "token"}} { // the last: plan 0040
		if err != nil {
			break
		}
		err = collect(q.table, `SELECT id, `+q.column+` FROM `+q.table+` WHERE `+q.column+` IS NOT NULL`, func(sc func(...any) error) (ct, error) {
			var id int64
			var b []byte
			if err := sc(&id, &b); err != nil {
				return ct{}, err
			}
			return ct{q.table, fmt.Sprintf("%s/%d/%s", q.table, id, q.column), b}, nil
		})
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
		default:
			out = append(out, string(pt))
		}
	}
	return out, nil
}

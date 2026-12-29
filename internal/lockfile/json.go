package lockfile

import (
	"encoding/json"
	"io"
	"net/url"
	"strings"
)

// The JSON files are read token by token; one package at a time is held. encoding/json
// refuses nesting beyond 10,000, also in the parts that are only skipped.

func delim(d *json.Decoder, want json.Delim) error {
	t, err := d.Token()
	if err != nil || t != want {
		return ErrForm
	}
	return nil
}

// object calls fn for each key of the object that comes next; fn reads the value.
func object(d *json.Decoder, fn func(key string) error) error {
	if err := delim(d, '{'); err != nil {
		return err
	}
	for d.More() {
		t, err := d.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return ErrForm
		}
		if err := fn(key); err != nil {
			return err
		}
	}
	return delim(d, '}')
}

func skip(d *json.Decoder) error {
	var v json.RawMessage
	if d.Decode(&v) != nil {
		return ErrForm
	}
	return nil
}

// publicNPM reports whether an address of a tarball is the public registry's.
func publicNPM(address string) bool {
	if address == "" {
		return true // the file does not say
	}
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && (u.Host == "registry.npmjs.org" || u.Host == "registry.yarnpkg.com")
}

func npmLock(r io.Reader, out *found) error {
	d := json.NewDecoder(r)
	version, packages := 0, false
	err := object(d, func(key string) error {
		switch key {
		case "lockfileVersion":
			if d.Decode(&version) != nil {
				return ErrForm
			}
		case "packages":
			packages = true
			return object(d, func(where string) error {
				var p struct {
					Name     string `json:"name"`
					Version  string `json:"version"`
					Resolved string `json:"resolved"`
					Dev      bool   `json:"dev"`
					Link     bool   `json:"link"`
				}
				if d.Decode(&p) != nil {
					return ErrForm
				}
				i := strings.LastIndex(where, "node_modules/")
				if where == "" {
					return nil // the app itself
				}
				if i < 0 || p.Link || !publicNPM(p.Resolved) {
					out.leftOut++
					return nil
				}
				name := p.Name
				if name == "" {
					name = where[i+len("node_modules/"):]
				}
				return out.add(Package{Ecosystem: NPM, Name: name, Version: p.Version, Dev: p.Dev})
			})
		default:
			return skip(d)
		}
		return nil
	})
	switch {
	case err != nil:
		return err
	case version == 1:
		return ErrOldNPM
	case version < 2 || !packages:
		return ErrForm
	}
	return nil
}

func composerLock(r io.Reader, out *found) error {
	d := json.NewDecoder(r)
	seen := false
	err := object(d, func(key string) error {
		if key != "packages" && key != "packages-dev" {
			return skip(d)
		}
		seen = true
		if err := delim(d, '['); err != nil {
			return err
		}
		for d.More() {
			var p struct {
				Name    string `json:"name"`
				Version string `json:"version"`
				// Packagist marks its own packages with this.
				Notify string `json:"notification-url"`
			}
			if d.Decode(&p) != nil {
				return ErrForm
			}
			if !strings.HasPrefix(p.Notify, "https://packagist.org/") || strings.HasPrefix(p.Version, "dev-") {
				out.leftOut++
				continue
			}
			if err := out.add(Package{Ecosystem: Packagist, Name: p.Name, Version: strings.TrimPrefix(p.Version, "v"), Dev: key == "packages-dev"}); err != nil {
				return err
			}
		}
		return delim(d, ']')
	})
	if err == nil && !seen {
		err = ErrForm
	}
	return err
}

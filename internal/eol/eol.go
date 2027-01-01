// Package eol says when support ends for the things that run here (plan 0059 D8). The
// dates come from endoflife.date (MIT): a reduced copy is built into the program, and the
// daily check replaces it once a week. The whole product list is fetched, so no request
// says what is in use; only the products below are kept. What is not listed is "unknown",
// never guessed. Nothing here runs at load.
package eol

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

// MaxBytes is the most of the published list that is read.
const MaxBytes = 8 << 20

// URL is where the list is published.
const URL = "https://endoflife.date/api/v1/products/full"

// Products are the only ones kept.
var Products = []string{"ubuntu", "debian", "docker-engine", "postgresql", "mysql", "mariadb", "redis", "valkey",
	"mongodb", "clickhouse", "nodejs", "python", "php", "ruby", "go"}

//go:embed dates.json
var builtIn []byte

// Release is one release line of a product. A date is "2029-05-31", "" when none is
// announced.
type Release struct {
	Name string `json:"r"`
	// End is the end of support (for Debian, of long-term support).
	End string `json:"end,omitempty"`
	// Ended is true when the source says it is over without a date.
	Ended bool `json:"ended,omitempty"`
	// Regular is the end of regular support, when long-term support follows it.
	Regular string `json:"regular,omitempty"`
	// Extended is the end of paid extended support (Ubuntu Pro).
	Extended string `json:"ext,omitempty"`
}

// Dates is the reduced list.
type Dates struct {
	Date     string               `json:"date"` // when the source made it, "2026-12-29"
	Products map[string][]Release `json:"products"`
}

// BuiltIn is the copy inside the program.
func BuiltIn() Dates {
	var d Dates
	_ = json.Unmarshal(builtIn, &d)
	return d
}

var errForm = errors.New("the list is not in the expected form")

type product struct {
	Name     string `json:"name"`
	Releases []struct {
		Name     string  `json:"name"`
		EoasFrom *string `json:"eoasFrom"`
		EolFrom  *string `json:"eolFrom"`
		IsEol    bool    `json:"isEol"`
		EoesFrom *string `json:"eoesFrom"`
	} `json:"releases"`
}

func date(p *string) string {
	if p == nil {
		return ""
	}
	if _, err := time.Parse(time.DateOnly, *p); err != nil {
		return ""
	}
	return *p
}

// Reduce reads the published list as a stream and keeps the products above.
func Reduce(r io.Reader) (Dates, error) {
	out := Dates{Products: map[string][]Release{}}
	d := json.NewDecoder(io.LimitReader(r, MaxBytes))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return out, errForm
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return out, errForm
		}
		switch key {
		case "generated_at":
			var s string
			if d.Decode(&s) != nil || len(s) < 10 {
				return out, errForm
			}
			if _, err := time.Parse(time.DateOnly, s[:10]); err != nil {
				return out, errForm
			}
			out.Date = s[:10]
		case "result":
			if t, err := d.Token(); err != nil || t != json.Delim('[') {
				return out, errForm
			}
			for d.More() {
				var p product
				if d.Decode(&p) != nil {
					return out, errForm
				}
				if !slices.Contains(Products, p.Name) {
					continue
				}
				list := []Release{}
				for _, x := range p.Releases {
					if x.Name == "" || len(x.Name) > 16 || len(list) >= 200 {
						continue
					}
					rel := Release{Name: x.Name, End: date(x.EolFrom)}
					rel.Ended = rel.End == "" && x.IsEol
					switch p.Name {
					case "debian":
						rel.Regular = date(x.EoasFrom)
					case "ubuntu":
						if e := date(x.EoesFrom); e > rel.End {
							rel.Extended = e
						}
					}
					list = append(list, rel)
				}
				out.Products[p.Name] = list
			}
			if _, err := d.Token(); err != nil {
				return out, errForm
			}
		default:
			var skip json.RawMessage
			if d.Decode(&skip) != nil {
				return out, errForm
			}
		}
	}
	// A renamed date field would call every release supported.
	for _, name := range []string{"ubuntu", "debian", "docker-engine"} {
		if !slices.ContainsFunc(out.Products[name], func(r Release) bool { return r.End != "" }) {
			return out, errForm
		}
	}
	if _, err := d.Token(); err != nil || out.Date == "" || len(out.Products) < 3 {
		return out, errForm
	}
	return out, nil
}

// The states.
const (
	Supported = "supported"
	Ending    = "ending" // within Soon
	Ended     = "ended"
	Unknown   = "unknown"
)

// Soon is what "ends soon" means (features §15); Stale is when a copy is old enough to
// say its date beside "Supported".
const (
	Soon  = 90 * 24 * time.Hour
	Stale = 180 * 24 * time.Hour
)

// Find is the release line of a version: the longest name the version is or begins with.
func (d Dates) Find(product, version string) (Release, bool) {
	var best Release
	for _, r := range d.Products[product] {
		if (version == r.Name || strings.HasPrefix(version, r.Name+".") || strings.HasPrefix(version, r.Name+"-")) && len(r.Name) > len(best.Name) {
			best = r
		}
	}
	return best, best.Name != ""
}

// State judges a release at a time.
func (r Release) State(now time.Time) string {
	if r.Ended {
		return Ended
	}
	if r.End == "" {
		return Supported
	}
	end, err := time.Parse(time.DateOnly, r.End)
	if err != nil {
		return Unknown
	}
	switch left := end.Add(24 * time.Hour).Sub(now); {
	case left <= 0:
		return Ended
	case left <= Soon+24*time.Hour:
		return Ending
	}
	return Supported
}

// Old reports whether the copy is older than Stale.
func (d Dates) Old(now time.Time) bool {
	at, err := time.Parse(time.DateOnly, d.Date)
	return err != nil || now.Sub(at) > Stale
}

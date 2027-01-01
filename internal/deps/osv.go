package deps

// The client of OSV.dev (plan 0061, D5). Sent: ecosystem, name, version. Nothing about the
// app, the project or the server.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/lockfile"
)

// Host is the only host the check talks to.
const Host = "https://api.osv.dev"

const (
	batchSize = 500
	maxPages  = 20
	// maxRefs is how many problems one check holds, of all packages together. A normal
	// app has some hundreds; past this the answer is incomplete and no more is asked.
	maxRefs    = 5000
	maxBatch   = 8 << 20
	maxRecord  = 4 << 20
	maxSummary = 300
	maxFixed   = 3
)

// Key is one question.
type Key struct{ Ecosystem, Name, Version string }

// Ref is one problem OSV names for a key.
type Ref struct {
	ID       string `json:"id"`
	Modified string `json:"modified"`
}

// Record is what is kept of a problem's text.
type Record struct {
	ID, Modified, CVE, Summary, Severity string
	Withdrawn                            bool
	Fixed                                map[string][]string // "ecosystem name"
}

// OSV asks OSV.dev.
type OSV struct {
	Client *http.Client // of fetch.Client: public addresses only, no redirects
	Base   string       // Host; tests give their own
}

var idForm = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`) })

// ErrOSV is every failure of OSV: fixed words, nothing of an answer.
var ErrOSV = errors.New("OSV.dev could not be asked")

func (o *OSV) do(ctx context.Context, method, path string, body any, limit int64, out any) error {
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.Base+path, in)
	if err != nil {
		return ErrOSV
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "ServerDock")
	res, err := o.Client.Do(req)
	if err != nil {
		return ErrOSV
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ErrOSV
	}
	r := io.LimitReader(res.Body, limit+1)
	b, err := io.ReadAll(r)
	if err != nil || int64(len(b)) > limit || json.Unmarshal(b, out) != nil {
		return ErrOSV
	}
	return nil
}

type query struct {
	Package struct {
		Ecosystem string `json:"ecosystem"`
		Name      string `json:"name"`
	} `json:"package"`
	Version   string `json:"version"`
	PageToken string `json:"page_token,omitempty"`
}

// batchResult is one question's answer. One with no field at all means no problems, so one
// with a field that is not known is no answer: the problems may stand under it.
type batchResult struct {
	Vulns []Ref
	Next  string
}

func (r *batchResult) UnmarshalJSON(b []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	for name, v := range fields {
		var into any
		switch name {
		case "vulns":
			into = &r.Vulns
		case "next_page_token":
			into = &r.Next
		default:
			return ErrOSV
		}
		if err := json.Unmarshal(v, into); err != nil {
			return err
		}
	}
	return nil
}

// Query asks about each key; before is called before every request and ends the asking with
// its error. complete false: not every question was answered, which is never "none".
// A key that does not pass the check is not sent and makes the answer incomplete.
func (o *OSV) Query(ctx context.Context, keys []Key, before func(context.Context) error) (refs map[Key][]Ref, complete bool, err error) {
	refs, complete = map[Key][]Ref{}, true
	total := 0
	var send []query
	var whose []Key
	seen := map[Key]bool{}
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		if !lockfile.ValidName(k.Ecosystem, k.Name) || !lockfile.ValidVersion(k.Version) {
			complete = false
			continue
		}
		q := query{Version: k.Version}
		q.Package.Ecosystem, q.Package.Name = k.Ecosystem, k.Name
		send, whose = append(send, q), append(whose, k)
	}
	for page := 0; len(send) > 0; page++ {
		if page > maxPages {
			return refs, false, nil
		}
		var next []query
		var nextWhose []Key
		for i := 0; i < len(send); i += batchSize {
			if err := before(ctx); err != nil {
				return nil, false, err
			}
			chunk := send[i:min(i+batchSize, len(send))]
			var out struct {
				Results []batchResult `json:"results"`
			}
			if err := o.do(ctx, http.MethodPost, "/v1/querybatch", map[string]any{"queries": chunk}, maxBatch, &out); err != nil {
				return nil, false, err
			}
			if len(out.Results) != len(chunk) {
				return nil, false, ErrOSV
			}
			for j, r := range out.Results {
				k := whose[i+j]
				for _, v := range r.Vulns {
					if !idForm().MatchString(v.ID) || len(v.Modified) > 40 || len(refs[k]) >= 500 {
						complete = false
						continue
					}
					if total >= maxRefs {
						return refs, false, nil
					}
					refs[k] = append(refs[k], v)
					total++
				}
				if r.Next != "" {
					q := chunk[j]
					q.PageToken = r.Next
					next, nextWhose = append(next, q), append(nextWhose, k)
				}
			}
		}
		send, whose = next, nextWhose
	}
	return refs, complete, nil
}

// Record reads the text of one problem.
func (o *OSV) Record(ctx context.Context, id string) (Record, error) {
	if !idForm().MatchString(id) {
		return Record{}, ErrOSV
	}
	var in struct {
		ID        string   `json:"id"`
		Modified  string   `json:"modified"`
		Withdrawn string   `json:"withdrawn"`
		Aliases   []string `json:"aliases"`
		Summary   string   `json:"summary"`
		Details   string   `json:"details"`
		Specific  struct {
			Severity any `json:"severity"`
		} `json:"database_specific"`
		Affected []struct {
			Package struct {
				Ecosystem string `json:"ecosystem"`
				Name      string `json:"name"`
			} `json:"package"`
			Ranges []struct {
				Type   string `json:"type"`
				Events []struct {
					Fixed string `json:"fixed"`
				} `json:"events"`
			} `json:"ranges"`
		} `json:"affected"`
	}
	if err := o.do(ctx, http.MethodGet, "/v1/vulns/"+id, nil, maxRecord, &in); err != nil {
		return Record{}, err
	}
	out := Record{ID: id, Modified: in.Modified, Withdrawn: in.Withdrawn != "", Fixed: map[string][]string{}}
	for _, a := range append([]string{id}, in.Aliases...) {
		if strings.HasPrefix(a, "CVE-") && idForm().MatchString(a) {
			out.CVE = a
			break
		}
	}
	text := in.Summary
	if text == "" {
		text, _, _ = strings.Cut(in.Details, "\n")
	}
	out.Summary = clean(text)
	if s, ok := in.Specific.Severity.(string); ok {
		switch w := strings.ToLower(s); w {
		case "critical", "high", "low":
			out.Severity = w
		case "moderate", "medium":
			out.Severity = "medium"
		}
	}
	for _, a := range in.Affected {
		eco, name := a.Package.Ecosystem, a.Package.Name
		if !lockfile.ValidName(eco, name) {
			continue
		}
		if eco == lockfile.PyPI {
			name = lockfile.PyPIName(name)
		}
		key := eco + " " + name
		for _, r := range a.Ranges {
			if r.Type == "GIT" {
				continue
			}
			for _, e := range r.Events {
				if e.Fixed != "" && lockfile.ValidVersion(e.Fixed) && len(out.Fixed[key]) < maxFixed && !slices.Contains(out.Fixed[key], e.Fixed) {
					out.Fixed[key] = append(out.Fixed[key], e.Fixed)
				}
			}
		}
	}
	return out, nil
}

// clean makes outside text one line of plain characters.
func clean(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if r := []rune(s); len(r) > maxSummary {
		s = string(r[:maxSummary-1]) + "…"
	}
	return s
}

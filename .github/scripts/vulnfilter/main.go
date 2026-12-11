// Command vulnfilter reads the output of `govulncheck -format json ./...` on
// stdin and fails unless every called finding is a narrow, still-valid
// exception listed in .github/vuln-accepted.json (maintainer accepted
// 2026-12-11; the reasons are in docs/security-evidence.md).
//
//	set -o pipefail
//	govulncheck -format json ./... | go run ./.github/scripts/vulnfilter
//
// It fails when:
//   - the stream is empty or not govulncheck JSON (no config message);
//   - a called finding (trace[0].function set) has an ID that is not accepted;
//   - an accepted finding is now reported for another module@version;
//   - the OSV entry of an accepted ID now has a fixed version for the module;
//   - an accepted ID is no longer reported (remove the stale entry);
//   - the list is past its expiry date.
//
// govulncheck's own exit status is the caller's job (pipefail): in JSON mode
// it exits non-zero only when the scan itself failed.
//
// Standard library only: it must never add a module to go.mod.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
)

// Accepted is the shape of .github/vuln-accepted.json.
type Accepted struct {
	Comment string   `json:"comment"`
	Module  string   `json:"module"`
	Version string   `json:"version"`
	Expires string   `json:"expires"` // YYYY-MM-DD, the last day the list is valid (UTC)
	IDs     []string `json:"ids"`
}

// message is one govulncheck JSON message; only the fields read here.
type message struct {
	Config  *json.RawMessage `json:"config"`
	OSV     *osvEntry        `json:"osv"`
	Finding *finding         `json:"finding"`
}

type osvEntry struct {
	ID       string `json:"id"`
	Affected []struct {
		Package struct {
			Name string `json:"name"`
		} `json:"package"`
		Ranges []struct {
			Events []struct {
				Introduced string `json:"introduced"`
				Fixed      string `json:"fixed"`
			} `json:"events"`
		} `json:"ranges"`
	} `json:"affected"`
}

type finding struct {
	OSV   string `json:"osv"`
	Trace []struct {
		Module   string `json:"module"`
		Version  string `json:"version"`
		Package  string `json:"package"`
		Function string `json:"function"`
		Receiver string `json:"receiver"`
	} `json:"trace"`
}

func main() {
	list := flag.String("accepted", ".github/vuln-accepted.json", "the accepted-findings file")
	flag.Parse()
	acc, err := loadAccepted(*list)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vulnfilter: FAIL: %v\n", err)
		os.Exit(1)
	}
	out, problems := Check(os.Stdin, acc, time.Now())
	for _, line := range out {
		fmt.Println(line)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintf(os.Stderr, "vulnfilter: FAIL: %s\n", p)
		}
		fmt.Fprintf(os.Stderr, "vulnfilter: %d problem(s); see docs/security-evidence.md (Accepted govulncheck findings)\n", len(problems))
		os.Exit(1)
	}
}

func loadAccepted(path string) (Accepted, error) {
	var a Accepted
	b, err := os.ReadFile(path)
	if err != nil {
		return a, fmt.Errorf("read the accepted list: %w", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, fmt.Errorf("%s: %w", path, err)
	}
	return a, a.validate()
}

func (a Accepted) validate() error {
	var errs []string
	if a.Module == "" || a.Version == "" {
		errs = append(errs, "module and version are required")
	}
	if _, err := time.Parse(time.DateOnly, a.Expires); err != nil {
		errs = append(errs, fmt.Sprintf("expires %q is not a YYYY-MM-DD date", a.Expires))
	}
	seen := map[string]bool{}
	for _, id := range a.IDs {
		if id == "" || seen[id] {
			errs = append(errs, fmt.Sprintf("empty or repeated id %q", id))
		}
		seen[id] = true
	}
	if len(errs) > 0 {
		return errors.New("accepted list: " + strings.Join(errs, "; "))
	}
	return nil
}

// Check reads a govulncheck JSON stream and returns informational lines and
// the problems that must fail the run.
func Check(r io.Reader, acc Accepted, now time.Time) (info, problems []string) {
	if err := acc.validate(); err != nil {
		return nil, []string{err.Error()}
	}
	allowed := map[string]bool{}
	for _, id := range acc.IDs {
		allowed[id] = true
	}
	want := acc.Module + "@" + acc.Version

	dec := json.NewDecoder(r)
	var (
		msgs      int
		sawConfig bool
		osvs      = map[string]*osvEntry{}
		called    = map[string][]string{} // ID -> distinct module@version of trace[0]
	)
	for {
		var m message
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return info, append(problems, fmt.Sprintf("govulncheck output is not valid JSON after %d message(s): %v", msgs, err))
		}
		msgs++
		if m.Config != nil {
			sawConfig = true
		}
		if m.OSV != nil && m.OSV.ID != "" {
			osvs[m.OSV.ID] = m.OSV
		}
		if f := m.Finding; f != nil && len(f.Trace) > 0 && f.Trace[0].Function != "" {
			mv := f.Trace[0].Module + "@" + f.Trace[0].Version
			if !slices.Contains(called[f.OSV], mv) {
				called[f.OSV] = append(called[f.OSV], mv)
			}
		}
	}
	if msgs == 0 {
		return info, append(problems, "govulncheck printed nothing; the scan did not run")
	}
	if !sawConfig {
		return info, append(problems, "govulncheck output has no config message; this is not a govulncheck -format json stream")
	}

	expiry, _ := time.Parse(time.DateOnly, acc.Expires)
	if !now.UTC().Before(expiry.AddDate(0, 0, 1)) {
		problems = append(problems, fmt.Sprintf("the accepted list expired on %s: re-check the advisories and renew or remove the exception (maintainer decision)", acc.Expires))
	}

	ids := make([]string, 0, len(called))
	for id := range called {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		mvs := called[id]
		if !allowed[id] {
			problems = append(problems, fmt.Sprintf("%s: called vulnerable code in %s; it is not accepted, fix it (upgrade or remove the call)", id, strings.Join(mvs, ", ")))
			continue
		}
		for _, mv := range mvs {
			if mv != want {
				problems = append(problems, fmt.Sprintf("%s: now reported in %s, but the exception covers only %s; re-check it", id, mv, want))
			}
		}
	}

	for _, id := range acc.IDs {
		if _, ok := called[id]; !ok {
			problems = append(problems, fmt.Sprintf("%s: accepted but no longer reported as called; remove the stale entry from .github/vuln-accepted.json", id))
			continue
		}
		e := osvs[id]
		if e == nil {
			problems = append(problems, fmt.Sprintf("%s: no OSV entry in the stream, so the fix status cannot be checked", id))
			continue
		}
		var fixed []string
		for _, a := range e.Affected {
			if a.Package.Name != acc.Module {
				continue
			}
			for _, rg := range a.Ranges {
				for _, ev := range rg.Events {
					if ev.Fixed != "" {
						fixed = append(fixed, ev.Fixed)
					}
				}
			}
		}
		if len(fixed) > 0 {
			problems = append(problems, fmt.Sprintf("%s: %s now has a fixed version (%s); upgrade and remove the exception", id, acc.Module, strings.Join(fixed, ", ")))
			continue
		}
		info = append(info, fmt.Sprintf("vulnfilter: accepted %s in %s (no fixed version; expires %s)", id, want, acc.Expires))
	}
	if len(problems) == 0 {
		info = append(info, fmt.Sprintf("vulnfilter: ok, %d called finding(s), all accepted", len(called)))
	}
	return info, problems
}

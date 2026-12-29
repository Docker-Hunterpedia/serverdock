package vuln

import (
	"os"
	"slices"
	"strings"
	"unicode"
)

// Run is the whole check: what the child does.
func Run(t Task) (Answer, error) {
	a := Answer{Findings: []Finding{}}
	f, err := os.Open(t.Status)
	if err != nil {
		return a, err
	}
	pkgs, err := ReadStatus(f)
	_ = f.Close()
	if err != nil {
		return a, err
	}
	if len(pkgs) == 0 {
		return a, ErrFormat
	}
	a.Packages = len(pkgs)
	others, ok := otherRepositories(t.AptDir, pkgs)
	a.OtherUnknown = !ok
	mine := pkgs[:0:0]
	for _, p := range pkgs {
		if !others[p.Name] {
			mine = append(mine, p)
			continue
		}
		a.NotCheckedCount++
		if len(a.NotChecked) < maxNames {
			a.NotChecked = append(a.NotChecked, p.Name)
		}
	}
	slices.Sort(a.NotChecked)
	var out []Finding
	switch t.Distro {
	case "ubuntu":
		out, err = ubuntu(t, mine, &a)
	case "debian":
		out, err = debian(t, mine, &a)
	default:
		err = ErrRelease
	}
	if err != nil {
		return a, err
	}
	Sort(out)
	if len(out) > MaxFindings {
		a.More = len(out) - MaxFindings
		out = out[:MaxFindings]
	}
	if out != nil {
		a.Findings = out
	}
	return a, nil
}

// summary cleans text from outside: one line, no controls, at most 200 characters.
func summary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if n++; n > MaxSummary {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

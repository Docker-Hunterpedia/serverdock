package agentops

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D: what of a command may be shown. Every value of a variable is replaced by the
// variable's name, and what only looks like a secret is hidden. Both are found in the text as
// it was, in one pass, so the text cannot grow round by round and one secret cannot leave a
// piece of another.

const adoptHidden = "[hidden]"

type secretValue struct{ name, value string }

// masker holds every form of every value that must not be shown.
type masker []secretValue

// add takes a variable's value in the forms a command may repeat it: as it is, without space
// around it, percent-encoded, and the password of a URL.
func (m *masker) add(name, value string) {
	forms := []string{value, strings.TrimSpace(value)}
	if u, err := url.Parse(strings.TrimSpace(value)); err == nil && u.User != nil {
		if p, ok := u.User.Password(); ok {
			forms = append(forms, p)
		}
	}
	for _, f := range urlPassword.FindAllStringSubmatch(value, -1) {
		forms = append(forms, f[1])
	}
	for _, f := range slices.Clone(forms) {
		forms = append(forms, url.QueryEscape(f), url.PathEscape(f))
	}
	for _, f := range forms {
		if v := (secretValue{name, f}); len(f) >= adoptMaxSecrets && !slices.Contains(*m, v) {
			*m = append(*m, v)
		}
	}
}

const secretWord = `[A-Za-z0-9_.-]*(?i:pass|secret|token|key|auth)[A-Za-z0-9_.-]*`

var (
	// scheme://user:PASSWORD@
	urlPassword = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]*:([^\s/]+)@`)
	// NAME=VALUE, --flag=VALUE, Name: VALUE and --flag VALUE, where the name says secret.
	namedSecret = regexp.MustCompile(`(?:` + secretWord + `(?:=|:[ \t]+(?:(?i:bearer|basic|token)[ \t]+)?)|--?` + secretWord + `[ \t]+)("[^"]*"|'[^']*'|[^\s"'-][^\s"']*)`)
	secretFlag  = regexp.MustCompile(`^--?` + secretWord + `$`)
	// A reference to a variable is not the secret itself.
	onlyRef = regexp.MustCompile(`^["']?\$[{(]?[A-Za-z_][A-Za-z0-9_]*[})]?["']?$`)
)

type span struct {
	from, to int
	text     string
	guessed  bool
}

// mask is s as it may be shown; guessed: something was hidden that no variable names.
// flagValue: s is what follows a flag that names a secret.
func (m masker) mask(s string, flagValue bool) (out string, guessed bool) {
	var spans []span
	for _, v := range m {
		for at := 0; ; {
			i := strings.Index(s[at:], v.value)
			if i < 0 {
				break
			}
			from := at + i
			spans = append(spans, span{from: from, to: from + len(v.value), text: "[value of " + v.name + "]"})
			at = from + 1
		}
	}
	guess := func(from, to int) {
		if from < to && !onlyRef.MatchString(s[from:to]) {
			spans = append(spans, span{from, to, adoptHidden, true})
		}
	}
	for _, re := range []*regexp.Regexp{urlPassword, namedSecret} {
		for _, f := range re.FindAllStringSubmatchIndex(s, -1) {
			guess(f[2], f[3])
		}
	}
	if flagValue && !strings.HasPrefix(s, "-") {
		guess(0, len(s))
	}
	// The earliest first and, at one place, the longest: what overlaps becomes one.
	slices.SortStableFunc(spans, func(a, b span) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return b.to - a.to
	})
	var b strings.Builder
	done := 0
	for i := 0; i < len(spans); {
		cur := spans[i]
		text, known := cur.text, !cur.guessed
		for i++; i < len(spans) && spans[i].from < cur.to; i++ {
			next := spans[i]
			if next.to > cur.to { // another one reaches further: name both
				cur.to = next.to
				if !strings.Contains(text, next.text) {
					text += next.text
				}
				known = known && !next.guessed
			} else if !next.guessed && !known && next.from == cur.from && next.to == cur.to {
				text, known = next.text, true // a variable's name says more than "hidden"
			}
		}
		b.WriteString(s[done:cur.from])
		b.WriteString(text)
		done = cur.to
		guessed = guessed || !known
	}
	b.WriteString(s[done:])
	return b.String(), guessed
}

// argv masks a command. hidden: the arguments something was hidden in without a variable.
// A command that is too long for ServerDock is cut here; it is refused anyway.
func (m masker) argv(in []string) (out []string, hidden []int) {
	if len(in) > adoptMaxArgs+1 {
		in = in[:adoptMaxArgs+1] // one more than allowed, so it is still refused
	}
	out = make([]string, len(in))
	for i, a := range in {
		if len(a) > policy.MaxCommandArg {
			out[i] = "[too long]"
			continue
		}
		masked, guessed := m.mask(a, i > 0 && secretFlag.MatchString(in[i-1]))
		out[i] = masked
		if guessed {
			hidden = append(hidden, i)
		}
	}
	return out, hidden
}

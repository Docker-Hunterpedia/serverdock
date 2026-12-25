package agentops

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D: what of a command may be shown. Every value of a variable is replaced by the
// variable's name, and what only looks like a secret is hidden. Both are found in the text as
// it was, in one pass, so the text cannot grow round by round and one secret cannot leave a
// piece of another.

const adoptHidden = "[hidden]"

// part: value is not the variable's whole value, so $(NAME) cannot stand for it.
type secretValue struct {
	name, value string
	part        bool
}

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
	for _, f := range urlPassword().FindAllStringSubmatch(value, -1) {
		forms = append(forms, f[1])
	}
	for _, f := range slices.Clone(forms) {
		forms = append(forms, url.QueryEscape(f), url.PathEscape(f))
	}
	for _, f := range forms {
		v := secretValue{name, f, f != value}
		if len(f) >= adoptMaxSecrets && !slices.ContainsFunc(*m, func(o secretValue) bool { return o.value == f && (v.part || !o.part) }) {
			*m = append(*m, v)
		}
	}
}

const secretWord = `[A-Za-z0-9_.-]*(?i:pass|pwd|cred|secret|token|key|auth)[A-Za-z0-9_.-]*`

var (
	// scheme://user:PASSWORD@
	urlPassword = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]*:([^\s/]+)@`) })
	// http(s)://TOKEN@, as Git hosts take a token: the name of a user is shorter.
	urlToken = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?i)https?://([^/\s:@]{8,})(?::x-oauth-basic)?@`) })
	// Tokens that are known by how they begin, a JWT and a private key.
	knownSecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:gh[pousr]_|github_pat_|glpat-|[sr]k_(?:live|test)_|xox[abprs]-|AKIA)[A-Za-z0-9_-]{8,}|eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*)`)
	})
	// NAME=VALUE, --flag=VALUE, Name: VALUE and --flag VALUE, where the name says secret. A
	// value may begin with one "-", not with two: that is the next flag.
	namedSecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:(` + secretWord + `)(?:=|:[ \t]+(?:(?i:bearer|basic|token)[ \t]+)?)|(--?` + secretWord + `)[ \t]+)((?:"[^"]*"|'[^']*'|-?[^\s"'-])(?:"[^"]*"|'[^']*'|[^\s"'])*)`)
	})
	// "password": "VALUE", as JSON names it.
	jsonSecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`"` + secretWord + `"\s*:\s*"((?:\\.|[^"\\])+)"`)
	})
	// -u name:PASSWORD and --user=name:PASSWORD; numbers only after the ":" are a group's id.
	userPassword = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:^|\s)(?:-u[ \t]*|--user[= \t])["']?[^\s:"'$]+:([^\s"']*[^\s"'0-9][^\s"']*)`)
	})
	// mysql -pPASSWORD and its relatives, written with nothing between.
	mysqlPassword = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:^|[\s/"';&|])(?:mysql|mariadb)[a-z-]*\s[^;&|\n]*?(?:\s)-p([^\s"'-][^\s"']*)`)
	})
	secretFlag = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^--?` + secretWord + `$`) })
	flagIs     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(--?` + secretWord + `)=`) })
	// A reference to a variable is not the secret itself.
	onlyRef = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^["']?\$[{(]?[A-Za-z_][A-Za-z0-9_]*[})]?["']?$`) })
)

type span struct {
	from, to int
	text     string
	guessed  bool
	name     string // what stands in front of a guess
	variable string // whose whole value it is, when not guessed
}

// flagBefore is what the arguments before argv[i] say about it: the flag that names a secret,
// "-u" for a user with a password, "-p" for mysql's password, which stands against its flag.
func flagBefore(argv []string, i int) string {
	switch a := argv[i]; {
	case i == 0:
	case secretFlag().MatchString(argv[i-1]):
		return argv[i-1]
	case argv[i-1] == "-u" || argv[i-1] == "--user":
		return "-u"
	case len(a) > 2 && strings.HasPrefix(a, "-p"):
		if name := path.Base(argv[0]); strings.HasPrefix(name, "mysql") && name != "mysqld" || strings.HasPrefix(name, "mariadb") && name != "mariadbd" {
			return "-p"
		}
	}
	return ""
}

// hits are the places in s that must not be shown, the earliest first. flag: the argument
// before s, when it is a flag that names a secret.
func (m masker) hits(s, flag string) []span {
	var spans []span
	for _, v := range m {
		first := len(spans)
		for at := 0; ; {
			i := strings.Index(s[at:], v.value)
			if i < 0 {
				break
			}
			from := at + i
			at = from + 1
			if n := len(spans); n > first && from < spans[n-1].to {
				spans[n-1].to, spans[n-1].guessed = from+len(v.value), true // it overlaps itself
				continue
			}
			spans = append(spans, span{from: from, to: from + len(v.value), text: "[value of " + v.name + "]", guessed: v.part, variable: v.name})
		}
	}
	guess := func(from, to int, name string) {
		if from >= 0 && from < to && !onlyRef().MatchString(s[from:to]) {
			spans = append(spans, span{from: from, to: to, text: adoptHidden, guessed: true, name: name})
		}
	}
	for _, re := range []*regexp.Regexp{urlPassword(), urlToken()} {
		for _, f := range re.FindAllStringSubmatchIndex(s, -1) {
			guess(f[2], f[3], "")
		}
	}
	for _, f := range knownSecret().FindAllStringIndex(s, -1) {
		guess(f[0], f[1], "")
	}
	for _, f := range namedSecret().FindAllStringSubmatchIndex(s, -1) {
		name := 2
		if f[name] < 0 {
			name = 4
		}
		// Inside something found already it is no name but a piece of the secret.
		if in := func(x span) bool { return x.from < f[name+1] && f[name] < x.to }; slices.ContainsFunc(spans, in) {
			guess(f[6], f[7], "")
			continue
		}
		guess(f[6], f[7], s[f[name]:f[name+1]])
	}
	for _, re := range []*regexp.Regexp{jsonSecret(), userPassword(), mysqlPassword()} {
		for _, f := range re.FindAllStringSubmatchIndex(s, -1) {
			guess(f[2], f[3], "")
		}
	}
	switch {
	case flag == "-p":
		guess(2, len(s), flag)
	case flag == "-u":
		if name, pass, ok := strings.Cut(s, ":"); ok && strings.Trim(pass, "0123456789") != "" {
			guess(len(name)+1, len(s), flag)
		}
	case flag != "" && !strings.HasPrefix(s, "--"):
		guess(0, len(s), flag)
	}
	if f := flagIs().FindStringSubmatchIndex(s); f != nil { // --password=all of the rest
		guess(f[1], len(s), s[f[2]:f[3]])
	}
	// The earliest first and, at one place, the longest: what overlaps becomes one.
	slices.SortStableFunc(spans, func(a, b span) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return b.to - a.to
	})
	var out []span
	for i := 0; i < len(spans); {
		cur := spans[i]
		for i++; i < len(spans) && spans[i].from < cur.to; i++ {
			next := spans[i]
			if cur.name == "" {
				cur.name = next.name
			}
			switch {
			case next.to > cur.to: // another one reaches further
				cur.to, cur.text, cur.guessed = next.to, adoptHidden, true
			case !next.guessed && cur.guessed && next.from == cur.from && next.to == cur.to:
				cur.text, cur.guessed, cur.variable = next.text, false, next.variable // a variable's whole value says more
			}
		}
		out = append(out, cur)
	}
	return out
}

// mask is s as it may be shown, and the parts of it that no variable stands for, in order:
// each gets an answer of its own. They are counted from the places found, never from the
// shown text, which the container's author can write.
func (m masker) mask(s, flag string) (out string, parts []string) {
	var b strings.Builder
	done := 0
	for _, h := range m.hits(s, flag) {
		b.WriteString(s[done:h.from])
		b.WriteString(h.text)
		done = h.to
		if h.guessed {
			parts = append(parts, m.shownName(h.name))
		}
	}
	b.WriteString(s[done:])
	return b.String(), parts
}

// shownName is the name in front of a hidden part, left out when it holds a value itself.
func (m masker) shownName(name string) string {
	if slices.ContainsFunc(m, func(v secretValue) bool { return strings.Contains(name, v.value) }) {
		return ""
	}
	return agent.CleanText(name, adoptNameLen)
}

// argv masks a command. hidden: the parts that no variable stands for, without the field.
// A command that is too long for ServerDock is cut here; it is refused anyway.
func (m masker) argv(in []string) (out []string, hidden []AdoptHidden) {
	if len(in) > adoptMaxArgs+1 {
		in = in[:adoptMaxArgs+1] // one more than allowed, so it is still refused
	}
	out = make([]string, len(in))
	total := 0
	for i, a := range in {
		if total += len(a); len(a) > policy.MaxCommandArg || total > policy.MaxCommandTotal {
			out[i] = "[too long]"
			continue
		}
		masked, parts := m.mask(a, flagBefore(in, i))
		out[i] = masked
		for n, name := range parts {
			hidden = append(hidden, AdoptHidden{Arg: i, Part: n, Name: name})
		}
	}
	return out, hidden
}

// AdoptSpan is one place in an argument that adopt_read does not show as it is.
type AdoptSpan struct {
	From, To int
	// Variable holds exactly this text as its whole value. "": a hidden part, counted in the
	// order AdoptHidden counts them.
	Variable string
}

// AdoptSpans finds in each argument what AdoptContainer replaced or hid: values are the
// variables that are not the image's own.
func AdoptSpans(values []AdoptValue, argv []string) [][]AdoptSpan {
	var m masker
	for _, v := range values {
		m.add(agent.CleanText(v.Name, adoptNameLen), v.Value)
	}
	out := make([][]AdoptSpan, len(argv))
	for i, a := range argv {
		for _, h := range m.hits(a, flagBefore(argv, i)) {
			s := AdoptSpan{From: h.from, To: h.to}
			if !h.guessed {
				s.Variable = h.variable
			}
			out[i] = append(out[i], s)
		}
	}
	return out
}

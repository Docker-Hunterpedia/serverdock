package redact

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// For text that leaves the server (plan 0047, logs for AI clients) a secret is also looked
// for in the parts an app is likely to print on their own and in the usual encodings.
//
// What is made from a value must not blank a normal log, or tell by what is blanked that a
// common word is a secret: a part or an encoded form is made only of 8 bytes or more that
// are not one of commonWords, and no part is taken from a key that names a user, a host or
// a setting (plainKeys). The values themselves are hidden as ForSecrets hides them.

const (
	minDerived = 8       // as minPiece and policy.MinSecretLen
	maxEncoded = 4 << 10 // a longer value is not encoded
	maxDerived = 8 << 20 // bytes of derived forms; more is refused, not left out
	maxJSON    = 1 << 20
	maxBreaks  = 64
)

var (
	commonWords = []string{"localhost", "127.0.0.1", "0.0.0.0", "password", "postgres", "postgresql", "production", "development",
		"disabled", "undefined", "information", "anonymous", "administrator", "readonly", "read-only", "readwrite", "application/json"}
	plainKeys = []string{"user", "username", "host", "hostname", "port", "name", "database", "dbname", "driver", "level", "mode", "env", "environment"}

	keyLine = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^\s*(?:export\s+|-\s+)?["']?([A-Za-z0-9_.-]+)["']?\s*[:=]\s*(\S.*?)\s*[,;]?\s*$`)
	})
	urlUserinfo = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@"']*:([^/\s"']+)@`)
	})
	// The token after "Bearer", and the value of a secret query parameter of a URL.
	afterBearer = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\bbearer[ \t]+([A-Za-z0-9._~+/=-]+)`)
	})
	// "password=..." inside a line of settings (a database's "host=db user=app password=..."),
	// "_authToken=" and "_password=" of an .npmrc,
	// and a token in the place of the user name of a web address.
	setting = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(?:\b(?:password|passwd|pwd)|_authToken|_password)=(?:'([^']*)'|"([^"]*)"|([^\s;&"']+))`)
	})
	tokenAsUser = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\bhttps?://([^/\s:@"']+)@`)
	})
	queryKey = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)[?&][a-z0-9_-]*(?:key|token|secret|password|auth|sig)=([^&#\s"']+)`)
	})
)

// ForOutside is ForSecrets for values and the contents of secret files, with their parts
// and encodings. It is false when they would be more than one call may hold.
func ForOutside(values, files []string) (*Redactor, bool) {
	all := slices.Clone(values)
	for _, v := range values {
		if strings.Contains(v, "\r\n") { // lines of output end without the "\r"
			all = append(all, strings.ReplaceAll(v, "\r\n", "\n"))
		}
	}
	for _, f := range files {
		all = append(all, FileLines(f)...)
	}
	for _, text := range slices.Concat(values, files) {
		all = append(all, parts(text)...)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	// The limit is asked first: it stands before the memory the forms take.
	derived := map[string]struct{}{}
	size := 0
	for _, v := range all {
		for _, f := range encodings(strings.TrimSpace(v)) {
			if _, ok := derived[f]; ok {
				continue
			}
			if size += len(f); size > maxDerived {
				return nil, false
			}
			derived[f] = struct{}{}
		}
	}
	forms := slices.AppendSeq(ForSecrets(all...).values, maps.Keys(derived))
	// A read can begin inside a value of several lines: what follows each of its line breaks
	// is looked for too. Not of a long one, whose endings together would be many times its size,
	// and after no more than maxBreaks of them: endings that begin alike make a search slow.
	for _, v := range slices.Compact(slices.Sorted(slices.Values(values))) {
		if len(v) > maxEncoded {
			continue
		}
		v = strings.ReplaceAll(v, "\r\n", "\n")
		for i, n := strings.IndexByte(v, '\n'), 0; i >= 0 && n < maxBreaks; i, n = strings.IndexByte(v, '\n'), n+1 {
			if v = v[i+1:]; derivable(v) {
				forms = append(forms, v)
			}
		}
	}
	slices.Sort(forms)
	r := New(slices.Compact(forms)...)
	r.lines = true
	return r, true
}

func derivable(s string) bool {
	return len(s) >= minDerived && !slices.Contains(commonWords, strings.ToLower(s))
}

// plainKey says whether a key names something that is not a secret; "db.user" and
// "DB_HOST" count by their last word.
func plainKey(k string) bool {
	k = strings.ToLower(k)
	if i := strings.LastIndexAny(k, "_.-"); i >= 0 {
		k = k[i+1:]
	}
	return slices.Contains(plainKeys, k)
}

// parts are the texts an app could print without the rest of text: the right side of
// "key: value" and "key = value" lines, the strings of a JSON text, the token after
// "Bearer", a "password=" setting, and the password, a token as the user name or a secret query
// parameter of a URL, as written and decoded.
func parts(text string) []string {
	var out []string
	add := func(key, v string) {
		if !plainKey(key) && derivable(v) {
			out = append(out, v)
		}
	}
	var doc any
	if len(text) <= maxJSON && json.Unmarshal([]byte(text), &doc) == nil {
		var walk func(key string, v any, depth int)
		walk = func(key string, v any, depth int) {
			if depth > maxDepth {
				return
			}
			switch v := v.(type) {
			case string:
				add(key, v)
			case []any:
				for _, e := range v {
					walk(key, e, depth+1)
				}
			case map[string]any:
				for k, e := range v {
					walk(k, e, depth+1)
				}
			}
		}
		walk("", doc, 0)
	}
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		m := keyLine().FindStringSubmatch(line)
		if m == nil || strings.HasPrefix(m[2], "//") { // the colon of a URL's scheme
			continue
		}
		v := m[2]
		if q := v[0]; q == '"' || q == '\'' {
			if end := strings.IndexByte(v[1:], q); end >= 0 {
				v = v[1 : 1+end]
			}
		} else {
			v, _, _ = strings.Cut(v, " #")
		}
		add(m[1], strings.TrimSpace(v))
	}
	for _, re := range []*regexp.Regexp{urlUserinfo(), afterBearer(), queryKey(), tokenAsUser(), setting()} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			v := strings.Join(m[1:], "") // one group of each form matched
			add("", v)
			if p, err := url.PathUnescape(v); err == nil && p != v {
				add("", p)
			}
		}
	}
	return out
}

// encodings are v in base64 (both alphabets, at each of the three places it can start in a
// longer encoded text), percent-encoded and in hex.
func encodings(v string) []string {
	if !derivable(v) || len(v) > maxEncoded {
		return nil
	}
	b := []byte(v)
	out := []string{hex.EncodeToString(b), strings.ToUpper(hex.EncodeToString(b))}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		out = append(out, enc.EncodeToString(b), strings.TrimRight(enc.EncodeToString(b), "="))
		for before, skip := range []int{0, 2, 3} {
			// Only the characters that nothing before or after v changes.
			s := enc.EncodeToString(append(make([]byte, before), b...))
			out = append(out, s[skip:8*(before+len(b))/6])
		}
	}
	userinfo := strings.TrimPrefix(url.UserPassword("", v).String(), ":")
	for _, p := range []string{url.QueryEscape(v), url.PathEscape(v), userinfo} {
		if p != v {
			out = append(out, p, lowerEscapes(p))
		}
	}
	return out
}

// lowerEscapes writes the hex digits of %XX in lower case.
func lowerEscapes(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			copy(b[i+1:i+3], strings.ToLower(s[i+1:i+3]))
		}
	}
	return string(b)
}

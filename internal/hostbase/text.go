package hostbase

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

var urlPatterns = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`[A-Za-z0-9_-]{20,}`)
})

// IsBidiOrZeroWidth says r changes how the text around it is shown, or is not seen.
func IsBidiOrZeroWidth(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	switch r {
	case 0x200E, 0x200F, 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF:
		return true
	}
	return false
}

// CleanLine is one line of another program's text with
// nothing in it that a terminal or a page would act on, and no credential of a URL.
func CleanLine(line string) string {
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimRight(line, "\r")
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	line = stripControls(line)
	var b strings.Builder
	b.Grow(len(line))
	for _, r := range line {
		if !IsBidiOrZeroWidth(r) {
			b.WriteRune(r)
		}
	}
	out := redactURLs(b.String())
	return out
}

// stripControls removes escape sequences and control characters and repairs bad UTF-8.
func stripControls(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == utf8.RuneError && n <= 1:
			b.WriteRune(unicode.ReplacementChar)
		case r == '\t':
			b.WriteByte('\t')
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// skipEscape returns the index after the escape sequence that starts at s[i] (an ESC).
// CSI ends at a final byte 0x40 to 0x7e, OSC at BEL or ESC \. Any other ESC is dropped
// with the one byte that follows it.
func skipEscape(s string, i int) int {
	i++
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		i++
		for i < len(s) {
			c := s[i]
			i++
			if c >= 0x40 && c <= 0x7e {
				break
			}
		}
		return i
	case ']':
		i++
		for i < len(s) {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			i++
		}
		return i
	}
	return i + 1
}

// redactURLs redacts every scheme://... run (up to white space) on the line.
func redactURLs(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var out strings.Builder
	for len(s) > 0 {
		i := strings.Index(s, "://")
		if i < 0 {
			out.WriteString(s)
			break
		}
		start := i
		for start > 0 && isSchemeByte(s[start-1]) {
			start--
		}
		end := i + 3
		for end < len(s) {
			r, n := utf8.DecodeRuneInString(s[end:])
			if unicode.IsSpace(r) {
				break
			}
			end += n
		}
		out.WriteString(s[:start])
		out.WriteString(s[start : i+3])
		out.WriteString(redactURLRest(s[i+3 : end]))
		s = s[end:]
	}
	return out.String()
}

func isSchemeByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-'
}

// redactURLRest redacts what follows "scheme://": userinfo (everything up to the last "@"),
// query values and long tokens in the path.
func redactURLRest(rest string) string {
	// Userinfo first, up to the last "@" of the whole token: a "#" or "?" inside a password
	// ("https://user:p#ss@host/x") must not end the userinfo early and leave half of it visible.
	user := ""
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		user, rest = "***@", rest[i+1:]
	}
	frag := ""
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest, frag = rest[:i], "#***"
	}
	query := ""
	hasQuery := false
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		rest, query, hasQuery = rest[:i], rest[i+1:], true
	}
	// rest is host and path: the host never holds a token, but a path does.
	host, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	path = urlPatterns().ReplaceAllString(path, "***")
	res := user + host + path
	if hasQuery {
		parts := strings.Split(query, "&")
		for j, p := range parts {
			if k, _, ok := strings.Cut(p, "="); ok {
				parts[j] = k + "=***"
			} else if p != "" {
				parts[j] = "***"
			}
		}
		res += "?" + strings.Join(parts, "&")
	}
	return res + frag
}

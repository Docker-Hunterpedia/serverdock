package localops

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The filter of query texts (plan 0064, A4). A database's own record of queries keeps
// comments and some literals, among them the password of ALTER ROLE. Only statements that
// read or change rows are shown, without comments, with every string and number replaced
// (PostgreSQL stores some statements as they were sent, not with $1). Where the
// scanner is not certain how the database read a byte, there is no text at all.

var shownStatements = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "WITH"}

// wordByte is a byte of a name or keyword; every byte of a letter beyond ASCII is one.
func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

// numberEnd returns the index after the number that begins at i, in any of its spellings (4.5,
// .5, 1e-5, 0xff, 3_000). A name that begins with a digit goes with it.
func numberEnd(s string, i int) int {
	hex := strings.HasPrefix(s[i:], "0x") || strings.HasPrefix(s[i:], "0X")
	j := i + 1
	for ; j < len(s); j++ {
		// A sign has a digit after it; without one, -- begins a comment.
		sign := (s[j] == '+' || s[j] == '-') && !hex && (s[j-1] == 'e' || s[j-1] == 'E') && j+1 < len(s) && digit(s[j+1])
		if !wordByte(s[j]) && s[j] != '.' && !sign {
			break
		}
	}
	return j
}

// quoted returns the index after the closing quote of the literal or name that opens at i. A
// doubled quote is one of its characters. A backslash escapes the next byte if escapes, and
// otherwise, if strict, makes the end uncertain: it depends on a setting of the database.
func quoted(s string, i int, escapes, strict bool) (int, bool) {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if escapes {
				j++
			} else if strict {
				return 0, false
			}
		case q:
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1, true
		}
	}
	return 0, false
}

// dollarTag is the tag of a dollar-quoted string that opens at i ($$ or $name$).
func dollarTag(s string, i int) (string, bool) {
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '$':
			return s[i : j+1], true
		case !wordByte(s[j]) || j == i+1 && s[j] >= '0' && s[j] <= '9':
			return "", false
		}
	}
	return "", false
}

// comment returns the index after the comment that opens at i, or i when none does. PostgreSQL
// nests block comments; MySQL does not, knows # and needs a blank after --.
func comment(s string, i int, mysql bool) (int, bool) {
	rest := s[i:]
	line := mysql && rest[0] == '#'
	if strings.HasPrefix(rest, "--") {
		line = line || !mysql || len(rest) == 2 || rest[2] <= ' '
	}
	if line {
		// PostgreSQL ends it at a carriage return too, MySQL at a newline only.
		ends := "\r\n"
		if mysql {
			ends = "\n"
		}
		if n := strings.IndexAny(rest, ends); n >= 0 {
			return i + n + 1, true
		}
		return len(s), true
	}
	if !strings.HasPrefix(rest, "/*") {
		return i, true
	}
	// MySQL runs what is in /*! */.
	if mysql && strings.HasPrefix(rest, "/*!") {
		return 0, false
	}
	for j, depth := i+2, 1; j+1 < len(s); j++ {
		switch {
		case s[j] == '*' && s[j+1] == '/':
			j++
			if depth--; depth == 0 {
				return j + 1, true
			}
		case !mysql && s[j] == '/' && s[j+1] == '*':
			j++
			depth++
		}
	}
	return 0, false
}

// safeQueryText is the text of a statement as it may be shown; false: none.
func safeQueryText(s string, mysql bool) (string, bool) {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", false
	}
	out := make([]byte, 0, len(s))
	ended := false // after a ; only blanks and comments may follow
	for i := 0; i < len(s); {
		c := s[i]
		end, ok := comment(s, i, mysql)
		if !ok {
			return "", false
		}
		if end > i {
			out = append(out, ' ')
			i = end
			continue
		}
		if c <= ' ' {
			out = append(out, ' ')
			i++
			continue
		}
		if ended {
			return "", false
		}
		literal := c == '\'' || mysql && c == '"'
		switch {
		case literal:
			escapes := false
			// E'...', B'...', X'...', N'...': the letter goes with the string.
			if n := len(out); n > 0 && i > 0 && wordByte(s[i-1]) && (i < 2 || !wordByte(s[i-2]) && s[i-2] != '$') {
				escapes = !mysql && (s[i-1] == 'e' || s[i-1] == 'E')
				out = out[:n-1]
			}
			if end, ok = quoted(s, i, escapes, true); !ok {
				return "", false
			}
			out = append(out, '?')
		case c == '"' || mysql && c == '`':
			if end, ok = quoted(s, i, false, false); !ok {
				return "", false
			}
			out = append(out, s[i:end]...)
		case c == '$' && !mysql:
			if i+1 < len(s) && digit(s[i+1]) { // $1, a parameter's place
				for end = i + 1; end < len(s) && digit(s[end]); end++ {
				}
				// PostgreSQL 14 does not know 0x1F or 963_912: it reads a number and a name, and
				// writes $1 for the number. What follows directly is the rest of the value.
				if end < len(s) && wordByte(s[end]) {
					if end = numberEnd(s, i+1); end < len(s) && s[end] == '$' {
						return "", false
					}
					out = append(out, '?')
					break
				}
				out = append(out, s[i:end]...)
				break
			}
			tag, ok := dollarTag(s, i)
			if !ok {
				return "", false
			}
			n := strings.Index(s[i+len(tag):], tag)
			if n < 0 {
				return "", false
			}
			end = i + 2*len(tag) + n
			out = append(out, '?')
		case digit(c) || c == '.' && i+1 < len(s) && digit(s[i+1]) && (i == 0 || !wordByte(s[i-1])):
			// PostgreSQL 14 reads 1a$b$ as a number and a name; read otherwise, what
			// follows is out of step.
			if end = numberEnd(s, i); !mysql && end < len(s) && s[end] == '$' {
				return "", false
			}
			out = append(out, '?')
		case wordByte(c):
			for end = i + 1; end < len(s) && (wordByte(s[end]) || s[end] == '$'); end++ {
			}
			out = append(out, s[i:end]...)
		default:
			ended = c == ';'
			end = i + 1
			out = append(out, c)
		}
		i = end
	}
	text := strings.Join(strings.Fields(string(out)), " ")
	first, _, _ := strings.Cut(text, " ")
	if !slices.Contains(shownStatements, strings.ToUpper(first)) {
		return "", false
	}
	return agent.CleanText(text, agentops.HealthTextMax), true
}

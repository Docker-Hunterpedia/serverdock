package compose

import (
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

var (
	errShell = errors.New("this needs a shell: write the command as a list")
	errQuote = errors.New("a quote or a backslash is left open: write the command as a list")
)

// splitWords splits a command written as one string as Docker Compose does (POSIX words, "\n"
// and "\t" outside single quotes), with no shell. Where Compose would silently cut the string
// (; & | < > #) or a shell would be expected (backquotes, parentheses other than $(NAME)), it
// is refused.
func splitWords(s string) ([]string, error) {
	var out []string
	var word strings.Builder
	inWord := false
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && quote != '\'':
			if i++; i == len(s) {
				return nil, errQuote
			}
			switch s[i] {
			case 'n':
				word.WriteByte('\n')
			case 't':
				word.WriteByte('\t')
			default:
				word.WriteByte(s[i])
			}
			inWord = true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote, inWord = c, true
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			if inWord {
				out, inWord = append(out, word.String()), false
				word.Reset()
			}
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			// $(NAME) is ServerDock's own reference to a variable: it stays as written.
			end := strings.IndexByte(s[i+2:], ')')
			if end < 0 || policy.ValidateEnvName(s[i+2:i+2+end]) != nil {
				return nil, errShell
			}
			word.WriteString(s[i : i+3+end])
			i, inWord = i+2+end, true
		case strings.IndexByte(";&|<>`()", c) >= 0 || c == '#' && word.Len() == 0:
			return nil, errShell
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errQuote
	}
	if inWord {
		out = append(out, word.String())
	}
	return out, nil
}

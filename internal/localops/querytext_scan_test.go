package localops

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

// PostgreSQL's own reading of a statement, after its scan.l, as far as it says what is a
// comment, a string or a number. old: PostgreSQL 14, which takes a name right after a number.
var (
	scanNum14 = regexp.MustCompile(`^(([0-9]+|[0-9]*\.[0-9]+|[0-9]+\.[0-9]*)[eE][-+]?[0-9]+|[0-9]*\.[0-9]+|[0-9]+\.[0-9]*|[0-9]+)`)
	scanNum18 = regexp.MustCompile(`^(0[xX](_?[0-9a-fA-F])+|0[oO](_?[0-7])+|0[bB](_?[01])+|(([0-9](_?[0-9])*)?\.[0-9](_?[0-9])*|[0-9](_?[0-9])*\.?)([eE][-+]?[0-9](_?[0-9])*)?)`)
	scanName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*`)
	scanTag   = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)
	scanParam = regexp.MustCompile(`^\$[0-9]+`)
	scanMore  = regexp.MustCompile(`^([ \t\n\r\f]|--[^\n\r]*)*`)
)

// hiddenSpans are the parts of s that must not be shown; false: PostgreSQL refuses s.
func hiddenSpans(s string, old bool) (h [][2]int, ok bool) {
	str := func(r string, open int, esc bool) int {
		for j := open + 1; j < len(r); {
			switch {
			case esc && r[j] == '\\':
				j += 2
			case r[j] != '\'':
				j++
			case j+1 < len(r) && r[j+1] == '\'':
				j += 2
			default:
				// A string goes on after a newline and another quote.
				more := scanMore.FindString(r[j+1:])
				k := j + 1 + len(more)
				if !strings.ContainsAny(more, "\n\r") || k >= len(r) || r[k] != '\'' {
					return j + 1
				}
				j = k + 1
			}
		}
		return -1
	}
	hide := func(from, to int) { h = append(h, [2]int{from, to}) }
	for i := 0; i < len(s); {
		r := s[i:]
		n := 1
		switch {
		case strings.HasPrefix(r, "--"):
			if n = strings.IndexAny(r, "\r\n"); n < 0 {
				n = len(r)
			}
			hide(i, i+n)
		case strings.HasPrefix(r, "/*"):
			depth, j := 1, 2
			for depth > 0 {
				switch {
				case j+1 >= len(r):
					return nil, false
				case r[j] == '*' && r[j+1] == '/':
					depth, j = depth-1, j+2
				case r[j] == '/' && r[j+1] == '*':
					depth, j = depth+1, j+2
				default:
					j++
				}
			}
			n = j
			hide(i, i+n)
		case r[0] == '\'':
			if n = str(r, 0, false); n < 0 {
				return nil, false
			}
			hide(i, i+n)
		case len(r) > 1 && strings.IndexByte("eExXbBnN", r[0]) >= 0 && r[1] == '\'':
			if n = str(r, 1, r[0]|32 == 'e'); n < 0 {
				return nil, false
			}
			hide(i, i+n)
		case len(r) > 2 && r[0]|32 == 'u' && r[1] == '&' && r[2] == '\'':
			if n = str(r, 2, false); n < 0 {
				return nil, false
			}
			hide(i, i+n)
		case r[0] == '"':
			j := 1
			for ; ; j++ {
				if j >= len(r) {
					return nil, false
				}
				if r[j] == '"' {
					if j+1 >= len(r) || r[j+1] != '"' {
						break
					}
					j++
				}
			}
			n = j + 1
		case r[0] == '$':
			if p := scanParam.FindString(r); p != "" {
				n = len(p)
				if !old && n < len(r) && scanName.MatchString(r[n:]) {
					return nil, false
				}
				break
			}
			tag := scanTag.FindString(r)
			if tag == "" {
				return nil, false
			}
			end := strings.Index(r[len(tag):], tag)
			if end < 0 {
				return nil, false
			}
			n = 2*len(tag) + end
			hide(i, i+n)
		case scanName.MatchString(r):
			n = len(scanName.FindString(r))
		case digit(r[0]) || r[0] == '.' && len(r) > 1 && digit(r[1]):
			re := scanNum18
			if old {
				re = scanNum14
			}
			n = len(re.FindString(r))
			hide(i, i+n)
			if !old && n < len(r) && scanName.MatchString(r[n:]) {
				return nil, false
			}
		}
		i += n
	}
	return h, true
}

// No word that PostgreSQL reads as part of a comment or a value is shown, whatever stands
// around it: random statements, judged by the scanner above.
func TestSafeQueryTextAgainstPostgresRules(t *testing.T) {
	parts := []string{"'", "'", "'", "''", "\"", "$", "$", "$b$", "$$", "b", "a", "e", "E", "x", "U&", "1", "0", "963", ".", "_", "-", "--", "/*", "*/", "*", "/", "\\", "\r", "\n", " ", " ", ",", "(", "\f", "\t", "$1", "1e", "0x", "+", "&", "@"}
	for _, old := range []bool{true, false} {
		rnd := rand.New(rand.NewSource(7)) //nolint:gosec // the same statements every run
		shown := 0
		for range 300_000 {
			var b strings.Builder
			b.WriteString("SELECT ")
			type word struct {
				at   int
				text string
			}
			var words []word
			for k := 3 + rnd.Intn(16); k > 0; k-- {
				if rnd.Intn(4) != 0 {
					b.WriteString(parts[rnd.Intn(len(parts))])
					continue
				}
				w := " q" + string(rune('f'+len(words))) + "q "
				words = append(words, word{b.Len() + 1, w[1:4]})
				b.WriteString(w)
			}
			s := b.String()
			hidden, ok := hiddenSpans(s, old)
			if !ok {
				continue
			}
			got, ok := safeQueryText(s, false)
			if !ok {
				continue
			}
			shown++
			for _, w := range words {
				for _, span := range hidden {
					if w.at >= span[0] && w.at+3 <= span[1] && strings.Contains(got, w.text) {
						t.Fatalf("PostgreSQL 14 rules %v: %q is shown as %q, with %q of a comment or value", old, s, got, w.text)
					}
				}
			}
		}
		if shown < 10_000 {
			t.Errorf("only %d statements gave a text: this proves little", shown)
		}
	}
}

package compose

import (
	"errors"
	"fmt"
	"strings"
)

// Var is one variable a stack's file may interpolate. Secret variables make every
// environment entry that uses them a secret variable of the service.
type Var struct {
	Name   string
	Value  string
	Secret bool
}

// interpolator expands $VAR, ${VAR}, ${VAR:-default}, ${VAR-default},
// ${VAR:?message}, ${VAR?message} and $$ from the variables of the request only.
// It never reads the process environment (plan 0002: interpolation reads only the
// service's own variables). It records whether a secret variable was used.
type interpolator struct {
	vars  map[string]Var
	spent int // bytes read and written by every expansion, against maxText
	depth int // ${ within ${, against maxNesting
	// missing are the names used with no value and no default, once per use.
	missing []string
	// lenient: a variable without a value or default stands as "1", so that the file can still
	// be read, and a required one is only missing (loadStack's review). What it went into is
	// known from missing and is never compared or shown.
	lenient bool
}

// lacking is what a variable without a value stands as.
func (ip *interpolator) lacking() string {
	if ip.lenient {
		return "1"
	}
	return ""
}

func newInterpolator(vars []Var) *interpolator {
	m := make(map[string]Var, len(vars))
	for _, v := range vars {
		m[v.Name] = v
	}
	return &interpolator{vars: m}
}

// maxExpanded bounds one expanded value, so a default that repeats a long variable
// cannot blow up the model.
const maxExpanded = 64 << 10

// expand returns s with every reference replaced, and whether a secret variable was
// used. An error never contains a variable's value.
func (ip *interpolator) expand(s string) (string, bool, error) {
	if !strings.Contains(s, "$") {
		return s, false, nil
	}
	if ip.depth >= maxNesting {
		return "", false, fmt.Errorf("${} references are nested more than %d deep", maxNesting)
	}
	if ip.spent += len(s); ip.spent > maxText {
		return "", false, errTooMuch
	}
	var b strings.Builder
	secret := false
	for i := 0; i < len(s); {
		c := s[i]
		if c != '$' {
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(s) {
			b.WriteByte('$')
			i++
			continue
		}
		switch n := s[i+1]; {
		case n == '$':
			b.WriteByte('$')
			i += 2
		case n == '{':
			if strings.HasPrefix(s[i:], "${{project.") || strings.HasPrefix(s[i:], "${{environment.") {
				return "", false, errors.New("in a Compose file a reference to a shared variable is written $${{project.NAME}} or $${{environment.NAME}}")
			}
			end := matchBrace(s, i+2)
			if end < 0 {
				return "", false, errors.New("a ${ reference is not closed")
			}
			ip.depth++
			val, sec, err := ip.braced(s[i+2 : end])
			ip.depth--
			if err != nil {
				return "", false, err
			}
			secret = secret || sec
			b.WriteString(val)
			i = end + 1
		case isNameStart(n):
			j := i + 1
			for j < len(s) && isNameChar(s[j]) {
				j++
			}
			v, ok := ip.vars[s[i+1:j]]
			if ok {
				b.WriteString(v.Value)
				secret = secret || v.Secret
			} else {
				ip.missing = append(ip.missing, s[i+1:j])
				b.WriteString(ip.lacking())
			}
			i = j
		default:
			// A lone "$" followed by something else is kept, as Compose does.
			b.WriteByte('$')
			i++
		}
		if b.Len() > maxExpanded {
			return "", false, errors.New("a value is too long after interpolation")
		}
	}
	if ip.spent += b.Len(); ip.spent > maxText {
		return "", false, errTooMuch
	}
	return b.String(), secret, nil
}

var errTooMuch = errors.New("interpolated, the file holds too much text")

// matchBrace finds the "}" that closes a ${ opened before start, allowing nested ${}
// in a default.
func matchBrace(s string, start int) int {
	depth := 1
	for i := start; i < len(s); i++ {
		switch {
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '{':
			depth++
			i++
		case s[i] == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func (ip *interpolator) braced(expr string) (string, bool, error) {
	name := expr
	op, rest := "", ""
	for k := 0; k < len(expr); k++ {
		if !isNameChar(expr[k]) {
			name = expr[:k]
			switch {
			case strings.HasPrefix(expr[k:], ":-"), strings.HasPrefix(expr[k:], ":?"), strings.HasPrefix(expr[k:], ":+"):
				op, rest = expr[k:k+2], expr[k+2:]
			case expr[k] == '-' || expr[k] == '?' || expr[k] == '+':
				op, rest = expr[k:k+1], expr[k+1:]
			default:
				return "", false, fmt.Errorf("${%s} is not a reference Compose understands", clip(expr, 40))
			}
			break
		}
	}
	if name == "" || !isNameStart(name[0]) {
		return "", false, errors.New("a ${} reference has no variable name")
	}
	v, set := ip.vars[name]
	empty := !set || v.Value == ""
	switch op {
	case "":
		if !set {
			ip.missing = append(ip.missing, name)
			return ip.lacking(), false, nil
		}
		return v.Value, v.Secret, nil
	case ":-", "-":
		if (op == ":-" && empty) || (op == "-" && !set) {
			if ip.lenient && !set { // what stands there depends on a variable that is not there
				ip.missing = append(ip.missing, name)
			}
			return ip.expand(rest)
		}
		return v.Value, v.Secret, nil
	case ":+", "+":
		if (op == ":+" && !empty) || (op == "+" && set) {
			return ip.expand(rest)
		}
		if ip.lenient && !set {
			ip.missing = append(ip.missing, name)
		}
		return "", false, nil
	default: // ":?", "?"
		if (op == ":?" && empty) || (op == "?" && !set) {
			if ip.lenient {
				ip.missing = append(ip.missing, name)
				return ip.lacking(), false, nil
			}
			msg, sec, _ := ip.expand(rest)
			if msg == "" || sec { // a message built from a secret is never shown
				msg = "it is required"
			}
			return "", false, fmt.Errorf("the variable %s is missing: %s", name, clip(msg, 120))
		}
		return v.Value, v.Secret, nil
	}
}

func isNameStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isNameChar(c byte) bool  { return isNameStart(c) || c >= '0' && c <= '9' }

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

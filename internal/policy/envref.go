package policy

import "strings"

// A reference to a shared variable (plan 0051 D6) is exactly ${{project.NAME}} or
// ${{environment.NAME}}. Any other "${{" is literal text; "$${{project.NAME}}" gives the
// reference's own text.

// The two scopes of a shared variable.
const (
	ScopeProject     = "project"
	ScopeEnvironment = "environment"
)

// EnvPart is one piece of a value: literal Text, or a reference to Name in Scope.
type EnvPart struct {
	Text  string
	Scope string
	Name  string
}

// refAt reads a reference at the start of s and returns its length, 0 when there is none.
func refAt(s string) (scope, name string, n int) {
	rest, ok := strings.CutPrefix(s, "${{")
	if !ok {
		return "", "", 0
	}
	end := strings.Index(rest, "}}")
	if end < 0 {
		return "", "", 0
	}
	scope, name, ok = strings.Cut(rest[:end], ".")
	if !ok || (scope != ScopeProject && scope != ScopeEnvironment) || validEnvNameShape(name) != nil {
		return "", "", 0
	}
	return scope, name, len("${{") + end + len("}}")
}

// ParseEnvRefs cuts a value into its parts, in one pass. An escape becomes literal text.
func ParseEnvRefs(value string) []EnvPart {
	var out []EnvPart
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, EnvPart{Text: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(value); {
		if value[i] == '$' && strings.HasPrefix(value[i:], "$$") {
			if _, _, n := refAt(value[i+1:]); n > 0 {
				lit.WriteString(value[i+1 : i+1+n])
				i += 1 + n
				continue
			}
		}
		if scope, name, n := refAt(value[i:]); n > 0 {
			flush()
			out = append(out, EnvPart{Scope: scope, Name: name})
			i += n
			continue
		}
		lit.WriteByte(value[i])
		i++
	}
	flush()
	return out
}

// HasEnvRefSyntax says the value holds a reference or an escaped one: what makes a new or
// changed value a marked one.
func HasEnvRefSyntax(value string) bool {
	if !strings.Contains(value, "${{") {
		return false
	}
	parts := ParseEnvRefs(value)
	return len(parts) != 1 || parts[0].Name != "" || parts[0].Text != value
}

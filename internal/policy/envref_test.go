package policy

import (
	"slices"
	"testing"
)

func TestParseEnvRefs(t *testing.T) {
	lit := func(s string) EnvPart { return EnvPart{Text: s} }
	p := func(n string) EnvPart { return EnvPart{Scope: "project", Name: n} }
	e := func(n string) EnvPart { return EnvPart{Scope: "environment", Name: n} }
	for _, c := range []struct {
		value string
		want  []EnvPart
		marks bool
	}{
		{"", nil, false},
		{"plain $X $(Y) ${Z}", []EnvPart{lit("plain $X $(Y) ${Z}")}, false},
		{"${{project.A}}", []EnvPart{p("A")}, true},
		{"${{environment.a_1}}", []EnvPart{e("a_1")}, true},
		{"u:${{project.PW}}@${{environment.HOST}}/db", []EnvPart{lit("u:"), p("PW"), lit("@"), e("HOST"), lit("/db")}, true},
		{"$${{project.A}}", []EnvPart{lit("${{project.A}}")}, true},
		{"$$${{project.A}}", []EnvPart{lit("$${{project.A}}")}, true},
		{"${{ project.A }}", []EnvPart{lit("${{ project.A }}")}, false},
		{"${{service.A}}", []EnvPart{lit("${{service.A}}")}, false},
		{"${{project.1A}} ${{project.}} ${{project.A", []EnvPart{lit("${{project.1A}} ${{project.}} ${{project.A")}, false},
		{"${{ secrets.X }} ${{project.A}}", []EnvPart{lit("${{ secrets.X }} "), p("A")}, true},
		{"${{x ${{project.A}}", []EnvPart{lit("${{x "), p("A")}, true},
	} {
		if got := ParseEnvRefs(c.value); !slices.Equal(got, c.want) {
			t.Errorf("%q: %+v, want %+v", c.value, got, c.want)
		}
		if HasEnvRefSyntax(c.value) != c.marks {
			t.Errorf("%q: marks %v", c.value, !c.marks)
		}
	}
}

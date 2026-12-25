package adopt

import (
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// applyOne answers one container that has the variables env and the given command or health
// line, and returns what would be stored.
func applyOne(t *testing.T, env [][2]string, command, health []string, in StartIn) (compose.Service, error) {
	t.Helper()
	c := agentops.AdoptContainer{ID: id("a"), Raw: &agentops.AdoptRaw{Command: command, Health: health}}
	for _, kv := range env {
		c.Env = append(c.Env, agentops.AdoptEnv{Name: kv[0], Short: len(kv[1]) < policy.MinSecretLen})
		c.Raw.Env = append(c.Raw.Env, agentops.AdoptValue{Name: kv[0], Value: kv[1]})
	}
	c.Command = command // masked in life; only its presence is looked at
	svc := compose.Service{Name: "web"}
	if health != nil {
		c.Health = &agentops.AdoptHealth{}
		svc.Healthcheck = &policy.HealthCheck{Shell: "masked"}
	}
	if len(in.Move) > 0 && in.NoSecret == nil && command != nil {
		in.NoSecret = said("command") // the rest of the command is asked about too
	}
	a, err := newAnswers(in)
	if err != nil {
		return svc, err
	}
	if err := a.apply(PlanService{Name: "web"}, c, &svc); err != nil {
		return svc, err
	}
	return svc, a.unused()
}

func moveOf(field string, arg, part int, variable string) Move {
	m := Move{Container: id("a"), Field: field, Arg: arg, Variable: variable}
	if part >= 0 {
		m.Part = &part
	}
	return m
}

func said(field string) []NoSecret { return []NoSecret{{id("a"), field}} }

// D3-8: only a variable's whole, exact value becomes $(NAME). Every other form is a part of
// its own, what is stored expands to the container's argument again, and a value that a
// command uses cannot be left out.
func TestAdoptStoresOnlyWholeValuesAsReferences(t *testing.T) {
	const url = "postgres://app:s3cretpassw@db/x"
	vars := [][2]string{{"DATABASE_URL", url}, {"KEY", "a b+c/d=e"}, {"LONG", "abcdefgh12"}, {"TAIL", "gh12ijkl34"}, {"PAD", "  padded-value  "}}
	for name, c := range map[string]struct {
		argv   []string
		in     StartIn
		want   []string
		refuse string
	}{
		"a whole value":         {argv: []string{"--url", url}, in: StartIn{NoSecret: said("command")}, want: []string{"--url", "$(DATABASE_URL)"}},
		"inside an argument":    {argv: []string{"x=abcdefgh12;y"}, in: StartIn{NoSecret: said("command")}, want: []string{"x=$(LONG);y"}},
		"an original reference": {argv: []string{"$(HOME) abcdefgh12"}, in: StartIn{NoSecret: said("command")}, want: []string{"$$(HOME) $(LONG)"}},
		"a URL's password":      {argv: []string{"--password=s3cretpassw"}, in: StartIn{Move: []Move{moveOf("command", 0, 0, "PW")}}, want: []string{"--password=$(PW)"}},
		"a percent-encoded value": {argv: []string{"k=a+b%2Bc%2Fd%3De"}, in: StartIn{Move: []Move{moveOf("command", 0, 0, "ENC")}},
			want: []string{"k=$(ENC)"}},
		"a trimmed value":     {argv: []string{"p=padded-value"}, in: StartIn{Move: []Move{moveOf("command", 0, 0, "TRIM")}}, want: []string{"p=$(TRIM)"}},
		"two that overlap":    {argv: []string{"abcdefgh12ijkl34"}, in: StartIn{Move: []Move{moveOf("command", 0, 0, "BOTH")}}, want: []string{"$(BOTH)"}},
		"a part not answered": {argv: []string{"--password=s3cretpassw"}, in: StartIn{NoSecret: said("command")}, refuse: "is hidden"},
		"a $ before a value":  {argv: []string{"x$abcdefgh12"}, in: StartIn{NoSecret: said("command")}, refuse: "stays the same"},
	} {
		svc, err := applyOne(t, vars, c.argv, nil, c.in)
		if c.refuse != "" {
			if err == nil || !strings.Contains(err.Error(), c.refuse) {
				t.Errorf("%s: err = %v", name, err)
			}
			continue
		}
		if err != nil || !slices.Equal(svc.Command, c.want) {
			t.Errorf("%s: %q %v, want %q", name, svc.Command, err, c.want)
			continue
		}
		var all []policy.EnvVar
		for _, e := range svc.Env {
			all = append(all, policy.EnvVar{Name: e.Name, Value: e.Value})
		}
		if back, err := policy.ExpandCommand(svc.Command, all); err != nil || !slices.Equal(back, c.argv) {
			t.Errorf("%s: expands to %q, %v", name, back, err)
		}
	}
	_, err := applyOne(t, [][2]string{{"PIN", "p1n99"}}, []string{"--x", "p1n99"}, nil,
		StartIn{NoSecret: said("command"), Variables: []VarChoice{{id("a"), "PIN", choiceLeave}}})
	if err == nil || !strings.Contains(err.Error(), "cannot be left out") {
		t.Errorf("left out: %v", err)
	}
}

// Each thing the new container will not have is ticked by itself.
func TestAdoptEveryDropIsTicked(t *testing.T) {
	c := agentops.AdoptContainer{ID: id("a"), Raw: &agentops.AdoptRaw{}}
	s := PlanService{Name: "web", Confirm: []PlanDrop{{Key: "labels"}, {Key: "read_by", Target: "/srv"}}}
	for n, ticks := range [][]Tick{nil, {{id("a"), "labels", ""}}, {{id("a"), "labels", ""}, {id("a"), "read_by", "/srv"}}} {
		a, err := newAnswers(StartIn{Confirm: ticks})
		if err != nil {
			t.Fatal(err)
		}
		err = a.apply(s, c, &compose.Service{})
		if (err == nil) != (n == 2) {
			t.Errorf("%d ticks: %v", n, err)
		}
	}
}

func TestAdoptShellHealthLine(t *testing.T) {
	vars := [][2]string{{"PW", "abcdefgh12"}, {"SPACED", "abc def ghi"}}
	svc, err := applyOne(t, vars, nil, []string{"CMD-SHELL", "ping -a abcdefgh12 $(date)"}, StartIn{NoSecret: said("healthcheck")})
	if err != nil || svc.Healthcheck.Shell != `ping -a "$PW" $(date)` || svc.Healthcheck.Command != nil {
		t.Fatalf("%q %v", svc.Healthcheck.Shell, err)
	}
	for name, line := range map[string]string{
		"single quotes": "ping -a 'abcdefgh12'", "double quotes": `echo "x" abcdefgh12`, "a backslash": `echo \; abcdefgh12`,
		"arithmetic": "echo $((1)) abcdefgh12", "a $ before": "echo $abcdefgh12", "a value with spaces": "ping abc def ghi",
	} {
		if svc, err := applyOne(t, vars, nil, []string{"CMD-SHELL", line}, StartIn{NoSecret: said("healthcheck")}); err == nil {
			t.Errorf("%s: stored %q", name, svc.Healthcheck.Shell)
		} else if strings.Contains(err.Error(), "abcdefgh12") || strings.Contains(err.Error(), "abc def") {
			t.Errorf("%s: the error holds the value: %v", name, err)
		}
	}
	svc, err = applyOne(t, vars, nil, []string{"CMD", "ping", "abcdefgh12"}, StartIn{NoSecret: said("healthcheck")})
	if err != nil || !slices.Equal(svc.Healthcheck.Command, []string{"ping", "$(PW)"}) || svc.Healthcheck.Shell != "" {
		t.Fatalf("%q %v", svc.Healthcheck.Command, err)
	}
}

// D3-9: an answer names a place; each hidden part is answered by itself, and unknown, out of
// range and missing answers are refused.
func TestAdoptChoices(t *testing.T) {
	argv := []string{"run", "A_TOKEN=aaaaaaaa1 B_SECRET=bbbbbbbb2", "plainword99"}
	ok := []Move{moveOf("command", 1, 0, "A"), moveOf("command", 1, 1, "B")}
	svc, err := applyOne(t, nil, argv, nil, StartIn{Move: ok})
	if err != nil || !slices.Equal(svc.Command, []string{"run", "A_TOKEN=$(A) B_SECRET=$(B)", "plainword99"}) {
		t.Fatalf("%q %v", svc.Command, err)
	}
	if len(svc.Env) != 2 || svc.Env[0] != (compose.EnvVar{Name: "A", Value: "aaaaaaaa1", Secret: true}) {
		t.Fatalf("env %+v", svc.Env)
	}
	svc, err = applyOne(t, nil, argv, nil, StartIn{Move: append(slices.Clone(ok), moveOf("command", 2, -1, "W"))})
	if err != nil || svc.Command[2] != "$(W)" {
		t.Fatalf("a whole argument moved: %q %v", svc.Command, err)
	}
	other := func(m Move) []Move { return append(slices.Clone(ok), m) }
	for name, in := range map[string]StartIn{
		"nothing answered":          {},
		"one part of two":           {Move: ok[:1]},
		"a part cannot stay":        {Move: []Move{moveOf("command", 1, 0, ""), moveOf("command", 1, 1, "")}},
		"a plain secret":            {Move: []Move{{Container: id("a"), Field: "command", Arg: 2, Variable: "P", Plain: true}, ok[0], ok[1]}},
		"a part out of range":       {Move: other(moveOf("command", 1, 2, "C"))},
		"an argument out of range":  {Move: other(moveOf("command", 9, -1, "C"))},
		"another field":             {Move: other(moveOf("entrypoint", 0, -1, "C"))},
		"another container":         {Move: other(Move{Container: id("b"), Field: "command", Arg: 2, Variable: "C"})},
		"a whole argument of parts": {Move: []Move{moveOf("command", 1, -1, "C")}},
		"two texts for one name":    {Move: []Move{moveOf("command", 1, 0, "A"), moveOf("command", 1, 1, "A")}},
		"a bad name":                {Move: []Move{moveOf("command", 1, 0, "A B"), ok[1]}},
		"a tick nobody asked for":   {Move: ok, Confirm: []Tick{{id("a"), "labels", ""}}},
		"a port nobody offered":     {Move: ok, Web: []WebPort{{id("a"), 80}}},
		"the same answer twice":     {Move: other(ok[0])},
	} {
		if _, err := applyOne(t, nil, argv, nil, in); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if _, err := applyOne(t, [][2]string{{"A", "something-else"}}, argv, nil, StartIn{Move: ok}); err == nil {
		t.Error("the name of a variable the container has was taken")
	}
	if _, err := applyOne(t, nil, []string{"tiny"}, nil, StartIn{Move: []Move{moveOf("command", 0, -1, "T")}}); err == nil {
		t.Error("a text too short to be a secret was moved")
	}
	// A short text moves too, as a plain variable: nothing hidden has to stay in the command.
	short := moveOf("command", 0, -1, "T")
	short.Plain = true
	svc, err = applyOne(t, nil, []string{"tiny"}, nil, StartIn{Move: []Move{short}})
	if err != nil || svc.Command[0] != "$(T)" || svc.Env[0] != (compose.EnvVar{Name: "T", Value: "tiny"}) {
		t.Errorf("a short text: %q %+v %v", svc.Command, svc.Env, err)
	}
}

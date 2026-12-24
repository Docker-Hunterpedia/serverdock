package compose

import (
	"context"
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func TestApplyNeedsAKnownOrigin(t *testing.T) {
	for name, from := range map[string]Origin{
		"none":                       {},
		"an unknown one":             {Source: "upload"},
		"a template with no name":    {Source: SourceTemplate, Version: "1"},
		"a template with no version": {Source: SourceTemplate, Template: "a"},
		"a file of a template":       {Source: SourceFile, Template: "a", Version: "1"},
	} {
		if _, err := Apply(context.Background(), Deps{}, actions.Call{}, StackIn{}, from); !errors.Is(err, actions.ErrInvalidInput) {
			t.Error(name, err)
		}
	}
}

// Templates and adoption apply a file without the action compose.deploy: the project is
// judged by the registry's guard all the same, before anything is read or saved.
func TestApplyAsksTheGuardForTheProject(t *testing.T) {
	g := newRig(t)
	var asked string
	no := errors.New("held")
	g.reg.SetGuard(func(_ context.Context, name string, in any) error {
		if s, ok := in.(StackIn); ok && name == "compose.deploy" {
			asked = s.Project
			return no
		}
		return nil
	})
	_, err := Apply(context.Background(), g.deps, actions.Call{Actor: admin()}, StackIn{Project: "shop", File: stackFile, Variables: []VarIn{{Name: "PW", Value: "sentinel-pw-0123456789", Secret: true}}}, Origin{Source: SourceFile})
	if !errors.Is(err, no) || asked != "shop" {
		t.Fatal(asked, err)
	}
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM projects`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

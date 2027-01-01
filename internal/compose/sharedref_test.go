package compose

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A reference is written with two dollars; with one the refusal says so (plan 0051 D6).
func TestSharedReferenceInFile(t *testing.T) {
	ip := newInterpolator(nil)
	got, _, err := ip.expand("db://$${{project.PW}}@h")
	if err != nil || got != "db://${{project.PW}}@h" {
		t.Fatalf("%q %v", got, err)
	}
	if _, _, err := ip.expand("${{environment.PW}}"); err == nil || !strings.Contains(err.Error(), "$${{environment.NAME}}") {
		t.Fatalf("%v", err)
	}
}

// A new app cannot refer to a shared variable yet, and a token adds no reference to one that
// exists (plan 0051 D6).
func TestSharedReferenceThroughAnApply(t *testing.T) {
	g := newRig(t)
	ref := strings.Replace(twoServices, "MODE: a", `MODE: "$${{project.PW}}"`, 1)
	out := g.must("compose.check", stack(ref)).(CheckOut)
	if out.OK || !strings.Contains(fmt.Sprint(out.Problems), "a new app cannot refer to a shared variable yet") {
		t.Fatalf("a new app: %+v", out.Problems)
	}
	g.must("compose.deploy", stack(twoServices))
	in := stack(ref)
	chk := g.must("compose.check", in).(CheckOut)
	in["digest"] = chk.Digest
	token := actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin)
	if _, err := g.call(token, "compose.deploy", in); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("a token added a reference: %v", err)
	}
	if got := g.env("shop/api", "MODE"); got != "a" {
		t.Fatalf("changed to %q", got)
	}
}

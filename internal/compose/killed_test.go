package compose

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// killAt ends an apply as a process that dies does: at the first run of action for which
// hit is true, the call stack is left and nothing more is saved.
func (g *rig) killAt(action string, hit func(in any) bool, in map[string]any) {
	g.t.Helper()
	chk := g.check(in)
	in = map[string]any{"project": in["project"], "file": in["file"], "variables": in["variables"], "digest": chk.Digest}
	armed := true // SetGuard adds a guard, so this one is switched off afterwards
	defer func() { armed = false }()
	g.reg.SetGuard(func(_ context.Context, name string, v any) error {
		if armed && name == action && hit(v) {
			// The registry recovers a panic; this leaves the whole stack, and nothing after
			// the call runs, as in a process that was killed.
			runtime.Goexit()
		}
		return nil
	})
	returned := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.call(admin(), "compose.deploy", in)
		returned = true
	}()
	<-done
	if returned {
		g.t.Fatal("the apply was not cut off")
	}
}

const killFile = "services:\n  a:\n    image: nginx:1.27\n  b:\n    image: redis:7\n    command: [redis-server]\n"

func creates(name string) func(any) bool {
	return func(v any) bool { in, ok := v.(deploy.ServiceCreateIn); return ok && in.Name == name }
}

func TestKilledBetweenTwoServicesTheSecondApplyFinishes(t *testing.T) {
	g := newRig(t)
	g.killAt("services.create", creates("b"), stack(killFile))
	chk := g.check(stack(killFile))
	equal(t, changes(chk))
	if !chk.Services[0].Exists || chk.Services[1].Exists {
		t.Fatalf("%+v", chk.Services)
	}
	// Without a check the second apply is refused, as for any stack that exists.
	if _, err := Apply(context.Background(), g.deps, actions.Call{Actor: admin()}, StackIn{Project: "shop", File: killFile}, Origin{Source: SourceFile}); !errors.Is(err, actions.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := g.apply(stack(killFile), "no conflict is expected"); err != nil {
		t.Fatal(err)
	}
	if got := g.get("shop/b").Command; len(got) != 1 {
		t.Fatal(got)
	}
	equal(t, changes(g.check(stack(killFile))))
}

// Cut off inside a service, after it was created: nothing says what the file said, so what
// is missing is asked about once.
func TestKilledInsideAServiceTheRestIsAskedOnce(t *testing.T) {
	g := newRig(t)
	g.killAt("services.set_command", func(any) bool { return true }, stack(killFile))
	equal(t, changes(g.check(stack(killFile))), "b command conflict")
	if _, err := g.apply(stack(killFile), UseFile); err != nil {
		t.Fatal(err)
	}
	if got := g.get("shop/b").Command; len(got) != 1 {
		t.Fatal(got)
	}
	equal(t, changes(g.check(stack(killFile))))
}

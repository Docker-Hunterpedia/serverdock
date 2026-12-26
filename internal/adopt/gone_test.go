package adopt

import (
	"context"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// D6: "the old app is not fully back" ends when a person closes the case. The record stays
// returned, so its new services stay held.
func TestAdoptGoneCaseIsClosedByAPerson(t *testing.T) {
	g, j := returned(t)
	var resolved []string
	g.d.Resolve = func(key string) { resolved = append(resolved, key) }
	g.register()
	g.w.on = func(_ context.Context, call string) error {
		if call == "read" {
			g.w.edit("a", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Fatalf("%v, state %s", err, g.state())
	}
	key := jobs.AdoptionGoneKey(1)
	if slices.Contains(resolved, key) {
		t.Fatal("resolved although not everything is back")
	}
	listed := func() []string {
		out, err := list(context.Background(), g.d, ListIn{})
		if err != nil || len(out.Adoptions) != 1 {
			t.Fatal(err, out)
		}
		return out.Adoptions[0].Actions
	}
	if got := listed(); !slices.Equal(got, []string{"close"}) {
		t.Fatalf("actions %q", got)
	}
	if _, err := g.invoke1(fresh(), "adopt.close", `{"project":"shop","state":"returned"}`, "shop"); err != nil {
		t.Fatal(err)
	}
	if g.count("alerts WHERE resolved_at IS NULL") != 0 || !slices.Contains(resolved, key) || g.state() != jobs.AdoptionReturned {
		t.Errorf("not closed: %q, state %s", resolved, g.state())
	}
	if got := listed(); len(got) != 0 {
		t.Errorf("actions afterwards %q", got)
	}
	if _, err := g.invoke1(fresh(), "adopt.close", `{"project":"shop","state":"returned"}`, "shop"); err == nil {
		t.Error("closed twice")
	}
}

// D6: it also ends by itself when a later adoption of the same app is adopted, or goes back
// with everything; another app's case stays.
func TestAdoptGoneCaseEndsWithTheApp(t *testing.T) {
	for name, finish := range map[string]func(*testing.T) (*starter, []string){
		"adopted": func(t *testing.T) (*starter, []string) {
			g := newStarter(t)
			var resolved []string
			g.d.Resolve = func(key string) { resolved = append(resolved, key) }
			g.register()
			g.apps.step = succeed
			g.queued()
			earlier(g)
			if err := g.run.Run(context.Background(), g.job()); err != nil {
				t.Fatal(err)
			}
			return g, resolved
		},
		"returned": func(t *testing.T) (*starter, []string) {
			g, j := returned(t)
			var resolved []string
			g.d.Resolve = func(key string) { resolved = append(resolved, key) }
			g.register()
			earlier(g)
			if err := g.run.Run(context.Background(), j); err != nil {
				t.Fatal(err)
			}
			return g, resolved
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, resolved := finish(t)
			if !slices.Contains(resolved, jobs.AdoptionGoneKey(-1)) || slices.Contains(resolved, jobs.AdoptionGoneKey(-2)) {
				t.Errorf("resolved %q", resolved)
			}
		})
	}
}

// earlier adds two returned records: -1 of the app under adoption, -2 of another.
func earlier(g *starter) {
	g.exec(`INSERT INTO adoptions(id, project_name, source_name, digest, choices_json, state, created_at)
		SELECT -1, 'old', source_name, digest, '{}', 'returned', created_at FROM adoptions WHERE id > 0 LIMIT 1`)
	g.exec(`INSERT INTO adoptions(id, project_name, source_name, digest, choices_json, state, created_at)
		SELECT -2, 'other', 'other', digest, '{}', 'returned', created_at FROM adoptions WHERE id > 0 LIMIT 1`)
}

package deploy

import (
	"context"
	"slices"
	"testing"
)

// While a database records slow queries (plan 0064), its start names the libraries after its
// own command; otherwise the command is as stored.
func TestStartCommandNamesThePreloadedLibraries(t *testing.T) {
	flags := []string{"-c", "shared_preload_libraries=a,pg_stat_statements", "-c", "pg_stat_statements.track_utility=off"}
	for name, c := range map[string]struct {
		f    frozen
		want []string
	}{
		"off":             {f: frozen{}},
		"its own command": {f: frozen{command: []string{"postgres", "-c", "max_connections=50"}}, want: []string{"postgres", "-c", "max_connections=50"}},
		"the image's":     {f: frozen{preload: "a,pg_stat_statements"}, want: append([]string{"postgres"}, flags...)},
		"after its own":   {f: frozen{command: []string{"postgres", "-N", "50"}, preload: "a,pg_stat_statements"}, want: append([]string{"postgres", "-N", "50"}, flags...)},
	} {
		if got := c.f.argv(); !slices.Equal(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%s: %q", name, got)
		}
		s := Snapshot{}
		c.f.apply(&s, "stop-first", false)
		if !slices.Equal(s.Command, c.want) {
			t.Errorf("%s: a deploy runs %q", name, s.Command)
		}
	}
}

// A list that is being tried is for the deploys its own request queues, of its own service.
func TestATriedListReachesOnlyItsOwnDeploy(t *testing.T) {
	ctx := WithPreload(context.Background(), 1, "pg_stat_statements")
	for service, want := range map[int64]string{1: "pg_stat_statements", 2: "stored"} {
		if got := PreloadFor(ctx, service, "stored"); got != want {
			t.Errorf("%d: %q", service, got)
		}
	}
	if got := PreloadFor(context.Background(), 1, "stored"); got != "stored" {
		t.Error(got)
	}
}

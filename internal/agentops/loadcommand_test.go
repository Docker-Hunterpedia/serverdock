package agentops

import (
	"slices"
	"strings"
	"testing"
)

// Who reads a dump and how, for each kind of file. No program runs as root, and a kind that
// is not the engine's is refused.
func TestLoadCommandPinsUserAndArgv(t *testing.T) {
	a := LoadArgs{DB: "shop", User: "app", ID: strings.Repeat("a", 32), Source: "src"}
	for _, c := range []struct {
		engine, kind, user, before string
		argv                       []string
	}{
		{"postgres", "postgres_custom", "postgres", "", []string{"pg_restore", "-U", "app", "-d", "shop_sdload", "--no-owner", "--no-privileges", "--exit-on-error", "--single-transaction"}},
		{"postgres", "postgres_sql", "postgres", "\\restrict KEY\n", []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-U", "app", "-d", "shop_sdload", "-f", "-"}},
		{"mysql", "mysql_sql", "mysql", "", []string{"mysql", "-uroot", "--binary-mode", "shop"}},
		{"mongodb", "mongodb_archive", "mongodb", "", []string{"bash", "-c", mongoConfigScript, "mongorestore", "--username", "app", "--authenticationDatabase", "admin",
			"--stopOnError", "--archive", "--nsInclude=src.*", "--nsFrom=src.*", "--nsTo=shop.*"}},
	} {
		a.Engine, a.Kind = c.engine, c.kind
		user, argv, before, err := loadCommand(a, "KEY")
		if err != nil || user != c.user || before != c.before || !slices.Equal(argv, c.argv) {
			t.Errorf("%s: %v user %q before %q argv %q", c.kind, err, user, before, argv)
		}
		for _, other := range []string{"postgres", "mysql", "mongodb", "redis"} {
			if other == c.engine {
				continue
			}
			a.Engine = other
			if _, _, _, err := loadCommand(a, "KEY"); err == nil {
				t.Errorf("%s was taken for %s", c.kind, other)
			}
		}
	}
}

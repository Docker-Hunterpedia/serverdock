package deploy

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// The largest shared sets, changed again and again with deploys that name the versions, stay
// within what one read of a project's secrets may check.
func TestSharedSecretsAtTheLimits(t *testing.T) {
	c := newCfgRig(t)
	ctx := context.Background()
	const names, size, versions = 90, 200, 25
	var refs []envDocVar
	for i := range names {
		refs = append(refs, envDocVar{Name: fmt.Sprintf("V%03d", i), Value: fmt.Sprintf("${{project.V%03d}}", i), Secret: true, Ref: true})
	}
	env := c.envVersion(1, refs...)
	c.pointAt(env)
	var project int64
	if err := c.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'p'`).Scan(&project); err != nil {
		t.Fatal(err)
	}
	for v := range versions {
		var vars []envDocVar
		for i := range names {
			value := fmt.Sprintf("s%02d-%03d-", v, i)
			vars = append(vars, envDocVar{Name: fmt.Sprintf("V%03d", i), Value: value + strings.Repeat("x", size-len(value))})
		}
		var id int64
		if err := c.st.WriteTx(ctx, func(tx *sql.Tx) error {
			var err error
			if id, err = insertShared(ctx, tx, c.box, project, "project", vars, adminActor(), "x"); err != nil {
				return err
			}
			return pruneShared(ctx, tx, project, "project")
		}); err != nil {
			t.Fatal(err)
		}
		s := snapWith(sv(env, 1))
		s.SharedProjectID = id
		c.fixture(v+1, s, v == versions-1)
	}
	secrets := &Secrets{DB: c.st, Box: c.box}
	if _, err := secrets.ForProject(ctx, "p"); err != nil {
		t.Fatal(err)
	}
}

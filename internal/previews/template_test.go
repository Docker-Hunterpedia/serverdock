package previews

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

func TestFromTemplate(t *testing.T) {
	st := storetest.Open(t)
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'blog', 'x'), (2, 'shop', 'x')`,
		`INSERT INTO compose_stacks(project_id, source, template, template_version, account, applied_at) VALUES (1, 'template', 'wordpress', '1', 'claimed', 'x')`,
		`INSERT INTO compose_stacks(project_id, source, applied_at) VALUES (2, 'file', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for project, want := range map[string]bool{"blog": true, "shop": false, "none": false} {
		if got, err := FromTemplate(context.Background(), st.R, project); err != nil || got != want {
			t.Errorf("%s: %v %v", project, got, err)
		}
	}
}

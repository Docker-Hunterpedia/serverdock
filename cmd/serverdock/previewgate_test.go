package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Every changing action that names a service or a project is decided for previews (plan 0045).
func TestEveryActionOnAServiceOrProjectIsDecidedForPreviews(t *testing.T) {
	cfg := serverConfig{Data: newData(t), ControlSocket: shortSock(t)}
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	st, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'base-pr-7', 'x')`,
		`INSERT INTO previews(id, base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
			VALUES (1, 'base', 7, 1, 'active', 0, 'topic', '` + strings.Repeat("a", 40) + `', 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	_, stop := startServer(t, cfg)
	defer stop()

	// The guard is wired: an administrator adds nothing to a preview's project.
	_, err = reg.Load().Invoke(context.Background(), actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), "services.create",
		[]byte(`{"project":"base-pr-7","name":"x","image_ref":"nginx:1","container_port":80}`), actions.Options{})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "this is a preview") {
		t.Errorf("services.create in a preview's project: %v", err)
	}

	for _, a := range reg.Load().List() {
		if a.Risk == actions.RiskRead || a.InputType.Kind() != reflect.Struct {
			continue
		}
		for i := range a.InputType.NumField() {
			name, _, _ := strings.Cut(a.InputType.Field(i).Tag.Get("json"), ",")
			switch name {
			case "service", "project", "from", "to", "of", "upload_service":
				if !deploy.PreviewDecided(a.Name) {
					t.Errorf("%s takes %q: say in deploy.previewRules whether a preview refuses it", a.Name, name)
				}
			}
		}
	}
}

package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Every changing action that names a service or a project is decided for previews (plan 0045).
func TestEveryActionOnAServiceOrProjectIsDecidedForPreviews(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	cfg := serverConfig{Data: newData(t), ControlSocket: shortSock(t), DockerSocket: sock}
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	st, err := store.Open(context.Background(), cfg.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'base-pr-7', 'x')`,
		// A queued build of the system actor goes to the preview path, not to the build engine,
		// which cannot rebuild that actor. It is no preview's work, so it is refused there.
		`INSERT INTO jobs(id, kind, lock_key, actor_kind, actor_id, actor_blob, payload_json, state, max_attempts, timeout_s, created_at, enqueued_at, run_after)
			VALUES (1, 'build', 'service:99', 'system', 'system', '` + jobs.SystemActorBlob + `', '{"build":1,"preview":1}', 'queued', 1, 60, '` + jobs.FormatTime(time.Now()) + `', '` + jobs.FormatTime(time.Now()) + `', '` + jobs.FormatTime(time.Now()) + `')`,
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

	db, err := sql.Open("sqlite", "file:"+filepath.Join(cfg.Data, "serverdock.db")+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	asked := 0
	for deadline := time.Now().Add(20 * time.Second); asked == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'jobs.run_preview_step' AND result = 'error'`).Scan(&asked); err != nil {
			t.Fatal(err)
		}
	}
	if asked != 1 {
		t.Errorf("a system build did not reach jobs.run_preview_step")
	}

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
				// Plan 0051: an action that moves a service or brings back a version says how
				// shared variables stay with whoever may connect them.
				decided, person := deploy.SharedDecided(a.Name)
				if !decided {
					t.Errorf("%s takes %q: say in deploy.sharedRules how shared variables are kept", a.Name, name)
				}
				if person && !a.SessionOnly && !a.Sensitive {
					t.Errorf("%s: sharedPerson, and the registry lets a token run it", a.Name)
				}
			}
		}
	}
}

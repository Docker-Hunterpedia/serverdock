package auth

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func seedApps(a *aenv) {
	a.t.Helper()
	exec := func(q string) {
		if _, err := a.st.W.Exec(q); err != nil {
			a.t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	for i, name := range []string{"web", "db"} {
		exec(fmt.Sprintf(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (%d, 1, '%s', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i+1, name))
	}
	exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (2, 'redis', '', '', 'x')`)
}

func TestAUploadTokenKeepsItsLimitFromCreationToAJob(t *testing.T) {
	a := newAEnv(t)
	seedApps(a)
	out := a.mustInv(a.user(), "tokens.create", `{"name":"ci","scope":"write","upload_service":"p/web"}`).Out.(TokenCreateOut)
	c, err := a.s.VerifyToken(ctx, out.Token)
	if err != nil || !c.UploadOnly || c.UploadService != 1 || c.Scope != "write" {
		t.Fatalf("%+v %v", c, err)
	}
	list := a.mustInv(a.user(), "tokens.list", "").Out.(TokenListOut)
	if !list.Tokens[0].UploadOnly || list.Tokens[0].UploadService != "p/web" {
		t.Fatalf("%+v", list.Tokens[0])
	}
	// The actor a job is run as, rebuilt from a blob that holds no limit.
	queued := actions.TokenActor(strconv.FormatInt(out.ID, 10), actions.RoleAdmin, actions.ScopeWrite)
	got, err := a.s.RefreshJobActor(ctx, queued, time.Now())
	if service, only := got.UploadOnly(); err != nil || !only || service != 1 {
		t.Fatalf("a job of an upload token lost its limit: %v %v %v", service, only, err)
	}
	// An ordinary token has none.
	plain := a.createToken("write", 1)
	got, err = a.s.RefreshJobActor(ctx, actions.TokenActor(strconv.FormatInt(plain.ID, 10), actions.RoleAdmin, actions.ScopeWrite), time.Now())
	if _, only := got.UploadOnly(); err != nil || only {
		t.Fatalf("an ordinary token: %v %v", only, err)
	}
	// Deleting the app revokes the token, and it never becomes an ordinary one.
	if _, err := a.st.W.Exec(`DELETE FROM services WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.s.VerifyToken(ctx, out.Token); !errors.Is(err, ErrBadAPIToken) {
		t.Fatalf("after the app was deleted: %v", err)
	}
	var only, app any
	if err := a.st.R.QueryRow(`SELECT upload_only, upload_service_id FROM api_tokens WHERE id = ?`, out.ID).Scan(&only, &app); err != nil || only != int64(1) || app != nil {
		t.Fatalf("%v %v %v", only, app, err)
	}
}

func TestWhatAUploadTokenIsNotMadeFor(t *testing.T) {
	a := newAEnv(t)
	seedApps(a)
	count := func() int { return a.count(`SELECT count(*) FROM api_tokens`) }
	for name, c := range map[string]struct {
		in   string
		want error
	}{
		"read scope":  {`{"name":"ci","scope":"read","upload_service":"p/web"}`, actions.ErrInvalidInput},
		"admin scope": {`{"name":"ci","scope":"admin","upload_service":"p/web"}`, actions.ErrInvalidInput},
		"no service":  {`{"name":"ci","scope":"write","upload_service":"web"}`, actions.ErrInvalidInput},
		"unknown app": {`{"name":"ci","scope":"write","upload_service":"p/none"}`, actions.ErrNotFound},
		"a database":  {`{"name":"ci","scope":"write","upload_service":"p/db"}`, actions.ErrConflict},
	} {
		if _, err := a.inv(a.user(), "tokens.create", c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	sess, err := a.s.LookupSession(ctx, a.secret)
	if err != nil {
		t.Fatal(err)
	}
	member := actions.UserSessionActor(strconv.FormatInt(a.uid, 10), a.public, actions.RoleMember, actions.ScopeWrite, sess.MFAFreshUntil)
	if _, err := a.inv(member, "tokens.create", `{"name":"ci","scope":"write","upload_service":"p/web"}`); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a member: %v", err)
	}
	if count() != 0 {
		t.Fatalf("%d tokens were made", count())
	}
}

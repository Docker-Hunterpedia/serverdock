package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0039 C: changing what a person may do, and taking it away.

type personJobs struct{ s *jobs.Store }

func (p personJobs) CancelPersonJobsTx(ctx context.Context, tx *sql.Tx, user int64, running bool, reason string) (func(), error) {
	_, _, err := p.s.CancelPersonJobsTx(ctx, tx, user, running, reason)
	return func() {}, err
}

// person is a member with a session, a pending sign-in, a token, and jobs of both: the session's
// queued and running one, the token's queued one.
type somebody struct {
	id                     int64
	secret, public, token  string
	queued, running, byTok int64
}

func (a *aenv) somebody(name string) somebody {
	a.t.Helper()
	var p somebody
	p.id, p.secret = a.member(name)
	sess, err := a.s.LookupSession(ctx, p.secret)
	if err != nil {
		a.t.Fatal(err)
	}
	p.public = sess.PublicID
	if _, err := a.s.CreatePending(ctx, p.id, "203.0.113.6"); err != nil {
		a.t.Fatal(err)
	}
	tok, t, err := a.s.CreateToken(ctx, p.id, "ci", "write", 30, false)
	if err != nil {
		a.t.Fatal(err)
	}
	p.token = tok
	job := func(kind, actor, session, state string) int64 {
		res, err := a.st.W.Exec(`INSERT INTO jobs (kind, lock_key, state, actor_kind, actor_id, actor_session, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES ('deploy', ?, ?, ?, ?, NULLIF(?, ''), '{}', '2026-12-07T10:00:00.000Z', '{}', '2026-12-07T10:00:00.000Z', 60, '2026-12-07T10:00:00.000Z')`,
			fmt.Sprintf("service:%s-%s-%s", name, actor, state), state, actor, map[string]string{"user": strconv.FormatInt(p.id, 10), "token": strconv.FormatInt(t.ID, 10)}[actor], session)
		if err != nil {
			a.t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	p.queued = job("deploy", "user", p.public, "queued")
	p.running = job("deploy", "user", p.public, "running")
	p.byTok = job("deploy", "token", "", "queued")
	return p
}

// ended says which of the person's access is gone.
func (a *aenv) state(job int64) string {
	a.t.Helper()
	var state string
	var cancel bool
	if err := a.st.R.QueryRow(`SELECT state, cancel_requested FROM jobs WHERE id = ?`, job).Scan(&state, &cancel); err != nil {
		a.t.Fatal(err)
	}
	if state == "running" && cancel {
		return "stopping"
	}
	return state
}

func (a *aenv) wantEnded(p somebody, running string) {
	a.t.Helper()
	if _, err := a.s.LookupSession(ctx, p.secret); err == nil {
		a.t.Error("the session still works")
	}
	if _, err := a.s.VerifyToken(ctx, p.token); err == nil {
		a.t.Error("the token still works")
	}
	if n := a.count(`SELECT count(*) FROM auth_pending WHERE user_id = ?`, p.id); n != 0 {
		a.t.Errorf("%d pending sign-ins", n)
	}
	if n := a.count(`SELECT count(*) FROM api_tokens WHERE user_id = ? AND revoked_at IS NOT NULL`, p.id); n != 1 {
		a.t.Errorf("tokens are revoked, not deleted: %d", n)
	}
	if got := [3]string{a.state(p.queued), a.state(p.running), a.state(p.byTok)}; got != [3]string{"cancelled", running, "cancelled"} {
		a.t.Errorf("jobs (queued, running, token's): %v", got)
	}
}

// others: nothing of the administrator's was touched.
func (a *aenv) wantAdminUntouched() {
	a.t.Helper()
	if _, err := a.s.LookupSession(ctx, a.secret); err != nil {
		a.t.Errorf("the admin's session: %v", err)
	}
}

func TestARoleChangeEndsSessionsTokensAndQueuedJobs(t *testing.T) {
	a := newAEnv(t)
	jc := personJobs{jobs.NewStore(a.st, a.clk.Now)}
	p := a.somebody("mo")
	var told []Revoked
	a.s.OnRevoked(func(r Revoked) { told = append(told, r) })

	if _, err := a.s.SetRole(ctx, a.uid, a.public, p.id, actions.RoleMember, jc); err == nil {
		t.Error("a member was made a member")
	}
	if _, err := a.s.LookupSession(ctx, p.secret); err != nil {
		t.Fatalf("a refused change ended the session: %v", err)
	}
	if name, err := a.s.SetRole(ctx, a.uid, a.public, p.id, actions.RoleAdmin, jc); err != nil || name != "mo" {
		t.Fatal(name, err)
	}
	if len(told) != 1 || told[0] != (Revoked{User: p.id}) { // what ends the person's terminals
		t.Errorf("told %+v", told)
	}
	a.wantEnded(p, "running") // a running job goes on
	a.wantAdminUntouched()

	// Demotion, too, and it takes the invitations the person made.
	q := a.somebody("ana")
	a.st.W.Exec(`UPDATE users SET scope = 'admin' WHERE id = ?`, q.id)
	sess, err := a.s.LookupSession(ctx, q.secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.s.Invite(ctx, q.id, sess.PublicID, "zed"); err != nil {
		t.Fatal(err)
	}
	a.invite("kept")
	if _, err := a.s.SetRole(ctx, a.uid, a.public, q.id, actions.RoleMember, jc); err != nil {
		t.Fatal(err)
	}
	a.wantEnded(q, "running")
	if n, k := a.count(`SELECT count(*) FROM member_invites WHERE username = 'zed'`), a.count(`SELECT count(*) FROM member_invites`); n != 0 || k != 1 {
		t.Errorf("invitations: %d of the demoted, %d in all", n, k)
	}
	if _, err := a.s.SetRole(ctx, a.uid, a.public, a.uid, actions.RoleMember, jc); err == nil {
		t.Error("an admin demoted themselves")
	}
}

func TestSigningSomebodyOut(t *testing.T) {
	a := newAEnv(t)
	p := a.somebody("mo")
	if err := a.s.SignOutPerson(ctx, a.uid, a.public, p.id, personJobs{jobs.NewStore(a.st, a.clk.Now)}); err != nil {
		t.Fatal(err)
	}
	a.wantEnded(p, "stopping")
	a.wantAdminUntouched()
	if a.count(`SELECT count(*) FROM users WHERE id = ? AND password_hash IS NOT NULL AND scope = 'write'`, p.id) != 1 {
		t.Error("the person was changed")
	}
}

func TestRemovingSomebody(t *testing.T) {
	a := newAEnv(t)
	jc := personJobs{jobs.NewStore(a.st, a.clk.Now)}
	p := a.somebody("mo")
	a.st.W.Exec(`UPDATE users SET scope = 'admin' WHERE id = ?`, p.id)
	sess, _ := a.s.LookupSession(ctx, p.secret)
	if _, _, _, err := a.s.Invite(ctx, p.id, sess.PublicID, "zed"); err != nil {
		t.Fatal(err)
	}
	a.st.W.Exec(`INSERT INTO recovery_codes(user_id, hash) VALUES (?, x'01')`, p.id)
	a.st.W.Exec(`INSERT INTO auth_known_ips(user_id, ip_key, last_ok_at) VALUES (?, '203.0.113.6', 1)`, p.id)
	a.st.W.Exec(`INSERT INTO passkeys(user_id, credential_id, public_key, algorithm, sign_count, transports, aaguid, backup_eligible, user_handle, name, rp_id, created_at)
		VALUES (?, x'01', x'02', -7, 0, '', x'00', 0, x'03', 'k', 'p.example', 1)`, p.id)

	if err := a.s.Remove(ctx, a.uid, a.public, p.id, "not-mo", jc); err == nil {
		t.Error("removed under another name")
	}
	if err := a.s.Remove(ctx, a.uid, a.public, a.uid, "admin", jc); err == nil {
		t.Error("an admin removed themselves")
	}
	if err := a.s.Remove(ctx, a.uid, a.public, p.id, "mo", jc); err != nil {
		t.Fatal(err)
	}
	a.wantEnded(p, "stopping")
	a.wantAdminUntouched()
	for q, want := range map[string]int{
		`SELECT count(*) FROM users WHERE id = ? AND username = 'removed:' || id AND removed_name = 'mo' AND removed_at IS NOT NULL AND password_hash IS NULL AND totp_seed IS NULL AND totp_confirmed_at IS NULL`: 1,
		`SELECT count(*) FROM passkeys WHERE user_id = ?`:          0,
		`SELECT count(*) FROM recovery_codes WHERE user_id = ?`:    0,
		`SELECT count(*) FROM auth_known_ips WHERE user_id = ?`:    0,
		`SELECT count(*) FROM member_invites WHERE invited_by = ?`: 0,
	} {
		if got := a.count(q, p.id); got != want {
			t.Errorf("%s: %d", q, got)
		}
	}
	if err := a.s.Remove(ctx, a.uid, a.public, p.id, "mo", jc); err == nil {
		t.Error("removed twice")
	}
	// The name can be invited again, and gets a new id.
	res, err := a.s.JoinComplete(ctx, a.begin(a.invite("mo")))
	if err != nil || res.UserID == p.id {
		t.Errorf("%+v %v", res.UserID, err)
	}
	people, _, err := a.s.People(ctx)
	if err != nil || len(people) != 2 || people[1].Username != "mo" || people[1].Role != "member" || people[1].Sessions != 1 {
		t.Errorf("%+v %v", people, err)
	}
}

// A request of a removed or demoted administrator that was already running changes nothing.
func TestAPersonWhoLostTheirAccessCanNoLongerWrite(t *testing.T) {
	a := newAEnv(t)
	p := a.somebody("ana")
	a.st.W.Exec(`UPDATE users SET scope = 'admin' WHERE id = ?`, p.id)
	m := a.somebody("mo")
	if err := a.s.Remove(ctx, a.uid, a.public, p.id, "ana", nil); err != nil {
		t.Fatal(err)
	}
	_, _, _, inviteErr := a.s.Invite(ctx, p.id, p.public, "x")
	_, roleErr := a.s.SetRole(ctx, p.id, p.public, m.id, actions.RoleAdmin, nil)
	_, _, tokenErr := a.s.createToken(ctx, p.id, p.public, "late", "admin", 30, false, "", nil)
	for what, err := range map[string]error{
		"invite": inviteErr, "set_role": roleErr, "token": tokenErr,
		"remove":   a.s.Remove(ctx, p.id, p.public, a.uid, "admin", nil),
		"sign_out": a.s.SignOutPerson(ctx, p.id, p.public, a.uid, nil),
		"cancel":   a.s.CancelInvite(ctx, p.id, p.public, 1),
	} {
		if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", what, err)
		}
	}
	a.wantAdminUntouched()
}

// Two administrators act against each other at once: the order of the writes settles it, and an
// administrator remains. Run with -race -count=20.
func TestTheLastAdminUnderConcurrentChanges(t *testing.T) {
	for name, act := range map[string]func(a *aenv, by, byPublic, target any) error{
		"remove": func(a *aenv, by, pub, target any) error {
			return a.s.Remove(ctx, by.(int64), pub.(string), target.(somebodyRef).id, target.(somebodyRef).name, nil)
		},
		"demote": func(a *aenv, by, pub, target any) error {
			_, err := a.s.SetRole(ctx, by.(int64), pub.(string), target.(somebodyRef).id, actions.RoleMember, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAEnv(t)
			p := a.somebody("ana")
			a.st.W.Exec(`UPDATE users SET scope = 'admin' WHERE id = ?`, p.id)
			var wg sync.WaitGroup
			var one, two error
			wg.Go(func() { one = act(a, a.uid, a.public, somebodyRef{p.id, "ana"}) })
			wg.Go(func() { two = act(a, p.id, p.public, somebodyRef{a.uid, "admin"}) })
			wg.Wait()
			if (one == nil) == (two == nil) {
				t.Fatalf("exactly one has to win: %v / %v", one, two)
			}
			if n := a.count(`SELECT count(*) FROM users WHERE scope = 'admin' AND removed_at IS NULL AND password_hash IS NOT NULL`); n != 1 {
				t.Errorf("%d administrators", n)
			}
		})
	}
}

type somebodyRef struct {
	id   int64
	name string
}

func TestPromotionIsAnnounced(t *testing.T) {
	a := newAEnv(t)
	p := a.somebody("mo")
	var told []string
	reg := actions.New(a.sink, nil, actions.WithClock(a.clk.Now))
	RegisterAuthActions(reg, a.s, ActionDeps{Hasher: a.s.hasher, OnPromoted: func(_ int64, n string) { told = append(told, n) }})
	for _, role := range []string{"admin", "member"} {
		if _, err := reg.Invoke(ctx, a.user(), "members.set_role", fmt.Appendf(nil, `{"id":%d,"role":%q}`, p.id, role), actions.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(told) != 1 || told[0] != "mo" {
		t.Errorf("%v", told)
	}
}

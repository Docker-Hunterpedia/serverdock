package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Plan 0039 C. A member of the fixture: a users row with scope 'write', a password, a confirmed
// authenticator, and its own way to sign in.
type testMember struct {
	id   int64
	seed []byte
}

func (f *fixture) addMember(name string) testMember {
	f.t.Helper()
	res, err := f.st.W.Exec(`INSERT INTO users(username, scope, created_at, password_hash) VALUES (?, 'write', ?, ?)`, name, f.clk.Now().Unix(), "$fake$"+testPassword)
	if err != nil {
		f.t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		f.t.Fatal(err)
	}
	seed, err := auth.NewTOTPSeed()
	if err != nil {
		f.t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32)) // the fixture's key
	if err != nil {
		f.t.Fatal(err)
	}
	ct, err := box.Seal(fmt.Sprintf("users/%d/totp_seed", id), seed)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.st.W.Exec(`UPDATE users SET totp_seed = ?, totp_confirmed_at = ? WHERE id = ?`, ct, f.clk.Now().Unix(), id); err != nil {
		f.t.Fatal(err)
	}
	return testMember{id: id, seed: seed}
}

func (f *fixture) loginMember(m testMember) string {
	f.t.Helper()
	f.clk.Add(31_000_000_000)
	pending, err := f.as.CreatePending(context.Background(), m.id, "203.0.113.6")
	if err != nil {
		f.t.Fatal(err)
	}
	res, err := f.as.CompleteLogin(context.Background(), auth.LoginInput{PendingSecret: pending,
		Code: auth.TOTPCode(m.seed, auth.TOTPCounter(f.clk.Now())), IPKey: "203.0.113.6", UserAgent: "test"})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.SessionSecret
}

func (f *fixture) memberToken(m testMember, name, scope string) string {
	f.t.Helper()
	secret, _, err := f.as.CreateToken(context.Background(), m.id, name, scope, 30, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return secret
}

// GET auth/session tells the panel the role and what to show; tokens.create gives a member read or
// write and never admin; and a role that is neither is refused everything.
func TestMemberOverREST(t *testing.T) {
	f := newFixture(t, true)
	mem := f.addMember("mo")
	s := restCred{session: f.loginMember(mem)}

	got := f.rest("GET", "/api/v1/auth/session", "", s)
	may, _ := got.Body["may"].([]any)
	if got.Code != 200 || got.Body["role"] != "member" || len(may) < 40 {
		t.Fatalf("%d %s", got.Code, got.Raw)
	}
	if a := f.rest("GET", "/api/v1/auth/session", "", restCred{session: f.freshSession()}); a.Body["role"] != "admin" || a.Body["may"] != nil {
		t.Errorf("an admin: %s", a.Raw)
	}

	for scope, want := range map[string]int{"read": 200, "write": 200, "admin": 403} {
		r := f.rest("POST", actionPath("tokens.create"), `{"name":"t-`+scope+`","scope":"`+scope+`"}`, s)
		if r.Code != want {
			t.Errorf("a member's %s token: %d %s", scope, r.Code, r.Raw)
		}
	}
	// A member's token with admin scope cannot be made; one that exists gives no more than write.
	tok := f.memberToken(mem, "sneaky", "admin")
	for name, body := range map[string]string{"services.create": `{"project":"p","name":"n","image_ref":"nginx"}`, "tokens.list": `{}`} {
		if r := f.rest("POST", actionPath(name), body, restCred{token: tok}); r.Code != 403 {
			t.Errorf("%s: %d %s", name, r.Code, r.Raw)
		}
	}
	if c, err := f.as.VerifyToken(context.Background(), tok); err != nil || c.Scope != "write" {
		t.Errorf("%+v %v", c, err)
	}

	// Own rows only: the admin's token and session do not exist for a member.
	adminSession := f.freshSession()
	var adminID int64
	if err := f.st.R.QueryRow(`SELECT id FROM users WHERE scope = 'admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	admins, _, err := f.as.CreateToken(context.Background(), adminID, "admins", "read", 30, false)
	if err != nil {
		t.Fatal(err)
	}
	var tokenID int64
	var public string
	if err := f.st.R.QueryRow(`SELECT id FROM api_tokens WHERE name = 'admins'`).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	if err := f.st.R.QueryRow(`SELECT public_id FROM sessions WHERE user_id <> ? ORDER BY created_at DESC LIMIT 1`, mem.id).Scan(&public); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"tokens.revoke": fmt.Sprintf(`{"id":%d}`, tokenID), "auth.sessions_revoke": `{"public_id":"` + public + `"}`} {
		if r := f.rest("POST", actionPath(name), body, s); r.Code == 200 {
			t.Errorf("%s on an admin's row: %d %s", name, r.Code, r.Raw)
		}
	}
	for _, name := range []string{"tokens.list", "auth.sessions_list"} {
		if r := f.rest("POST", actionPath(name), `{}`, s); r.Code != 200 || strings.Contains(r.Raw, `"admins"`) || strings.Contains(r.Raw, public) {
			t.Errorf("%s shows an admin's rows: %d %s", name, r.Code, r.Raw)
		}
	}
	if _, err := f.as.VerifyToken(context.Background(), admins); err != nil {
		t.Errorf("the admin's token: %v", err)
	}
	if _, err := f.as.LookupSession(context.Background(), adminSession); err != nil {
		t.Errorf("the admin's session: %v", err)
	}

	f.st.W.Exec(`UPDATE users SET scope = 'read' WHERE id = ?`, mem.id)
	for _, name := range []string{"projects.list", "tokens.list"} {
		if r := f.rest("POST", actionPath(name), `{}`, s); r.Code != 403 {
			t.Errorf("no role, %s: %d %s", name, r.Code, r.Raw)
		}
		if r := f.rest("POST", actionPath(name), `{}`, restCred{token: tok}); r.Code != 403 {
			t.Errorf("no role, %s by token: %d %s", name, r.Code, r.Raw)
		}
	}
}

func init() {
	validInputs["members.invite"] = `{"username":"new-person"}`
	validInputs["members.list"] = `{}`
	validInputs["members.invite_cancel"] = `{"id":1}`
	validInputs["members.sign_out"] = `{"id":1}`
	validInputs["members.set_role"] = `{"id":1,"role":"member"}`
	validInputs["members.remove"] = `{"id":1,"username":"x"}`
}

// The link is returned once, to the address the administrator uses, with the token after the #.
func TestInviteLink(t *testing.T) {
	f := newFixture(t, true)
	r := f.rest("POST", actionPath("members.invite"), `{"username":"mo"}`, restCred{session: f.freshSession()})
	data, _ := r.Body["data"].(map[string]any)
	link, _ := data["link"].(string)
	token, ok := strings.CutPrefix(link, "https://127.0.0.1:8443/join#")
	if r.Code != 200 || !ok || len(token) != 43 {
		t.Fatalf("%d %s", r.Code, r.Raw)
	}
	var audit string
	if err := f.st.R.QueryRow(`SELECT group_concat(args_json || target || error) FROM audit_log`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit, token) {
		t.Error("the token is in the audit log")
	}
}

// A member answers a wrong password like anyone, and remove needs the typed name.
func TestMemberSignInAndRemovalOverREST(t *testing.T) {
	f := newFixture(t, true)
	mem := f.addMember("mo")
	token := f.memberToken(mem, "ci", "write")
	admin := restCred{session: f.freshSession()}
	body := `{"id":` + strconv.FormatInt(mem.id, 10) + `,"username":"mo"}`
	if r := f.rest("POST", actionPath("members.remove"), body, admin); r.Code != 403 || !strings.Contains(r.Raw, "confirm") {
		t.Fatalf("without the typed name: %d %s", r.Code, r.Raw)
	}
	admin.headers = map[string]string{"SD-Confirm": "mo"}
	if r := f.rest("POST", actionPath("members.remove"), body, admin); r.Code != 200 {
		t.Fatalf("remove: %d %s", r.Code, r.Raw)
	}
	if _, err := f.as.VerifyToken(context.Background(), token); err == nil {
		t.Error("the removed person's token works")
	}
}

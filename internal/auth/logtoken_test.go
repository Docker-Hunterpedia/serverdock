package auth

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A token that may read logs (plan 0047): made by an administrator for named projects, and
// asked of the database on every call.
func TestTokenThatMayReadLogs(t *testing.T) {
	a := newAEnv(t)
	for _, p := range []string{"shop", "shop-staging", "other"} {
		if _, err := a.st.W.Exec(`INSERT INTO projects(name, created_at) VALUES (?, 'x')`, p); err != nil {
			t.Fatal(err)
		}
	}
	many := `"p0"`
	for i := 1; i <= MaxLogProjects; i++ {
		many += `,"p` + strconv.Itoa(i) + `"`
	}
	before := a.count(`SELECT count(*) FROM api_tokens`)
	for name, in := range map[string]string{
		"logs and changes":   `{"name":"ai","scope":"read","can_propose":true,"can_read_logs":true,"log_projects":["shop"]}`,
		"no project chosen":  `{"name":"ai","scope":"read","can_read_logs":true}`,
		"projects alone":     `{"name":"ai","scope":"read","log_projects":["shop"]}`,
		"write scope":        `{"name":"ai","scope":"write","can_read_logs":true,"log_projects":["shop"]}`,
		"a project twice":    `{"name":"ai","scope":"read","can_read_logs":true,"log_projects":["shop","Shop"]}`,
		"21 projects":        `{"name":"ai","scope":"read","can_read_logs":true,"log_projects":[` + many + `]}`,
		"an unknown project": `{"name":"ai","scope":"read","can_read_logs":true,"log_projects":["shop","nope"]}`,
		"all":                `{"name":"ai","scope":"read","can_read_logs":true,"log_projects":["*"]}`,
	} {
		if _, err := a.inv(a.user(), "tokens.create", in); err == nil {
			t.Errorf("%s: a token was made", name)
		}
	}
	in := `{"name":"ai","scope":"read","can_read_logs":true,"log_projects":["shop-staging","shop"]}`
	member := actions.UserSessionActor(strconv.FormatInt(a.uid, 10), a.public, actions.RoleMember, actions.ScopeAdmin, a.clk.Now().Add(time.Minute))
	if _, err := a.inv(member, "tokens.create", in); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a member: %v", err)
	}
	if _, err := a.inv(actions.MCPActor("m", actions.RoleAdmin), "tokens.create", in); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("an AI client: %v", err)
	}
	if n := a.count(`SELECT count(*) FROM api_tokens`); n != before || a.count(`SELECT count(*) FROM token_log_projects`) != 0 {
		t.Fatal("a refused token left rows")
	}
	out := a.mustInv(a.user(), "tokens.create", in).Out.(TokenCreateOut)
	plain := a.createToken("read", 30)
	may := func(id int64) string {
		t.Helper()
		got, err := a.s.LogProjects(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, " ")
	}
	if got := may(out.ID); got != "shop shop-staging" {
		t.Errorf("%q", got)
	}
	if got := may(plain.ID); got != "" {
		t.Errorf("a token without the switch: %q", got)
	}
	list := a.mustInv(a.user(), "tokens.list", `{}`).Out.(TokenListOut)
	if i := slices.IndexFunc(list.Tokens, func(t TokenInfo) bool { return t.ID == out.ID }); i < 0 || strings.Join(list.Tokens[i].LogProjects, " ") != "shop shop-staging" {
		t.Errorf("%+v", list)
	}
	for name, q := range map[string][2]string{
		"owner made a member":      {`UPDATE users SET scope = 'write'`, `UPDATE users SET scope = 'admin'`},
		"the owner cannot sign in": {`UPDATE users SET totp_confirmed_at = NULL`, `UPDATE users SET totp_confirmed_at = 1`},
		"revoked":                  {`UPDATE api_tokens SET revoked_at = 1`, `UPDATE api_tokens SET revoked_at = NULL`},
		"expired":                  {`UPDATE api_tokens SET expires_at = expires_at - 100000000`, `UPDATE api_tokens SET expires_at = expires_at + 100000000`},
		"the switch off":           {`UPDATE api_tokens SET can_read_logs = 0`, `UPDATE api_tokens SET can_read_logs = 1 WHERE name = 'ai'`},
	} {
		if _, err := a.st.W.Exec(q[0]); err != nil {
			t.Fatal(name, err)
		}
		if got := may(out.ID); got != "" {
			t.Errorf("%s: %q", name, got)
		}
		if _, err := a.st.W.Exec(q[1]); err != nil {
			t.Fatal(name, err)
		}
	}
	if _, err := a.st.W.Exec(`DELETE FROM projects WHERE name = 'shop'`); err != nil {
		t.Fatal(err)
	}
	if got := may(out.ID); got != "shop-staging" {
		t.Errorf("a deleted project: %q", got)
	}
}

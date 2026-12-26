package changes_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
)

// Plan 0039 C: the requests of a member's tokens.

const memberAsker, memberAsker2 = 61, 62

func newMemberRig(t *testing.T) *rig {
	r := newRig(t)
	r.exec(`INSERT INTO users(id, username, scope, created_at, password_hash, totp_confirmed_at) VALUES (2, 'mo', 'write', 1, 'x', 1)`)
	for _, id := range []int{memberAsker, memberAsker2} {
		r.exec(`INSERT INTO api_tokens(id, user_id, name, hash, prefix, scope, created_at, expires_at, can_propose) VALUES (?, 2, 'ana', ?, 'x', 'read', 1, ?, 1)`,
			id, []byte(strings.Repeat("m", 30)+string(rune('a'+id-61))+"0"), r.now.Add(48*3600e9).Unix())
	}
	return r
}

// The name of a token is what its owner chose, so the request shows who he is.
func TestARequestShowsItsOwnerAndRole(t *testing.T) {
	r := newMemberRig(t)
	out, err := r.propose(memberAsker, "services.restart", m{"service": "shop/web"})
	if err != nil {
		t.Fatal(err)
	}
	q := r.shown(out.Request)
	if q.Token != "ana" || q.Owner != "mo" || q.OwnerRole != "member" {
		t.Errorf("token %q owner %q role %q", q.Token, q.Owner, q.OwnerRole)
	}
	if a := r.shown(r.ask("services.restart", m{"service": "shop/web"})); a.Owner != "ana" || a.OwnerRole != "admin" {
		t.Errorf("an admin's: %+v", a)
	}
}

func TestAMembersRequestCannotNameACommit(t *testing.T) {
	r := newMemberRig(t)
	r.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, auto_deploy, created_at, updated_at) VALUES (1, 'git', 'https://github.com/o/r', 'main', 'Dockerfile', '', 1, 'x', 'x')`)
	_, err := r.propose(memberAsker, "builds.start", m{"service": "shop/web", "commit": strings.Repeat("a", 40)})
	if !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "commit") {
		t.Errorf("a commit: %v", err)
	}
	if _, err := r.propose(memberAsker, "builds.start", m{"service": "shop/web"}); err != nil {
		t.Errorf("the branch: %v", err)
	}
	if _, err := r.propose(asker, "builds.start", m{"service": "shop/web", "commit": strings.Repeat("a", 40)}); err != nil {
		t.Errorf("an admin's token: %v", err)
	}
}

// Five waiting requests per person, however many tokens he makes.
func TestTheLimitOfWaitingRequestsCountsPerOwner(t *testing.T) {
	r := newMemberRig(t)
	for i := range 5 {
		token := int64(memberAsker)
		if i%2 == 1 {
			token = memberAsker2
		}
		if _, err := r.propose(token, "services.set_maintenance", m{"service": "shop/web", "on": true, "message": strings.Repeat("x", i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := r.propose(memberAsker2, "services.restart", m{"service": "shop/web"})
	r.refused(err, "too many requests")
	if _, err := r.propose(asker, "services.restart", m{"service": "shop/web"}); err != nil {
		t.Errorf("another person: %v", err)
	}
	if _, err := r.svc.Describe(context.Background(), memberAsker, changes.DescribeIn{}); err != nil {
		t.Error(err)
	}
}

package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// proven gives every source a proof and a seen commit.
func (r *missedRig) proven() {
	r.t.Helper()
	r.sql(`UPDATE git_sources SET push_proven_at = ?, seen_sha = ?`, jobs.FormatTime(time.Now()), strings.Repeat("a", 40))
}

// left is "proof seen" of an app: 1 for each that is there.
func (r *missedRig) left(name string) string {
	r.t.Helper()
	var s string
	if err := r.st.R.QueryRow(`SELECT (g.push_proven_at IS NOT NULL) || ' ' || (g.seen_sha IS NOT NULL) FROM git_sources g JOIN services s ON s.id = g.service_id WHERE s.name = ?`, name).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

// Plan 0066 E1, E2: what ends the proof and what was seen.
func TestWhatEndsTheProofOfPushes(t *testing.T) {
	set := func(r *missedRig, git m) {
		must[ServiceChangeOut](r.svcRig, "services.set_git_source", m{"service": "p/web", "git": git})
	}
	for name, c := range map[string]struct {
		change func(r *missedRig)
		want   string
	}{
		"the same source again": {func(r *missedRig) { set(r, m{"repo_url": acme, "branch": "main"}) }, "1 1"},
		"another repository":    {func(r *missedRig) { set(r, m{"repo_url": acme + "2", "branch": "main"}) }, "0 0"},
		"another branch":        {func(r *missedRig) { set(r, m{"repo_url": acme, "branch": "next"}) }, "0 0"},
		"the switch":            {func(r *missedRig) { set(r, m{"repo_url": acme, "branch": "main", "auto_deploy": false}) }, "0 0"},
		"a new webhook": {func(r *missedRig) {
			must[WebhookCreateOut](r.svcRig, "webhooks.create", m{"service": "p/web", "provider": "gitea"})
		}, "0 0"},
		"the webhook deleted": {func(r *missedRig) { must[WebhookOut](r.svcRig, "webhooks.delete", m{"service": "p/web"}) }, "0 0"},
		"the webhook moved": {func(r *missedRig) {
			r.createGit("new", m{"git": m{"repo_url": acme, "branch": "main"}})
			r.sql(`UPDATE webhooks SET service_id = (SELECT id FROM services WHERE name = 'new')`)
		}, "0 0"},
	} {
		r := newMissedRig(t)
		r.app("web", acme)
		r.proven()
		c.change(r)
		if got := r.left("web"); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// Plan 0066 E1: an absence of more than 24 hours ends the proofs, judged by the last sign of
// life; so does a clock that went back, and no readable time.
func TestALongAbsenceEndsTheProofs(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		after time.Duration
		want  string
	}{
		"23 hours":          {23 * time.Hour, "1 1"},
		"25 hours":          {25 * time.Hour, "0 1"},
		"9 minutes ahead":   {-9 * time.Minute, "1 1"},
		"11 minutes ahead":  {-11 * time.Minute, "0 1"},
		"right after a use": {0, "1 1"},
	} {
		r := newMissedRig(t)
		r.app("web", acme)
		r.proven()
		r.running()
		if err := EndStaleProofs(ctx, r.st, t.TempDir(), time.Now().Add(c.after)); err != nil {
			t.Fatal(err)
		}
		if got := r.left("web"); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}

	// A start killed right after it, and a second quick one: the proof is already gone.
	r := newMissedRig(t)
	r.app("web", acme)
	r.proven()
	r.running()
	for range 2 {
		if err := EndStaleProofs(ctx, r.st, t.TempDir(), time.Now().Add(48*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got := r.left("web"); got != "0 1" {
			t.Fatalf("%s", got)
		}
	}

	// A time that cannot be read counts as away.
	r = newMissedRig(t)
	r.app("web", acme)
	r.proven()
	if err := jobs.NewStore(r.st, nil).QueueAt(ctx, jobs.KindMissedPushes, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.sql(`UPDATE jobs SET enqueued_at = 'zzz' WHERE kind = 'missed_pushes'`)
	if err := EndStaleProofs(ctx, r.st, t.TempDir(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := r.left("web"); got != "0 1" {
		t.Errorf("unreadable: %s", got)
	}
}

// running writes a sign of life of the running server.
func (r *missedRig) running() {
	r.t.Helper()
	if err := jobs.NewStore(r.st, nil).QueueAt(context.Background(), jobs.KindMissedPushes, time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

// Where no app runs on this server, the daily job is the only sign of life. It was queued a
// day ago: that it has started counts too.
func TestAStartedJobIsASignOfLife(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.proven()
	r.running()
	r.sql(`UPDATE jobs SET enqueued_at = ?, started_at = NULL`, jobs.FormatTime(time.Now().Add(-25*time.Hour)))
	r.sql(`UPDATE jobs SET state = 'running', started_at = ? WHERE kind = 'missed_pushes'`, jobs.FormatTime(time.Now().Add(-time.Hour)))
	before := r.left("web")
	if err := EndStaleProofs(context.Background(), r.st, t.TempDir(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := r.left("web"); got != before || got == "0 1" {
		t.Errorf("before %s, after %s", before, got)
	}
}

// A console command on a stopped server writes the audit log and ends jobs: neither says
// that the server was there.
func TestAConsoleCommandIsNoSignOfLife(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.proven()
	r.running()
	r.sql(`UPDATE jobs SET enqueued_at = ?`, jobs.FormatTime(time.Now().Add(-7*24*time.Hour)))
	now := jobs.FormatTime(time.Now())
	// As reset-login leaves them: audit rows of now (the rig's own actions wrote some) and a
	// job cancelled now.
	r.sql(`UPDATE jobs SET state = 'cancelled', started_at = NULL, finished_at = ?`, now)
	if r.num(`SELECT COUNT(*) FROM audit_log WHERE ts >= '`+time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15")+`'`) == 0 {
		t.Fatal("no console audit row")
	}
	if err := EndStaleProofs(context.Background(), r.st, t.TempDir(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := r.left("web"); got != "0 1" {
		t.Errorf("%s", got)
	}
}

// A start that could not end the proofs goes on to write fresh signs of life, so the next
// one that can ends them whatever the signs say, once.
func TestProofsThatCouldNotBeEndedAreEndedLater(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.proven()
	r.running()
	data := t.TempDir()
	cut, cancel := context.WithCancel(context.Background())
	cancel()
	if err := EndStaleProofs(cut, r.st, data, time.Now()); err == nil {
		t.Fatal("the write did not fail")
	}
	if got := r.left("web"); got != "1 1" {
		t.Fatalf("%s", got)
	}
	for i, want := range []string{"0 1", "1 1"} {
		if err := EndStaleProofs(context.Background(), r.st, data, time.Now()); err != nil {
			t.Fatal(err)
		}
		if got := r.left("web"); got != want {
			t.Errorf("start %d: %s, want %s", i+2, got, want)
		}
		r.proven()
		if err := EndStaleProofs(context.Background(), r.st, data, time.Now()); err != nil || r.left("web") != "1 1" {
			t.Errorf("start %d: the mark stayed (%v)", i+2, err)
		}
	}
}

// Plan 0066 E2: a build of a push, and one that is a duplicate, mark the commit as handled; a
// person's build marks nothing. commit_named is 1 only where somebody chose the commit.
func TestAPushThatBuildsIsSeen(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	seen := func() (s, named string) {
		t.Helper()
		if err := r.st.R.QueryRow(`SELECT COALESCE((SELECT seen_sha FROM git_sources), ''), COALESCE((SELECT group_concat(commit_named, '') FROM (SELECT commit_named FROM builds ORDER BY id)), '')`).Scan(&s, &named); err != nil {
			t.Fatal(err)
		}
		return s, named
	}
	must[BuildStartOut](r.svcRig, "builds.start", m{"service": "p/web"})
	must[BuildStartOut](r.svcRig, "builds.start", m{"service": "p/web", "commit": strings.Repeat("a", 40)})
	if s, named := seen(); s != "" || named != "01" {
		t.Fatalf("by hand: %q %q", s, named)
	}
	hook := webhookActorOf("web")
	sha := strings.Repeat("b", 40)
	for _, status := range []string{"queued", "duplicate"} {
		r.sql(`UPDATE git_sources SET seen_sha = NULL`)
		out, err := callAs[BuildStartOut](r.svcRig, hook, "builds.start", m{"service": "p/web", "commit": sha})
		if s, named := seen(); err != nil || out.Status != status || s != sha || named != "010" {
			t.Fatalf("%s: %+v %v %q %q", status, out, err, s, named)
		}
	}
	// A generic webhook may name any commit.
	r.sql(`UPDATE webhooks SET provider = 'generic'`)
	if _, err := callAs[BuildStartOut](r.svcRig, hook, "builds.start", m{"service": "p/web", "commit": strings.Repeat("d", 40)}); err != nil {
		t.Fatal(err)
	}
	if _, named := seen(); named != "0101" {
		t.Errorf("generic: %q", named)
	}
}

// Plan 0066 E2: a refused push is handled too, but a call without a whole commit id must not
// empty what was seen.
func TestARefusedPushIsSeen(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	sha := strings.Repeat("b", 40)
	note := func(commit string) string {
		t.Helper()
		if err := NoteRefusedPush(context.Background(), r.st, "p/web", commit, time.Now()); err != nil {
			t.Fatal(err)
		}
		var s string
		if err := r.st.R.QueryRow(`SELECT COALESCE(seen_sha, '') FROM git_sources`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := note(sha); got != "" {
		t.Fatalf("nothing holds or stops the app: %q", got)
	}
	for _, block := range []string{`restore_hold = 1`, `stopped_at = 'x'`, `locked_at = 'x'`} {
		r.sql(`UPDATE git_sources SET seen_sha = NULL`)
		r.sql(`UPDATE services SET restore_hold = 0, stopped_at = NULL, locked_at = NULL`)
		r.sql(`UPDATE services SET ` + block)
		if got := note(sha); got != sha {
			t.Fatalf("%s: %q", block, got)
		}
		for _, other := range []string{"", "abcdef0", strings.Repeat("B", 40)} {
			if got := note(other); got != sha {
				t.Fatalf("%s, %q: %q", block, other, got)
			}
		}
	}
}

func webhookActorOf(name string) actions.Actor { return actions.WebhookActor("hook:1", "p/"+name) }

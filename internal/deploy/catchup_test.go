package deploy

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" //nolint:gosec // Git's object names
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// fetchAnswer is a fetch answer that holds the one commit.
func fetchAnswer(commit []byte) []byte {
	p := binary.BigEndian.AppendUint32([]byte("PACK"), 2)
	p = binary.BigEndian.AppendUint32(p, 1)
	n := len(commit)
	c := byte(1<<4) | byte(n&15)
	for n >>= 4; n > 0; n >>= 7 {
		p = append(p, c|0x80)
		c = byte(n & 0x7f)
	}
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(commit)
	_ = w.Close()
	p = append(append(append(p, c), z.Bytes()...), make([]byte, sha1.Size)...)
	line := "\x01" + string(p)
	return fmt.Appendf(nil, "000dpackfile\n%04x%s0000", len(line)+4, line)
}

// push makes the host's branch point at a commit with the message and returns its id.
func (h *gitHost) push(message string) string {
	h.commit = []byte("tree " + strings.Repeat("0", 40) + "\n\n" + message + "\n")
	s := sha1.New() //nolint:gosec // Git's object names
	fmt.Fprintf(s, "commit %d\x00", len(h.commit))
	s.Write(h.commit)
	h.sha = hex.EncodeToString(s.Sum(nil))
	return h.sha
}

const (
	liveImage = "serverdock.invalid/s1:b1"
	then      = "2026-01-01T00:00:00.000000000Z"
)

// caughtRig is an app that pushes deploy: live from a push's build, the repository's id
// known and a push received an hour ago; and a newer commit at the host.
func caughtRig(t *testing.T) (*missedRig, string) {
	t.Helper()
	r := newMissedRig(t)
	r.app("web", acme)
	r.sql(`DROP TRIGGER IF EXISTS deploys_snapshot_immutable`)
	r.sql(`UPDATE deploys SET snapshot_json = '{"image_ref":"` + liveImage + `","commit":"` + strings.Repeat("a", 40) + `"}'`)
	r.sql(`INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, commit_named, image_tag, actor_kind, actor_id, created_at)
		VALUES (1, 1, 'succeeded', 'webhook', 'main', '` + strings.Repeat("a", 40) + `', 0, '` + liveImage + `', 'webhook', 'hook:1', '` + then + `')`)
	r.sql(`UPDATE git_sources SET repo_id = '42', push_proven_at = ?`, jobs.FormatTime(time.Now().Add(-time.Hour)))
	return r, r.host.push("fix the thing")
}

// caughtUp counts the builds the look started.
func (r *missedRig) caughtUp() int64 { return r.num(`SELECT COUNT(*) FROM builds WHERE caught_up = 1`) }

func (r *missedRig) state() (s string) {
	r.t.Helper()
	if err := r.st.R.QueryRow(`SELECT COALESCE(seen_sha, '-') || ' ' || (push_proven_at IS NOT NULL) FROM git_sources`).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

func TestAMissedPushIsCaughtUp(t *testing.T) {
	r, sha := caughtRig(t)
	if out := r.check(); out.CaughtUp != 1 {
		t.Fatalf("%+v", out)
	}
	if got := r.state(); got != sha+" 0" {
		t.Fatalf("seen and proof used: %s", got)
	}
	var trigger, commit string
	var named, low int
	var job int64
	if err := r.st.R.QueryRow(`SELECT b.trigger, b.commit_sha, b.commit_named, j.low_priority, j.id FROM builds b JOIN jobs j ON j.id = b.job_id WHERE b.caught_up = 1`).Scan(&trigger, &commit, &named, &low, &job); err != nil {
		t.Fatal(err)
	}
	if trigger != "webhook" || commit != sha || named != 0 || low != 1 {
		t.Fatalf("%s %s named %d low %d", trigger, commit, named, low)
	}
	if got := r.found("web"); got != (PushCheckOut{}) {
		t.Fatalf("a line beside the build: %+v", got)
	}
	if b := must[BuildsListOut](r.svcRig, "builds.list", m{"service": "p/web"}).Builds[0]; !b.CaughtUp {
		t.Fatalf("not labelled: %+v", b)
	}
	if err := r.runJob(job); err != nil {
		t.Fatal(err)
	}
	if n := r.num(`SELECT COUNT(*) FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE j.low_priority = 1`); n != 1 {
		t.Fatalf("%d deploys of low priority", n)
	}
	// Each commit is tried once at most, also after a proof of a later push.
	r.sql(`UPDATE git_sources SET push_proven_at = ?`, jobs.FormatTime(time.Now()))
	if out := r.check(); out.CaughtUp != 0 {
		t.Fatalf("again: %+v", out)
	}
}

// Every row of E3 that does not build: nothing is queued, and what it says of the commit.
func TestWhatIsNotCaughtUp(t *testing.T) {
	snapshot := func(image string) string {
		return `UPDATE deploys SET snapshot_json = '{"image_ref":"` + image + `"}'`
	}
	deploy := func(kind, status, image string) string {
		return `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, 2, '` + kind + `', '{"image_ref":"` + image + `"}', '` + status + `', 'user', '1', '` + then + `')`
	}
	build := func(source, ref string, named int) string {
		return fmt.Sprintf(`INSERT INTO builds(service_id, number, status, trigger, source, ref, commit_named, actor_kind, actor_id, created_at) VALUES (1, 2, 'failed', 'user', '%s', '%s', %d, 'user', '1', '%s')`, source, ref, named, then)
	}
	const shown, hidden = true, false
	for name, c := range map[string]struct {
		change      func(r *missedRig, sha string)
		line        bool
		seen, again bool
	}{
		"no proof": {change: sqlStep(`UPDATE git_sources SET push_proven_at = NULL`), line: shown},
		"a proof of 31 days": {change: func(r *missedRig, _ string) {
			r.sql(`UPDATE git_sources SET push_proven_at = ?`, jobs.FormatTime(time.Now().Add(-31*24*time.Hour)))
		}, line: shown},
		"a start that could not judge its absence": {change: func(r *missedRig, _ string) { r.e.NoCatchUp = true }, line: shown},
		"no id known":                 {change: sqlStep(`UPDATE git_sources SET repo_id = NULL`), line: shown},
		"id not shown":                {change: func(r *missedRig, _ string) { r.host.id = 0 }, line: shown},
		"another repository":          {change: func(r *missedRig, _ string) { r.host.id = 7 }, line: hidden},
		"the commit was handled":      {change: func(r *missedRig, sha string) { r.sql(`UPDATE git_sources SET seen_sha = ?`, sha) }, line: hidden, seen: true},
		"a build of the commit":       {change: func(r *missedRig, sha string) { r.sql(`UPDATE builds SET commit_sha = ?`, sha) }, line: hidden},
		"rolled back":                 {change: sqlStep(deploy("rollback", "succeeded", liveImage)), line: shown},
		"a failed rollback":           {change: sqlStep(deploy("rollback", "failed", liveImage)), line: shown},
		"an image":                    {change: sqlStep(snapshot("nginx:1")), line: shown},
		"a promoted version":          {change: sqlStep(snapshot("serverdock.invalid/s9:b1")), line: shown},
		"a sent folder":               {change: sqlStep(build("upload", "main", 0)), line: shown},
		"a named commit":              {change: sqlStep(build("git", "main", 1)), line: shown},
		"another branch was built":    {change: sqlStep(build("git", "side", 0)), line: shown},
		"a build from before this":    {change: sqlStep(`UPDATE builds SET commit_named = NULL`), line: shown},
		"the rows are gone":           {change: sqlStep(`DELETE FROM builds`), line: shown},
		"its server is away":          {change: sqlStep(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('far', 'pending', 'x', 'x'); DROP TRIGGER projects_server_fixed; UPDATE projects SET server_name = 'far'`), line: shown, again: true},
		"the message is not readable": {change: func(r *missedRig, _ string) { r.host.commit = []byte("other") }, line: shown},
		"asks for no build":           {change: func(r *missedRig, _ string) { r.host.push("docs [skip ci]") }, line: hidden, seen: true},
		"stopped":                     {change: sqlStep(`UPDATE services SET stopped_at = 'x', stop_job_id = 999999`), line: hidden, seen: true},
		"held by a restore":           {change: sqlStep(`UPDATE services SET restore_hold = 1`), line: hidden, seen: true},
		"locked":                      {change: sqlStep(`UPDATE services SET locked_at = 'x'`), line: hidden, seen: true},
	} {
		r, sha := caughtRig(t)
		c.change(r, sha)
		sha = r.host.sha
		apps, err := r.e.watchedApps(context.Background())
		if err != nil || len(apps) != 1 {
			t.Fatal(name, apps, err)
		}
		if out := r.check(); out.CaughtUp != 0 || r.caughtUp() != 0 {
			t.Errorf("%s: %+v", name, out)
		}
		if got := r.found("web"); (got.Commit != "") != c.line {
			t.Errorf("%s: %+v", name, got)
		}
		var seen string
		_ = r.st.R.QueryRow(`SELECT COALESCE(seen_sha, '') FROM git_sources`).Scan(&seen)
		if (seen == sha) != c.seen {
			t.Errorf("%s: seen %q", name, seen)
		}
		if c.again {
			queued, again, err := r.e.catchUp(context.Background(), r.e.GitHTTP, mustRepo(t, acme), apps[0], repoAnswer{}, sha, "t")
			if queued || !again || err != nil {
				t.Errorf("%s: %v %v %v", name, queued, again, err)
			}
		}
	}
}

func sqlStep(q string) func(*missedRig, string) {
	return func(r *missedRig, _ string) { r.sql(q) }
}

// A build or a deploy that is under way is not stopped, and the app is looked at again.
func TestWorkUnderWayIsNotStopped(t *testing.T) {
	r, _ := caughtRig(t)
	q := must[BuildStartOut](r.svcRig, "builds.start", m{"service": "p/web"})
	apps, err := r.e.watchedApps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, again, err := r.e.catchUp(context.Background(), r.e.GitHTTP, mustRepo(t, acme), apps[0], repoAnswer{}, r.host.sha, "t")
	if !again || err != nil || r.caughtUp() != 0 || r.num(`SELECT COUNT(*) FROM jobs WHERE state = 'queued' AND kind = 'build'`) != 1 || q.Status != "queued" {
		t.Fatalf("%v %v", again, err)
	}
}

// The round's time running out while an app is judged is no failure of the run: the app is
// looked at again in the second round.
func TestTheEndOfTheRoundsTimeAsksAgain(t *testing.T) {
	r, sha := caughtRig(t)
	apps, err := r.e.watchedApps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	over, cancel := context.WithCancel(context.Background())
	cancel()
	queued, again, err := r.e.catchUp(over, r.e.GitHTTP, mustRepo(t, acme), apps[0], repoAnswer{}, sha, "t")
	if queued || !again || err != nil || r.caughtUp() != 0 {
		t.Fatalf("%v %v %v", queued, again, err)
	}
}

// What changes between judging and queuing is asked again with the write: nothing is queued
// and nothing written.
func TestWhatChangesBeforeTheQueuingStopsIt(t *testing.T) {
	for name, change := range map[string]string{
		"a warning":          `UPDATE git_sources SET repo_warning = 'other'`,
		"another id":         `UPDATE git_sources SET repo_id = '7'`,
		"a push arrived":     `UPDATE git_sources SET push_proven_at = '2999-01-01T00:00:00.000000000Z'`,
		"the switch":         `UPDATE git_sources SET auto_deploy = 0`,
		"the branch":         `UPDATE git_sources SET branch = 'next'`,
		"rolled back":        `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, 2, 'rollback', '{}', 'queued', 'user', '1', '` + then + `')`,
		"a deploy is queued": `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at) VALUES ('deploy', 'service:1', 'queued', 'user', '1', 'x', 'x', '{}', 'x', 60, 'x')`,
		"stopped in between": `UPDATE services SET stopped_at = 'x', stop_job_id = 999999`,
		"locked in between":  `UPDATE services SET locked_at = 'x'`,
	} {
		r, _ := caughtRig(t)
		r.host.onFetch = func() { r.sql(change) }
		if out := r.check(); out.CaughtUp != 0 || r.caughtUp() != 0 {
			t.Errorf("%s: %+v", name, out)
		}
		var used bool
		if err := r.st.R.QueryRow(`SELECT push_proven_at IS NULL AND auto_deploy = 1 AND branch = 'main' FROM git_sources`).Scan(&used); err != nil || used {
			t.Errorf("%s: the proof was used up (%v)", name, err)
		}
	}
}

// E4 again with the deploy: a version chosen while the build waits or runs stays.
func TestAVersionChosenWhileItBuildsStays(t *testing.T) {
	rollback := `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, 2, 'rollback', '{"image_ref":"` + liveImage + `"}', 'succeeded', 'user', '1', '` + then + `')`
	for name, whileItRuns := range map[string]bool{"while it waits": false, "while it runs": true} {
		r, _ := caughtRig(t)
		r.check()
		var job int64
		if err := r.st.R.QueryRow(`SELECT job_id FROM builds WHERE caught_up = 1`).Scan(&job); err != nil {
			t.Fatal(name, err)
		}
		if whileItRuns {
			r.fb.during = func() { r.sql(rollback) }
		} else {
			r.sql(rollback)
		}
		r.sql(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
		_ = r.runJob(job)
		var status, reason string
		if err := r.st.R.QueryRow(`SELECT status, COALESCE(reason, '') FROM builds WHERE caught_up = 1`).Scan(&status, &reason); err != nil {
			t.Fatal(err)
		}
		if status != "failed" || reason != chosenAnother || r.num(`SELECT COUNT(*) FROM deploys`) != 2 {
			t.Errorf("%s: %s %q", name, status, reason)
		}
	}
}

func mustRepo(t *testing.T, raw string) build.Repo {
	t.Helper()
	repo, err := build.ParseRepoURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// One second round a start, five minutes later, for what could not be judged; it finds a
// push that was missed in between.
func TestOneSecondRoundForWhatCouldNotBeJudged(t *testing.T) {
	r, _ := caughtRig(t)
	var at []time.Time
	r.e.Again = func(_ context.Context, when time.Time) error { at = append(at, when); return nil }
	r.host.down = "git.example.com"
	start := time.Now()
	r.check()
	if len(at) != 1 || at[0].Sub(start) < secondRound-time.Second || at[0].Sub(start) > secondRound+time.Minute {
		t.Fatalf("%v", at)
	}
	// Still down: no third round.
	r.check()
	if len(at) != 1 {
		t.Fatalf("%v", at)
	}
	r.host.down = ""
	sha := r.host.push("pushed between the rounds")
	if out := r.check(); out.CaughtUp != 1 || r.state() != sha+" 0" {
		t.Fatalf("%+v %s", out, r.state())
	}
}

// A round in which everything could be judged has no second one.
func TestNoSecondRoundWithoutAReason(t *testing.T) {
	r, _ := caughtRig(t)
	r.e.Again = func(context.Context, time.Time) error { t.Fatal("queued again"); return nil }
	r.check()
}

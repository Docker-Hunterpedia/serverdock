package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// dockerLike reads as Docker and the agent do: whole seconds for since and until, both
// included, and only the last lines.
type dockerLike struct {
	aiSource
	logs map[string][]aiLine
}

func (s *dockerLike) LogsWindow(_ context.Context, c string, n int, w agent.LogWindow) (io.ReadCloser, error) {
	s.wins = append(s.wins, w)
	var out []string
	for _, l := range s.logs[c] {
		if (w.Since != 0 && l.at.Before(time.Unix(w.Since, 0))) || (w.Until != 0 && l.at.After(time.Unix(w.Until, 0))) {
			continue
		}
		out = append(out, l.at.Format("2006-01-02T15:04:05.000000000Z")+" "+l.text+"\n")
	}
	return io.NopCloser(strings.NewReader(strings.Join(out[max(0, len(out)-n):], ""))), nil
}

var reachBase = time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)

// every makes n lines, the first at reachBase+from.
func every(n int, from, step time.Duration, word string) []aiLine {
	lines := make([]aiLine, n)
	for i := range lines {
		lines[i] = aiLine{at: reachBase.Add(from + time.Duration(i)*step), text: fmt.Sprintf("%s %d", word, i)}
	}
	return lines
}

func dockerRig(t *testing.T) (*aiRig, *dockerLike) {
	t.Helper()
	r := newAIRig(t)
	src := &dockerLike{logs: map[string][]aiLine{}}
	r.l.Src = src
	return r, src
}

var aiWorker = strings.Repeat("b", 64)

// A container that reached its limit says so, and "back to" is not an older line of another.
func TestAIBackToIsOfTheContainerThatWasCut(t *testing.T) {
	r, src := dockerRig(t)
	src.logs[r.web] = append([]aiLine{{at: reachBase, text: "ERROR boom"}}, every(3000, time.Minute, time.Millisecond, "ok")...)
	src.logs[aiWorker] = every(3, -time.Hour, time.Second, "idle")
	out := r.search(t, "", "ERROR")
	oldest := reachBase.Add(time.Minute + 2001*time.Millisecond) // 1,000 lines, the first left out
	if !out.Back.Equal(oldest) || !strings.Contains(all(out), "web web.1: only its newest 1,000 lines were read, back to 2026-12-23T14:01:02.001000000Z.") || strings.Contains(all(out), "worker worker.1: only") {
		t.Errorf("back %v: %q", out.Back, all(out))
	}
	// No container cut: the oldest line of all.
	src.logs[r.web] = every(3, 0, time.Second, "ok")
	if out := r.search(t, "", "ERROR"); !out.Back.Equal(reachBase.Add(-time.Hour+time.Second)) || strings.Contains(all(out), "only its newest") {
		t.Errorf("back %v: %q", out.Back, all(out))
	}
}

// What the agent cuts by bytes is said too.
func TestAIBackToAfterTheAgentsByteLimit(t *testing.T) {
	r := newAIRig(t)
	r.src.out[r.web] = stamped(strings.Fields(strings.Repeat(strings.Repeat("w-", 20_000)+" ", 25))...)
	out, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Until: reachBase.Add(time.Hour)})
	if err != nil || !strings.Contains(all(out), "web web.1: only its newest 1 MiB was read, back to ") {
		t.Errorf("%.400s %v", all(out), err)
	}
}

// Paging back with the stamp of the oldest line given reaches every line, but the first of
// all, which every read leaves out.
func TestAIPagingBackLosesNoLines(t *testing.T) {
	r, src := dockerRig(t)
	var log []aiLine
	for i := range 30 { // 1,500 lines in bursts of 50 within a third of a second
		log = append(log, every(50, time.Duration(i)*1700*time.Millisecond, 7*time.Millisecond, fmt.Sprintf("burst%d", i))...)
	}
	src.logs[r.web] = log
	seen := map[string]bool{}
	var until time.Time
	for pages := 0; pages < 20; pages++ {
		out, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Until: until})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Lines) == 0 {
			break
		}
		for _, l := range out.Lines {
			seen[l] = true
		}
		f := strings.Fields(out.Lines[0])
		if until, err = time.Parse(time.RFC3339, f[2]); err != nil {
			t.Fatal(out.Lines[0], err)
		}
	}
	if len(seen) != len(log)-1 {
		t.Errorf("%d of %d lines", len(seen), len(log))
	}
}

// Only lines from since on and before until are searched, to the line's own time.
func TestAISinceAndUntilToTheLinesOwnTime(t *testing.T) {
	r, src := dockerRig(t)
	src.logs[r.web] = append([]aiLine{{at: reachBase, text: "first"}}, every(10, 100*time.Millisecond, 100*time.Millisecond, "line")...)
	out, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Since: reachBase.Add(300 * time.Millisecond), Until: reachBase.Add(600 * time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"web web.1 2026-12-23T14:00:00.300000000Z line 2", "web web.1 2026-12-23T14:00:00.400000000Z line 3", "web web.1 2026-12-23T14:00:00.500000000Z line 4"}
	if fmt.Sprint(out.Lines) != fmt.Sprint(want) {
		t.Errorf("%q", out.Lines)
	}
	if w := src.wins[0]; w.Since != reachBase.Unix() || w.Until != reachBase.Unix()+1 {
		t.Errorf("the agent was asked %+v", w)
	}
}

func TestAISearchSaysThatTheWindowLiesBeforeTheLiveVersion(t *testing.T) {
	r, src := dockerRig(t)
	mustExec(t, r.l.DB, `UPDATE deploys SET started_at = ?`, reachBase.Format(time.RFC3339))
	src.logs[r.web] = every(3, time.Second, time.Second, "ok")
	note := "web was deployed at 2026-12-23T14:00:00Z; the output of the version before is not here."
	for name, c := range map[string]struct {
		in   AISearch
		says bool
	}{
		"since before":          {AISearch{Since: reachBase.Add(-time.Minute)}, true},
		"since after":           {AISearch{Since: reachBase.Add(time.Minute)}, false},
		"the 15 minutes before": {AISearch{Until: reachBase.Add(time.Minute)}, true},
		"until long after":      {AISearch{Until: reachBase.Add(time.Hour)}, false},
		"now":                   {AISearch{}, false},
	} {
		c.in.Project, c.in.App = "p", "web"
		out, err := r.l.AISearch(context.Background(), c.in)
		if err != nil || strings.Contains(all(out), note) != c.says {
			t.Errorf("%s: %q %v", name, all(out), err)
		}
	}
}

func TestAINotesSayWhyThereAreNoLines(t *testing.T) {
	r := newAIRig(t)
	// One chatty container: the note names it.
	r.src.out[r.web] = agent.LogWindowFullLine + "\n"
	ask := func(app string) string {
		out, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: app, Until: reachBase})
		if err != nil {
			t.Fatal(err)
		}
		return all(out)
	}
	if got := ask(""); !strings.Contains(got, "Too much output before that time in web web.1. Choose a later start, or name one app.") {
		t.Errorf("%q", got)
	}
	if got := ask("web"); !strings.Contains(got, "in web web.1. Choose a later start.") || strings.Contains(got, "name one app") {
		t.Errorf("%q", got)
	}
	// The only line of a container is left out, and said to be.
	r.src.out[r.web] = ""
	r.src.out[aiWorker] = ""
	if got := all(r.search(t, "web", "")); !strings.Contains(got, "web web.1: the only line read was left out, so nothing of it is shown here. The live output in the panel shows it.") {
		t.Errorf("%q", got)
	}
	r.src.out[r.web] = stamped("two")
	if got := all(r.search(t, "web", "")); strings.Contains(got, "the only line read") {
		t.Errorf("%q", got)
	}
}

// Without times the lines stand container by container, and the answer says what that means.
func TestAIMoreLinesWithoutTimes(t *testing.T) {
	r := newAIRig(t)
	r.src.old = true
	for _, id := range []string{r.web, aiWorker} {
		r.src.out[id] = stamped(strings.Fields(strings.Repeat("line ", 250))...)
	}
	got := all(r.search(t, "", ""))
	if !strings.Contains(got, "These lines have no times: they stand container by container, and some containers may be missing. Name one app.") || strings.Contains(got, "only the newest are given") {
		t.Errorf("%.600s", got[len(got)-600:])
	}
}

func TestAIDeployLogSaysThatOnlyTheEndIsGiven(t *testing.T) {
	r := newAIRig(t)
	long := &AILogs{}
	lines := make([]aiLine, aiMaxLines+1)
	r.l.aiGive(t.Context(), lines, redact.ForSecrets(aiOwn), "", long)
	if len(long.Notes) != 1 || long.Notes[0] != aiDeployMore {
		t.Errorf("%q", long.Notes)
	}
}

// ailogs reading: the live version only, the order over containers, another server's own
// source, and its lease.
func TestAISearchReadsTheLiveVersionInOrder(t *testing.T) {
	r, src := dockerRig(t)
	var svc int64
	if err := r.l.DB.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	old := addDeploy(t, r.l.DB, svc, 2, "superseded", "10.250.0.9")
	r.l.Routes.Track(Container{ID: strings.Repeat("e", 64), Service: svc, Deploy: old, State: StateRunning, IP: "10.250.0.9"})
	src.logs[strings.Repeat("e", 64)] = every(3, 0, time.Second, "before")
	src.logs[r.web] = every(3, 0, 2*time.Second, "web")
	src.logs[aiWorker] = every(3, time.Second, 2*time.Second, "worker")
	out := r.search(t, "", "")
	var got []string
	for _, l := range out.Lines {
		f := strings.Fields(l)
		got = append(got, f[3]+f[4])
	}
	if want := "[web1 worker1 web2 worker2]"; fmt.Sprint(got) != want || out.Containers != 2 || !out.Back.Equal(reachBase.Add(2*time.Second)) {
		t.Errorf("%v of %d, back %v", got, out.Containers, out.Back)
	}
}

func TestAISearchOfAnotherServerUsesItsSourceAndEndsItsLease(t *testing.T) {
	r, local := dockerRig(t)
	mustExec(t, r.l.DB, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, r.l.DB, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, r.l.DB, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	remote := &dockerLike{logs: map[string][]aiLine{r.web: every(2, 0, time.Second, "remote")}}
	fs := &viewServers{routes: r.l.Routes, src: remote}
	r.l.Servers = fs
	out := r.search(t, "web", "")
	if !out.Remote || len(out.Lines) != 1 || len(local.wins) != 0 || len(remote.wins) != 1 || fs.released != 1 {
		t.Errorf("%+v: local %d, remote %d, released %d", out, len(local.wins), len(remote.wins), fs.released)
	}
}

type viewServers struct {
	routes   *Routes
	src      LiveLogSource
	released int
}

func (f *viewServers) LogView(context.Context, string) (*Routes, LiveLogSource, func(), error) {
	return f.routes, f.src, func() { f.released++ }, nil
}

type failingSrc struct {
	aiSource
	err error
}

func (s *failingSrc) LogsWindow(context.Context, string, int, agent.LogWindow) (io.ReadCloser, error) {
	return nil, s.err
}

func TestAINotesOfWhatWasNotRead(t *testing.T) {
	r := newAIRig(t)
	r.l.Src = &failingSrc{err: errors.New("broken")}
	if got := all(r.search(t, "web", "")); !strings.Contains(got, "web web.1 was not read: the agent did not answer.") {
		t.Errorf("%q", got)
	}
	r.l.Src = &failingSrc{err: hub.ErrAgentConnecting}
	if _, err := r.l.AISearch(context.Background(), AISearch{Project: "p"}); !errors.Is(err, actions.ErrUnavailable) || !strings.Contains(err.Error(), "just connected") {
		t.Errorf("%v", err)
	}
	r.l.Src = r.src
	mustExec(t, r.l.DB, `UPDATE services SET active_deploy_id = NULL WHERE name = 'web'`)
	mustExec(t, r.l.DB, `UPDATE services SET static_json = '{}' WHERE name = 'worker'`)
	got := all(r.search(t, "", ""))
	for _, want := range []string{"web has no container to read.", "worker is a static site: it has no output."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing: %q", want, got)
		}
	}
}

func TestAIDeployLogSaysThatItWasCut(t *testing.T) {
	r := newAIRig(t)
	r.l.Deploys = &DeployLogs{Root: filepath.Join(t.TempDir(), "deploy-logs"), DB: r.l.DB, Secrets: noSecrets, Log: slog.New(slog.DiscardHandler),
		Src: &aiSource{out: map[string]string{r.web: strings.Repeat(strings.Repeat("Zz9short ", 400)+"\n", 900)}}}
	var d int64
	if err := r.l.DB.R.QueryRow(`SELECT active_deploy_id FROM services WHERE name = 'web'`).Scan(&d); err != nil {
		t.Fatal(err)
	}
	if err := r.l.Deploys.Keep(context.Background(), d, r.web); err != nil {
		t.Fatal(err)
	}
	// The kept text grows past the cap when the reader's values are taken out.
	r.l.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return redact.ForSecrets("Zz9short"), nil }
	out, err := r.l.AIDeployLog(context.Background(), "p", "web", 1)
	if err != nil || !strings.Contains(all(out), "The kept log was cut at 1 MiB.") {
		t.Errorf("%.300q %v", all(out), err)
	}
}

// reachTrace is a request that ran for three seconds and ended at at+3s.
func reachTrace(t *testing.T, r *reqRig) (string, time.Time) {
	t.Helper()
	r.live.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return redact.New(logSecret), nil }
	at := time.Now().Add(-time.Minute).Truncate(time.Second).UTC()
	id := fmt.Sprintf("%08x", at.Unix()) + strings.Repeat("f", 24)
	r.write(r.svc, reqlog.Entry{ID: id, Time: at.Add(3 * time.Second).UnixMilli(), Millis: 3000, Method: "GET", Domain: "shop.example.com", Status: 502, Path: "/", Via: "direct"})
	return id, at
}

func TestAITraceReadsAroundTheRequest(t *testing.T) {
	r := newReqRig(t)
	id, at := reachTrace(t, r)
	web := strings.Repeat("c", 64)
	line := func(d time.Duration, text string) aiLine { return aiLine{at: at.Add(d), text: text} }
	src := &dockerLike{logs: map[string][]aiLine{web: {line(-time.Hour, "x"), line(-1500*time.Millisecond, "before it"), line(-time.Second, "got "+id), line(time.Minute, "later "+id)}}}
	src.logs[web] = append(src.logs[web], every(2000, time.Since(reachBase)+time.Hour, time.Millisecond, "noise")...)
	r.live.Src = src
	out, err := r.live.AITrace(context.Background(), []string{"p"}, id)
	if err != nil {
		t.Fatal(err)
	}
	if w := src.wins[0]; w.Since != at.Unix()-2 || w.Until != at.Unix()+5 {
		t.Errorf("the agent was asked %+v, the request was at %d", w, at.Unix())
	}
	if len(src.wins) != 1 || len(out.Lines) != 2 || !strings.Contains(out.Lines[1], "got "+id) {
		t.Errorf("%d reads: %q", len(src.wins), all(out))
	}
}

// Without a window, or when it holds too much, the newest lines are read, and that is said.
func TestAITraceFallsBackToTheNewestLines(t *testing.T) {
	note := "The output around the time of the request could not be read, so only the newest output was searched."
	r := newReqRig(t)
	id, _ := reachTrace(t, r)
	r.output = outputSrc("first\nhandling " + id + "\n") // an agent without logs/1
	out, err := r.live.AITrace(context.Background(), []string{"p"}, id)
	if err != nil || len(out.Lines) != 2 || !strings.Contains(all(out), note) {
		t.Errorf("an old agent: %q %v", all(out), err)
	}
	src := &fullWindow{aiSource: aiSource{out: map[string]string{strings.Repeat("c", 64): stamped("handling " + id)}}}
	r.live.Src = src
	out, err = r.live.AITrace(context.Background(), []string{"p"}, id)
	if err != nil || len(out.Lines) != 2 || !strings.Contains(all(out), note) || strings.Contains(all(out), "Too much output") || out.Containers != 1 {
		t.Errorf("a full window: %d containers, %q %v", out.Containers, all(out), err)
	}
	if len(src.wins) != 2 || src.wins[1] != (agent.LogWindow{Timestamps: true}) {
		t.Errorf("%+v", src.wins)
	}
}

type fullWindow struct{ aiSource }

func (s *fullWindow) LogsWindow(ctx context.Context, c string, n int, w agent.LogWindow) (io.ReadCloser, error) {
	if w.Until != 0 {
		s.wins = append(s.wins, w)
		return io.NopCloser(strings.NewReader(agent.LogWindowFullLine + "\n")), nil
	}
	return s.aiSource.LogsWindow(ctx, c, n, w)
}

func TestAITraceNamesTheAppsWithoutARequestLog(t *testing.T) {
	r := newReqRig(t)
	r.live.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return redact.New(logSecret), nil }
	addService(t, r.st, "quiet")
	bad := addService(t, r.st, "bad")
	mustExec(t, r.st, `INSERT INTO app_guard(service_id, log_mode, log_days, created_at, updated_at) VALUES (?, 'errors', 7, 1, 1)`, bad)
	_, err := r.live.AITrace(context.Background(), []string{"p"}, strings.Repeat("9", 32))
	want := "no request with this ID in the projects of this token. No request log is kept for p/quiet. Only requests that failed are logged for p/bad."
	if !errors.Is(err, actions.ErrNotFound) || err == nil || err.Error() != want {
		t.Errorf("%v", err)
	}
	// Another project's apps are not named.
	_, err = r.live.AITrace(context.Background(), []string{"q"}, strings.Repeat("9", 32))
	if err == nil || strings.Contains(err.Error(), "p/") {
		t.Errorf("%v", err)
	}
}

// The trace starts at the ID's time: a line logged long before it is not the request's.
func TestAITraceStartsAtTheIDsTime(t *testing.T) {
	r := newReqRig(t)
	id, at := reachTrace(t, r)
	early := fmt.Sprintf("%08x", at.Add(time.Hour).Unix()) + strings.Repeat("a", 24)
	r.write(r.svc, reqlog.Entry{ID: early, Time: at.UnixMilli(), Method: "GET", Domain: "shop.example.com", Status: 200, Path: "/", Via: "direct"})
	if _, err := r.live.AITrace(context.Background(), []string{"p"}, early); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("a line from before the ID was made: %v", err)
	}
	r.output = outputSrc("")
	if out, err := r.live.AITrace(context.Background(), []string{"p"}, id); err != nil || len(out.Lines) == 0 {
		t.Errorf("%+v %v", out, err)
	}
}

// A request log that could not be cleaned is said not to be read, and an app without a log
// is not looked at.
func TestAITraceWithoutTheSecretsReadsNoRequestLog(t *testing.T) {
	r := newReqRig(t)
	addService(t, r.st, "quiet")
	r.live.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }
	out, err := r.live.AITrace(context.Background(), []string{"p"}, strings.Repeat("9", 32))
	got := all(out)
	if err != nil || len(out.Lines) != 0 || !strings.Contains(got, "The request logs of p were not read. "+aiNoSecrets) || strings.Contains(got, "log of p/quiet was not") {
		t.Errorf("%q %v", got, err)
	}
}

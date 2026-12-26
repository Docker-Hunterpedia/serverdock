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

const (
	aiOwn       = "OwnSecretValue-123"
	aiNeighbour = "NeighbourSecret-456"
	aiStampText = "2026-12-23T14:02:00.000000000Z "
)

// aiSource is this server's agent: each container's output, with Docker's times.
type aiSource struct {
	out  map[string]string
	wins []agent.LogWindow
	old  bool // an agent without logs/1
}

func (s *aiSource) LogsWindow(_ context.Context, c string, _ int, w agent.LogWindow) (io.ReadCloser, error) {
	s.wins = append(s.wins, w)
	if s.old {
		return nil, hub.ErrNoPastLogs
	}
	// A read begins with a line that is always left out.
	return io.NopCloser(strings.NewReader(aiStampText + "the end of a longer line\n" + s.out[c])), nil
}
func (s *aiSource) LogsOnce(_ context.Context, c string, _ int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("the end of a longer line\n" + strings.ReplaceAll(s.out[c], aiStampText, ""))), nil
}
func (s *aiSource) Logs(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return s.LogsOnce(ctx, c, n)
}

func stamped(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(aiStampText + l + "\n")
	}
	return b.String()
}

type aiRig struct {
	l   *LiveLogs
	src *aiSource
	web string
}

// newAIRig is a project "p" with the apps web and worker, each with a running container.
func newAIRig(t testing.TB) *aiRig {
	t.Helper()
	st := openStore(t)
	routes := NewRoutes(st, &fakeProxy{}, nil)
	ids := map[string]string{"web": strings.Repeat("a", 64), "worker": strings.Repeat("b", 64)}
	for i, name := range []string{"web", "worker"} {
		svc := addService(t, st, name)
		ip := []string{"10.250.0.2", "10.250.0.3"}[i]
		d := addDeploy(t, st, svc, 1, "succeeded", ip)
		mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
		routes.Track(Container{ID: ids[name], Service: svc, Deploy: d, State: StateRunning, IP: ip})
	}
	src := &aiSource{out: map[string]string{}}
	rd := redact.ForSecrets(aiOwn, aiNeighbour)
	l := &LiveLogs{DB: st, Routes: routes, Src: src,
		Secrets:        func(context.Context, int64) (*redact.Redactor, error) { return rd, nil },
		ProjectSecrets: func(context.Context, string) (*redact.Redactor, error) { return rd, nil }}
	return &aiRig{l: l, src: src, web: ids["web"]}
}

func (r *aiRig) search(t *testing.T, app, text string) AILogs {
	t.Helper()
	out, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: app, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func all(o AILogs) string { return strings.Join(o.Lines, "\n") + "\n" + strings.Join(o.Notes, "\n") }

func TestAISearchRemovesSecretsAndAddresses(t *testing.T) {
	r := newAIRig(t)
	r.src.out[r.web] = stamped(
		"own "+aiOwn+" neighbour "+aiNeighbour,
		"login by someone@example.com from 203.0.113.9:5432 and [2001:db8::17]:80, then fe80::1: refused",
		"a coloured \x1b[31mOwnSecret\x1b[0mValue-123 secret",
		"std::fmt at 12:30:45 keeps version 1.2 and aa:bb:cc:dd:ee:ff",
	)
	out := r.search(t, "web", "")
	got := all(out)
	for _, leak := range []string{aiOwn, aiNeighbour, "someone@", "203.0.113.9", "2001:db8", "fe80::1"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q left the server:\n%s", leak, got)
		}
	}
	for _, kept := range []string{"web web.1 2026-12-23T14:02:00.000000000Z own [redacted]", "[email] from [address]:5432", "[[address]]:80", "[address]: refused", "std::fmt at 12:30:45 keeps version 1.2 and aa:bb:cc:dd:ee:ff"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q is missing:\n%s", kept, got)
		}
	}
	if out.Read != 4 || out.Containers != 1 || out.Back.IsZero() {
		t.Errorf("%+v", out)
	}
}

// A secret that stands across a cut, or across the parts Docker makes of a long line, is
// removed whole, for AI clients and in the panel.
func TestAISearchCutsAfterItRemoves(t *testing.T) {
	r := newAIRig(t)
	split := strings.Repeat("x", dockerPartial-7)
	r.src.out[r.web] = stamped(
		strings.Repeat("x", aiLineCut-5)+aiOwn,
		strings.Repeat("y", MaxLogLine-5)+aiOwn,
		split+aiOwn[:7]+aiStampText+aiOwn[7:],
	)
	got := all(r.search(t, "web", ""))
	if strings.Contains(got, aiOwn[:4]) {
		t.Errorf("a part of a secret left:\n%.300s", got)
	}
	rc, clean, err := r.l.Open(context.Background(), "p/web", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if s := clean(strings.Repeat("y", MaxLogLine-5) + aiOwn); strings.Contains(s, aiOwn[:4]) {
		t.Errorf("the panel cut before it removed: %q", s[len(s)-20:])
	}
}

func TestAISearchDropsKeysAndLongBase64(t *testing.T) {
	r := newAIRig(t)
	body := strings.Repeat("Ab1+", 16)
	r.src.out[r.web] = stamped(
		"MIIEshortTailOfAKey", // the start of its block was before the read
		"-----END RSA PRIVATE KEY-----",
		"before",
		body,
		"-----BEGIN PRIVATE KEY-----",
		"short",
		"and more of it, with words",
	)
	out := r.search(t, "web", "")
	if len(out.Lines) != 1 || !strings.HasSuffix(out.Lines[0], " before") {
		t.Errorf("%q", out.Lines)
	}
}

// A search cannot confirm a secret: the answer to one is the answer to a text that is not there.
func TestAISearchCannotFindWhatWasRemoved(t *testing.T) {
	r := newAIRig(t)
	r.src.out[r.web] = stamped("key="+aiOwn+" for a@example.com at 10.0.0.1", "quiet")
	absent := r.search(t, "web", "zzzzzz")
	for _, text := range []string{aiOwn, aiOwn[:6], "a@example.com", "10.0.0.1", "[redacted]", "redacted", "[email]", "[address]", `key=a.*|\[redacted\]`, "key=[redacted]", "key=Own"} {
		got := r.search(t, "web", text)
		if all(got) != all(absent) || got.Read != absent.Read || len(got.Lines) != 0 {
			t.Errorf("%q: %q", text, all(got))
		}
	}
	if got := r.search(t, "web", "KEY="); len(got.Lines) != 1 {
		t.Errorf("a text beside the secret: %q", all(got))
	}
}

func TestAISearchIsBounded(t *testing.T) {
	r := newAIRig(t)
	var lines []string
	for range 600 {
		lines = append(lines, "line "+strings.Repeat("z", 100))
	}
	r.src.out[r.web] = stamped(lines...) + stamped(strings.Repeat("l", aiLongLine+1), "newest") + aiStampText + "cut off mid " + aiOwn[:8]
	out := r.search(t, "web", "")
	got := all(out)
	if len(out.Lines) != aiMaxLines || !strings.HasSuffix(out.Lines[len(out.Lines)-1], "newest") || !strings.Contains(got, "only the newest") ||
		!strings.Contains(got, "1 lines over 64 KiB") || strings.Contains(got, aiOwn[:8]) {
		t.Errorf("%d %s", len(out.Lines), got[len(got)-600:])
	}
	// One call at a time, over all tokens.
	r.l.aiBusy.Store(true)
	_, err := r.l.AISearch(context.Background(), AISearch{Project: "p"})
	if !errors.Is(err, actions.ErrRateLimited) {
		t.Errorf("a second call: %v", err)
	}
	r.l.aiBusy.Store(false)
}

func TestAISearchReadsAtMostFourMiB(t *testing.T) {
	st := openStore(t)
	routes := NewRoutes(st, &fakeProxy{}, nil)
	src := &aiSource{out: map[string]string{}}
	var mb []string
	for range 1000 {
		mb = append(mb, "k="+strings.Repeat("w ", 500))
	}
	for i := range aiMaxContainers + 1 {
		name := "app" + string(rune('a'+i))
		svc := addService(t, st, name)
		ip := "10.250.1." + string(rune('1'+i%9))
		d := addDeploy(t, st, svc, 1, "succeeded", ip)
		mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
		routes.Track(Container{ID: name, Service: svc, Deploy: d, State: StateRunning})
		src.out[name] = stamped(mb...)
	}
	l := &LiveLogs{DB: st, Routes: routes, Src: src, ProjectSecrets: func(context.Context, string) (*redact.Redactor, error) { return redact.ForSecrets(aiOwn), nil }}
	start := time.Now()
	out, err := l.AISearch(context.Background(), AISearch{Project: "p", Text: "not there"})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > aiReadTime {
		t.Errorf("took %v", d)
	}
	got := all(out)
	if out.Read > aiReadBytes/1000 || !strings.Contains(got, "read in part") || !strings.Contains(got, "was not read") || !strings.Contains(got, "Only 20 of 21") {
		t.Errorf("read %d: %.500s", out.Read, got)
	}
}

func TestAISearchPastTime(t *testing.T) {
	r := newAIRig(t)
	until := time.Date(2026, 12, 23, 14, 3, 0, 0, time.UTC)
	ask := func() (AILogs, error) {
		return r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Until: until})
	}
	r.src.out[r.web] = stamped("then")
	out, err := ask()
	if err != nil || len(out.Lines) != 1 || r.src.wins[0] != (agent.LogWindow{Until: until.Unix(), Timestamps: true}) {
		t.Fatalf("%+v %+v %v", out, r.src.wins, err)
	}
	for name, c := range map[string]struct{ stream, says string }{
		"the agent says so":        {agent.LogWindowFullLine + "\n", "Too much output before that time"},
		"the stream stops":         {stamped("old line", "old line") + aiStampText + "half", "Too much output before that time"},
		"the agent could not read": {stamped("old line") + "serverdock-agent: log stream failed\n", "no lines are given"},
	} {
		r.src.out[r.web] = c.stream
		out, err := ask()
		if err != nil || len(out.Lines) != 0 || !strings.Contains(all(out), c.says) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
	r.src.old, r.src.out[r.web] = true, stamped("now")
	if _, err := ask(); !errors.Is(err, actions.ErrUnavailable) || !strings.Contains(err.Error(), "cannot look at a past time") {
		t.Errorf("an old agent: %v", err)
	}
	if out := r.search(t, "web", ""); len(out.Lines) != 1 || !strings.HasSuffix(out.Lines[0], "web.1 now") {
		t.Errorf("an old agent, the output of now: %+v", out)
	}
}

func TestLogsFailClosedWithoutSecrets(t *testing.T) {
	r := newAIRig(t)
	r.src.out[r.web] = stamped(aiOwn)
	r.l.ProjectSecrets, r.l.Secrets = nil, nil
	out := r.search(t, "web", "")
	if len(out.Lines) != 0 || !strings.Contains(all(out), "could not be read") || len(r.src.wins) != 0 {
		t.Errorf("%+v", out)
	}
	if _, _, err := r.l.Open(context.Background(), "p/web", "", 10); err == nil {
		t.Error("the panel's live logs without secrets")
	}
}

func TestProjectSecretsHoldsEveryAppAndTheReaders(t *testing.T) {
	st := openStore(t)
	box := testBox(t, 5)
	for i, name := range []string{"web", "db"} {
		c := &cfgRig{rrig: &rrig{t: t, st: st}, box: box}
		c.svc = addService(t, st, name)
		c.pointAt(c.envVersion(1, envDocVar{Name: "A", Value: []string{aiOwn, aiNeighbour}[i], Secret: true}, envDocVar{Name: "B", Value: "plain-value-of-" + name}))
		if name == "db" {
			sealed, err := box.Seal("database_readers/"+itoa(c.svc)+"/password_enc", []byte("ReaderPassword-789"))
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, c.svc)
			mustExec(t, st, `INSERT INTO database_readers(service_id, account, password_enc, created_at) VALUES (?, 'serverdock_reader', ?, 1)`, c.svc, sealed)
		}
	}
	s := &Secrets{DB: st, Box: box}
	rd, err := s.ForProject(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	if got := rd.String(aiOwn + " " + aiNeighbour + " ReaderPassword-789 plain-value-of-web"); got != "[redacted] [redacted] [redacted] plain-value-of-web" {
		t.Errorf("%s", got)
	}
	if _, err := (&Secrets{DB: st, Box: testBox(t, 9)}).ForProject(context.Background(), "p"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("the wrong key: %v", err)
	}
	// A value from before a change stays hidden while its version is kept.
	var web int64
	if err := st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	c := &cfgRig{rrig: &rrig{t: t, st: st, svc: web}, box: box}
	c.pointAt(c.envVersion(2, envDocVar{Name: "A", Value: "the-newer-value", Secret: true}))
	if rd, err = s.ForProject(context.Background(), "p"); err != nil || rd.String(aiOwn+" the-newer-value") != "[redacted] [redacted]" {
		t.Errorf("after a change: %v", err)
	}
	// The version in use is not there: what it holds is not known, so nothing is given.
	dep := addDeployWithSnap(t, st, web, 1, "running", "10.250.0.7", `{"env_version_id":999999}`)
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, web)
	if _, err := s.ForProject(context.Background(), "p"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("a version that is gone: %v", err)
	}
}

func TestAIDeployLog(t *testing.T) {
	r := newAIRig(t)
	st := r.l.DB
	root := filepath.Join(t.TempDir(), "deploy-logs")
	dl := &DeployLogs{Root: root, DB: st, Secrets: noSecrets, Log: slog.New(slog.DiscardHandler),
		Src: &aiSource{out: map[string]string{r.web: "started\nneighbour " + aiNeighbour + " peer 10.1.2.3\n-----BEGIN PRIVATE KEY-----\nAAAA\n"}}}
	var deploy int64
	if err := st.R.QueryRow(`SELECT d.id FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'web'`).Scan(&deploy); err != nil {
		t.Fatal(err)
	}
	r.l.Deploys = dl
	out, err := r.l.AIDeployLog(context.Background(), "p", "web", 1)
	if err != nil || len(out.Lines) != 0 || !strings.Contains(all(out), "No log is kept") {
		t.Fatalf("no log: %+v %v", out, err)
	}
	if err := dl.Keep(context.Background(), deploy, r.web); err != nil {
		t.Fatal(err)
	}
	out, err = r.l.AIDeployLog(context.Background(), "p", "web", 1)
	got := all(out)
	if err != nil || !strings.Contains(got, "neighbour [redacted] peer [address]") || strings.Contains(got, "AAAA") || strings.Contains(got, "BEGIN") {
		t.Errorf("%s %v", got, err)
	}
	if _, err := r.l.AIDeployLog(context.Background(), "p", "web", 7); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("an unknown deploy: %v", err)
	}
}

func TestAITraceOnlyOfTheNamedProjects(t *testing.T) {
	r := newReqRig(t)
	r.live.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return redact.New(logSecret), nil }
	id := fmt.Sprintf("%08x", time.Now().Unix()) + strings.Repeat("d", 24)
	r.write(r.svc, reqlog.Entry{ID: id, Method: "GET", Domain: "shop.example.com", Status: 502, Path: "/u/x@example.com/" + logSecret,
		Address: "203.0.113.9", Via: "direct", Country: "DE", CFCountry: "FR", Agent: "curl-agent", Ray: "230b030023ae2822-SJC"})
	r.output = outputSrc("the end of a longer line\nhandling " + id + " from 203.0.113.9 with " + logSecret + "\nother line\n")
	out, err := r.live.AITrace(context.Background(), []string{"p"}, id)
	if err != nil {
		t.Fatal(err)
	}
	got := all(out)
	for _, leak := range []string{logSecret, "x@example.com", "203.0.113.9", "curl-agent", "DE", "FR", "230b0300", "other line"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q: %s", leak, got)
		}
	}
	if len(out.Lines) != 2 || !strings.Contains(out.Lines[0], "p/web request log:") || !strings.Contains(out.Lines[0], "502") || !strings.Contains(out.Lines[1], "handling "+id) {
		t.Errorf("%q", out.Lines)
	}
	_, other := r.live.AITrace(context.Background(), []string{"q"}, id)
	_, unknown := r.live.AITrace(context.Background(), []string{"p"}, strings.Repeat("9", 32))
	if other == nil || unknown == nil || other.Error() != unknown.Error() || !errors.Is(other, actions.ErrNotFound) {
		t.Errorf("another project: %v; unknown: %v", other, unknown)
	}
}

// The cleaning has a deadline of its own, which no search text changes.
func TestNoLinesWhenCleaningTakesTooLong(t *testing.T) {
	l := &LiveLogs{aiCleanFor: time.Nanosecond}
	for _, text := range []string{"", "a", "not there"} {
		var out AILogs
		if got := l.aiGive(t.Context(), []aiLine{{text: "a line"}}, nil, text, &out); got != nil || len(out.Notes) != 1 || out.Notes[0] != aiTooSlow {
			t.Fatalf("%q: lines %q, notes %q", text, got, out.Notes)
		}
	}
}

// A form or a secret over several lines is found, and the line breaks stay.
func TestAICleansAContainersLinesTogether(t *testing.T) {
	l := &LiveLogs{}
	rd, ok := redact.ForOutside([]string{"correct\nhorse\nbattery"}, nil)
	if !ok {
		t.Fatal("refused")
	}
	var out AILogs
	var lines []aiLine
	for i, s := range []string{"DB_PASSWORD:", "  Unkn0wnSecretValue", `"name": "API_TOKEN",`, `"value": "Zz9secretvalue"`, "say correct", "horse", "battery now", "end"} {
		lines = append(lines, aiLine{where: "web", at: time.Unix(int64(i), 0), text: s})
	}
	got := strings.Join(l.aiGive(t.Context(), lines, rd, "", &out), "\n")
	for _, leak := range []string{"Unkn0wnSecretValue", "Zz9secretvalue", "correct", "horse", "battery"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q: %s", leak, got)
		}
	}
	if strings.Count(got, "\n") != 7 || !strings.HasSuffix(got, "end") {
		t.Errorf("%s", got)
	}
}

// One line that only looks like the start of a key hides a few lines, which are counted,
// and not all that follows. Key text behind a prefix and in the URL alphabet is dropped.
func TestAIKeyFilter(t *testing.T) {
	var f pemFilter
	feed := func(s string) { f.feed(aiLine{text: s}) }
	feed("GET /?q=-----BEGIN x")
	for i := range 12 {
		feed(fmt.Sprintf("request %d served in 3ms", i))
	}
	if len(f.kept) != 12-pemOtherLines+1 || f.dropped != pemOtherLines {
		t.Fatalf("kept %d, dropped %d", len(f.kept), f.dropped)
	}
	const body = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"
	f = pemFilter{}
	for _, s := range []string{"I " + body, "2026 app: " + strings.ReplaceAll(body, "9", "_"), strings.ReplaceAll(body[:44], "B", "-")} {
		feed(s)
	}
	if len(f.kept) != 0 || f.dropped != 3 {
		t.Errorf("kept %v", f.kept)
	}
	f = pemFilter{}
	normal := []string{"GET /api/v1/projects/42/services/web/deploys?limit=20 200 3ms", "commit 9f2c4e1a7b3d5f6e8a0c2b4d6f8e0a1c3b5d7f9e", "id 0b4e7a0e-5f1c-4b8e-9d3a-2f6c1e8b7a90 done", "com.example.billing.service.impl.InvoiceServiceImpl started"}
	for _, s := range normal {
		feed(s)
	}
	if len(f.kept) != len(normal) || f.dropped != 0 {
		t.Errorf("a normal log: kept %d, dropped %d", len(f.kept), f.dropped)
	}
}

// One redactor of the project from the start: an app's own secret that is the start of a
// neighbour's longer one does not leave the rest of it.
func TestAITraceUsesTheProjectsRedactorFromTheStart(t *testing.T) {
	r := newReqRig(t)
	long := logSecret + "-neighbour-tail"
	r.live.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return redact.New(logSecret, long), nil }
	id := fmt.Sprintf("%08x", time.Now().Unix()) + strings.Repeat("e", 24)
	r.write(r.svc, reqlog.Entry{ID: id, Method: "GET", Domain: "shop.example.com", Status: 502, Path: "/k/" + long, Via: "direct"})
	r.output = outputSrc("")
	out, err := r.live.AITrace(context.Background(), []string{"p"}, id)
	if err != nil || strings.Contains(all(out), "neighbour-tail") {
		t.Errorf("%s %v", all(out), err)
	}
}

// The answer says which of the two it was: the values could not be read, or there are more
// than a read may check.
func TestAINoteSaysWhyThereAreNoLines(t *testing.T) {
	r := newAIRig(t)
	for err, want := range map[error]string{ErrSecretsUnavailable: aiNoSecrets, ErrTooManySecrets: aiTooMany} {
		r.l.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return nil, err }
		if got := r.search(t, "web", ""); len(got.Lines) != 0 || len(got.Notes) != 1 || got.Notes[0] != want {
			t.Errorf("%v: %q", err, all(got))
		}
	}
}

// An ID that was not looked for to the end is not said to be unknown.
func TestAITraceOutOfTimeDoesNotSayNotFound(t *testing.T) {
	r := newReqRig(t)
	r.live.aiReadFor = time.Nanosecond
	r.live.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) {
		t.Error("a redactor was made when the time was already up")
		return nil, ErrSecretsUnavailable
	}
	out, err := r.live.AITrace(context.Background(), []string{"p"}, strings.Repeat("9", 32))
	if err != nil || len(out.Lines) != 0 || !strings.Contains(all(out), "The request log of p/web was not read to the end.") {
		t.Errorf("%q %v", all(out), err)
	}
}

// A search says how many lines the key filter took; a block that opens in the left-out first
// line is still a block.
func TestAIKeyFilterInARead(t *testing.T) {
	r := newAIRig(t)
	r.src.out[r.web] = stamped("x -----BEGIN y", "quiet")
	if got := all(r.search(t, "web", "nothing")); !strings.Contains(got, "2 lines were dropped because they looked like part of a key.") {
		t.Errorf("%q", got)
	}
	budget := 1 << 20
	if got := aiRead(strings.NewReader("-----BEGIN PRIVATE KEY-----\nshort\n"), "web", false, &budget); len(got.lines) != 0 || got.keyed != 1 {
		t.Errorf("%+v", got)
	}
}

// The deadline of the cleaning is asked again after the last container.
func TestNoLinesWhenTheLastContainerTakesTooLong(t *testing.T) {
	l := &LiveLogs{aiCleanFor: 2 * time.Millisecond}
	line := strings.Repeat("password=abc Authorization: Bearer abcdefgh12345 ", 100)
	var lines []aiLine
	for range 200 {
		lines = append(lines, aiLine{where: "web", text: line})
	}
	if l.aiCleanAll(t.Context(), lines, nil, l.aiCleanFor) {
		t.Error("the deadline was not seen")
	}
}

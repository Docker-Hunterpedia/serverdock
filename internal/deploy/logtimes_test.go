package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

// Logs by time in the panel (plan 0069, A20).

var t0 = time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)

// stampAt is a line as Docker stamps it, i seconds after 14:00.
func stampAt(i int, text string) string {
	return t0.Add(time.Duration(i)*time.Second).Format("2006-01-02T15:04:05.000000000Z") + " " + text + "\n"
}

// timedSrc gives each container what the test says. The first line of a read is left out.
type timedSrc struct {
	aiSource
	bodies  map[string]func(ctx context.Context) (io.ReadCloser, error)
	once    int // reads without times
	windows int
}

func (s *timedSrc) LogsWindow(ctx context.Context, c string, _ int, _ agent.LogWindow) (io.ReadCloser, error) {
	s.windows++
	return s.bodies[c](ctx)
}

func (s *timedSrc) LogsOnce(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	s.once++
	return s.aiSource.LogsOnce(ctx, c, n)
}

func gives(body string) func(context.Context) (io.ReadCloser, error) {
	return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
}

func fails(err error) func(context.Context) (io.ReadCloser, error) {
	return func(context.Context) (io.ReadCloser, error) { return nil, err }
}

// hanging gives what it has and then nothing more until the search's time is over.
type hanging struct {
	ctx  context.Context
	rest io.Reader
}

func (h hanging) Read(p []byte) (int, error) {
	if n, _ := h.rest.Read(p); n > 0 {
		return n, nil
	}
	<-h.ctx.Done()
	return 0, h.ctx.Err()
}
func (hanging) Close() error { return nil }

func timeRig(t *testing.T, web, worker func(context.Context) (io.ReadCloser, error)) (*aiRig, *timedSrc) {
	t.Helper()
	r := newAIRig(t)
	other := strings.Repeat("b", 64)
	src := &timedSrc{aiSource: aiSource{out: map[string]string{}}, bodies: map[string]func(context.Context) (io.ReadCloser, error){r.web: web, other: worker}}
	r.l.Src = src
	return r, src
}

func (r *aiRig) timed(t *testing.T, ctx context.Context, in SearchIn) SearchOut {
	t.Helper()
	if err := in.Validate(); err != nil {
		t.Fatal(err)
	}
	out, err := r.l.search(ctx, adminActor(), in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const since = "2026-12-23T14:00:00Z"

func lines(out SearchOut) string {
	var b strings.Builder
	for _, m := range out.Matches {
		b.WriteString(m.Line + "\n")
	}
	return b.String()
}

func notesOf(out SearchOut) string {
	var b strings.Builder
	for _, s := range out.Services {
		b.WriteString(s.Service + ": " + s.Note + "\n")
	}
	return b.String() + out.Note
}

// The first of the silent cuts: the time runs out. The services not reached are named, and
// with an end the lines of the one in work must not pass for the last ones.
func TestTimedSearchTellsThatTheTimeRanOut(t *testing.T) {
	half := func(ctx context.Context) (io.ReadCloser, error) {
		return hanging{ctx, strings.NewReader(stampAt(0, "cut off") + stampAt(1, "one") + stampAt(2, "two"))}, nil
	}
	for name, c := range map[string]struct {
		in    SearchIn
		web   string
		lines string
	}{
		"since": {SearchIn{Services: []string{"p/web", "p/worker"}, Since: since}, searchReadInPart, "one\ntwo\n"},
		"until": {SearchIn{Services: []string{"p/web", "p/worker"}, Until: "2026-12-23T14:05:00Z"}, searchTooMuchBefore, ""},
	} {
		r, _ := timeRig(t, half, gives(stampAt(0, "x")))
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		out := r.timed(t, ctx, c.in)
		cancel()
		if lines(out) != c.lines || len(out.Services) != 2 || !strings.Contains(out.Services[0].Note, c.web) || out.Services[1].Note != searchNoTime {
			t.Errorf("%s: %q\n%s", name, lines(out), notesOf(out))
		}
	}
}

// The second: 8 MiB of one container. The unfinished line, which can hold the start of a
// secret, is not shown, and it is said that the newest were not reached.
func TestSearchTellsThatItStoppedAtTheByteLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(stampAt(0, "cut off"))
	for i := 1; i <= 5000; i++ {
		b.WriteString(stampAt(i, fmt.Sprintf("line %d %s", i, strings.Repeat("z", 2000))))
	}
	r, _ := timeRig(t, gives(b.String()), gives(""))
	out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since, Query: "line"})
	last := out.Matches[len(out.Matches)-1].Line
	if !strings.Contains(out.Services[0].Note, searchReadInPart) || strings.Contains(out.Services[0].Note, "Cut:") || strings.HasPrefix(last, "line 5000 ") || !strings.HasSuffix(last, "zzz") {
		t.Errorf("%s\nlast %.40q", notesOf(out), last)
	}
	// Exactly the unfinished line: a secret half across the limit.
	line := stampAt(1, strings.Repeat("q", 1000))
	n := (searchReadCap - len(stampAt(0, "cut off"))) / len(line)
	room := searchReadCap - len(stampAt(0, "cut off")) - n*len(line)
	stamp := len(stampAt(2, "")) - 1
	body := stampAt(0, "cut off") + strings.Repeat(line, n-1) + stampAt(2, strings.Repeat("p", len(line)+room-stamp-8)+aiOwn)
	r, _ = timeRig(t, gives(body), gives(""))
	out = r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since, Query: "ppp"})
	if strings.Contains(lines(out), aiOwn[:5]) || len(out.Matches) != 0 || !strings.Contains(out.Services[0].Note, "1 line at 14:00:02 UTC was left out: it had no end yet.") {
		t.Errorf("%.200q\n%s", lines(out), notesOf(out))
	}
	// The same without times: the cut line is not searched either.
	r.src.out[r.web] = strings.Repeat("q\n", (searchReadCap-30)/2) + strings.Repeat("p", 40) + aiOwn
	r.l.Src = r.src
	out = r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Query: "ppp"})
	if len(out.Matches) != 0 || !strings.Contains(out.Services[0].Note, searchReadInPart) {
		t.Errorf("%.200q\n%s", lines(out), notesOf(out))
	}
}

// The third and the fourth: more than 20 services is not "more lines matched", and of more
// than 500 matches the newest of all services are kept.
func TestSearchKeepsTheNewestMatches(t *testing.T) {
	body := func(from int) string {
		var b strings.Builder
		b.WriteString(stampAt(0, "cut off"))
		for i := range 400 {
			b.WriteString(stampAt(from+2*i, fmt.Sprintf("n%04d", from+2*i)))
		}
		return b.String()
	}
	r, _ := timeRig(t, gives(body(1)), gives(body(2)))
	out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web", "p/worker"}, Since: since, Tail: 5000})
	if len(out.Matches) != SearchMaxMatches || !out.Truncated || out.Matches[0].Line != "n0301" || out.Matches[499].Line != "n0800" || out.Matches[499].Time != "2026-12-23T14:13:20Z" {
		t.Errorf("%d %v %q %q %q", len(out.Matches), out.Truncated, out.Matches[0].Line, out.Matches[len(out.Matches)-1].Line, out.Matches[len(out.Matches)-1].Time)
	}
	// One container with more than twice as many: the older ones are dropped as it reads.
	var b strings.Builder
	b.WriteString(stampAt(0, "cut off"))
	for i := 1; i <= 1700; i++ {
		b.WriteString(stampAt(i, fmt.Sprintf("n%04d", i)))
	}
	r, _ = timeRig(t, gives(b.String()), gives(""))
	out = r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since, Tail: 5000})
	if len(out.Matches) != SearchMaxMatches || !out.Truncated || out.Matches[0].Line != "n1201" || out.Matches[499].Line != "n1700" {
		t.Errorf("%d %v %q", len(out.Matches), out.Truncated, out.Matches[0].Line)
	}
}

func TestSearchOfMoreThanTwentyServicesSaysSo(t *testing.T) {
	r, _ := timeRig(t, gives(stampAt(0, "x")), gives(stampAt(0, "x")))
	for i := range 21 {
		svc := addService(t, r.l.DB, fmt.Sprintf("z%02d", i))
		mustExec(t, r.l.DB, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, addDeploy(t, r.l.DB, svc, 1, "succeeded", "10.250.1.1"), svc)
	}
	r.l.Src = r.src
	out := r.timed(t, context.Background(), SearchIn{Query: "nothing like it"})
	if out.Note != searchFirstServices || out.Truncated || len(out.Services) != 20 {
		t.Errorf("%q %v %d", out.Note, out.Truncated, len(out.Services))
	}
}

// Every sentence of plan 0069 D4 about one container's read.
func TestTimedSearchSaysWhatItLeftOut(t *testing.T) {
	many := func(n int) string {
		var b strings.Builder
		b.WriteString(stampAt(0, "cut off"))
		for i := 1; i <= n; i++ {
			b.WriteString(stampAt(i, "l"))
		}
		return b.String()
	}
	until := "2026-12-23T15:00:00Z"
	for name, c := range map[string]struct {
		in        SearchIn
		body      string
		says      []string
		never     []string
		matches   int
		oldestSet bool
	}{
		"the limit of lines": {in: SearchIn{Since: since, Tail: 100}, body: many(99), matches: 99,
			says: []string{"Cut: only the newest 100 lines were read, back to 14:00:01 UTC. Set To to that time to see older ones."}},
		"under the limit": {in: SearchIn{Since: since, Tail: 100}, body: many(98), matches: 98, never: []string{"Cut:"}},
		"1,000 lines with an end": {in: SearchIn{Since: since, Until: until}, body: many(999), matches: SearchMaxMatches,
			says: []string{"Cut: only the newest 1,000 lines were read, back to 14:00:01 UTC."}},
		"1 MiB with an end": {in: SearchIn{Since: since, Until: until}, body: stampAt(0, "cut off") + strings.Repeat(stampAt(1, strings.Repeat("m", 3000)), 325), matches: 325,
			says: []string{"Cut: only the newest 1 MiB was read, back to 14:00:01 UTC."}},
		"the first line, named": {in: SearchIn{Since: since}, body: stampAt(7, "half of a line"), never: []string{"No line"},
			says: []string{"1 line at 14:00:07 UTC was left out: it can be the second half of a longer one. Live output shows it if it is among the newest 1,000 lines."}},
		"a line over 64 KiB": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(3, strings.Repeat("g", 70<<10)) + stampAt(4, strings.Repeat("g", 70<<10)), never: []string{"No line"},
			says: []string{"2 lines from 14:00:03 UTC were left out: they are longer than 64 KiB."}},
		"a line with no end": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(1, "whole") + strings.TrimRight(stampAt(5, "half"), "\n"), matches: 1,
			says: []string{"1 line at 14:00:05 UTC was left out: it had no end yet."}},
		"the other stream inside": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(2, strings.Repeat("s", dockerPartial)+"from the other output, without its time"),
			says: []string{"1 line at 14:00:02 UTC was left out: a line of the other output stands inside it."}},
		"no time of Docker's": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(1, "fine") + "a bare line\n", matches: 1,
			says: []string{"1 line was left out: it came without Docker's time."}},
		"nothing at all": {in: SearchIn{Since: since}, body: "",
			says: []string{"No line in this time. The app wrote nothing, or Docker no longer keeps it."}},
		"none matched": {in: SearchIn{Since: since, Query: "absent"}, body: many(240), oldestSet: true,
			says: []string{"Read 240 lines; none matched."}},
		"the oldest is later": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(61, "late"), matches: 1, oldestSet: true,
			says: []string{"The oldest line in this time is from 14:01:01 UTC. The app wrote nothing before, or Docker no longer keeps it."}},
		"the oldest is within a minute": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(60, "soon"), matches: 1, never: []string{"oldest"}},
		"outside the time is not read":  {in: SearchIn{Since: "2026-12-23T14:00:10Z", Until: "2026-12-23T14:00:20Z"}, body: stampAt(0, "x") + stampAt(9, "before") + stampAt(10, "in") + stampAt(19, "in") + stampAt(20, "after"), matches: 2},
		"the agent gave up": {in: SearchIn{Since: since, Until: until}, body: stampAt(0, "x") + stampAt(1, "older") + agent.LogWindowFullLine + "\n",
			says: []string{searchTooMuchBefore}},
		"the agent could not read": {in: SearchIn{Since: since}, body: "serverdock-agent: log stream failed\n",
			says: []string{searchUnreadable}, never: []string{"No line"}},
		"an app prints the agent's words": {in: SearchIn{Since: since}, body: stampAt(0, "x") + stampAt(1, agent.LogWindowFullLine), matches: 1, never: []string{"Not read"}},
	} {
		r, _ := timeRig(t, gives(c.body), gives(""))
		c.in.Services = []string{"p/web"}
		out := r.timed(t, context.Background(), c.in)
		note := out.Services[0].Note
		for _, s := range c.says {
			if !strings.Contains(note, s) {
				t.Errorf("%s: %q is missing in %q", name, s, note)
			}
		}
		for _, s := range c.never {
			if strings.Contains(note, s) {
				t.Errorf("%s: %q must not be in %q", name, s, note)
			}
		}
		if len(out.Matches) != c.matches || c.oldestSet && out.Services[0].Oldest == "" {
			t.Errorf("%s: %d matches, want %d, oldest %q (%s)", name, len(out.Matches), c.matches, out.Services[0].Oldest, note)
		}
	}
}

// Without times an app's line with the agent's words is an ordinary line.
func TestSearchWithoutTimesKeepsTheAgentsWords(t *testing.T) {
	r := newAIRig(t)
	r.src.out[r.web] = agent.LogWindowFullLine + "\nafter\n"
	out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Query: "."})
	if len(out.Matches) != 2 || out.Matches[0].Line != agent.LogWindowFullLine || out.Matches[0].Time != "" || len(r.src.wins) != 0 {
		t.Errorf("%q %d windows\n%s", lines(out), len(r.src.wins), notesOf(out))
	}
}

// Docker's time stands inside a long line, at the 16 KiB: it is taken off before the secrets,
// and no search finds the secret or a part of it.
func TestTimedSearchRemovesASecretAcrossDockersCut(t *testing.T) {
	// Colour codes are removed, so the cut stands near the start of what is shown.
	long := strings.Repeat("\x1b[0m", (dockerPartial-7)/4) + strings.Repeat("x", (dockerPartial-7)%4) + aiOwn[:7] + aiStampText + aiOwn[7:]
	r, _ := timeRig(t, gives(stampAt(0, "x")+stampAt(1, long)+stampAt(2, strings.Repeat("y", MaxLogLine-5)+aiOwn)), gives(""))
	for _, q := range []string{"", aiOwn[:4], aiOwn[7:]} {
		out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since, Query: q, Literal: true})
		if got := lines(out); strings.Contains(got, aiOwn[:4]) || strings.Contains(got, aiOwn[7:]) || q != "" && len(out.Matches) != 0 || q == "" && len(out.Matches) != 2 {
			t.Errorf("%q: %d matches", q, len(out.Matches))
		}
	}
}

// An agent without logs/1 is never asked for the untimed lines instead.
func TestTimedSearchOfAnAgentThatCannot(t *testing.T) {
	for err, want := range map[error]string{hub.ErrNoPastLogs: searchOldAgent, hub.ErrAgentConnecting: searchJustConnected, errors.New("gone"): "not searched: the agent did not answer"} {
		r, src := timeRig(t, fails(err), gives(""))
		out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since})
		if out.Services[0].Note != want || len(out.Matches) != 0 || src.once != 0 || src.windows != 1 {
			t.Errorf("%v: %q, %d untimed reads", err, out.Services[0].Note, src.once)
		}
	}
	// A source that knows no times at all, and no times asked: as before.
	r, src := timeRig(t, gives(""), gives(""))
	src.out[r.web] = "hello\n"
	out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Query: "hello"})
	if src.once != 1 || src.windows != 0 || len(out.Matches) != 1 {
		t.Errorf("%d %d %q", src.once, src.windows, lines(out))
	}
}

func TestSearchInTimes(t *testing.T) {
	for name, c := range map[string]struct {
		in SearchIn
		ok bool
	}{
		"nothing":                 {SearchIn{}, false},
		"only spaces":             {SearchIn{Query: "  "}, false},
		"since alone reads":       {SearchIn{Since: since}, true},
		"until alone reads":       {SearchIn{Until: since, Query: " "}, true},
		"with a fraction":         {SearchIn{Since: "2026-12-23T14:00:00.5Z"}, true},
		"until after since":       {SearchIn{Since: since, Until: "2026-12-23T14:00:01Z"}, true},
		"until at since":          {SearchIn{Since: since, Until: since}, false},
		"until before since":      {SearchIn{Since: since, Until: "2026-12-23T13:00:00Z"}, false},
		"no time":                 {SearchIn{Since: "yesterday"}, false},
		"before 1970":             {SearchIn{Since: "1969-01-01T00:00:00Z"}, false},
		"the request log":         {SearchIn{Since: since, Sources: []string{"requests"}}, false},
		"both sources with times": {SearchIn{Query: "a", Until: since, Sources: []string{"output", "requests"}}, false},
		"output with times":       {SearchIn{Since: since, Sources: []string{"output"}}, true},
	} {
		if err := c.in.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTimedSearchSaysThatOtherContainersWereNotRead(t *testing.T) {
	r, _ := timeRig(t, gives(stampAt(0, "x")+stampAt(1, "hi")), gives(""))
	mustExec(t, r.l.DB, `INSERT INTO deploy_instances (deploy_id, k, replica, ip, process)
		SELECT s.active_deploy_id, n.k, n.k, '10.250.0.' || (1 + n.k), '' FROM services s, (SELECT 1 AS k UNION SELECT 2 UNION SELECT 3) n WHERE s.name = 'web'`)
	out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since})
	if !strings.HasPrefix(out.Services[0].Note, "Only one of 3 containers was read. Choose another one above.") {
		t.Error(notesOf(out))
	}
	out = r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Instance: "web.1", Since: since})
	if strings.Contains(out.Services[0].Note, "Only one of") {
		t.Error(notesOf(out))
	}
}

// offsets is *ServerSync for the clock of one server.
type offsets struct {
	LogServers
	ms int64
}

func (o offsets) Status(string) (SyncStatus, bool) {
	return SyncStatus{OffsetMS: o.ms, Measured: true}, true
}

// The live version went live at 14:00:00. The sentence is left out only when the start is
// later by ServerDock's clock and by the server's.
func TestSearchSaysWhenTheLiveVersionIsNewer(t *testing.T) {
	const want = "Deploy 2 went live at 14:00 UTC. Output of the version before is not here; its last lines are on its deploy's page."
	for name, c := range map[string]struct {
		from   time.Duration
		offset time.Duration
		remote bool
		says   bool
		first  bool
	}{
		"between the deploy's start and end":     {from: -5 * time.Minute, says: true},
		"later":                                  {from: time.Second},
		"the server is ahead":                    {from: time.Minute, offset: 2 * time.Minute, remote: true, says: true},
		"later by both clocks":                   {from: 3 * time.Minute, offset: 2 * time.Minute, remote: true},
		"the server is behind":                   {from: -time.Minute, offset: -2 * time.Minute, remote: true, says: true},
		"later than both with the server behind": {from: time.Minute, offset: -2 * time.Minute, remote: true},
		"this server has one clock":              {from: time.Minute, offset: 2 * time.Minute},
	} {
		r := newAIRig(t)
		mustExec(t, r.l.DB, `UPDATE deploys SET started_at = ?, finished_at = ?`, t0.Add(-10*time.Minute).Format(timeLayout), t0.Format(timeLayout))
		// A version served before this one; without it there is nothing that is not here.
		mustExec(t, r.l.DB, `UPDATE deploys SET number = 2`)
		if !c.first {
			mustExec(t, r.l.DB, `INSERT INTO deploys(service_id, number, status, kind, snapshot_json, actor_kind, actor_id, created_at, committed_at) SELECT service_id, 1, 'succeeded', kind, snapshot_json, actor_kind, actor_id, created_at, created_at FROM deploys`)
		}
		if c.remote {
			mustExec(t, r.l.DB, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
			mustExec(t, r.l.DB, `DROP TRIGGER projects_server_fixed`)
			mustExec(t, r.l.DB, `UPDATE projects SET server_name = 'web1'`)
		}
		r.l.Servers = offsets{ms: c.offset.Milliseconds()}
		got := r.l.wentLive(context.Background(), "p/web", t0.Add(c.from))
		if c.says && got != want || !c.says && got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestCrashWindow(t *testing.T) {
	for name, c := range map[string]struct {
		offset time.Duration
		known  bool
		shift  time.Duration
		ok     bool
	}{
		"this server":         {0, true, 0, true},
		"1 s ahead":           {time.Second, true, 0, true},
		"5 s ahead":           {5 * time.Second, true, 5 * time.Second, true},
		"90 s ahead":          {90 * time.Second, true, 90 * time.Second, true},
		"90 s behind":         {-90 * time.Second, true, 0, true},
		"10 min ahead":        {10 * time.Minute, true, 0, false},
		"10 min behind":       {-10 * time.Minute, true, 0, false},
		"not known":           {0, false, 0, false},
		"2 min exactly ahead": {2 * time.Minute, true, 2 * time.Minute, true},
	} {
		from, until, ok := crashWindow(t0, c.offset, c.known)
		if ok != c.ok || ok && (!from.Equal(t0.Add(c.shift-5*time.Minute)) || !until.Equal(t0.Add(c.shift+10*time.Second))) {
			t.Errorf("%s: %v %v %v", name, from, until, ok)
		}
	}
}

// The AI's answer names the time that was asked for, also when it has no line.
func TestAILogsNameTheTimeAsked(t *testing.T) {
	r := newAIRig(t)
	for _, body := range []string{"", stamped("hello")} {
		r.src.out[r.web] = body
		out, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Since: t0, Until: t0.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(all(out), "Time asked for: from 2026-12-23T14:00:00Z until 2026-12-23T15:00:00Z (UTC).") {
			t.Errorf("%q: %s", body, all(out))
		}
	}
}

// A time of another day than the one asked for says its date; within one day it does not.
func TestSearchNoteTimeHasItsDateOnAnotherDay(t *testing.T) {
	at := time.Date(2026, 12, 22, 23, 59, 7, 0, time.UTC)
	day := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.UTC) }
	for name, c := range map[string]struct {
		span aiSpan
		want string
	}{
		"no time asked":     {aiSpan{}, "23:59:07 UTC"},
		"the same day":      {aiSpan{from: day(22, 1), until: day(22, 23)}, "23:59:07 UTC"},
		"To is another day": {aiSpan{until: day(23, 14)}, "2026-12-22 23:59:07 UTC"},
		"over midnight":     {aiSpan{from: day(22, 1), until: day(23, 2)}, "2026-12-22 23:59:07 UTC"},
		"only From":         {aiSpan{from: day(21, 1)}, "2026-12-22 23:59:07 UTC"},
	} {
		if got := c.span.clock(at); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// With more than a read gives in one second, "To that time" would give the same lines again.
func TestSearchCutInsideOneSecond(t *testing.T) {
	oldest := time.Date(2026, 12, 23, 14, 0, 5, 400_000_000, time.UTC)
	for until, want := range map[time.Time]string{
		time.Date(2026, 12, 23, 14, 0, 6, 0, time.UTC):  "Set To to one second earlier;",
		time.Date(2026, 12, 23, 14, 0, 30, 0, time.UTC): "Set To to that time to see older ones.",
	} {
		note := strings.Join(timed{lines: agent.LogWindowLines, oldest: oldest, read: 1}.notes(aiSpan{until: until}, 0, false), " ")
		if !strings.Contains(note, want) {
			t.Errorf("To %s: %q", until.Format("15:04:05"), note)
		}
	}
}

// A connection that ends during a read is not an app that wrote nothing.
func TestTimedSearchAndAIReadSayThatTheConnectionEnded(t *testing.T) {
	lost := func(body string) func(context.Context) (io.ReadCloser, error) {
		return func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(io.MultiReader(strings.NewReader(body), readerFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }))), nil
		}
	}
	for name, body := range map[string]string{"nothing came": "", "some lines came": stampAt(0, "x") + stampAt(1, "one")} {
		for _, until := range []string{"", "2026-12-23T14:05:00Z"} {
			r, _ := timeRig(t, lost(body), gives(""))
			out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since, Until: until})
			if len(out.Matches) != 0 || out.Services[0].Note != searchConnection {
				t.Errorf("search, %s, until %q: %d lines, %q", name, until, len(out.Matches), out.Services[0].Note)
			}
		}
		r, _ := timeRig(t, lost(body), gives(""))
		ai, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Since: t0, Until: t0.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if said := all(ai); !strings.Contains(said, "the connection to this server ended") || strings.Contains(said, "one") && strings.Contains(said, "14:00:01") {
			t.Errorf("AI read, %s: %s", name, said)
		}
	}
}

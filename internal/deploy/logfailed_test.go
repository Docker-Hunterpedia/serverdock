package deploy

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// An agent that is not up to date joins its "log stream failed" to half a line. No reader
// gives that half: it can be half a secret, which no redaction recognises.
func TestNoReaderGivesTheHalfLineBeforeTheAgentsFailure(t *testing.T) {
	const half = "KEY=halfsecr"
	// Whole lines, then the start of one and the agent's words.
	broken := stampAt(0, "first") + stampAt(1, "a whole line") + strings.TrimRight(stampAt(2, half), "\n") + agent.LogFailedLine + "\n"
	plain := "first\na whole line\n" + half + agent.LogFailedLine + "\n"

	t.Run("a search about a time", func(t *testing.T) {
		r, _ := timeRig(t, gives(broken), gives(""))
		out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since})
		if strings.Contains(lines(out), half) || out.Services[0].Note != searchUnreadable {
			t.Errorf("%q %q", lines(out), out.Services[0].Note)
		}
	})
	t.Run("a search without times", func(t *testing.T) {
		r := newAIRig(t)
		r.src.out[r.web] = plain
		out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Query: "."})
		if got := lines(out); strings.Contains(got, half) || !strings.Contains(got, "a whole line") {
			t.Errorf("%q", got)
		}
	})
	t.Run("an AI read", func(t *testing.T) {
		r := newAIRig(t)
		r.src.out[r.web] = broken
		out := r.search(t, "web", "")
		if got := all(out); strings.Contains(got, half) || !strings.Contains(got, "a whole line") || !strings.Contains(got, "could not be read in full") {
			t.Errorf("%q", got)
		}
	})
	t.Run("the kept deploy log", func(t *testing.T) {
		g := newLogRig(t)
		d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
		g.src.set("c1", plain)
		if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
			t.Fatal(err)
		}
		if got := g.text(d); strings.Contains(got, half) || !strings.Contains(got, "a whole line\n"+agent.LogFailedLine) {
			t.Errorf("%q", got)
		}
	})
	t.Run("a request's trace", func(t *testing.T) {
		r := newReqRig(t)
		id := hexTime(time.Now().Add(-time.Minute)) + strings.Repeat("a", 24)
		r.write(r.svc, reqlog.Entry{ID: id, Status: 500, Path: "/x", Via: "direct"})
		r.output = outputSrc("request " + id + " a whole line\nrequest " + id + " " + half + agent.LogFailedLine + "\n")
		var out TraceOut
		if err := r.call(reqSession, "requests.trace", TraceIn{ID: id, Service: "p/web"}, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Output) != 1 || strings.Contains(out.Output[0].Line, half) {
			t.Errorf("%+v", out.Output)
		}
	})
}

type lostSrc string

func (s lostSrc) Logs(context.Context, string, int) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(string(s)), iotest.ErrReader(io.ErrUnexpectedEOF))), nil
}

func (s lostSrc) LogsOnce(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return s.Logs(ctx, c, n)
}

// A connection that ends while a trace reads is said, and the half last line is not shown.
func TestRequestTraceSaysThatTheReadWasCut(t *testing.T) {
	r := newReqRig(t)
	id := hexTime(time.Now().Add(-time.Minute)) + strings.Repeat("a", 24)
	r.write(r.svc, reqlog.Entry{ID: id, Status: 500, Path: "/x", Via: "direct"})
	r.live.Src = lostSrc("request " + id + " a whole line\nrequest " + id + " KEY=halfsecr")
	var out TraceOut
	if err := r.call(reqSession, "requests.trace", TraceIn{ID: id, Service: "p/web"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, m := range out.Output {
		if strings.Contains(m.Line, "halfsecr") {
			t.Errorf("the half line was shown: %q", m.Line)
		}
	}
	if notes := strings.Join(out.Notes, "|"); !strings.Contains(notes, "read only in part: the connection to this server ended") {
		t.Errorf("not said: %q", notes)
	}
}

// A read with an end: a long line the app has not finished is not in it, and that is said.
func TestReadsWithAnEndSayTheUnfinishedLine(t *testing.T) {
	body := stampAt(0, "first") + stampAt(1, "a whole line") + agent.LogWindowOpenLine + "\n"
	r, _ := timeRig(t, gives(body), gives(""))
	out := r.timed(t, context.Background(), SearchIn{Services: []string{"p/web"}, Since: since, Until: "2026-12-23T15:00:00Z"})
	if note := out.Services[0].Note; len(out.Matches) != 1 || !strings.Contains(note, "1 line was left out: the app had not finished writing it.") || strings.Contains(note, "set To") {
		t.Errorf("%q %q", lines(out), note)
	}
	ai := newAIRig(t)
	ai.src.out[ai.web] = body
	got, err := ai.l.AISearch(context.Background(), AISearch{Project: "p", App: "web", Until: time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)})
	if err != nil || !strings.Contains(all(got), "a whole line") || !strings.Contains(all(got), "had not finished its last line") {
		t.Errorf("%+v %v", got, err)
	}
}

// An agent that is not up to date gives the unfinished start of a long line: the kept log
// of a candidate that still runs must not store the half secret at its end.
func TestKeptLogDropsTheEndOfAnUnfinishedLongLine(t *testing.T) {
	const secret = "s3cretValue-across-the-cut"
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.New(secret), nil }
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	g.src.set("c1", "a whole line\n"+strings.Repeat("x", 2*dockerPartial-10)+secret[:10])
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	got := g.text(d)
	if strings.Contains(got, secret[:6]) || !strings.Contains(got, "a whole line\n") || !strings.Contains(got, logHalfNote) {
		t.Errorf("%d bytes, ends %q", len(got), got[max(0, len(got)-200):])
	}
}

// The agent leaves the unfinished line out, so what comes can be short of a full tail by its
// pieces. The first line is still taken for the end of a cut one.
func TestKeptLogSkipsTheFirstLineOfATailThatIsNearlyFull(t *testing.T) {
	g := newLogRig(t)
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	g.src.set("c1", "half-of-a-first-line\n"+strings.Repeat("line\n", LogTail-4))
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	if got := g.text(d); strings.Contains(got, "half-of-a-first-line") {
		t.Error("the first line of a nearly full tail was kept")
	}
}

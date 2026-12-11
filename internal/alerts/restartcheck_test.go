package alerts

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	t1000 = time.Date(2026, 12, 11, 10, 4, 0, 0, time.UTC)
	first = RestartPoint{What: "docker", At: t1000}
)

func okCheck(n int) RestartCheck {
	return RestartCheck{First: first, Latest: first, Events: 1, StartedAt: t1000.Add(2*time.Minute + 14*time.Second), Checked: n, Healthy: n}
}

func TestRestartCheckQuietWhenAllCameBack(t *testing.T) {
	e, f, _, st := rig(t)
	e.RestartChecked(okCheck(7))
	e.Wait()
	if f.count() != 1 || !f.sent[0].Quiet || f.sent[0].Kind != KindHostRestart {
		t.Fatalf("%+v", f.sent)
	}
	m := f.sent[0]
	if m.Title != "Docker restarted: all 7 services came back" || !strings.Contains(m.Text, "All 7 services were healthy 2 min 10 s after that restart.") || !strings.Contains(m.Text, "Docker restarted at 10:04 UTC.") {
		t.Fatalf("%q / %q", m.Title, m.Text)
	}
	key := fmt.Sprintf("host_restart:docker:%d", t1000.Unix())
	if s, q, _ := sendState(t, st, key); s != SendSent || q != 1 {
		t.Fatalf("%q %d", s, q)
	}
}

func TestRestartCheckLoudNamesTheBadOnes(t *testing.T) {
	e, f, _, _ := rig(t)
	rc := okCheck(5)
	rc.Healthy = 3
	rc.Bad = []ServiceWhy{{"shop/api", "exited"}, {"blog/web", "health check failed (HTTP 502)"}}
	e.RestartChecked(rc)
	e.Wait()
	if f.count() != 1 || f.sent[0].Quiet {
		t.Fatalf("%+v", f.sent)
	}
	m := f.sent[0]
	if m.Title != "Docker restarted: 2 services did not come back" ||
		!strings.Contains(m.Text, "Not healthy 2 min 10 s after that restart: shop/api (exited), blog/web (health check failed (HTTP 502)).") ||
		!strings.Contains(m.Text, "Their logs are in the panel.") {
		t.Fatalf("%q / %q", m.Title, m.Text)
	}
}

func TestRestartCheckMeasuresTheRealDelayNotTwoMinutes(t *testing.T) {
	rc := okCheck(1)
	rc.StartedAt = t1000.Add(5*time.Minute + 24*time.Second)
	_, d, _ := restartText(rc)
	if !strings.Contains(d, "5 min 20 s") || strings.Contains(d, "2 min") {
		t.Fatal(d)
	}
	// Several restarts: the time is measured from the latest, the text says how many.
	rc = okCheck(2)
	rc.Events = 3
	rc.Latest = RestartPoint{What: "docker", At: t1000.Add(3 * time.Minute)}
	rc.StartedAt = rc.Latest.At.Add(2 * time.Minute)
	_, d, _ = restartText(rc)
	if !strings.Contains(d, "Docker restarted 3 times between 10:04 and 10:07 UTC.") || !strings.Contains(d, "2 min after that restart") {
		t.Fatal(d)
	}
}

func TestRestartCheckListsAtMostTen(t *testing.T) {
	rc := okCheck(20)
	for i := range 15 {
		rc.Bad = append(rc.Bad, ServiceWhy{fmt.Sprintf("p/s%d", i), "exited"})
	}
	title, d, quiet := restartText(rc)
	if quiet || title != "Docker restarted: 15 services did not come back" || !strings.Contains(d, "p/s9 (exited), and 5 more") || strings.Contains(d, "p/s10") {
		t.Fatal(title, d)
	}
}

func TestRestartCheckNotCheckedAndDockerDownAndConnection(t *testing.T) {
	rc := okCheck(6)
	rc.Healthy = 6
	rc.NotChecked = []ServiceWhy{{"a/b", "a deploy, restart or delete was running"}}
	title, d, quiet := restartText(rc)
	if !quiet || title != "Docker restarted: all 6 services came back; 1 not checked (a deploy, restart or delete was running)" || !strings.Contains(d, "Not checked: a/b (a deploy, restart or delete was running).") {
		t.Fatal(title, d)
	}
	down := okCheck(0)
	down.DockerDown = true
	if title, _, quiet = restartText(down); quiet || !strings.Contains(title, "Docker is not answering") {
		t.Fatal(title, quiet)
	}
	conn := okCheck(2)
	conn.First = RestartPoint{What: "docker_connection", At: t1000}
	conn.Latest = conn.First
	title, d, _ = restartText(conn)
	if strings.Contains(title, "restarted") || strings.Contains(d, "Docker restarted at") || !strings.Contains(title, "Docker connection restored") {
		t.Fatal(title, d)
	}
	srv := okCheck(1)
	srv.Latest.What = "server"
	if title, _, _ = restartText(srv); !strings.HasPrefix(title, "Server restarted: all 1 service came back") {
		t.Fatal(title)
	}
}

func TestRestartCheckAlertOncePerKey(t *testing.T) {
	e, f, c, st := rig(t)
	e.RestartChecked(okCheck(2))
	e.Wait()
	// A retried job (an hour later, past the dedupe window) sends nothing new.
	c.t = c.t.Add(2 * time.Hour)
	e.RestartChecked(okCheck(2))
	e.Wait()
	var n int
	if err := st.R.QueryRow(`SELECT count(*), 0 FROM alerts WHERE kind = ?`, KindHostRestart).Scan(&n, new(int)); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if f.count() != 1 {
		t.Fatalf("sent %d", f.count())
	}
	// A different first restart is its own alert.
	rc := okCheck(2)
	rc.First = RestartPoint{What: "server", At: t1000.Add(time.Hour)}
	rc.Latest = rc.First
	e.RestartChecked(rc)
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("sent %d", f.count())
	}
}

func TestRestartCheckQuietUsesTheQuietSliceAndLoudTheReserve(t *testing.T) {
	e, f, _, _ := rig(t)
	for i := range 40 {
		rc := okCheck(1)
		rc.First = RestartPoint{What: "docker", At: t1000.Add(time.Duration(i) * time.Minute)}
		rc.Latest = rc.First
		e.RestartChecked(rc)
	}
	bad := okCheck(1)
	bad.First = RestartPoint{What: "server", At: t1000}
	bad.Latest = bad.First
	bad.Bad = []ServiceWhy{{"a/b", "exited"}}
	e.RestartChecked(bad)
	e.Wait()
	loud := 0
	for _, m := range f.sent {
		if !m.Quiet {
			loud++
		}
	}
	if loud != 1 || f.count() != HourlyCap-LoudReserve+1 {
		t.Fatalf("loud %d total %d", loud, f.count())
	}
}

func TestRestartCheckTextHasNoOddNames(t *testing.T) {
	rc := okCheck(1)
	rc.Bad = []ServiceWhy{{"evil\x1b[31m/x y", "exited"}}
	_, d, _ := restartText(rc)
	if strings.ContainsAny(d, "\x1b ") && strings.Contains(d, "evil") {
		t.Fatalf("%q", d)
	}
	if !strings.Contains(d, "? (exited)") {
		t.Fatalf("%q", d)
	}
}

// More services not looked at than looked at: the alert is loud and does not say they came back.
func TestRestartCheckLoudWhenMostWereNotChecked(t *testing.T) {
	rc := okCheck(1)
	rc.NotChecked = []ServiceWhy{{"a/b", "its state was not known yet"}, {"c/d", "its state was not known yet"}}
	title, d, quiet := restartText(rc)
	if quiet || strings.Contains(title, "came back") || !strings.Contains(title, "2 services not checked") || !strings.Contains(d, "a/b (its state was not known yet)") {
		t.Fatal(quiet, title, d)
	}
	rc.NotChecked = rc.NotChecked[:1] // equal: not more
	if _, _, quiet = restartText(rc); !quiet {
		t.Fatal("one of two is not more than half")
	}
	none := okCheck(0)
	none.NotChecked = []ServiceWhy{{"a/b", "time ran out"}}
	if _, _, quiet = restartText(none); quiet {
		t.Fatal("nothing was checked: loud")
	}
}

// A restart whose time was not known says so, and measures from the time it was noticed.
func TestRestartCheckUnknownTimeIsSaidSo(t *testing.T) {
	rc := okCheck(2)
	rc.First.Unknown, rc.Latest.Unknown = true, true
	title, d, _ := restartText(rc)
	if !strings.Contains(d, "The time of the restart is not known; ServerDock noticed it at 10:04 UTC.") ||
		!strings.Contains(d, "healthy 2 min 10 s after it was noticed") || strings.Contains(d, "Docker restarted at") || !strings.HasPrefix(title, "Docker restarted") {
		t.Fatal(title, d)
	}
	rc.Latest.What, rc.First.What = "docker_connection", "docker_connection"
	_, d, _ = restartText(rc)
	if !strings.Contains(d, "the time is not known; ServerDock noticed it at 10:04 UTC") {
		t.Fatal(d)
	}
}

package deploy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The time while stopping (plan 0069, D8).

func TestStopOrder(t *testing.T) {
	list := func(states ...string) (out []agentops.ListedContainer) {
		for i, s := range states {
			out = append(out, agentops.ListedContainer{ID: string(rune('a' + i)), State: s})
		}
		return out
	}
	for name, c := range map[string]struct {
		states []string
		ids    string
		want   time.Duration
	}{
		"one":                              {[]string{"running"}, "a", 30 * time.Second},
		"five are one round":               {[]string{"running", "running", "restarting", "paused", "running"}, "abcde", 30 * time.Second},
		"six are two":                      {[]string{"running", "running", "running", "running", "running", "running"}, "abcdef", time.Minute},
		"one runs beside five that do not": {[]string{"exited", "created", "dead", "removing", "exited", "running"}, "fabcde", 30 * time.Second},
		"none runs":                        {[]string{"exited"}, "a", 0},
		"a state nobody knows":             {[]string{"running", ""}, "ab", 0},
		"nothing":                          {nil, "", 0},
	} {
		ids, longest := stopOrder(list(c.states...), 30)
		if strings.Join(ids, "") != c.ids || longest != c.want {
			t.Errorf("%s: %q %s, want %q %s", name, ids, longest, c.ids, c.want)
		}
	}
	if _, longest := stopOrder(list("running"), 0); longest != 0 {
		t.Errorf("no grace time: %s", longest)
	}
}

// All three numbers are always sent, also 0, and the seconds never pass the longest wait.
func TestStopProgressNumbers(t *testing.T) {
	start := time.Now()
	for after, want := range map[time.Duration]string{
		-time.Second:             `{"elapsed_s":0,"longest_s":30,"over":false}`,
		0:                        `{"elapsed_s":0,"longest_s":30,"over":false}`,
		11900 * time.Millisecond: `{"elapsed_s":11,"longest_s":30,"over":false}`,
		30 * time.Second:         `{"elapsed_s":30,"longest_s":30,"over":true}`,
		time.Hour:                `{"elapsed_s":30,"longest_s":30,"over":true}`,
	} {
		got, err := json.Marshal(stopProgress(stopAt{start, 30 * time.Second}, start.Add(after)))
		if err != nil || string(got) != want {
			t.Errorf("%s: %s %v", after, got, err)
		}
	}
}

// services.get has the count while Docker is asked, and not before and not after: also when
// the stop fails, and a second try counts from the start again.
func TestServiceGetCountsAStop(t *testing.T) {
	g, _ := powerRig(t)
	progress := func() *StopOut {
		out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
		if err != nil {
			t.Error(err)
			return nil
		}
		return out.(ServiceOut).Stop
	}
	var during []StopOut
	var asked []int
	g.ops.stopGraceFn = func(grace int) {
		asked = append(asked, grace)
		if s := progress(); s != nil {
			during = append(during, *s)
		}
	}
	g.ops.stopErrFn = func(string) error { return errors.New("Docker does not answer") }
	g.power(stopAdmin, "services.stop")
	if len(during) == 0 || len(asked) == 0 {
		t.Fatalf("%d stops, %d with a stop object", len(asked), len(during))
	}
	for _, s := range during {
		if s.Progress == nil || s.Progress.LongestS != asked[0] || s.Progress.ElapsedS > 1 || s.Progress.Over {
			t.Errorf("during: %+v", s.Progress)
		}
	}
	if s := progress(); s != nil && s.Progress != nil {
		t.Errorf("after a failed stop: %+v", s.Progress)
	}
	if _, ok := g.routes.stopOf(g.svc); ok {
		t.Error("the entry stayed after a failed stop")
	}
	g.ops.stopErrFn, during = nil, nil
	g.power(stopAdmin, "services.stop")
	if _, ok := g.routes.stopOf(g.svc); ok {
		t.Error("the entry stayed after a stop")
	}
	if len(during) == 0 || during[0].Progress == nil || during[0].Progress.ElapsedS > 1 {
		t.Errorf("the second try: %+v", during)
	}
}

// The entry goes also when the stop ends in a panic.
func TestStopProgressGoesWithAPanic(t *testing.T) {
	g, _ := powerRig(t)
	var held bool
	g.ops.stopGraceFn = func(int) {
		_, held = g.routes.stopOf(g.svc)
		panic("Docker is gone")
	}
	func() {
		defer func() { recover() }()
		g.runner.stopContainers(t.Context(), g.svc)
	}()
	if _, ok := g.routes.stopOf(g.svc); !held || ok {
		t.Errorf("held %v, still there %v", held, ok)
	}
}

// services.get gives the window before a memory kill, five minutes before to ten seconds
// after it (plan 0069, D7).
func TestServiceGetGivesTheWindowOfAKill(t *testing.T) {
	g, _ := powerRig(t)
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	mustExec(t, g.st, `UPDATE services SET last_oom_at = ? WHERE id = ?`, at.Format(timeLayout), g.svc)
	out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	oom := out.(ServiceOut).OOM
	if oom == nil || oom.LogsFrom != at.Add(-5*time.Minute).Format(timeLayout) || oom.LogsUntil != at.Add(10*time.Second).Format(timeLayout) {
		t.Errorf("%+v", oom)
	}
}

package autoupdate

import (
	"testing"
	"time"
)

func st(level Level, w *Window, loud bool, repo string) *State {
	return &State{Level: level, Window: w, Loud: loud, ApprovedRepo: repo}
}

func TestClassifyBothDirections(t *testing.T) {
	win := &Window{Start: 180, End: 300, TZ: "UTC"}
	long := &Window{Start: 120, End: 360, TZ: "UTC"}
	moved := &Window{Start: 240, End: 360, TZ: "UTC"}
	base := st(LevelPatch, win, false, "docker.io/library/nginx")
	cases := []struct {
		name            string
		from, to        *State
		resume          bool
		widens, narrows bool
		reason          string
	}{
		{"off to on", nil, base, false, true, false, ReasonOn},
		{"on to off", base, nil, false, false, true, ReasonOff},
		{"patch to minor", base, st(LevelMinor, win, false, base.ApprovedRepo), false, true, false, ReasonLevelWider},
		{"minor to patch", st(LevelMinor, win, false, base.ApprovedRepo), base, false, false, true, ReasonLevelNarrower},
		{"window removed", base, st(LevelPatch, nil, false, base.ApprovedRepo), false, true, false, ReasonWindowRemoved},
		{"window added", st(LevelPatch, nil, false, base.ApprovedRepo), base, false, false, true, ReasonWindowAdded},
		{"window longer", base, st(LevelPatch, long, false, base.ApprovedRepo), false, true, false, ReasonWindowLonger},
		{"window shorter", st(LevelPatch, long, false, base.ApprovedRepo), base, false, false, true, ReasonWindowShorter},
		{"window moved", base, st(LevelPatch, &Window{Start: 240, End: 360, TZ: "UTC"}, false, base.ApprovedRepo), false, true, false, ReasonWindowMoved},
		{"quiet to loud", base, st(LevelPatch, win, true, base.ApprovedRepo), false, false, true, ReasonNotifyLoud},
		{"loud to quiet", st(LevelPatch, win, true, base.ApprovedRepo), base, false, true, false, ReasonNotifyQuiet},
		{"new repo", base, st(LevelPatch, win, false, "ghcr.io/acme/api"), false, true, false, ReasonRepoChanged},
		{"resume", base, base, true, true, false, ReasonResume},
		{"resume of an off policy", nil, nil, true, true, false, ReasonResume},
		{"nothing", base, base, false, false, false, ""},
		{"off to off", nil, nil, false, false, false, ""},
	}
	_ = moved
	for _, c := range cases {
		v := Classify(c.from, c.to, c.resume)
		if v.Widens != c.widens || v.Narrows != c.narrows {
			t.Errorf("%s: widens %v narrows %v (%v), want %v %v", c.name, v.Widens, v.Narrows, v.Reasons, c.widens, c.narrows)
		}
		if c.reason != "" && !v.Has(c.reason) {
			t.Errorf("%s: reasons %v lack %s", c.name, v.Reasons, c.reason)
		}
	}
	// A mixed change widens and narrows, with both reasons.
	v := Classify(base, st(LevelMinor, nil, true, base.ApprovedRepo), false)
	if !v.Widens || !v.Narrows || len(v.Reasons) != 3 {
		t.Fatalf("mixed: %+v", v)
	}
}

func TestDueAndEligible(t *testing.T) {
	old := Settle
	defer func() { Settle = old }()
	Settle = 24 * time.Hour
	now := utc(2026, 12, 11, 12, 0)
	p := &Policy{Enabled: true, Level: LevelPatch, CandidateRef: "1.2.4", CandidateDigest: "sha256:a", CandidateSeenAt: now.Add(-2 * time.Hour).Unix(), CandidateCheckedAt: now.Unix(), LastAt: now.Add(-48 * time.Hour).Unix()}
	if d, ok := p.Due(now); !ok || !d.Equal(now.Add(22*time.Hour)) {
		t.Fatalf("settling: %v %v", d, ok)
	}
	p.CandidateSeenAt = now.Add(-30 * time.Hour).Unix()
	if d, ok := p.Due(now); !ok || !d.Equal(now) {
		t.Fatalf("settled, no window: %v %v", d, ok)
	}
	p.Window = &Window{Start: 180, End: 300, TZ: "UTC"}
	if d, _ := p.Due(now); !d.Equal(utc(2026, 12, 12, 3, 0)) {
		t.Fatalf("settled, window closed: %v", d)
	}
	// The window opening wins when it is later than the settle time, and the settle time
	// wins when the window is open before it.
	p.CandidateSeenAt = now.Add(-2 * time.Hour).Unix() // settles 2026-12-12 10:00
	if d, _ := p.Due(now); !d.Equal(utc(2026, 12, 13, 3, 0)) {
		t.Fatalf("settle ends after the day's window: %v", d)
	}
	for name, mod := range map[string]func(*Policy){
		"off":     func(p *Policy) { p.Enabled = false },
		"paused":  func(p *Policy) { p.PausedAt = 1 },
		"running": func(p *Policy) { p.LastOutcome = OutcomeRunning },
		"skipped": func(p *Policy) { p.SkipDigest = "sha256:a" },
		"tried":   func(p *Policy) { p.LastAt = p.CandidateCheckedAt },
		"none":    func(p *Policy) { p.CandidateRef, p.CandidateDigest = "", "" },
	} {
		q := *p
		mod(&q)
		if q.Eligible() {
			t.Errorf("%s: eligible", name)
		}
		if _, ok := q.Due(now); ok {
			t.Errorf("%s: due", name)
		}
	}
}

func TestNormaliseRepo(t *testing.T) {
	for in, want := range map[string]string{
		"nginx:1.27.3": "docker.io/library/nginx", "DOCKER.IO/library/nginx": "docker.io/library/nginx", "ghcr.io/acme/api:1.2.3": "ghcr.io/acme/api",
		"GHCR.io/acme/api@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": "ghcr.io/acme/api",
		"registry.example:443/a/b:1": "registry.example/a/b", "registry.example:5000/a/b": "registry.example:5000/a/b", "acme/api:2": "docker.io/acme/api",
	} {
		got, err := NormaliseRepo(in)
		if err != nil || got != want {
			t.Errorf("%s: %q (%v), want %q", in, got, err, want)
		}
	}
	if _, err := NormaliseRepo("not a ref"); err == nil {
		t.Error("a bad reference was normalised")
	}
	if !SameRepo("docker.io/library/nginx", "nginx:1.28") || SameRepo("docker.io/library/nginx", "ghcr.io/library/nginx:1") || SameRepo("x", "!!") {
		t.Error("SameRepo")
	}
}

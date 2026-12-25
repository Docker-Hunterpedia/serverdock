package appcli

import (
	"strings"
	"testing"
)

func TestPreviews(t *testing.T) {
	p := newPanel(t).on("previews.list", m{"previews": []m{
		{"project": "shop", "number": 12, "state": "waiting", "fork": true, "needs_approval": true, "branch": "x", "commit": "abcdef0123456789", "addresses": []string{}, "server": "forks1"},
		{"project": "shop", "number": 7, "state": "active", "commit": "0123456789abcdef", "addresses": []string{"pr-7-web.example.com"}, "reason": "a\x1b[31mred"},
	}}).on("previews.rebuild", m{"project": "shop", "number": 7, "state": "creating"})
	r := signedIn(t, p)
	r.does(t, exitOK, "needs approval in the panel.", "", "previews", "shop")
	out := r.stdout.String()
	for _, part := range []string{"PR", "waiting", "abcdef012345", "fork or bot", "forks1", "own branch", "local", "pr-7-web.example.com"} {
		if !strings.Contains(out, part) {
			t.Errorf("no %q in %s", part, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Error("a text of the pull request can steer the terminal")
	}
	if _, body := p.calls("previews.list"); body != `{"project":"shop"}` {
		t.Errorf("%s", body)
	}
	r.does(t, exitOK, "pull request 7 is now creating.", "", "previews", "shop", "rebuild", "7")
	if _, body := p.calls("previews.rebuild"); body != `{"number":7,"project":"shop"}` {
		t.Errorf("%s", body)
	}
	n, _ := p.calls("previews.rebuild")
	for _, args := range [][]string{{"previews"}, {"previews", "shop", "rebuild"}, {"previews", "shop", "rebuild", "x"}, {"previews", "shop", "approve", "12"}} {
		r.does(t, exitUsage, "", "", args...)
	}
	if got, _ := p.calls("previews.rebuild"); got != n {
		t.Error("a refused command line rebuilt")
	}
	p.on("previews.rebuild", m{"project": "shop", "number": 12, "state": "waiting", "reason": "a new commit", "needs_approval": true})
	r.does(t, exitOK, "pull request 12 is now waiting: a new commit (needs approval in the panel).", "", "previews", "shop", "rebuild", "12")
	p.on("previews.rebuild", m{"project": "shop", "number": 7, "state": "removing", "reason_code": "reopened"})
	r.does(t, exitOK, "pull request 7 is now removing and starts again when the removal is done.", "", "previews", "shop", "rebuild", "7")
	p.on("previews.list", m{"previews": []m{}})
	r.does(t, exitOK, "shop has no previews.", "", "previews", "shop")
}

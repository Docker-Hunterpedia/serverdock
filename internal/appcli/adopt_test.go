package appcli

import (
	"strings"
	"testing"
)

func TestAdoptListAndStatus(t *testing.T) {
	p := newPanel(t)
	r := signedIn(t, p)
	of := func(state, stage string, working bool, actions ...string) m {
		return m{"adoptions": []m{{"project": "shop", "source": "old-shop", "state": state, "stage": stage, "working": working,
			"reason": "why\x1b[2J", "actions": actions, "services": []m{{"container": "shop-web-1", "service": "shop/web", "was_running": true, "gone": state == "returned"}}}}}
	}
	p.on("adopt.list", m{"adoptions": []m{}})
	r.does(t, exitOK, "Nothing has been adopted.", "", "adopt", "list")
	r.does(t, exitFailed, "", "no adoption of that name", "adopt", "status", "shop")

	p.on("adopt.list", of("adopted", "The new app runs", false, "go_back", "close"))
	r.does(t, exitOK, "old-shop  The new app runs", "", "adopt", "list")
	r.does(t, exitOK, "In the panel you can: go back, finish.", "", "adopt", "status", "shop")
	if _, body := p.calls("adopt.list"); body != `{"project":"shop"}` {
		t.Error(body)
	}
	p.on("adopt.list", of("copying", "Copying the data: 0 of 1 done", true, "go_back"))
	r.does(t, exitNotRun, "Copying the data", "", "adopt", "status", "shop")
	p.on("adopt.list", of("closed", "Finished", false))
	r.does(t, exitOK, "Closed by a person; look at the apps to see what runs.", "", "adopt", "status", "shop")
	p.on("adopt.list", of("returned", "The old app is not fully back", false, "close"))
	r.does(t, exitFailed, "gone", "", "adopt", "status", "shop")
	if s := r.stdout.String(); strings.ContainsRune(s, 0x1b) {
		t.Errorf("an escape reached the terminal: %q", s)
	}

	// What needs a session is not tried with a token.
	before := len(p.got)
	for _, sub := range []string{"plan", "start", "go-back", "close"} {
		r.does(t, exitFailed, "", "open Docker, then Adopt running containers, in the panel. Nothing was changed", "adopt", sub, "shop")
	}
	if len(p.got) != before {
		t.Error("the panel was asked")
	}
	r.does(t, exitUsage, "", "adopt list", "adopt")
}

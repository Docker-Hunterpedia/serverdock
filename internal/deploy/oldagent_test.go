package deploy

import (
	"errors"
	"strings"
	"testing"
)

// An agent too old for a large route list is named as such, to the person and to the jobs.
func TestARouteListTooLargeForAnOldAgentSaysUpdateIt(t *testing.T) {
	err := serr("web1", errRequestTooLarge)
	if !errors.Is(err, ErrAgentTooOld) || !strings.Contains(err.Error(), "update the agent of this server") {
		t.Errorf("%v", err)
	}
	if n := oldAgentNotice(err); !strings.Contains(n, "update the agent of this server (web1)") || !strings.HasPrefix(n, "Saved, but not applied") {
		t.Errorf("%q", n)
	}
}

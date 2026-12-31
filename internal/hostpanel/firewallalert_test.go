package hostpanel

import (
	"strings"
	"testing"

	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The alert of a change names the SSH rule, the addresses and the kept ports.
func TestTheFirewallAlertSaysWhatWasSet(t *testing.T) {
	for name, c := range map[string]struct {
		values map[string]string
		want   []string
	}{
		"these": {map[string]string{"state": On, "ssh": "these", "addresses": "203.0.113.7,2001:db8::/32", "keep": "tcp/25,udp/53", "ufw": Yes},
			[]string{"SSH for only 203.0.113.7, 2001:db8::/32.", "kept open by hand: tcp/25, udp/53.", "ufw is turned off", "goes back unless"}},
		"everybody": {map[string]string{"state": On, "ssh": "everybody"}, []string{"SSH for everybody.", "kept open by hand: none."}},
		"off":       {map[string]string{"state": Off}, []string{"turned off from the dashboard."}},
	} {
		t.Run(name, func(t *testing.T) {
			got := firewallAlertText(c.values)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
		})
	}
}

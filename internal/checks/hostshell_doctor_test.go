package checks

import (
	"strings"
	"testing"
)

func TestDoctorSaysTheShellOnTheServer(t *testing.T) {
	for name, c := range map[string]struct {
		conf, say string
		state     State
	}{
		"off":            {"", "Off.", Ok},
		"on":             {"user=deploy\nallow_root=no\ncan_become_root=no\n", "On, as deploy.", Ok},
		"can be root":    {"user=deploy\nallow_root=yes\ncan_become_root=yes\n", "when it was turned on", Warn},
		"hostile values": {"user=a\x1b[2J\ncan_become_root=no\n", "On, as a", Ok},
	} {
		env, m, _ := doctorEnv()
		if c.conf != "" {
			m.file(hostShellConfPath, c.conf, 0o644, 0, 0)
		}
		x := expectState(t, runOK(t, env), IDHostShell, c.state)
		if !strings.Contains(x.Detail, c.say) || strings.ContainsRune(x.Detail, 0x1b) {
			t.Errorf("%s: %q", name, x.Detail)
		}
	}
}

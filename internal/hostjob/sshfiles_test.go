package hostjob

import "testing"

func TestSSHFile(t *testing.T) {
	want := sshFileHeader + "PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin no\n"
	if got := string((SSHSettings{Password: SSHOff, Root: SSHOff}).Render()); got != want {
		t.Fatalf("%q", got)
	}
	for _, p := range []string{SSHOwn, SSHOff} {
		for _, r := range []string{SSHOwn, SSHKeys, SSHOff} {
			s := SSHSettings{Password: p, Root: r}
			if got, ok := ParseSSHFile(s.Render()); !ok || got != s {
				t.Errorf("%v: %v %v", s, got, ok)
			}
			// One byte more is somebody else's file.
			if _, ok := ParseSSHFile(append(s.Render(), '\n')); ok {
				t.Errorf("%v: a changed file was taken for ours", s)
			}
		}
	}
}

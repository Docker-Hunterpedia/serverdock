package checks

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// deniedFS answers "permission denied" for the listed paths (cloud-init's 0600 drop-in).
type deniedFS struct {
	*memFS
	denied map[string]bool
}

func (d deniedFS) ReadFile(name string, limit int) ([]byte, error) {
	if d.denied[name] {
		return nil, fs.ErrPermission
	}
	return d.memFS.ReadFile(name, limit)
}

func sshdFS(main string, dropIns map[string]string) *memFS {
	m := newMemFS().file(SSHDConfigPath, main, 0o644, 0, 0)
	for n, c := range dropIns {
		m.file("/etc/ssh/sshd_config.d/"+n, c, 0o644, 0, 0)
	}
	return m
}

const ubuntuMain = "Include /etc/ssh/sshd_config.d/*.conf\n#PasswordAuthentication yes\nKbdInteractiveAuthentication no\nUsePAM yes\n"

func TestSSHPasswordFromConfigAndDropIns(t *testing.T) {
	cases := []struct {
		name    string
		main    string
		dropIns map[string]string
		want    Tri
	}{
		{"default is yes", "UsePAM yes\n", nil, TriOn},
		{"ubuntu default with no drop-in", ubuntuMain, nil, TriOn},
		{"drop-in turns it off", ubuntuMain, map[string]string{"60-x.conf": "PasswordAuthentication no\n"}, TriOff},
		{"first value wins: 00 before 50", ubuntuMain, map[string]string{"00-serverdock.conf": "PasswordAuthentication no\n", "50-cloud-init.conf": "PasswordAuthentication yes\n"}, TriOff},
		{"first value wins: cloud-init yes first", ubuntuMain, map[string]string{"50-cloud-init.conf": "PasswordAuthentication yes\n", "60-x.conf": "PasswordAuthentication no\n"}, TriOn},
		{"main file before include wins", "PasswordAuthentication no\nInclude sshd_config.d/*.conf\nKbdInteractiveAuthentication no\n", map[string]string{"50-cloud-init.conf": "PasswordAuthentication yes\n"}, TriOff},
		{"key=value form and case", "passwordauthentication=no\nKbdInteractiveAuthentication NO\n", nil, TriOff},
		{"PAM keyboard-interactive still asks for a password", "PasswordAuthentication no\nUsePAM yes\n", nil, TriOn},
		{"old ChallengeResponse name", "PasswordAuthentication no\nChallengeResponseAuthentication no\nUsePAM yes\n", nil, TriOff},
		{"unknown value", "PasswordAuthentication maybe\n", nil, TriUnknown},
		{"authentication methods are not read yet", "AuthenticationMethods publickey\n", nil, TriUnknown},
		{"other files in the directory are not read", ubuntuMain, map[string]string{"notes.txt": "PasswordAuthentication no\n"}, TriOn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := SSHPasswordFromConfig(sshdFS(c.main, c.dropIns))
			if got.State != c.want {
				t.Fatalf("state %s (%s), want %s", got.State, got.Reason, c.want)
			}
			if got.Reason == "" {
				t.Error("every answer says why")
			}
		})
	}
}

func TestUnreadableDropInIsUnknownNeverOff(t *testing.T) {
	m := sshdFS(ubuntuMain, map[string]string{"10-ok.conf": "PasswordAuthentication no\n", "50-cloud-init.conf": "PasswordAuthentication yes\n"})
	got := SSHPasswordFromConfig(deniedFS{m, map[string]bool{"/etc/ssh/sshd_config.d/50-cloud-init.conf": true}})
	if got.State != TriUnknown {
		t.Fatalf("an unreadable drop-in must give unknown, got %s", got.State)
	}
	if !strings.Contains(got.Reason, "sudo serverdock doctor") {
		t.Errorf("the reason points at the doctor: %q", got.Reason)
	}
	// The main file unreadable or missing is unknown too.
	if got := SSHPasswordFromConfig(deniedFS{m, map[string]bool{SSHDConfigPath: true}}); got.State != TriUnknown {
		t.Errorf("unreadable main file: %s", got.State)
	}
	if got := SSHPasswordFromConfig(newMemFS()); got.State != TriUnknown {
		t.Errorf("missing main file: %s", got.State)
	}
}

func TestMatchBlockIsUnknown(t *testing.T) {
	main := "PasswordAuthentication no\nKbdInteractiveAuthentication no\nMatch Address 10.0.0.0/8\n  PasswordAuthentication yes\n"
	if got := SSHPasswordFromConfig(sshdFS(main, nil)); got.State != TriUnknown {
		t.Fatalf("a Match block that sets it must give unknown, got %s", got.State)
	}
	// A Match block that does not touch the deciding settings changes nothing.
	main = "PasswordAuthentication no\nKbdInteractiveAuthentication no\nMatch User git\n  X11Forwarding no\n"
	if got := SSHPasswordFromConfig(sshdFS(main, nil)); got.State != TriOff {
		t.Fatalf("an unrelated Match block: %s", got.State)
	}
	// A Match in a drop-in ends at that file's end.
	got := SSHPasswordFromConfig(sshdFS(ubuntuMain, map[string]string{"10-a.conf": "Match User git\n  X11Forwarding no\n", "20-b.conf": "PasswordAuthentication no\n"}))
	if got.State != TriOff {
		t.Fatalf("a Match block must not reach into the next file: %s", got.State)
	}
}

func TestSSHDTOutput(t *testing.T) {
	out := "port 22\npasswordauthentication no\nkbdinteractiveauthentication no\nusepam yes\n"
	if got := SSHDTOutput([]byte(out)); got.State != TriOff {
		t.Fatalf("got %s", got.State)
	}
	if got := SSHDTOutput([]byte("passwordauthentication yes\n")); got.State != TriOn {
		t.Fatalf("got %s", got.State)
	}
	if got := SSHDTOutput([]byte("sshd: no hostkeys available -- exiting.\n")); got.State != TriUnknown {
		t.Fatalf("got %s", got.State)
	}
}

func TestUpdatesPendingFromNotifierFile(t *testing.T) {
	notifier := "\n12 updates can be applied immediately.\n5 of these updates are standard security updates.\nTo see these additional updates run: apt list --upgradable\n"
	m := newMemFS().file(UpdatesNotifierPath, notifier, 0o644, 0, 0).file(AutoUpgradesPath, "APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n", 0o644, 0, 0)
	u := UpdatesFromFiles(m)
	if !u.Known || u.Pending != 12 || u.Security != 5 || u.Automatic != TriOn {
		t.Fatalf("got %+v", u)
	}
	one := "1 update can be applied immediately.\n1 of these updates is a standard security update.\n"
	u = UpdatesFromFiles(newMemFS().file(UpdatesNotifierPath, one, 0o644, 0, 0).file(AutoUpgradesPath, "APT::Periodic::Unattended-Upgrade \"0\";\n", 0o644, 0, 0))
	if !u.Known || u.Pending != 1 || u.Security != 1 || u.Automatic != TriOff {
		t.Fatalf("got %+v", u)
	}
	u = UpdatesFromFiles(newMemFS().file(UpdatesNotifierPath, "0 updates can be applied immediately.\n", 0o644, 0, 0))
	if !u.Known || u.Pending != 0 || u.Automatic != TriUnknown {
		t.Fatalf("got %+v", u)
	}
	// Missing or not understood is not known, never zero.
	if u := UpdatesFromFiles(newMemFS()); u.Known {
		t.Fatalf("missing file: %+v", u)
	}
	if u := UpdatesFromFiles(newMemFS().file(UpdatesNotifierPath, "something else\n", 0o644, 0, 0)); u.Known {
		t.Fatalf("unknown text: %+v", u)
	}
}

func TestListeningPortsFromProcNet(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1001 1
   1: 0100007F:46E8 00000000:0000 0A 00000000:00000000 00:00000000 00000000   999        0 1002 1
   2: 0100007F:0035 00000000:0000 0A 00000000:00000000 00:00000000 00000000   101        0 1003 1
   3: 0A00000A:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1004 1
   4: 00000000:01BB 0100007F:9C40 01 00000000:00000000 00:00000000 00000000     0        0 1005 1
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2001 1
   1: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2002 1
   2: 0000000000000000FFFF00000100007F:2382 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2003 1
`
	m := newMemFS().file("/proc/net/tcp", tcp, 0o444, 0, 0).file("/proc/net/tcp6", tcp6, 0o444, 0, 0)
	got, ok := PublicListeners(m)
	if !ok {
		t.Fatal("the files were readable")
	}
	// 22 on 0.0.0.0, 5432 on 10.0.0.10, 443 on ::. Loopback (127.0.0.1, ::1 and the
	// v4-mapped 127.0.0.1) is left out, and so is a connection that is not listening.
	want := []int{22, 443, 5432}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if _, ok := PublicListeners(newMemFS()); ok {
		t.Error("no file: not ok")
	}
	a, ok := ParseProcNetAddr("0A00000A")
	if !ok || a != netip.MustParseAddr("10.0.0.10") {
		t.Errorf("got %v", a)
	}
}

func goodStatus() *HostStatus {
	return &HostStatus{Format: HostStatusFormat, Checks: &HostStatusChecks{WrittenAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), SSHPassword: TriOff, Firewall: FirewallNone}}
}

func TestStatusFileNoFollowCappedStrict(t *testing.T) {
	good := `{"format":1,"checks":{"written_at":"2026-12-10T09:00:00Z","ssh_password":"off","firewall":"ufw"}}`
	m := newMemFS().file(HostStatusPath, good, 0o644, 0, 0)
	h, err := ReadHostStatus(m, HostStatusPath)
	if err != nil || h.Checks.SSHPassword != TriOff || h.Checks.Firewall != FirewallUFW {
		t.Fatalf("good file: %+v %v", h, err)
	}
	bad := map[string]string{
		"unknown field":   `{"format":1,"checks":{"written_at":"2026-12-10T09:00:00Z","ssh_password":"off","firewall":"ufw","x":1}}`,
		"bad enum":        `{"format":1,"checks":{"written_at":"2026-12-10T09:00:00Z","ssh_password":"maybe","firewall":"ufw"}}`,
		"bad firewall":    `{"format":1,"checks":{"written_at":"2026-12-10T09:00:00Z","ssh_password":"off","firewall":"pf"}}`,
		"no time":         `{"format":1,"checks":{"ssh_password":"off","firewall":"ufw"}}`,
		"newer format":    `{"format":2}`,
		"two documents":   good + good,
		"not json":        `ssh_password=off`,
		"larger than cap": `{"format":1` + strings.Repeat(" ", MaxHostStatus) + `}`,
	}
	for name, body := range bad {
		m := newMemFS().file(HostStatusPath, body, 0o644, 0, 0)
		if _, err := ReadHostStatus(m, HostStatusPath); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A link is refused, and so is a file the service user (or anyone but root) owns or can write.
	if _, err := ReadHostStatus(newMemFS().file("/x", good, 0o644, 0, 0).link(HostStatusPath, "/x"), HostStatusPath); err == nil {
		t.Error("a link was followed")
	}
	if _, err := ReadHostStatus(newMemFS().file(HostStatusPath, good, 0o644, 999, 999), HostStatusPath); err == nil {
		t.Error("a file not owned by root was accepted")
	}
	if _, err := ReadHostStatus(newMemFS().file(HostStatusPath, good, 0o666, 0, 0), HostStatusPath); err == nil {
		t.Error("a world-writable file was accepted")
	}
	if _, err := ReadHostStatus(newMemFS(), HostStatusPath); err != ErrNoHostStatus {
		t.Errorf("missing: %v", err)
	}
}

func TestStatusFileWrittenTempThenRename(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "serverdock-host")
	if err := WriteHostStatus(dir, goodStatus()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(dir)
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("dir mode: %v %v", st, err)
	}
	fst, err := os.Lstat(filepath.Join(dir, "status.json"))
	if err != nil || !fst.Mode().IsRegular() || fst.Mode().Perm() != 0o644 {
		t.Fatalf("file: %v %v", fst, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "status.json"))
	if _, err := DecodeHostStatus(b); err != nil {
		t.Fatalf("written file does not read back: %v", err)
	}
	// No temporary file is left behind, and a second write replaces the file.
	h := goodStatus()
	h.Checks.SSHPassword = TriOn
	if err := WriteHostStatus(dir, h); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("left behind: %v", ents)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "status.json"))
	if !strings.Contains(string(b), `"ssh_password":"on"`) {
		t.Fatalf("not replaced: %s", b)
	}
	// A status.json that is a link is replaced, never written through.
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "status.json"))
	if err := os.Symlink(target, filepath.Join(dir, "status.json")); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostStatus(dir, goodStatus()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatal("the write went through a link")
	}
	// A directory others can write is refused; an invalid value is never written.
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostStatus(dir, goodStatus()); err == nil {
		t.Error("a group- or world-writable directory was accepted")
	}
	bad := goodStatus()
	bad.Checks.Firewall = "pf"
	if err := WriteHostStatus(t.TempDir(), bad); err == nil {
		t.Error("an invalid status was written")
	}
}

// B1: under the doctor's 0077 umask Mkdir made the directory 0700 and the service (another
// user) could not read the status file. The directory is widened to 0755, also when an
// older run already left it 0700.
func TestStatusDirReadableUnderRestrictiveUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "serverdock-host")
	if err := WriteHostStatus(dir, goodStatus()); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(dir); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("new dir mode under umask 0077: %v %v", st.Mode().Perm(), err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostStatus(dir, goodStatus()); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(dir); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("existing 0700 dir not widened: %v %v", st.Mode().Perm(), err)
	}
}

func TestDoctorHostSecurityChecksFeedTheStatusFile(t *testing.T) {
	env, _, _, fr := goodHost()
	env.Mode = ModeDoctor
	fr.out = map[string]string{"sshd -T": "port 22\npasswordauthentication no\nkbdinteractiveauthentication no\nusepam yes\n", "ufw status": "Status: active\n"}
	fr.err = map[string]error{}
	rep := Run(context.Background(), env)
	ssh, ok := rep.Result(IDSSHPassword)
	if !ok || ssh.State != Ok || !strings.Contains(ssh.Detail, "from sshd -T") {
		t.Fatalf("ssh check: %+v", ssh)
	}
	h := HostStatusFromReport(rep, time.Unix(1_800_000_000, 0))
	if h.Checks.SSHPassword != TriOff || h.Checks.Firewall != FirewallUFW {
		t.Fatalf("status: %+v", h.Checks)
	}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	// Without root, sshd -T fails: the files are read, and the status file gets "unknown".
	delete(fr.out, "sshd -T")
	fr.err["sshd -T"] = errors.New("exit status 1")
	rep = Run(context.Background(), env)
	if h := HostStatusFromReport(rep, time.Now()); h.Checks.SSHPassword != TriUnknown {
		t.Fatalf("a file-based answer reached the status file: %+v", h.Checks)
	}
}

func FuzzSSHDConfig(f *testing.F) {
	f.Add(ubuntuMain, "PasswordAuthentication no\n")
	f.Add("Match all\nPasswordAuthentication yes\n", "Include /etc/ssh/sshd_config.d/*.conf\n")
	f.Add("Include sshd_config.d/*\n", "Include sshd_config.d/*\n")
	f.Fuzz(func(t *testing.T, main, dropIn string) {
		m := sshdFS(main, map[string]string{"a.conf": dropIn, "b.conf": dropIn})
		got := SSHPasswordFromConfig(m)
		switch got.State {
		case TriOn, TriOff, TriUnknown:
		default:
			t.Fatalf("state %q", got.State)
		}
	})
}

func FuzzStatusFile(f *testing.F) {
	f.Add([]byte(`{"format":1,"checks":{"written_at":"2026-12-10T09:00:00Z","ssh_password":"off","firewall":"ufw"}}`))
	f.Add([]byte(`{"format":1}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := DecodeHostStatus(b)
		if err != nil {
			return
		}
		if verr := h.Validate(); verr != nil {
			t.Fatalf("accepted an invalid status: %v", verr)
		}
	})
}

package hostjob

import (
	"slices"
	"strings"
	"testing"
)

const sshdDefault = `port 22
pubkeyauthentication yes
passwordauthentication no
permitrootlogin without-password
authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2
authorizedkeyscommand none
strictmodes yes
authenticationmethods any
revokedkeys none
forcecommand none
chrootdirectory none
pubkeyacceptedalgorithms ssh-ed25519,rsa-sha2-256`

func TestParseSSHD(t *testing.T) {
	c := ParseSSHD(strings.Split(sshdDefault, "\n"))
	files, standard := c.OwnKeyFiles()
	if !c.OK || !c.PubkeyAuth || c.PasswordAuth || c.PermitRootLogin != "without-password" || !standard || len(files) != 2 ||
		c.KeysCommand != "" || c.AllowDeny || c.ForceCommand || c.RevokedKeys || c.ChrootedSessions || !c.StrictModes ||
		!c.Alone("publickey") || !c.Accepts("ssh-rsa") || !c.Accepts("ssh-ed25519") || c.Accepts("ecdsa-sha2-nistp256") {
		t.Errorf("%+v %v %v", c, files, standard)
	}
	for name, change := range map[string]struct {
		line string
		is   func(SSHDConfig) bool
	}{
		"allow users":     {"allowusers bob", func(c SSHDConfig) bool { return c.AllowDeny }},
		"deny groups":     {"denygroups x", func(c SSHDConfig) bool { return c.AllowDeny }},
		"forced":          {"forcecommand /bin/x", func(c SSHDConfig) bool { return c.ForceCommand }},
		"revoked":         {"revokedkeys /etc/x", func(c SSHDConfig) bool { return c.RevokedKeys }},
		"a key command":   {"authorizedkeyscommand /usr/bin/x %u", func(c SSHDConfig) bool { return c.KeysCommand != "" }},
		"both methods":    {"authenticationmethods publickey,password", func(c SSHDConfig) bool { return !c.Alone("publickey") && !c.Alone("password") }},
		"either method":   {"authenticationmethods publickey password", func(c SSHDConfig) bool { return c.Alone("publickey") && c.Alone("password") }},
		"another place":   {"authorizedkeysfile /etc/ssh/keys/%u", func(c SSHDConfig) bool { _, ok := c.OwnKeyFiles(); return !ok }},
		"only the second": {"authorizedkeysfile .ssh/authorized_keys2", func(c SSHDConfig) bool { _, ok := c.OwnKeyFiles(); return !ok }},
		"with %h":         {"authorizedkeysfile %h/.ssh/authorized_keys", func(c SSHDConfig) bool { _, ok := c.OwnKeyFiles(); return ok }},
		"both places":     {"authorizedkeysfile .ssh/authorized_keys /etc/k/%u", func(c SSHDConfig) bool { _, ok := c.OwnKeyFiles(); return !ok }},
	} {
		if !change.is(ParseSSHD(append(strings.Split(sshdDefault, "\n"), change.line))) {
			t.Errorf("%s is not seen", name)
		}
	}
	for _, missing := range []string{"pubkeyauthentication", "passwordauthentication", "permitrootlogin", "authorizedkeysfile"} {
		lines := slices.DeleteFunc(strings.Split(sshdDefault, "\n"), func(l string) bool { return strings.HasPrefix(l, missing) })
		if ParseSSHD(lines).OK {
			t.Errorf("OK without %s", missing)
		}
	}
	for text, want := range map[string]bool{
		"#Match User x\nPasswordAuthentication no\n": false,
		"match user x\n":       true,
		"  Match=Address *\n":  true,
		"\"Match\" User x\n":   true,
		"Matching no\n":        false,
		"Include x\nMatch all": true,
	} {
		if match, _ := SSHDFile([]byte(text)); match != want {
			t.Errorf("%q: %v", text, match)
		}
	}
	if _, inc := SSHDFile([]byte("Include /etc/ssh/sshd_config.d/*.conf other # c\n")); !slices.Equal(inc, []string{"/etc/ssh/sshd_config.d/*.conf", "other"}) {
		t.Errorf("includes %v", inc)
	}
}

func FuzzSSHD(f *testing.F) {
	f.Add(sshdDefault)
	f.Add("authorizedkeysfile %h/%u\nallowusers \x00\nMatch all")
	f.Fuzz(func(t *testing.T, s string) {
		c := ParseSSHD(strings.Split(s, "\n"))
		files, standard := c.OwnKeyFiles()
		for _, f := range files {
			if f != KeyFile && f != KeyFile2 {
				t.Fatalf("a file of another name: %q", f)
			}
		}
		if standard && !slices.Contains(files, KeyFile) {
			t.Fatal("standard without authorized_keys")
		}
		c.Accepts("ssh-rsa")
		SSHDFile([]byte(s))
	})
}

func TestSignInKey(t *testing.T) {
	// The shape of a fingerprint; no key is behind it.
	testFingerprint := "SHA256:" + strings.Repeat("a", 43)
	ok := "Accepted publickey for deploy from 10.0.0.1 port 5022 ssh2: ED25519 " + testFingerprint
	if SignInKey(ok) != testFingerprint {
		t.Error("a sign-in is not read")
	}
	for _, m := range []string{
		"Invalid user " + ok + " from 10.0.0.2 port 1",
		"Failed publickey for deploy from 10.0.0.1 port 5022 ssh2: ED25519 " + testFingerprint,
		"Accepted password for deploy from 10.0.0.1 port 5022 ssh2",
		" " + ok,
	} {
		if SignInKey(m) != "" {
			t.Errorf("read from %q", m)
		}
	}
}

// Every path that could mean something to systemd, or lies elsewhere, is refused.
func TestValidFolder(t *testing.T) {
	for _, p := range []string{"/mnt/disk", "/media/usb/backups", "/srv/b", "/backup/sd", "/data/a.b-c_d"} {
		if !ValidFolder(p) {
			t.Errorf("%s is refused", p)
		}
	}
	for _, p := range []string{"", "/", "/mnt", "/srv", "/backup", "mnt/x", "/etc/x", "/var/lib/serverdock", "/mnt2/x", "/mnt/x/", "/mnt//x", "/mnt/../etc",
		"/mnt/./x", "/mnt/.hidden", "/mnt/-x", "/mnt/a b", "/mnt/a%n", "/mnt/a\nReadWritePaths=/", "/mnt/a\"b", "/mnt/a'b", "/mnt/a\\x20b",
		"/mnt/a:b", "/mnt/\u00e9", "/mnt/a\tb", "/mnt/" + strings.Repeat("a", 65), "/mnt/" + strings.Repeat("a/", 100) + "a"} {
		if ValidFolder(p) {
			t.Errorf("%q is accepted", p)
		}
	}
}

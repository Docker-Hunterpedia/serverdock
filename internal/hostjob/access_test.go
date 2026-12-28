package hostjob

import (
	"context"
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// testKey is a key of no use: its private half is known to anyone who reads this.
var testKey, testFingerprint = keyOf(1)

func keyOf(seed byte) (line, fingerprint string) {
	s := make([]byte, ed25519.SeedSize)
	s[0] = seed
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(s).Public())
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), ssh.FingerprintSHA256(pub)
}

func rsaKey(bits uint) string {
	n := new(big.Int).Lsh(big.NewInt(1), bits-1)
	n.SetBit(n, 0, 1)
	pub, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

func TestParseNewKey(t *testing.T) {
	got, err := ParseNewKey("  " + testKey + "  me@laptop\twork\u202e  \n")
	if err != nil || got.Line != testKey+" me@laptop work" || got.Fingerprint != testFingerprint || got.Type != "ssh-ed25519" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err = ParseNewKey(testKey); err != nil || got.Line != testKey {
		t.Errorf("without a name: %+v %v", got, err)
	}
	if _, err := ParseNewKey(rsaKey(2048)); err != nil {
		t.Errorf("RSA 2048: %v", err)
	}
	blob := strings.Fields(testKey)[1]
	for name, s := range map[string]string{
		"options":            `command="/bin/sh" ` + testKey,
		"an option of words": "restrict,pty " + testKey,
		"a second line":      testKey + "\n" + testKey,
		"a carriage return":  testKey + " a\rcommand=x",
		"another type word":  "ssh-rsa " + blob,
		"no type word":       "foo " + blob,
		"RSA 1024":           rsaKey(1024),
		"a security key":     "sk-ssh-ed25519@openssh.com " + blob,
		"dsa":                "ssh-dss " + blob,
		"cut":                testKey[:30],
		"a private key":      "-----BEGIN OPENSSH PRIVATE KEY-----",
		"nothing":            "",
		"too long":           testKey + " " + strings.Repeat("a", MaxNewKey),
	} {
		if _, err := ParseNewKey(s); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestParseAuthorizedKeys(t *testing.T) {
	other, otherFP := keyOf(2)
	blob := strings.Fields(testKey)[1]
	file := "# mine\n\n" + testKey + " laptop\r\n" + `  from="10.0.0.1",command="x y" ` + other + " ci\n" +
		"ssh-ed25519 broken\nfoo " + blob + "\n" + testKey
	keys, unreadable := ParseAuthorizedKeys([]byte(file))
	if len(keys) != 3 || unreadable != 2 {
		t.Fatalf("%+v, %d unreadable", keys, unreadable)
	}
	if k := keys[0]; k.Restricted || k.Fingerprint != testFingerprint || k.Name != "laptop" || file[k.Start:k.End] != testKey+" laptop\r\n" {
		t.Errorf("%+v", k)
	}
	if k := keys[1]; !k.Restricted || k.Fingerprint != otherFP || k.Name != "ci" {
		t.Errorf("%+v", k)
	}
	// The last line has no line break.
	if k := keys[2]; file[k.Start:k.End] != testKey || k.End != len(file) {
		t.Errorf("%+v", k)
	}
}

func FuzzAuthorizedKeys(f *testing.F) {
	f.Add([]byte("# c\n" + testKey + " n\n"))
	f.Add([]byte(`command="a b",no-pty ` + testKey + "\r\nssh-rsa AAAA\n\x00"))
	f.Add([]byte("\n\n\"" + testKey))
	f.Fuzz(func(t *testing.T, b []byte) {
		keys, unreadable := ParseAuthorizedKeys(b)
		last := 0
		for _, k := range keys {
			if k.Start < last || k.End <= k.Start || k.End > len(b) {
				t.Fatalf("lines overlap or leave the file: %+v", k)
			}
			last = k.End
			line := string(b[k.Start:k.End])
			if strings.Contains(strings.TrimSuffix(line, "\n"), "\n") {
				t.Fatalf("a key of more than one line: %q", line)
			}
			if !ValidFingerprint(k.Fingerprint) || strings.ContainsAny(k.Name, "\n\r\x00\x1b") {
				t.Fatalf("%+v", k)
			}
		}
		if unreadable < 0 {
			t.Fatal(unreadable)
		}
		// What may be added from a line is one line of type, key and name.
		if n, err := ParseNewKey(string(b)); err == nil {
			again, err := ParseNewKey(n.Line)
			if err != nil || again.Line != n.Line || again.Fingerprint != n.Fingerprint || strings.ContainsAny(n.Line, "\n\r") {
				t.Fatalf("%q then %+v %v", n.Line, again, err)
			}
		}
	})
}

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

func TestAccessValues(t *testing.T) {
	for _, c := range []struct {
		job    string
		values map[string]string
		ok     bool
	}{
		{JobKeyAdd, map[string]string{"account": "root", "key": testKey}, true},
		{JobKeyAdd, map[string]string{"account": "-x", "key": testKey}, false},
		{JobKeyAdd, map[string]string{"account": "a/b", "key": testKey}, false},
		{JobKeyAdd, map[string]string{"account": "root", "key": "restrict " + testKey}, false},
		{JobKeyAdd, map[string]string{"account": "root", "key": testKey, "file": "/etc/passwd"}, false},
		{JobKeyRemove, map[string]string{"account": "root", "fingerprint": testFingerprint}, true},
		{JobKeyRemove, map[string]string{"account": "root", "fingerprint": "SHA256:x"}, false},
		{JobTerminalSet, map[string]string{"state": "on", "account": "a", "allow_root": "no"}, true},
		{JobTerminalSet, map[string]string{"state": "off"}, true},
		{JobTerminalSet, map[string]string{"state": "off", "account": "a"}, false},
		{JobTerminalSet, map[string]string{"state": "on", "account": "a"}, false},
		{JobTerminalSet, map[string]string{"state": "on", "account": "a", "allow_root": "maybe"}, false},
		{JobFolderAdd, map[string]string{"path": "/srv/b"}, true},
		{JobFolderAdd, map[string]string{"path": "/etc"}, false},
		{JobFolderDrop, map[string]string{"path": "/srv/a b"}, false},
	} {
		_, _, err := CheckJob(Request{Job: c.job, Values: Values(c.values)})
		if (err == nil) != c.ok {
			t.Errorf("%s %v: %v", c.job, c.values, err)
		}
	}
	if _, _, err := CheckJob(Request{Job: RootReadKeys}); err == nil {
		t.Error("the read of keys is a job: it could be queued")
	}
	if _, _, err := CheckRootRead(Request{Job: JobKeyAdd}); err == nil {
		t.Error("a job is a read")
	}
}

type fakeCodes struct {
	used []string
	err  error
}

func (f *fakeCodes) UseCode(_ context.Context, session, code string) error {
	f.used = append(f.used, session+" "+code)
	return f.err
}

// The two actions that outlive a session take a code of their own, each time, and only after
// everything else that could refuse them.
func TestOwnCode(t *testing.T) {
	r := newRig(t)
	codes := &fakeCodes{}
	r.d.Codes, r.d.Hostname = codes, "box"
	reg := registry(t, r.d)
	add := `{"account":"sdops","key":"` + testKey + ` laptop","code":"111111"}`
	on := `{"account":"sdops","code":"222222"}`
	// No code window: the session's recent code is not asked for and would not be enough.
	for name, in := range map[string]string{ActionSSHKeyAdd: add, ActionTerminalOn: on} {
		r.q.payloads, codes.used = nil, nil
		res, err := invoke(t, r, reg, name, in)
		if err != nil || len(codes.used) != 1 || len(r.q.payloads) != 1 {
			t.Fatalf("%s: %v %v %v", name, res, err, codes.used)
		}
		codes.err = errors.New("wrong code")
		r.q.payloads = nil
		if _, err := invoke(t, r, reg, name, in); err == nil || len(r.q.payloads) != 0 {
			t.Errorf("%s with a wrong code: %v, %d queued", name, err, len(r.q.payloads))
		}
		codes.err = nil
		// Busy: the code is not used up.
		r.jobs.job, codes.used = true, nil
		if _, err := invoke(t, r, reg, name, in); err == nil || len(codes.used) != 0 {
			t.Errorf("%s while busy: %v %v", name, err, codes.used)
		}
		r.jobs.job = false
		r.d.Codes = nil
		if _, err := invoke(t, r, reg, name, in); err == nil || len(r.q.payloads) != 0 {
			t.Errorf("%s without a checker of codes: %v", name, err)
		}
		r.d.Codes = codes
	}
	if _, err := invoke(t, r, reg, ActionSSHKeyAdd, `{"account":"sdops","key":"`+testKey+`","code":""}`); err == nil {
		t.Error("a key was added without a code")
	}
	// Root: the server's name is typed.
	for _, in := range []string{
		`{"account":"root","allow_root":true,"code":"222222"}`,
		`{"account":"root","allow_root":true,"server_name":"other","code":"222222"}`,
	} {
		codes.used = nil
		if _, err := invoke(t, r, reg, ActionTerminalOn, in); err == nil || err.Error() != TextTypeName || len(codes.used) != 0 {
			t.Errorf("%s: %v", in, err)
		}
	}
	r.q.payloads = nil
	if _, err := invoke(t, r, reg, ActionTerminalOn, `{"account":"root","allow_root":true,"server_name":"box","code":"222222"}`); err != nil {
		t.Fatal(err)
	}
	if p, _ := decodePayload(r.q.payloads[0]); p.Values["allow_root"] != Yes || p.Values["state"] != On {
		t.Errorf("%+v", p)
	}
	// The console's marker wins, before a code is used; the dashboard's own does not.
	r.file(checks.HostShellOffMarker, "# Written by `serverdock host-shell disable`.\n")
	codes.used = nil
	if _, err := invoke(t, r, reg, ActionTerminalOn, on); err == nil || err.Error() != TextShellConsole || len(codes.used) != 0 {
		t.Errorf("against the console: %v", err)
	}
	r.file(checks.HostShellOffMarker, checks.HostShellPanelOff+"\n")
	if _, err := invoke(t, r, reg, ActionTerminalOn, on); err != nil {
		t.Errorf("after the dashboard's own off: %v", err)
	}
}

// The activity log, the status and the alert name a key by its fingerprint; its text and the
// person's name of it are in none.
func TestWhatIsKeptOfAKey(t *testing.T) {
	r := newRig(t)
	var alerts []string
	r.d.Alert = func(job int64, title, detail string) { alerts = append(alerts, title+" | "+detail) }
	values := map[string]string{"account": "sdops", "key": testKey + " secret-laptop-name"}
	p := Payload{Job: JobKeyAdd, Values: values, RequestID: testID}
	for _, state := range []string{StateSucceeded, StateUnknown, StateInterrupted, StateFailed} {
		r.d.record(7, p, state)
	}
	if len(alerts) != 3 || !strings.Contains(alerts[0], "sdops") || !strings.Contains(alerts[0], testFingerprint) {
		t.Errorf("alerts %v", alerts)
	}
	for _, s := range append(alerts, r.act.calls...) {
		if strings.Contains(s, "secret-laptop-name") || strings.Contains(s, strings.Fields(testKey)[1]) {
			t.Errorf("the key's text or name is kept: %s", s)
		}
	}
	in := RecordedIn{Job: JobKeyAdd, Values: Recorded(JobKeyAdd, values), State: StateSucceeded, RequestID: testID}
	if err := in.Validate(); err != nil {
		t.Errorf("what is recorded is refused: %v", err)
	}
	raw, _ := json.Marshal(p)
	if _, err := decodePayload(raw); err != nil {
		t.Errorf("payload: %v", err)
	}
	// The largest key that is added fits.
	raw, _ = json.Marshal(Payload{Job: JobKeyAdd, Values: map[string]string{"account": "sdops", "key": rsaKey(16384) + " " + strings.Repeat("n", 100)}, RequestID: testID})
	if _, err := decodePayload(raw); err != nil {
		t.Errorf("a large key: %v (%d bytes)", err, len(raw))
	}
	// Terminal off, a removed key and a removed folder raise nothing.
	alerts = nil
	r.d.record(8, Payload{Job: JobTerminalSet, Values: map[string]string{"state": Off}, RequestID: testID}, StateSucceeded)
	r.d.record(9, Payload{Job: JobKeyRemove, Values: map[string]string{"account": "a", "fingerprint": testFingerprint}, RequestID: testID}, StateSucceeded)
	r.d.record(10, Payload{Job: JobFolderDrop, Values: map[string]string{"path": "/srv/b"}, RequestID: testID}, StateSucceeded)
	if len(alerts) != 0 {
		t.Errorf("alerts %v", alerts)
	}
	r.d.record(11, Payload{Job: JobTerminalSet, Values: map[string]string{"state": On, "account": "sdops", "allow_root": No}, RequestID: testID}, StateSucceeded)
	r.d.record(12, Payload{Job: JobFolderAdd, Values: map[string]string{"path": "/srv/b"}, RequestID: testID}, StateSucceeded)
	if len(alerts) != 2 {
		t.Errorf("alerts %v", alerts)
	}
}

// A folder that a target uses stays, and both folder jobs wait for other jobs: they restart
// ServerDock.
func TestFolderRefusals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	v := map[string]string{"path": "/srv/b"}
	if got := r.d.Refuse(ctx, JobFolderDrop, v, 0); got != TextFolderUnknown {
		t.Errorf("without a way to ask: %q", got)
	}
	used, ask := true, error(nil)
	r.d.FolderInUse = func(context.Context, string) (bool, error) { return used, ask }
	if got := r.d.Refuse(ctx, JobFolderDrop, v, 0); got != TextFolderInUse {
		t.Errorf("in use: %q", got)
	}
	used, ask = false, errors.New("x")
	if got := r.d.Refuse(ctx, JobFolderDrop, v, 0); got != TextFolderUnknown {
		t.Errorf("not answered: %q", got)
	}
	ask = nil
	r.jobs.others = []jobs.RunningJob{{ID: 3}}
	for _, job := range []string{JobFolderAdd, JobFolderDrop} {
		if got := r.d.Refuse(ctx, job, v, 0); got != TextOtherJobs {
			t.Errorf("%s while a job runs: %q", job, got)
		}
	}
	r.jobs.others = nil
	for _, job := range []string{JobFolderAdd, JobFolderDrop} {
		if got := r.d.Refuse(ctx, job, v, 0); got != "" {
			t.Errorf("%s: %q", job, got)
		}
	}
}

func TestAccessSettings(t *testing.T) {
	r := newRig(t)
	on := true
	r.d.Terminal = func() (string, bool) { return "sdops", on }
	r.d.FolderProblem = func(p string) string {
		if p == "/mnt/gone" {
			return "not mounted"
		}
		return ""
	}
	if got := r.d.terminalSetting(); got != (TerminalSetting{State: TerminalOn, Account: "sdops"}) {
		t.Errorf("%+v", got)
	}
	on = false
	if got := r.d.terminalSetting(); got.State != TerminalOff || got.Account != "" {
		t.Errorf("%+v", got)
	}
	r.file(checks.HostShellOffMarker, "# console\n")
	if got := r.d.terminalSetting(); got.State != TerminalOffConsole {
		t.Errorf("%+v", got)
	}
	r.file(checks.HostFoldersPath, "# x\n/srv/b\n/mnt/gone\n")
	r.file(checks.HostFoldersDropIn, "ReadWritePaths=-/srv/b\nReadWritePaths=-/mnt/gone\n")
	if got := r.d.folders(); !slices.Equal(got, []FolderInfo{{Path: "/mnt/gone", Problem: "not mounted"}, {Path: "/srv/b"}}) {
		t.Errorf("%+v", got)
	}
	r.file(checks.HostFoldersDropIn, "")
	r.file(checks.HostFoldersPath, "/etc\n")
	if got := r.d.folders(); len(got) != 0 {
		t.Errorf("a list that is not root's: %+v", got)
	}
}

// Without the helpers, the list of keys is not made up.
func TestSSHKeysWithoutAnAnswer(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	a := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := reg.Invoke(context.Background(), a, ActionSSHKeys, json.RawMessage(`{}`), actions.Options{}); err == nil {
		t.Error("an answer out of nothing")
	}
}

// A connection that closes without a byte is "not asked" only when root's record does not
// hold the request.
func TestDroppedConnection(t *testing.T) {
	for name, c := range map[string]struct {
		record func(r *rig)
		want   string
	}{
		"no record yet":             {func(*rig) {}, TextNotReached},
		"a record that is not ours": {func(r *rig) { r.file(checks.HostJobsDir+"/"+RecordFile, "{}") }, TextUnknown},
	} {
		r := newRig(t)
		c.record(r)
		n := r.helper(func(Request, net.Conn) {})
		err := r.d.RunJob(context.Background(), job(false))
		if err == nil || err.Error() != c.want || *n != 1 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What cannot wait for the running job can be done on the server.
func TestRefusalNamesTheConsole(t *testing.T) {
	r := newRig(t)
	r.jobs.job = true
	reg := registry(t, r.d)
	for name, c := range map[string][2]string{
		ActionTerminalOff:  {`{}`, "sudo serverdock host-shell disable"},
		ActionSSHKeyRemove: {`{"account":"sdops","fingerprint":"` + testFingerprint + `"}`, "authorized_keys"},
	} {
		if _, err := invoke(t, r, reg, name, c[0]); err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := failureText(JobFolderDrop, ReasonRestart, ""); !strings.Contains(got, "without the folder") {
		t.Error(got)
	}
	if got := reasonText(JobFolderAdd, ReasonRestartLeft); strings.Contains(got, "was taken back") {
		t.Error(got)
	}
	if got := failureText(JobFolderAdd, ReasonDockerRoot, DetailNoDocker); !strings.Contains(got, "was not found") || !ValidDetail(DetailNoDocker) {
		t.Error(got)
	}
}

// The list and the drop-in that differ are said.
func TestFoldersThatDiffer(t *testing.T) {
	r := newRig(t)
	r.file(checks.HostFoldersPath, "/srv/listed\n/srv/both\n")
	r.file(checks.HostFoldersDropIn, "[Service]\nReadWritePaths=-/srv/both\nReadWritePaths=-/srv/written\nReadWritePaths=-/etc\n")
	got := r.d.folders()
	if len(got) != 3 || got[0] != (FolderInfo{Path: "/srv/both"}) || got[1].Path != "/srv/listed" || !strings.Contains(got[1].Problem, "do not name") ||
		got[2].Path != "/srv/written" || !strings.Contains(got[2].Problem, "Left over") {
		t.Errorf("%+v", got)
	}
}

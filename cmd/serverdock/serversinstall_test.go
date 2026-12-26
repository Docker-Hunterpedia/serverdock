package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/installscript"
)

// Tests of `serverdock servers install` (plan 0032 step 5). A fake ssh, ssh-keyscan, ssh-keygen and
// sudo on PATH record their argument lists and standard input; the fake ssh can also run the remote
// command here, with sh, so the real stage scripts are exercised against a real file system.

const (
	siFP    = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	siToken = "sde_Zq7-Xw2_Lm9KpR4tVb8NcY1HdJ5sFg3AeUo6iTxWz0Q"
	// A real-looking host key fingerprint, 43 base64 characters after SHA256:.
	siHostKey = "SHA256:AbCdEfGhIjKlMnOpQrStUvWxYz0123456789AbCdEfG"
	siOther   = "SHA256:ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"
)

const fakeSSH = `#!/bin/sh
n=$(ls "$FAKE"/ssh.*.argv 2>/dev/null | wc -l); i=$((n + 1))
printf '%s\n' "$@" >"$FAKE/ssh.$i.argv"
env | grep -E '^(FAKE_SECRET_CHECK)=' >/dev/null
for a in "$@"; do
	if [ "$a" = -G ]; then cat "$FAKE/ssh-G.out" 2>/dev/null; exit 0; fi
done
for a in "$@"; do last=$a; stage=$stage${a#-T}; [ "$a" = -T ] && isA=1; done
[ -n "$isA" ] && last="A:$last"
case $last in
A:*)
	last=${last#A:}
	cat >"$FAKE/ssh.$i.stdin"
	if [ -f "$FAKE/stageA.out" ]; then cat "$FAKE/stageA.out"; exit "$(cat "$FAKE/stageA.rc" 2>/dev/null || echo 0)"; fi
	# Run the real stage here.
	sh -c "$last" <"$FAKE/ssh.$i.stdin"
	exit $? ;;
*)
	if [ -f "$FAKE/clean" ]; then :; fi
	case $last in *sha256sum*) ;; *) [ -f "$FAKE/runClean" ] && { sh -c "$last"; exit $?; }; exit 0;; esac
	if [ -f "$FAKE/stageB.rc" ]; then exit "$(cat "$FAKE/stageB.rc")"; fi
	[ -f "$FAKE/runB" ] || exit 0
	sh -c "$last"
	exit $? ;;
*)
	[ -f "$FAKE/runClean" ] && { sh -c "$last"; exit $?; }
	exit 0 ;;
esac
`

const fakeKeyscan = `#!/bin/sh
printf '%s\n' "$@" >"$FAKE/keyscan.argv"
cat "$FAKE/keyscan.out" 2>/dev/null
`

// fake ssh-keygen: -F NAME answers from $FAKE/known; -lf - prints "256 <fp> host (TYPE)" where the fingerprint is
// the second word of the key line it reads (the tests write keys as "host ssh-ed25519 FPTOKEN").
const fakeKeygen = `#!/bin/sh
printf '%s\n' "$@" >>"$FAKE/keygen.argv"
if [ "$1" = -F ]; then [ -f "$FAKE/known" ] && exit 0; exit 1; fi
if [ "$1" = -lf ]; then
	read -r host type blob
	echo "256 $blob $host ($type)"
	exit 0
fi
exit 1
`

const fakeSudo = `#!/bin/sh
echo "sudo $*" >>"$FAKE/sudo.log"
SUDO_UID=$(id -u); export SUDO_UID
exec "$@"
`

type siRig struct {
	t      *testing.T
	fake   string
	token  string
	out    bytes.Buffer
	errb   bytes.Buffer
	script []byte
}

func newSIRig(t *testing.T) *siRig {
	t.Helper()
	r := &siRig{t: t, fake: t.TempDir()}
	bin := t.TempDir()
	for name, text := range map[string]string{"ssh": fakeSSH, "ssh-keyscan": fakeKeyscan, "ssh-keygen": fakeKeygen, "sudo": fakeSudo} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", r.fake)
	r.script = []byte("#!/bin/sh\n# a stamped installer (test)\nprintf '%s\\n' \"$*\" >\"$FAKE/installer.args\"\ncat \"$3\" >/dev/null\nexit 0\n")
	// A token file, mine, mode 600.
	r.token = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(r.token, []byte(siToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(r.fake, "known"), nil, 0o644) // the host is in known_hosts unless a test removes it
	return r
}

func (r *siRig) env(terminal *os.File) sshEnv {
	return sshEnv{LookPath: exec.LookPath, Terminal: terminal, Stdout: &r.out, Stderr: &r.errb, Euid: os.Geteuid(),
		Installer: func() ([]byte, error) { return r.script, nil }, TempDir: func() (string, error) { return os.MkdirTemp("", "sdssh-test-") }}
}

func (r *siRig) args(extra ...string) []string {
	return append([]string{"--ssh", "admin@203.0.113.7", "--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", siFP, "--enroll-token-file", r.token}, extra...)
}

func (r *siRig) run(extra ...string) int {
	r.t.Helper()
	null, _ := os.Open(os.DevNull)
	defer null.Close()
	return runServersInstall(context.Background(), r.args(extra...), r.env(null))
}

func (r *siRig) sshCalls() [][]string {
	var calls [][]string
	for i := 1; ; i++ {
		b, err := os.ReadFile(filepath.Join(r.fake, fmt.Sprintf("ssh.%d.argv", i)))
		if err != nil {
			return calls
		}
		calls = append(calls, strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"))
	}
}

func (r *siRig) stdin(i int) string {
	b, _ := os.ReadFile(filepath.Join(r.fake, fmt.Sprintf("ssh.%d.stdin", i)))
	return string(b)
}

func (r *siRig) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.fake, name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

const stageADir = "/tmp/serverdock-install.AbCdEfGh12\n"

func hasArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}

// TestServersInstallArgvHasNoSecretAndFixedOptions: the token is on stage A's standard input only,
// never in an argument list of any program; every ssh carries the fixed options, never accept-new or no.
func TestServersInstallArgvHasNoSecretAndFixedOptions(t *testing.T) {
	r := newSIRig(t)
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "0")
	r.write("known", "")
	if code := r.run("--proxy", "--install-docker"); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, r.out.String(), r.errb.String())
	}
	calls := r.sshCalls()
	if len(calls) != 2 {
		t.Fatalf("want two connections (upload, run), got %d: %v", len(calls), calls)
	}
	if !strings.HasPrefix(r.stdin(1), siToken+"\n#!/bin/sh") {
		t.Errorf("stage A's standard input is the token line, then the installer: %.60q", r.stdin(1))
	}
	fixed := []string{"StrictHostKeyChecking=yes", "UpdateHostKeys=no", "ForwardAgent=no", "ForwardX11=no", "ClearAllForwardings=yes",
		"PermitLocalCommand=no", "ControlMaster=no", "ControlPath=none", "ConnectTimeout=15", "VerifyHostKeyDNS=no"}
	for i, argv := range calls {
		joined := strings.Join(argv, " ")
		if strings.Contains(joined, siToken) {
			t.Errorf("call %d: the token is in ssh's arguments", i+1)
		}
		for _, f := range fixed {
			if !hasArg(argv, f) {
				t.Errorf("call %d lacks -o %s", i+1, f)
			}
		}
		for _, bad := range []string{"StrictHostKeyChecking=no", "accept-new", "StrictHostKeyChecking=ask", "-A", "-X", "-Y", "-L", "-R", "-D", "-o BatchMode=yes"} {
			if strings.Contains(" "+joined+" ", " "+bad+" ") || strings.Contains(joined, "accept-new") {
				t.Errorf("call %d has %q", i+1, bad)
			}
		}
		if !hasArg(argv, "-p") || !hasArg(argv, "22") || !hasArg(argv, "admin@203.0.113.7") {
			t.Errorf("call %d: %v", i+1, argv)
		}
	}
	if !hasArg(calls[0], "-T") || hasArg(calls[0], "-t") {
		t.Errorf("stage A has no terminal: %v", calls[0])
	}
	if !hasArg(calls[1], "-t") {
		t.Errorf("stage B needs the terminal for sudo: %v", calls[1])
	}
	last := calls[1][len(calls[1])-1]
	for _, want := range []string{"sudo sh -c '", "' sh '" + strings.TrimSpace(stageADir) + "' '" + installscript.SHA256(r.script) + "' '--server' 'wss://hub.example:7443/agent/connect' '--ca-fingerprint' '" + siFP + "'",
		"'--proxy' '--install-docker'"} {
		if !strings.Contains(last, want) {
			t.Errorf("stage B's command lacks %q:\n%s", want, last)
		}
	}
	if strings.Contains(last, siToken) {
		t.Error("the token is in stage B's command")
	}
	// The other programs saw no token either.
	for _, f := range []string{"keyscan.argv", "keygen.argv"} {
		if b, _ := os.ReadFile(filepath.Join(r.fake, f)); strings.Contains(string(b), siToken) {
			t.Errorf("%s holds the token", f)
		}
	}
	if strings.Contains(r.out.String()+r.errb.String(), siToken) {
		t.Error("the token is in the output")
	}
}

func TestServersInstallRootUserSkipsSudo(t *testing.T) {
	r := newSIRig(t)
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "0")
	args := []string{"--ssh", "root@203.0.113.7", "--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", siFP, "--enroll-token-file", r.token}
	null, _ := os.Open(os.DevNull)
	defer null.Close()
	if code := runServersInstall(context.Background(), args, r.env(null)); code != 0 {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	last := r.sshCalls()[1]
	if strings.HasPrefix(last[len(last)-1], "sudo ") {
		t.Error("root does not need sudo")
	}
}

func TestHostKeyMismatchStopsBeforeConnecting(t *testing.T) {
	r := newSIRig(t)
	r.write("ssh-G.out", "hostname 203.0.113.7\nuser admin\n")
	r.write("keyscan.out", "203.0.113.7 ssh-ed25519 "+siOther+"\n# comment\n")
	code := r.run("--host-key", siHostKey)
	if code == 0 || !strings.Contains(r.errb.String(), "do not match --host-key (it offered: "+siOther+")") {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	for _, argv := range r.sshCalls() {
		if !hasArg(argv, "-G") {
			t.Errorf("ssh connected: %v", argv)
		}
	}
	if len(r.sshCalls()) > 1 {
		t.Error("more than the config query")
	}
	if strings.Contains(r.out.String(), "Stage A") {
		t.Error("stage A started")
	}
}

func TestHostKeyMatchWritesOnlyTheMatchingLine(t *testing.T) {
	r := newSIRig(t)
	r.write("ssh-G.out", "hostname 203.0.113.7\n")
	r.write("keyscan.out", "203.0.113.7 ssh-rsa "+siOther+"\n203.0.113.7 ssh-ed25519 "+siHostKey+"\n")
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "0")
	if code := r.run("--host-key", siHostKey, "--port", "2222"); code != 0 {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	calls := r.sshCalls()
	argv := calls[len(calls)-1]
	var kh string
	for _, a := range argv {
		if strings.HasPrefix(a, "UserKnownHostsFile=") {
			kh = strings.TrimPrefix(a, "UserKnownHostsFile=")
		}
	}
	if kh == "" || !hasArg(argv, "GlobalKnownHostsFile=/dev/null") || !hasArg(argv, "2222") {
		t.Fatalf("options: %v", argv)
	}
	if _, err := os.Stat(kh); err == nil {
		t.Error("the temporary known_hosts was left behind")
	}
	if b, _ := os.ReadFile(filepath.Join(r.fake, "keyscan.argv")); !strings.Contains(string(b), "2222") || !strings.Contains(string(b), "ed25519,ecdsa,rsa") {
		t.Errorf("keyscan: %s", b)
	}
}

func TestHostKeyRefusedThroughJumpHost(t *testing.T) {
	for _, g := range []string{"proxyjump bastion.example\n", "proxycommand ssh -W %h:%p bastion\n", "hostname x\nproxyjump jump\n"} {
		r := newSIRig(t)
		r.write("ssh-G.out", g)
		r.write("keyscan.out", "203.0.113.7 ssh-ed25519 "+siHostKey+"\n")
		if code := r.run("--host-key", siHostKey); code == 0 || !strings.Contains(r.errb.String(), "cannot be checked through a jump host") {
			t.Errorf("%q: %d %s", g, code, r.errb.String())
		}
		if _, err := os.Stat(filepath.Join(r.fake, "keyscan.argv")); err == nil {
			t.Error("keyscan ran after a jump host was seen")
		}
	}
	// "none" is not a jump host.
	r := newSIRig(t)
	r.write("ssh-G.out", "proxyjump none\nproxycommand none\n")
	r.write("keyscan.out", "203.0.113.7 ssh-ed25519 "+siHostKey+"\n")
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "0")
	if code := r.run("--host-key", siHostKey); code != 0 {
		t.Errorf("none: %d %s", code, r.errb.String())
	}
}

func TestUnknownHostWithoutHostKeyStops(t *testing.T) {
	r := newSIRig(t)
	if err := os.Remove(filepath.Join(r.fake, "known")); err != nil {
		t.Fatal(err)
	}
	if code := r.run(); code == 0 || !strings.Contains(r.errb.String(), "is not in your known_hosts") || !strings.Contains(r.errb.String(), "--host-key SHA256:") {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	if len(r.sshCalls()) != 0 {
		t.Errorf("ssh ran: %v", r.sshCalls())
	}
}

func TestUnstampedInstallerRefused(t *testing.T) {
	r := newSIRig(t)
	env := r.env(os.Stdin)
	env.Installer = installscript.Script // a development build embeds none
	if _, err := installscript.Script(); err == nil {
		t.Skip("this build embeds a stamped installer")
	}
	code := runServersInstall(context.Background(), r.args(), env)
	if code == 0 || !strings.Contains(r.errb.String(), "this build's installer is not stamped with release keys; use a release binary") {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	if len(r.sshCalls()) != 0 {
		t.Error("a process ran")
	}
	// A script that still has its @@ places is not stamped either.
	env.Installer = func() ([]byte, error) { return nil, installscript.ErrUnstamped }
	if code := runServersInstall(context.Background(), r.args(), env); code == 0 {
		t.Error("accepted")
	}
}

func TestServersInstallValidation(t *testing.T) {
	r := newSIRig(t)
	bad := [][]string{
		{"--ssh", "-oProxyCommand=x@host"},
		{"--ssh", "admin@-host"},
		{"--ssh", "admin@ho st"},
		{"--ssh", "Admin@host"},
		{"--ssh", "ad min@host"},
		{"--ssh", "admin@host;rm"},
		{"--ssh", "admin@host'x"},
		{"--ssh", "admin"},
		{"--port", "0"},
		{"--port", "70000"},
		{"--host-key", "SHA256:short"},
		{"--host-key", "MD5:aa"},
		{"--server", "ws://hub.example/agent/connect"},
		{"--server", "wss://hub.example:7443/agent/connect'x"},
		{"--ca-fingerprint", "sha256:zz"},
		{"--version", "1.2"},
		{"--version", "1.2.3;x"},
		{"--release-base-url", "http://mirror.example/r"},
		{"--release-base-url", "https://u:p@mirror.example/r"},
	}
	for _, b := range bad {
		args := r.args()
		// Later flags win: append the bad value.
		args = append(args, b...)
		null, _ := os.Open(os.DevNull)
		code := runServersInstall(context.Background(), args, r.env(null))
		null.Close()
		if code == 0 {
			t.Errorf("%v accepted", b)
		}
	}
	if len(r.sshCalls()) != 0 {
		t.Error("ssh ran for a bad value")
	}
	// An argument that is not a flag (a token on the command line, say) is refused.
	null, _ := os.Open(os.DevNull)
	defer null.Close()
	if code := runServersInstall(context.Background(), append(r.args(), siToken), r.env(null)); code == 0 || strings.Contains(r.errb.String(), siToken) {
		t.Errorf("a positional argument: %d %s", code, r.errb.String())
	}
	// A token file that is group readable is refused by the same rule as everywhere.
	os.Chmod(r.token, 0o640)
	if code := r.run(); code == 0 || strings.Contains(r.errb.String(), siToken) {
		t.Errorf("a loose token file: %d", code)
	}
}

// TestRemoteCommandQuoting: random valid values go through the real quoting and come out of a
// shell as exactly the words that went in.
func TestRemoteCommandQuoting(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:/@=,+-"
	shells := []string{"sh", "dash", "bash"}
	for i := 0; i < 200; i++ {
		var words []string
		for j := 0; j < 1+rng.Intn(5); j++ {
			n := 1 + rng.Intn(30)
			b := make([]byte, n)
			for k := range b {
				b[k] = alphabet[rng.Intn(len(alphabet))]
			}
			words = append(words, string(b))
		}
		for _, sh := range shells {
			path, err := exec.LookPath(sh)
			if err != nil {
				continue
			}
			cmd := exec.Command(path, "-c", "printf '%s\\n' "+sshQuoteAll(words))
			out, err := cmd.Output()
			if err != nil || string(out) != strings.Join(words, "\n")+"\n" {
				t.Fatalf("%s: %v %q vs %q", sh, err, out, words)
			}
		}
	}
	// A value with a quote never reaches the quoting step: validation refuses it first.
	defer func() {
		if recover() == nil {
			t.Error("a quote was quoted")
		}
	}()
	sshQuote("a'b")
}

// The constants sit inside one pair of single quotes, in a string a login shell parses: no quote, no !,
// no semicolon, no newline, never rm -rf.
func TestRemoteConstantsHaveNoSingleQuote(t *testing.T) {
	for name, c := range map[string]string{"A": stageA, "B": stageB, "clean": stageClean} {
		if strings.ContainsAny(c, "'!;\n") {
			t.Errorf("stage %s has a quote, !, semicolon or newline", name)
		}
	}
	o := &sshInstallOpts{user: "admin", installerSHA256: strings.Repeat("a", 64), Server: "wss://h:1/agent/connect", CAFingerprint: siFP}
	for _, c := range []string{remoteA(), o.remoteB("/tmp/serverdock-install.AbCdEfGh12"), remoteClean("/tmp/serverdock-install.AbCdEfGh12")} {
		if !strings.HasPrefix(c, "sh -c '") && !strings.HasPrefix(c, "sudo sh -c '") {
			t.Errorf("a remote command is not sh -c '<CONST>': %.40s", c)
		}
	}
}

func TestStageBNeverUsesRmRf(t *testing.T) {
	for _, c := range []string{stageA, stageB, stageClean} {
		for _, bad := range []string{"rm -rf", "rm -fr", "rm -r ", "-rf", "find ", "xargs"} {
			if strings.Contains(c, bad) {
				t.Errorf("a stage uses %q", bad)
			}
		}
	}
}

func TestStageBIsOneAndChain(t *testing.T) {
	steps := strings.Split(stageB, " && ")
	for i, s := range steps {
		if strings.TrimSpace(s) == "" {
			t.Errorf("empty step %d", i)
		}
	}
	if len(steps) < 15 {
		t.Errorf("only %d steps", len(steps))
	}
	// The installer is the last step, and the hash check comes just before it.
	if !strings.HasPrefix(steps[len(steps)-1], `sh "$r/install.sh" --agent`) || !strings.Contains(steps[len(steps)-2], "sha256sum -c --quiet") {
		t.Error("the hash check must be the step before the run")
	}
	// The checks of step 1 precede the copy, and the copy precedes the removal.
	idx := func(sub string) int { return strings.Index(stageB, sub) }
	if !(idx(`stat -c %F "$d"`) < idx(`cat < "$d/token"`) && idx(`cat < "$d/token"`) < idx(`rm -f token install.sh`)) {
		t.Error("checks, then the copy, then the removal")
	}
	if !strings.Contains(stageB, `cd -P -- "$d" && [ "$(pwd -P)" = "$d" ] && rm -f token install.sh && cd / && rmdir "$d"`) {
		t.Error("the removal is not cd -P, pwd -P, rm of the two names, cd /, rmdir")
	}
	if !strings.Contains(stageB, `grep -Eqx "sde_[A-Za-z0-9_-]{43}"`) {
		t.Error("the copied token's content is not checked")
	}
}

// stageDir makes a stage-A-like directory as the current user: token, install.sh, mode 700.
func stageDir(t *testing.T, script []byte) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "serverdock-install.")
	if err != nil {
		t.Fatal(err)
	}
	// MkdirTemp makes serverdock-install.<random digits>; the fixed pattern wants 10 alphanumerics.
	if len(filepath.Base(d)) != len("serverdock-install.")+10 {
		os.Remove(d)
		d = "/tmp/serverdock-install." + fmt.Sprintf("%010d", rand.Int63n(1e10))
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	os.Chmod(d, 0o700)
	if err := os.WriteFile(filepath.Join(d, "token"), []byte(siToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "install.sh"), script, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

// runStageB runs a stage-B text here with sh, as the current user (sudo is a stand-in), and returns
// its combined output and status. The installer is a stub that records what it was given.
func runStageB(t *testing.T, text, dir, sha string, extra ...string) (string, int) {
	t.Helper()
	args := append([]string{"-c", text, "sh", dir, sha}, extra...)
	cmd := exec.Command("sh", args...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("SUDO_UID=%d", os.Geteuid()))
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func installerStub(t *testing.T) (script []byte, sha, record string) {
	t.Helper()
	record = filepath.Join(t.TempDir(), "record")
	script = []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >" + record + "\nprev=; for a in \"$@\"; do [ \"$prev\" = --enroll-token-file ] && cat \"$a\" >>" + record + "; prev=$a; done\nexit 0\n")
	return script, installscript.SHA256(script), record
}

// TestStageBChecksHashInRootOwnedDir: the installer runs from a copy in a new 0700 directory, only
// when its SHA-256 is the built-in one; the originals are removed, and the copy and its directory go.
func TestStageBChecksHashInRootOwnedDir(t *testing.T) {
	script, sha, record := installerStub(t)
	d := stageDir(t, script)
	out, code := runStageB(t, stageB, d, sha, "--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", siFP)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	b, _ := os.ReadFile(record)
	if !strings.Contains(string(b), "--agent --server wss://hub.example:7443/agent/connect --ca-fingerprint "+siFP+" --enroll-token-file /tmp/serverdock-root.") ||
		!strings.Contains(string(b), "--cleanup /tmp/serverdock-root.") || !strings.Contains(string(b), siToken) {
		t.Errorf("the installer got: %s", b)
	}
	if _, err := os.Stat(d); err == nil {
		t.Error("the upload directory was left")
	}
	if m, _ := filepath.Glob("/tmp/serverdock-root.*"); len(m) > 0 {
		for _, x := range m {
			// A root directory of another test run could be there; ours is gone when the trap ran.
			if b, _ := os.ReadFile(filepath.Join(x, "install.sh")); string(b) == string(script) {
				t.Errorf("the root-owned copy was left: %s", x)
			}
		}
	}

	// A different installer (the hash does not match) is never run, and nothing is left.
	d2 := stageDir(t, []byte("#!/bin/sh\necho tampered >"+record+".tampered\n"))
	out, code = runStageB(t, stageB, d2, sha)
	if code == 0 {
		t.Fatalf("a tampered installer ran: %s", out)
	}
	if _, err := os.Stat(record + ".tampered"); err == nil {
		t.Error("the tampered installer was executed")
	}
}

func TestStageBRefusesSymlinkDirOrFile(t *testing.T) {
	script, sha, record := installerStub(t)
	ran := func() bool { _, err := os.Stat(record); return err == nil }
	// A symlinked token.
	d := stageDir(t, script)
	other := filepath.Join(t.TempDir(), "other")
	os.WriteFile(other, []byte(siToken+"\n"), 0o600)
	os.Remove(filepath.Join(d, "token"))
	os.Symlink(other, filepath.Join(d, "token"))
	if out, code := runStageB(t, stageB, d, sha); code == 0 || ran() {
		t.Errorf("a symlinked token: %d %s", code, out)
	}
	// A symlinked install.sh.
	d = stageDir(t, script)
	os.Remove(filepath.Join(d, "install.sh"))
	real := filepath.Join(t.TempDir(), "real.sh")
	os.WriteFile(real, script, 0o700)
	os.Symlink(real, filepath.Join(d, "install.sh"))
	if out, code := runStageB(t, stageB, d, sha); code == 0 || ran() {
		t.Errorf("a symlinked installer: %d %s", code, out)
	}
	// The directory itself a symlink to a real, correct directory.
	real2 := stageDir(t, script)
	link := "/tmp/serverdock-install." + fmt.Sprintf("%010d", rand.Int63n(1e10))
	os.Symlink(real2, link)
	t.Cleanup(func() { os.Remove(link) })
	if out, code := runStageB(t, stageB, link, sha); code == 0 || ran() {
		t.Errorf("a symlinked directory: %d %s", code, out)
	}
	// Paths that are not the exact pattern.
	for _, p := range []string{"/tmp", "/etc", "/tmp/serverdock-install.short", "/tmp/serverdock-install.AbCdEfGh12/..", "/tmp/serverdock-install.AbCdEfGh12x", "/var/tmp/serverdock-install.AbCdEfGh12"} {
		if out, code := runStageB(t, stageB, p, sha); code == 0 || ran() {
			t.Errorf("%s: %d %s", p, code, out)
		}
	}
}

func TestStageBRefusesWrongOwnerOrMode(t *testing.T) {
	script, sha, record := installerStub(t)
	ran := func() bool { _, err := os.Stat(record); return err == nil }
	d := stageDir(t, script)
	os.Chmod(d, 0o755) // group and others may enter: the SSH user's other processes could swap files
	if out, code := runStageB(t, stageB, d, sha); code == 0 || ran() {
		t.Errorf("mode 755: %d %s", code, out)
	}
	d = stageDir(t, script)
	os.Chmod(d, 0o777)
	if out, code := runStageB(t, stageB, d, sha); code == 0 || ran() {
		t.Errorf("mode 777: %d %s", code, out)
	}
	// Another owner: only when this test may chown.
	if os.Geteuid() == 0 {
		d = stageDir(t, script)
		os.Chown(d, 12345, 12345)
		if out, code := runStageB(t, stageB, d, sha); code == 0 || ran() {
			t.Errorf("another owner: %d %s", code, out)
		}
	}
}

// TestStageBSwapsAfterTheChecksAreCaught: a token swapped for a link after the checks hands over no
// other file's content (the copy is checked by content), and a directory swapped for a link before the
// removal is caught by pwd -P (Z0032-1). The swap is injected into the real constant.
func TestStageBSwapsAfterTheChecksAreCaught(t *testing.T) {
	script, sha, record := installerStub(t)
	ran := func() bool { _, err := os.Stat(record); return err == nil }
	secret := filepath.Join(t.TempDir(), "shadow")
	os.WriteFile(secret, []byte("root:$6$not-a-token\n"), 0o600)

	// Token -> symlink to another file just before the copy.
	d := stageDir(t, script)
	swapped := strings.Replace(stageB, `cat < "$d/token" > "$r/token"`, `rm -f "$d/token" && ln -s `+secret+` "$d/token" && cat < "$d/token" > "$r/token"`, 1)
	if swapped == stageB {
		t.Fatal("the injection point moved")
	}
	out, code := runStageB(t, swapped, d, sha)
	if code == 0 || ran() {
		t.Fatalf("a swapped token was used: %d %s", code, out)
	}
	if b, _ := os.ReadFile(record); strings.Contains(string(b), "not-a-token") {
		t.Error("another file's content reached the installer")
	}
	if m, _ := filepath.Glob("/tmp/serverdock-root.*/token"); len(m) > 0 {
		for _, x := range m {
			if b, _ := os.ReadFile(x); strings.Contains(string(b), "not-a-token") {
				t.Errorf("the other file's content was left in %s", x)
			}
		}
	}

	// The directory swapped for a link just before the removal.
	d = stageDir(t, script)
	swapped = strings.Replace(stageB, `cd -P -- "$d"`, `mv "$d" "$d.real" && ln -s "$d.real" "$d" && cd -P -- "$d"`, 1)
	out, code = runStageB(t, swapped, d, sha)
	t.Cleanup(func() { os.RemoveAll(d + ".real"); os.Remove(d) })
	if code == 0 || ran() {
		t.Fatalf("a swapped directory passed: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(d+".real", "token")); err != nil {
		t.Error("files in the swapped-in directory were removed")
	}
}

// TestUploadStageReadDoesNotEatScript: stage A, run here for real with a token line and a script as
// standard input, leaves the token and the exact script bytes in a new 0700 directory and prints its path.
func TestUploadStageReadDoesNotEatScript(t *testing.T) {
	script := []byte("#!/bin/sh\nfirst line of the script\n" + strings.Repeat("x", 100000) + "\n")
	cmd := exec.Command("sh", "-c", stageA)
	cmd.Stdin = io.MultiReader(strings.NewReader(siToken+"\n"), bytes.NewReader(script))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	d := strings.TrimSpace(string(out))
	t.Cleanup(func() { os.RemoveAll(d) })
	if !remoteDirRE().MatchString(d) {
		t.Fatalf("stage A answered %q", d)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "install.sh")); !bytes.Equal(b, script) {
		t.Errorf("the script was altered or cut: %d bytes of %d", len(b), len(script))
	}
	if b, _ := os.ReadFile(filepath.Join(d, "token")); string(b) != siToken+"\n" {
		t.Errorf("token file %q", b)
	}
	if st, _ := os.Stat(d); st.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v", st.Mode())
	}
	for _, f := range []string{"token", "install.sh"} {
		if st, _ := os.Stat(filepath.Join(d, f)); st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode %v", f, st.Mode())
		}
	}
}

// TestStageARemoteDirMustMatchFixedPattern: an answer that is not the fixed pattern stops the command
// before stage B, and nothing is sent to rm for an answer that is not a pattern match.
func TestStageARemoteDirMustMatchFixedPattern(t *testing.T) {
	for _, bad := range []string{"/tmp/other\n", "/tmp/serverdock-install.short\n", "/tmp/serverdock-install.AbCdEfGh12/../x\n", "$(reboot)\n", "/tmp/serverdock-install.AbCdEfGh12; reboot\n", "\n", "/tmp/serverdock-install.AbCdEfGh12\n/tmp/serverdock-install.ZzZzZzZz99\n"} {
		r := newSIRig(t)
		r.write("stageA.out", bad)
		if code := r.run(); code == 0 {
			t.Errorf("%q accepted", bad)
		}
		if n := len(r.sshCalls()); n != 1 {
			t.Errorf("%q: %d ssh calls, want only stage A", bad, n)
		}
	}
}

// TestServersInstallNeverReadsTheTerminal: stage B's standard input is the terminal handed in, passed
// to ssh untouched; this program reads none of it (so a typed sudo password goes only to ssh).
func TestServersInstallNeverReadsTheTerminal(t *testing.T) {
	r := newSIRig(t)
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "0")
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	typed := "hunter2-typed-password\n"
	if _, err := pw.WriteString(typed); err != nil {
		t.Fatal(err)
	}
	code := runServersInstall(context.Background(), r.args(), r.env(pr))
	if code != 0 {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	pw.Close()
	left := make([]byte, 100)
	n, _ := pr.Read(left)
	// The fake ssh does not read its stdin for stage B either, so every byte is still there.
	if string(left[:n]) != typed {
		t.Errorf("the terminal was read: %q left of %q", left[:n], typed)
	}
	if strings.Contains(r.out.String()+r.errb.String(), "hunter2") {
		t.Error("the typed text was echoed")
	}
}

func TestServersInstallFailureSaysTheTokenMayBeUnusedAndCleansUp(t *testing.T) {
	r := newSIRig(t)
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "1")
	if code := r.run(); code == 0 {
		t.Fatal("a failed stage B passed")
	}
	if !strings.Contains(r.errb.String(), "stage B") || !strings.Contains(r.errb.String(), "token may still be unused") {
		t.Errorf("%s", r.errb.String())
	}
	if strings.Contains(r.out.String(), "reported that the agent connected") {
		t.Error("success was claimed")
	}
	calls := r.sshCalls()
	if len(calls) != 3 || !strings.Contains(calls[2][len(calls[2])-1], `rm -f "$1/token" "$1/install.sh"`) {
		t.Errorf("a clean-up connection was expected after the failure: %v", calls)
	}
	// Stage B exit 3 (installed, not connected yet) is not success.
	r2 := newSIRig(t)
	r2.write("stageA.out", stageADir)
	r2.write("stageB.rc", "3")
	if code := r2.run(); code == 0 || strings.Contains(r2.out.String(), "reported that the agent connected") || !strings.Contains(r2.out.String(), "had not connected") {
		t.Errorf("exit 3: %d\n%s", code, r2.out.String())
	}
}

// The cleanup command removes only the two names and the directory, for the exact pattern, and runs here.
func TestStageCleanRemovesOnlyTheTwoNamesAndTheDirectory(t *testing.T) {
	d := stageDir(t, []byte("x"))
	extra := filepath.Join(d, "keep")
	os.WriteFile(extra, []byte("k"), 0o600)
	out, err := exec.Command("sh", "-c", stageClean, "sh", d).CombinedOutput()
	if err == nil {
		t.Errorf("rmdir of a non-empty directory succeeded: %s", out)
	}
	if _, err := os.Stat(filepath.Join(d, "token")); err == nil {
		t.Error("token not removed")
	}
	if _, err := os.Stat(extra); err != nil {
		t.Error("an unnamed file was removed")
	}
	for _, p := range []string{"/tmp", "/etc/passwd", "/tmp/serverdock-install.x"} {
		if err := exec.Command("sh", "-c", stageClean, "sh", p).Run(); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}

// TestStageAAnswerIsTheOneMatchingLine (K2): the login shell may print a banner or a motd around
// stage A's answer. The client takes the one line that is exactly the fixed directory pattern, so
// the clean-up always names the right directory; two different matching lines, or none, give no
// directory (and the client says a copy of the token may remain).
func TestStageAAnswerIsTheOneMatchingLine(t *testing.T) {
	const d1, d2 = "/tmp/serverdock-install.AbCdEfGh12", "/tmp/serverdock-install.ZzZzZzZz99"
	for _, c := range []struct{ out, want string }{
		{d1 + "\n", d1},
		{"Welcome to host\nLast login: today\n" + d1 + "\nsee /tmp/serverdock-install.x for more\n", d1},
		{"  " + d1 + "\r\n", d1}, // a CRLF terminal
		{d1 + "\n" + d1 + "\n", d1},
		{d1 + "\n" + d2 + "\n", ""},
		{"no directory here\n", ""},
		{"", ""},
		{d1 + "/x\n", ""},
	} {
		if got := remoteDirFrom(c.out); got != c.want {
			t.Errorf("%q: got %q, want %q", c.out, got, c.want)
		}
	}
	// End to end: a banner around the answer, and stage B and the clean-up use that directory.
	r := newSIRig(t)
	r.write("stageA.out", "Welcome\n"+d1+"\nmotd line\n")
	r.write("stageB.rc", "0")
	if code := r.run(); code != 0 {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	calls := r.sshCalls()
	if len(calls) < 2 || !strings.Contains(strings.Join(calls[len(calls)-1], " "), d1) {
		t.Errorf("stage B did not use the directory: %v", calls)
	}
	// With no matching line the client stops and says where a copy may remain.
	r = newSIRig(t)
	r.write("stageA.out", "Welcome\nmotd line\n")
	if code := r.run(); code == 0 || !strings.Contains(r.errb.String(), "/tmp/serverdock-install.*") || len(r.sshCalls()) != 1 {
		t.Errorf("%d %d calls %s", code, len(r.sshCalls()), r.errb.String())
	}
}

// TestKnownHostsCommandRefusedWithHostKey: a KnownHostsCommand can add host keys of its own, so a
// pinned --host-key cannot be trusted with it; "none" is not one. The refusal comes before the
// scan and before anything is sent.
func TestKnownHostsCommandRefusedWithHostKey(t *testing.T) {
	r := newSIRig(t)
	r.write("ssh-G.out", "hostname 203.0.113.7\nknownhostscommand /usr/local/bin/hostkeys %H\n")
	r.write("keyscan.out", "203.0.113.7 ssh-ed25519 "+siHostKey+"\n")
	if code := r.run("--host-key", siHostKey); code == 0 || !strings.Contains(r.errb.String(), "KnownHostsCommand") {
		t.Fatalf("%d %s", code, r.errb.String())
	}
	if _, err := os.Stat(filepath.Join(r.fake, "keyscan.argv")); err == nil {
		t.Error("the scan ran after KnownHostsCommand was seen")
	}
	if len(r.sshCalls()) != 1 {
		t.Errorf("more than the config query: %v", r.sshCalls())
	}
	// "none" is not a command.
	r = newSIRig(t)
	r.write("ssh-G.out", "knownhostscommand none\n")
	r.write("keyscan.out", "203.0.113.7 ssh-ed25519 "+siHostKey+"\n")
	r.write("stageA.out", stageADir)
	r.write("stageB.rc", "0")
	if code := r.run("--host-key", siHostKey); code != 0 {
		t.Errorf("none: %d %s", code, r.errb.String())
	}
}

// TestStageCleanOfAGoneDirectorySucceeds (V6): stage B removes the directory itself once it has
// copied the files, so a clean-up that finds nothing there has nothing to do and succeeds; a
// directory that is not the pattern is still refused.
func TestStageCleanOfAGoneDirectorySucceeds(t *testing.T) {
	gone := "/tmp/serverdock-install.GoneGone12"
	os.RemoveAll(gone)
	if out, err := exec.Command("sh", "-c", stageClean, "sh", gone).CombinedOutput(); err != nil {
		t.Errorf("a gone directory: %v %s", err, out)
	}
	d := stageDir(t, []byte("x"))
	if out, err := exec.Command("sh", "-c", stageClean, "sh", d).CombinedOutput(); err != nil {
		t.Errorf("a present directory: %v %s", err, out)
	}
	if _, err := os.Stat(d); err == nil {
		t.Error("the directory is still there")
	}
	if err := exec.Command("sh", "-c", stageClean, "sh", "/tmp/serverdock-install.x").Run(); err == nil {
		t.Error("a name that is not the pattern was accepted")
	}
}

// TestStageBHangupRemovesItsRootCopy (K6): a dropped SSH connection sends SIGHUP to stage B. Without
// the HUP trap the shell dies without running its EXIT trap and the root-owned copy of the token and
// the installer stay in /tmp; with it they are removed.
func TestStageBHangupRemovesItsRootCopy(t *testing.T) {
	record := filepath.Join(t.TempDir(), "record")
	script := []byte("#!/bin/sh\necho \"$0\" >" + record + "\nexec sleep 30\n")
	d := stageDir(t, script)
	cmd := exec.Command("sh", "-c", stageB, "sh", d, installscript.SHA256(script))
	cmd.Env = append(os.Environ(), fmt.Sprintf("SUDO_UID=%d", os.Geteuid()))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var copyPath string
	for i := 0; i < 200 && copyPath == ""; i++ {
		if b, _ := os.ReadFile(record); len(b) > 0 {
			copyPath = strings.TrimSpace(string(b))
		}
		time.Sleep(25 * time.Millisecond)
	}
	if copyPath == "" {
		cmd.Process.Kill()
		t.Fatal("the installer never ran")
	}
	root := filepath.Dir(copyPath)
	t.Cleanup(func() { os.RemoveAll(root) })
	if _, err := os.Stat(filepath.Join(root, "token")); err != nil {
		t.Fatalf("the root copy of the token is not there while stage B runs: %v", err)
	}
	// What ssh does when the connection drops: SIGHUP to the whole process group.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
	err := cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 129 {
		t.Errorf("exit: %v (want 129)", err)
	}
	if _, err := os.Stat(root); err == nil {
		t.Errorf("the root copy %s was left after a hangup", root)
	}
}

// Add server's tick reaches the installer on the new server; clean is not handed on from here.
func TestServersInstallDockerPage(t *testing.T) {
	o := sshInstallOpts{Server: "wss://hub:7443/agent/connect", CAFingerprint: "sha256:x", DockerPage: "view"}
	if w := strings.Join(o.words(), " "); !strings.HasSuffix(w, "--docker-page view") {
		t.Errorf("%q", w)
	}
	o.DockerPage = ""
	if w := strings.Join(o.words(), " "); strings.Contains(w, "--docker-page") {
		t.Errorf("%q", w)
	}
	o = sshInstallOpts{SSH: "root@host", Port: 22, Server: "wss://hub:7443/agent/connect", TokenFile: "t", CAFingerprint: "sha256:" + strings.Repeat("a", 64), DockerPage: "clean"}
	if err := o.validate(); err == nil || !strings.Contains(err.Error(), "--docker-page is own or view") {
		t.Errorf("clean: %v", err)
	}
}

//go:build linux

package main

// Plan 0034 D4: `serverdock servers install` against a real sshd in a container, with the real
// OpenSSH client tools on this machine. The installer sent is a stub that records what it saw, so
// these tests cover the transport, the two stages, the quoting, sudo with a password, and fish and
// csh login shells; they do not test install.sh. They are gated like the other container tests
// (SERVERDOCK_CONTAINER_TESTS=1) and run once per image.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// sshdDockerfile is the target host. sshd listens on loopback only, takes keys only, and has no PAM
// (a container has no loginuid). admin needs a sudo password; fishuser and cshuser do not. The users'
// passwords are set at container start (never here), because an account with no password is locked
// and sshd refuses it even for a key. Defaults passprompt makes the prompt the same text for sudo and
// sudo-rs, so the test types the password only after that exact prompt.
const sshdDockerfile = `RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends openssh-server sudo fish coreutils >/dev/null \
 && (DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends csh >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends tcsh >/dev/null) \
 && rm -rf /var/lib/apt/lists/*
RUN mkdir -p /run/sshd && ssh-keygen -A \
 && useradd -m -s /bin/bash admin \
 && useradd -m -s "$(command -v fish)" fishuser \
 && useradd -m -s "$(command -v csh || command -v tcsh)" cshuser \
 && printf 'Defaults lecture=never\nDefaults passprompt="[sudo] password for %%p: "\nadmin ALL=(ALL) ALL\nfishuser ALL=(ALL) NOPASSWD: ALL\ncshuser ALL=(ALL) NOPASSWD: ALL\n' >/etc/sudoers.d/serverdock-test \
 && chmod 0440 /etc/sudoers.d/serverdock-test \
 && printf 'ListenAddress 127.0.0.1\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin prohibit-password\nAllowUsers admin fishuser cshuser root\nUsePAM no\nLogLevel VERBOSE\nAuthorizedKeysFile /etc/ssh/authorized_keys_test\n' >/etc/ssh/sshd_config
`

// sshdImage builds (once per base image) the target host image.
func sshdImage(t *testing.T, base string) string {
	t.Helper()
	dockerfile := "FROM " + base + "\n" + sshdDockerfile
	sum := sha256.Sum256([]byte(dockerfile))
	tag := "serverdock-sshd-test:" + strings.NewReplacer(":", "-", "/", "-").Replace(base) + "-" + hex.EncodeToString(sum[:4])
	v, _ := imageOnce.LoadOrStore(tag, &imageBuild{})
	b := v.(*imageBuild)
	b.once.Do(func() {
		if exec.Command("docker", "image", "inspect", tag).Run() == nil {
			b.tag = tag
			return
		}
		cmd := exec.Command("docker", "build", "-q", "-t", tag, "-")
		cmd.Stdin = strings.NewReader(dockerfile)
		out, err := cmd.CombinedOutput()
		if err != nil {
			b.err = fmt.Errorf("docker build of the sshd image for %s: %v\n%s", base, err, out)
			return
		}
		b.tag = tag
	})
	if b.err != nil {
		t.Fatal(b.err)
	}
	return b.tag
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// sshClientKey makes a throwaway ed25519 key, puts it in a throwaway ssh-agent and points
// SSH_AUTH_SOCK at it for this test (OpenSSH reads ~/.ssh from the passwd entry, not $HOME, and
// servers install has no -i). It returns the public key line. Parallel subtests are fine; t.Setenv is
// called here, on the parent, before any of them starts.
func sshClientKey(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sdagent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	key := filepath.Join(dir, "id")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "serverdock-test", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	sock := filepath.Join(dir, "a.sock")
	agent := exec.Command("ssh-agent", "-D", "-a", sock)
	if err := agent.Start(); err != nil {
		t.Fatalf("ssh-agent: %v", err)
	}
	t.Cleanup(func() { agent.Process.Kill(); agent.Wait() })
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Setenv("SSH_AUTH_SOCK", sock)
	if out, err := exec.Command("ssh-add", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-add: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(pub))
}

// sshdHost is one running target host.
type sshdHost struct {
	name        string
	port        int
	hostKey     string // SHA256:... of the ed25519 host key
	out         string // host directory mounted at /out
	adminSecret string // admin's sudo password; never printed
}

func docker(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// The arguments never hold a secret (passwords go on standard input), so they may be shown.
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// startSSHD starts the host for one image and waits until it answers.
func startSSHD(t *testing.T, image, pubKey string) *sshdHost {
	t.Helper()
	tag := sshdImage(t, image)
	out, err := os.MkdirTemp("", "sdsshd-out")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(out) })
	if err := os.Chmod(out, 0o777); err != nil {
		t.Fatal(err)
	}
	h := &sshdHost{name: fmt.Sprintf("sdsshd-%s-%d", randomHex(t, 4), containerSeq.Add(1)), port: freePort(t), out: out, adminSecret: randomHex(t, 12)}
	containerSlots <- struct{}{}
	t.Cleanup(func() {
		exec.Command("docker", "rm", "-f", h.name).Run()
		<-containerSlots
	})
	docker(t, "", "run", "-d", "--name", h.name, "--network", "host", "-v", out+":/out", tag,
		"/usr/sbin/sshd", "-D", "-e", "-p", strconv.Itoa(h.port))
	// Passwords go on standard input only: admin's is the sudo password; the others are random and
	// never used (an account with no password is locked, and sshd would refuse even a key).
	docker(t, "admin:"+h.adminSecret+"\nfishuser:"+randomHex(t, 12)+"\ncshuser:"+randomHex(t, 12)+"\n", "exec", "-i", h.name, "chpasswd")
	docker(t, pubKey+"\n", "exec", "-i", h.name, "sh", "-c", "cat > /etc/ssh/authorized_keys_test && chmod 644 /etc/ssh/authorized_keys_test")
	ready := false
	for i := 0; i < 100 && !ready; i++ {
		o, _ := exec.Command("ssh-keyscan", "-T", "2", "-p", strconv.Itoa(h.port), "-t", "ed25519", "127.0.0.1").Output()
		ready = len(bytes.TrimSpace(o)) > 0
		if !ready {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !ready {
		t.Fatalf("sshd did not answer on 127.0.0.1:%d\n%s", h.port, h.logs(t))
	}
	fp := docker(t, "", "exec", h.name, "ssh-keygen", "-lf", "/etc/ssh/ssh_host_ed25519_key.pub")
	f := strings.Fields(fp)
	if len(f) < 2 || !hostKeyRE().MatchString(f[1]) {
		t.Fatalf("no host key fingerprint in %q", fp)
	}
	h.hostKey = f[1]
	return h
}

// logs is everything sshd has logged so far (-e sends it to standard error, which docker keeps).
func (h *sshdHost) logs(t *testing.T) string {
	t.Helper()
	out, _ := exec.Command("docker", "logs", h.name).CombinedOutput()
	return string(out)
}

// leftovers lists the install directories still on the host.
func (h *sshdHost) leftovers(t *testing.T) string {
	t.Helper()
	out, _ := exec.Command("docker", "exec", h.name, "sh", "-c", "ls -d /tmp/serverdock-install.* /tmp/serverdock-root.* 2>/dev/null").CombinedOutput()
	return strings.TrimSpace(string(out))
}

// noAuthSince fails when sshd logged an authentication attempt after the log position before.
func (h *sshdHost) noAuthSince(t *testing.T, before string) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	after := h.logs(t)
	if !strings.HasPrefix(after, before) {
		t.Fatal("the sshd log changed under the test")
	}
	for _, line := range strings.Split(after[len(before):], "\n") {
		if strings.Contains(line, "Accepted") || strings.Contains(line, "Failed") || strings.Contains(line, "Invalid user") || strings.Contains(line, "Connection closed by authenticating user") {
			t.Errorf("an authentication attempt reached sshd where none was expected: %s", line)
		}
	}
}

func (h *sshdHost) waitLog(t *testing.T, want string) {
	t.Helper()
	for i := 0; i < 50; i++ {
		if strings.Contains(h.logs(t), want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("sshd's log has no %q line (positive control)", want)
}

// sshdRun is one run of servers install.
type sshdRun struct {
	code    int
	stdout  string
	stderr  string
	prompt  *promptWriter
	record  map[string]string // what the stub installer saw
	runID   string
	started bool // the stub ran
}

// runInstall runs servers install in this process against the host, as user, with a stub installer
// that exits with installerExit. extra are more command-line words (--host-key ...).
func (h *sshdHost) runInstall(t *testing.T, user string, installerExit int, extra ...string) *sshdRun {
	t.Helper()
	runID := randomHex(t, 8)
	stub := []byte("#!/bin/sh\nrec=/out/" + runID + "\nprev=; tok=\nfor a in \"$@\"; do [ \"$prev\" = --enroll-token-file ] && tok=$a; prev=$a; done\n" +
		"{ echo \"euid=$(id -u)\"; echo \"script=$0\"; echo \"args=$*\"; echo \"tokensha=$(sha256sum \"$tok\" | cut -d' ' -f1)\"; } >\"$rec\"\nchmod 644 \"$rec\"\nexit " + strconv.Itoa(installerExit) + "\n")
	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte(siToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pty := newTestPTY(t)
	secret := ""
	if user == "admin" {
		secret = h.adminSecret
	}
	pw := newPromptWriter(pty, user, secret)
	var stderr bytes.Buffer
	env := sshEnv{LookPath: exec.LookPath, Terminal: pty.slave, Stdout: pw, Stderr: &stderr, Euid: os.Geteuid(),
		Installer: func() ([]byte, error) { return stub, nil }, TempDir: func() (string, error) { return os.MkdirTemp("", "sdssh-test-") }}
	args := append([]string{"--ssh", user + "@127.0.0.1", "--port", strconv.Itoa(h.port), "--server", "wss://hub.example:7443/agent/connect",
		"--ca-fingerprint", siFP, "--enroll-token-file", tokFile, "--version", "0.1.1"}, extra...)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r := &sshdRun{runID: runID, prompt: pw}
	r.code = runServersInstall(ctx, args, env)
	r.stdout, r.stderr = pw.String(), stderr.String()
	if b, err := os.ReadFile(filepath.Join(h.out, runID)); err == nil {
		r.started = true
		r.record = map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			k, v, _ := strings.Cut(line, "=")
			r.record[k] = v
		}
	}
	// Neither the token nor the sudo password may reach the command's output.
	// Then both are blanked, so a later Fatalf that prints the output cannot show them.
	for _, sec := range []struct{ value, label string }{{siToken, "<token>"}, {h.adminSecret, "<password>"}} {
		if sec.value == "" {
			continue
		}
		if strings.Contains(r.stdout+r.stderr, sec.value) {
			t.Error("a secret (the token or the sudo password) reached the command's output")
			r.stdout = strings.ReplaceAll(r.stdout, sec.value, sec.label)
			r.stderr = strings.ReplaceAll(r.stderr, sec.value, sec.label)
		}
	}
	return r
}

var agentArgsRE = regexp.MustCompile(`^--agent --server wss://hub\.example:7443/agent/connect --ca-fingerprint ` + regexp.QuoteMeta(siFP) +
	` --version 0\.1\.1 --enroll-token-file /tmp/serverdock-root\.[A-Za-z0-9]{10}/token --cleanup /tmp/serverdock-root\.[A-Za-z0-9]{10}$`)

// wantSSHDInstalled checks that the stub installer ran as root from the root-owned copy with the right words.
func wantSSHDInstalled(t *testing.T, r *sshdRun) {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("exit %d, want 0\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if !r.started {
		t.Fatal("the stub installer did not run")
	}
	if r.record["euid"] != "0" {
		t.Errorf("the installer ran with euid %q, want 0", r.record["euid"])
	}
	if !regexp.MustCompile(`^/tmp/serverdock-root\.[A-Za-z0-9]{10}/install\.sh$`).MatchString(r.record["script"]) {
		t.Errorf("the installer ran from %q, want the root-owned copy in /tmp/serverdock-root.*", r.record["script"])
	}
	if !agentArgsRE.MatchString(r.record["args"]) {
		t.Errorf("the installer's arguments were %q", r.record["args"])
	}
	want := sha256.Sum256([]byte(siToken + "\n"))
	if r.record["tokensha"] != hex.EncodeToString(want[:]) {
		t.Errorf("the installer got a different token (hash %q)", r.record["tokensha"])
	}
}

func TestServersInstallSSHD(t *testing.T) {
	images := containerImages(t)
	for _, tool := range []string{"ssh", "ssh-keyscan", "ssh-keygen", "ssh-agent", "ssh-add"} {
		requireTool(t, tool)
	}
	pub := sshClientKey(t)
	for _, img := range images {
		t.Run(strings.NewReplacer(":", "_", ".", "_").Replace(img), func(t *testing.T) {
			t.Parallel()
			h := startSSHD(t, img, pub)

			t.Run("pinned_host_key_password_sudo", func(t *testing.T) {
				r := h.runInstall(t, "admin", 0, "--host-key", h.hostKey)
				wantSSHDInstalled(t, r)
				r.prompt.check(t, true)
				if l := h.leftovers(t); l != "" {
					t.Errorf("left on the host:\n%s", l)
				}
				h.waitLog(t, "Accepted publickey for admin") // positive control: the key login really happened
			})
			t.Run("known_hosts_mode", func(t *testing.T) {
				if os.Getenv(scriptToolsEnv) != "1" || os.Getenv("GITHUB_ACTIONS") != "true" {
					t.Skipf("known_hosts mode changes the real ~/.ssh/known_hosts; it runs only on a throwaway CI runner (%s=1 and GITHUB_ACTIONS=true)", scriptToolsEnv)
				}
				u, err := user.Current()
				if err != nil {
					t.Fatal(err)
				}
				name := "[127.0.0.1]:" + strconv.Itoa(h.port)
				scan, err := exec.Command("ssh-keyscan", "-T", "10", "-p", strconv.Itoa(h.port), "-t", "ed25519", "127.0.0.1").Output()
				if err != nil || len(bytes.TrimSpace(scan)) == 0 {
					t.Fatalf("ssh-keyscan: %v", err)
				}
				dir := filepath.Join(u.HomeDir, ".ssh")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				kh := filepath.Join(dir, "known_hosts")
				t.Cleanup(func() { exec.Command("ssh-keygen", "-R", name).Run() })
				f, err := os.OpenFile(kh, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				_, werr := f.Write(scan)
				f.Close()
				if werr != nil {
					t.Fatal(werr)
				}
				r := h.runInstall(t, "admin", 0)
				wantSSHDInstalled(t, r)
				r.prompt.check(t, true)
			})
			t.Run("unknown_host_stops", func(t *testing.T) {
				before := h.logs(t)
				r := h.runInstall(t, "admin", 0)
				if r.code != 1 || !strings.Contains(r.stderr, "is not in your known_hosts") {
					t.Errorf("exit %d, stderr:\n%s", r.code, r.stderr)
				}
				if r.started || h.leftovers(t) != "" {
					t.Error("something ran or was created on the host")
				}
				h.noAuthSince(t, before)
			})
			t.Run("wrong_host_key_stops", func(t *testing.T) {
				before := h.logs(t)
				r := h.runInstall(t, "admin", 0, "--host-key", siHostKey)
				if r.code != 1 || !strings.Contains(r.stderr, "do not match") {
					t.Errorf("exit %d, stderr:\n%s", r.code, r.stderr)
				}
				if r.started || h.leftovers(t) != "" {
					t.Error("something ran or was created on the host")
				}
				h.noAuthSince(t, before)
			})
			t.Run("root_user_skips_sudo", func(t *testing.T) {
				r := h.runInstall(t, "root", 0, "--host-key", h.hostKey)
				wantSSHDInstalled(t, r)
				r.prompt.check(t, false)
				if l := h.leftovers(t); l != "" {
					t.Errorf("left on the host:\n%s", l)
				}
			})
			t.Run("installer_exit_3", func(t *testing.T) {
				r := h.runInstall(t, "admin", 3, "--host-key", h.hostKey)
				if r.code != 1 {
					t.Errorf("exit %d, want 1", r.code)
				}
				if !r.started {
					t.Error("the stub installer did not run")
				}
				if !strings.Contains(r.stdout, "installed and started, but it had not connected") || strings.Contains(r.stdout, "reported that the agent connected") {
					t.Errorf("the output must say the agent was not connected:\n%s", r.stdout)
				}
				r.prompt.check(t, true)
			})
		})
	}
}

// TestStagesRunUnderNonPosixLoginShell: the remote commands are one sh -c '<CONST>' string, so a
// login shell that is not POSIX (fish, csh) only has to pass plain words to sh.
func TestStagesRunUnderNonPosixLoginShell(t *testing.T) {
	images := containerImages(t)
	for _, tool := range []string{"ssh", "ssh-keyscan", "ssh-keygen", "ssh-agent", "ssh-add"} {
		requireTool(t, tool)
	}
	pub := sshClientKey(t)
	for _, img := range images {
		t.Run(strings.NewReplacer(":", "_", ".", "_").Replace(img), func(t *testing.T) {
			t.Parallel()
			h := startSSHD(t, img, pub)
			for _, u := range []string{"fishuser", "cshuser"} {
				t.Run(u, func(t *testing.T) {
					r := h.runInstall(t, u, 0, "--host-key", h.hostKey)
					wantSSHDInstalled(t, r)
					r.prompt.check(t, false)
					if l := h.leftovers(t); l != "" {
						t.Errorf("left on the host:\n%s", l)
					}
				})
			}
		})
	}
}

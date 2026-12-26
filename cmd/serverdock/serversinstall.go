package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/installscript"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// `serverdock servers install` (plan 0032 D3, ADR 0031): install and enroll the agent of a remote
// server over SSH, with the admin's own OpenSSH client, from a Linux machine that has this binary.
// It never runs in the server process and never touches an SSH credential: OpenSSH reads keys,
// agents and passwords itself (and the sudo password goes from the terminal to ssh, not through
// this program). Host keys are always checked. Every remote command is a fixed `sh -c '<CONST>'`
// string; the values it needs are validated, then passed as separate single-quoted words, so
// the login shell on the far side (bash, zsh, fish, csh) only has to pass plain words to sh.

// stageA uploads (one connection): a private directory with a fixed template, the token line, then
// the installer, read from standard input. `read -r` reads a pipe byte by byte, so it never eats the
// script's first bytes. It prints the directory's path right after making it (K2), so the client
// can clean up whatever happens next.
const stageA = `umask 077 && d=$(mktemp -d /tmp/serverdock-install.XXXXXXXXXX) && printf "%s\n" "$d" && IFS= read -r t && printf "%s\n" "$t" > "$d/token" && cat > "$d/install.sh"`

// stageB runs as root from a root-owned copy (one connection, -t). One && chain: every step must
// succeed before the next. $1 is the directory stage A made, $2 the installer's SHA-256 (built in
// from this binary's embedded script), the rest are install.sh's agent arguments. The text has no
// single quote (it sits inside one), no ! (csh reads it inside quotes), no semicolon and no
// newline, and never rm -rf (X0032-1, Z0032-1). Its only backslashes are printf's \n.
//
//  1. d is the exact pattern, a real directory (stat %F is not "symbolic link"), owned by the SSH
//     user (SUDO_UID, or 0 when the user is root), mode exactly 700; token and install.sh are
//     regular files and not links.
//  2. A root-owned 0700 directory r, removed on every exit.
//  3. Copy by content (a link swapped in after step 1 cannot hand over another file's content: the
//     token must be exactly 48 bytes and match sde_ plus 43 characters, and the installer's hash is
//     checked).
//  4. Remove only the two named files and the directory: cd -P into d, check pwd -P is d (a
//     directory swapped for a link after step 1 is caught), rm -f the two names, cd /, rmdir.
//  5. sha256sum -c, then run the copy with the agent arguments.
const stageB = `umask 077 && d="$1" && s="$2" && shift 2 && printf "%s\n" "$d" | grep -Eqx "/tmp/serverdock-install[.][A-Za-z0-9]{10}" && ` +
	`[ "$(stat -c %F "$d")" = directory ] && [ "$(stat -c %u:%a "$d")" = "${SUDO_UID:-0}:700" ] && ` +
	`[ "$(stat -c %F "$d/token")" = "regular file" ] && [ "$(stat -c %F "$d/install.sh")" = "regular file" ] && ` +
	`r=$(mktemp -d /tmp/serverdock-root.XXXXXXXXXX) && trap "rm -f $r/token $r/install.sh && rmdir $r" EXIT && trap "exit 129" HUP INT TERM && ` +
	`cat < "$d/token" > "$r/token" && cat < "$d/install.sh" > "$r/install.sh" && ` +
	`[ "$(wc -c < "$r/token")" = 48 ] && grep -Eqx "sde_[A-Za-z0-9_-]{43}" "$r/token" && ` +
	`cd -P -- "$d" && [ "$(pwd -P)" = "$d" ] && rm -f token install.sh && cd / && rmdir "$d" && ` +
	`printf "%s  %s\n" "$s" "$r/install.sh" | sha256sum -c --quiet && ` +
	`sh "$r/install.sh" --agent "$@" --enroll-token-file "$r/token" --cleanup "$r"`

// stageClean removes what stage A left after a failure: the two named files and the directory, for a
// directory that matches the exact pattern. A directory that is already gone is success (stage B
// removes it itself once it has copied the files).
const stageClean = `printf "%s\n" "$1" | grep -Eqx "/tmp/serverdock-install[.][A-Za-z0-9]{10}" && rm -f "$1/token" "$1/install.sh" && ( rmdir "$1" 2>/dev/null || [ -z "$(ls -d "$1" 2>/dev/null)" ] )`

var (
	sshUserRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)
	})
	hostDNSRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	})
	remoteDirRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^/tmp/serverdock-install\.[A-Za-z0-9]{10}$`)
	})
	hostKeyRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	})
	plainWordRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9._:/@=,+-]+$`)
	})
	semverRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	})
	fpFlagRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	})
)

// sshInstallOpts is the parsed command line of `servers install`.
type sshInstallOpts struct {
	SSH             string // USER@HOST
	Port            int
	HostKey         string // SHA256:... or empty (the user's known_hosts decides)
	Server          string
	CAFingerprint   string
	TokenFile       string
	Version         string
	ReleaseBaseURL  string
	Proxy           bool
	InstallDocker   bool
	Force           bool
	DockerPage      string // --docker-page for the agent: empty, own or view
	user, host      string
	token           string // read from TokenFile; never leaves this struct except on stage A's standard input
	installer       []byte
	installerSHA256 string
}

// sshRunner is how this command starts a program. The real one uses os/exec with the argument
// list; the tests put fake ssh, ssh-keyscan and ssh-keygen on PATH.
type sshEnv struct {
	LookPath func(string) (string, error)
	TempDir  func() (string, error)
	Terminal *os.File // stage B's standard input: the real terminal, never read by this program
	Stdout   io.Writer
	Stderr   io.Writer
	Euid     int
	// Installer returns the stamped installer to send (installscript.Script); a test supplies its own.
	Installer func() ([]byte, error)
}

func realSSHEnv(stdout, stderr io.Writer) sshEnv {
	return sshEnv{LookPath: exec.LookPath, Terminal: os.Stdin, Stdout: stdout, Stderr: stderr, Euid: os.Geteuid(), Installer: installscript.Script,
		TempDir: func() (string, error) { return os.MkdirTemp("", "serverdock-ssh-") }}
}

func serversInstallMain(args []string, stdout, stderr io.Writer) int {
	return runServersInstall(context.Background(), args, realSSHEnv(stdout, stderr))
}

func parseInstallFlags(args []string, stderr io.Writer) (sshInstallOpts, error) {
	var o sshInstallOpts
	fs := flag.NewFlagSet("servers install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.SSH, "ssh", "", "USER@HOST to install on, over SSH (your OpenSSH client and your keys; ServerDock never sees them)")
	fs.IntVar(&o.Port, "port", 22, "SSH port")
	fs.StringVar(&o.HostKey, "host-key", "", "the host's key fingerprint, SHA256:... (as `ssh-keygen -lf` prints it). Without it the host must already be in your known_hosts")
	fs.StringVar(&o.Server, "server", "", "the hub URL the new server dials, wss://HOST:PORT/agent/connect")
	fs.StringVar(&o.CAFingerprint, "ca-fingerprint", "", "sha256:<hex> of the hub CA, printed with the token")
	fs.StringVar(&o.TokenFile, "enroll-token-file", "", "a file holding the one-time enrollment token (mode 600, yours)")
	fs.StringVar(&o.Version, "version", "", "release to install (default: this program's version)")
	fs.StringVar(&o.ReleaseBaseURL, "release-base-url", "", "where the release is downloaded from, and kept for the agent's own upgrades (https; default the official releases)")
	fs.BoolVar(&o.Proxy, "proxy", false, "this server serves domains: install the edge agent (the full serverdock binary, ports 80 and 443)")
	fs.BoolVar(&o.InstallDocker, "install-docker", false, "install Docker Engine on the server if it has none (the one opt-in)")
	fs.BoolVar(&o.Force, "force", false, "enroll again if the server already has an identity")
	fs.StringVar(&o.DockerPage, "docker-page", "", "what the panel may see of that server's Docker: own (the default) or view (everything, nothing of others removable); clean is set only on the server itself")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() != 0 {
		return o, fmt.Errorf("unexpected arguments (%d given); the token goes in --enroll-token-file, never on the command line", fs.NArg())
	}
	return o, nil
}

// validate checks every value before any process starts. It never echoes the token.
func (o *sshInstallOpts) validate() error {
	if o.SSH == "" || o.Server == "" || o.CAFingerprint == "" || o.TokenFile == "" {
		return errors.New("--ssh, --server, --ca-fingerprint and --enroll-token-file are required")
	}
	u, h, ok := strings.Cut(o.SSH, "@")
	if !ok || !sshUserRE().MatchString(u) {
		return errors.New("--ssh must be USER@HOST with a plain user name (lower-case letters, digits, _ . -)")
	}
	if !validSSHHost(h) {
		return errors.New("--ssh: the host must be a DNS name or an IP address, and must not start with -")
	}
	o.user, o.host = u, h
	if o.Port < 1 || o.Port > 65535 {
		return errors.New("--port must be 1 to 65535")
	}
	if o.HostKey != "" && !hostKeyRE().MatchString(o.HostKey) {
		return errors.New("--host-key must look like SHA256:... (43 characters), as `ssh-keygen -lf` prints it")
	}
	if o.DockerPage != "" && o.DockerPage != agentops.DockerPageOwn && o.DockerPage != agentops.DockerPageView {
		return errors.New("--docker-page is own or view here; clean is set on the server itself")
	}
	if !fpFlagRE().MatchString(o.CAFingerprint) {
		return errors.New("--ca-fingerprint must be sha256: and 64 lower-case hex digits")
	}
	if err := (&agent.ClientConfig{URL: o.Server, CAFingerprint: o.CAFingerprint}).Validate(); err != nil {
		return fmt.Errorf("--server: %w", err)
	}
	if strings.HasPrefix(o.Server, "ws://") {
		return errors.New("--server must be wss:// for a remote server")
	}
	if o.Version != "" {
		o.Version = strings.TrimPrefix(o.Version, "v")
		if !semverRE().MatchString(o.Version) {
			return errors.New("--version must look like 0.1.0")
		}
	} else if semverRE().MatchString(version) {
		o.Version = version
	}
	if o.ReleaseBaseURL != "" {
		b, err := release.ValidateBaseURL(o.ReleaseBaseURL, "")
		if err != nil {
			return errors.New("--release-base-url: " + strings.TrimPrefix(err.Error(), "--base-url "))
		}
		if !strings.HasPrefix(b, "https://") {
			return errors.New("--release-base-url must be an https URL")
		}
		o.ReleaseBaseURL = b
	}
	// Whatever else, every word sent to the remote side is plain: no quote, space, shell or
	// shell-expansion character can reach it.
	for _, w := range o.words() {
		if !plainWordRE().MatchString(w) {
			return fmt.Errorf("a value holds a character that cannot be sent to the server safely: %q", w)
		}
	}
	return nil
}

// validSSHHost: a DNS name or an IP literal, never starting with "-".
func validSSHHost(h string) bool {
	if h == "" || strings.HasPrefix(h, "-") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return !strings.ContainsAny(h, "%")
	}
	return hostDNSRE().MatchString(h) && !strings.Contains(h, "..")
}

// words are install.sh's agent arguments, as separate words (the token file and the cleanup
// directory are added by stage B, on the far side).
func (o *sshInstallOpts) words() []string {
	w := []string{"--server", o.Server, "--ca-fingerprint", o.CAFingerprint}
	if o.Version != "" {
		w = append(w, "--version", o.Version)
	}
	if o.ReleaseBaseURL != "" {
		w = append(w, "--base-url", o.ReleaseBaseURL)
	}
	if o.Proxy {
		w = append(w, "--proxy")
	}
	if o.InstallDocker {
		w = append(w, "--install-docker")
	}
	if o.Force {
		w = append(w, "--force")
	}
	if o.DockerPage != "" {
		w = append(w, "--docker-page", o.DockerPage)
	}
	return w
}

// shq single-quotes one word. validate has already limited every word to characters that need no
// quoting at all, so this only has to be correct, not clever; it refuses a quote outright.
func sshQuote(w string) string {
	if strings.ContainsRune(w, '\'') {
		panic("servers install: a quote reached the quoting step")
	}
	return "'" + w + "'"
}

func sshQuoteAll(ws []string) string {
	q := make([]string, len(ws))
	for i, w := range ws {
		q[i] = sshQuote(w)
	}
	return strings.Join(q, " ")
}

// remoteDirFrom returns the one line of a stage A answer that is exactly the fixed directory pattern
// (the login shell may print banners or motd lines around it), or "" when there is none or the
// matching lines differ.
func remoteDirFrom(out string) string {
	found := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !remoteDirRE().MatchString(line) {
			continue
		}
		if found != "" && found != line {
			return ""
		}
		found = line
	}
	return found
}

// remoteA, remoteB and remoteClean are the remote command strings: sh -c '<CONST>' and then the
// validated words, each single-quoted.
func remoteA() string { return "sh -c '" + stageA + "'" }

func (o *sshInstallOpts) remoteB(dir string) string {
	cmd := "sh -c '" + stageB + "' sh " + sshQuoteAll(append([]string{dir, o.installerSHA256}, o.words()...))
	if o.user != "root" {
		cmd = "sudo " + cmd
	}
	return cmd
}

func remoteClean(dir string) string { return "sh -c '" + stageClean + "' sh " + sshQuote(dir) }

func runServersInstall(ctx context.Context, args []string, env sshEnv) int {
	stderr := env.Stderr
	o, err := parseInstallFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "serverdock servers install:", err)
		return 2
	}
	// Everything below that can be refused is refused before any connection.
	script, err := env.Installer()
	if err != nil {
		fmt.Fprintln(stderr, "serverdock servers install:", err)
		return 1
	}
	o.installer, o.installerSHA256 = script, installscript.SHA256(script)
	if err := o.validate(); err != nil {
		fmt.Fprintln(stderr, "serverdock servers install:", err)
		return 2
	}
	o.token, err = agentcmd.ReadTokenFile("--enroll-token-file", o.TokenFile, env.Euid, agentcmd.ValidEnrollToken)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock servers install:", err)
		return 1
	}
	for _, tool := range []string{"ssh", "ssh-keyscan", "ssh-keygen"} {
		if _, err := env.LookPath(tool); err != nil {
			fmt.Fprintf(stderr, "serverdock servers install: %s was not found. This command uses your OpenSSH client; install it (Debian and Ubuntu: apt-get install openssh-client)\n", tool)
			return 1
		}
	}
	tmp, err := env.TempDir()
	if err != nil {
		fmt.Fprintln(stderr, "serverdock servers install:", err)
		return 1
	}
	defer os.RemoveAll(tmp) // our own 0700 directory, made just now
	opts, rc := o.hostKeyOptions(ctx, env, tmp)
	if rc != 0 {
		return rc
	}

	// Stage A: upload.
	fmt.Fprintf(env.Stdout, "Stage A: sending the installer to %s (one SSH connection; it may ask for your SSH password)...\n", o.SSH)
	var out bytes.Buffer
	a := o.sshCmd(ctx, env, opts, false, remoteA())
	a.Stdin = io.MultiReader(strings.NewReader(o.token+"\n"), bytes.NewReader(o.installer))
	a.Stdout, a.Stderr = &out, stderr
	if err := a.Run(); err != nil {
		fmt.Fprintf(stderr, "serverdock servers install: stage A (the upload) failed: %v\nNothing was installed. The token is still unused.\n", err)
		if d := remoteDirFrom(out.String()); d != "" {
			o.cleanRemote(ctx, env, opts, d)
		} else {
			fmt.Fprintln(stderr, "A copy of the token may remain on the server in /tmp/serverdock-install.*; remove that directory yourself.")
		}
		return 1
	}
	dir := remoteDirFrom(out.String())
	if dir == "" { // X0032-1: exactly the directory a fixed template makes
		fmt.Fprintln(stderr, "serverdock servers install: stage A did not answer with the upload directory; stopping. Nothing was installed. The token is still unused, but a copy may remain on the server in /tmp/serverdock-install.*: remove that directory yourself.")
		return 1
	}

	// Stage B: run as root from a root-owned, hash-checked copy. The terminal is ssh's own.
	fmt.Fprintf(env.Stdout, "Stage B: running the installer on %s as root (one SSH connection; sudo may ask for your password on this terminal)...\n", o.SSH)
	b := o.sshCmd(ctx, env, opts, true, o.remoteB(dir))
	b.Stdin, b.Stdout, b.Stderr = env.Terminal, env.Stdout, stderr
	err = b.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	switch {
	case err == nil:
		fmt.Fprintln(env.Stdout, "The installer on the server finished and reported that the agent connected to the hub. Check the server in the panel.")
		return 0
	case code == 3:
		// The agent installer's own word: installed and started, not connected yet.
		fmt.Fprintln(env.Stdout, "The agent was installed and started, but it had not connected to the hub within a minute. See: journalctl -u serverdock-agent on the server. The panel shows \"Waiting for enrollment\" until it does.")
		return 1
	default:
		fmt.Fprintf(stderr, "serverdock servers install: stage B (the installer on the server) failed (%v). The server may be half set up and the token may still be unused: run this command again, or issue a new token.\n", err)
		o.cleanRemote(ctx, env, opts, dir)
		return 1
	}
}

// hostKeyOptions returns the ssh options that make the host key check strict, and a non-zero exit
// code when the host cannot be trusted: a fingerprint that does not match (before anything is sent),
// a jump host, or an unknown host with no --host-key.
func (o *sshInstallOpts) hostKeyOptions(ctx context.Context, env sshEnv, tmp string) ([]string, int) {
	stderr := env.Stderr
	opts := []string{"-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no",
		"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
		"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ConnectTimeout=15", "-o", "VerifyHostKeyDNS=no", "-p", strconv.Itoa(o.Port)}
	port := strconv.Itoa(o.Port)
	if o.HostKey == "" {
		// The admin's known_hosts must already hold the host: ssh-keygen -F says so.
		name := o.host
		if o.Port != 22 {
			name = "[" + o.host + "]:" + port
		}
		if err := exec.CommandContext(ctx, "ssh-keygen", "-F", name).Run(); err != nil {
			fmt.Fprintf(stderr, "serverdock servers install: %s is not in your known_hosts, and no --host-key was given, so its key cannot be checked.\n"+
				"Get its fingerprint from your provider's console or from the machine itself (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub), then run this again with --host-key SHA256:...\n", o.host)
			return nil, 1
		}
		return opts, 0
	}
	// --host-key cannot be checked through a jump host: ssh-keyscan does not follow it.
	cfg, err := exec.CommandContext(ctx, "ssh", append(append([]string{"-G"}, opts...), o.user+"@"+o.host)...).Output()
	if err != nil {
		fmt.Fprintf(stderr, "serverdock servers install: ssh -G failed: %v\n", err)
		return nil, 1
	}
	for _, line := range strings.Split(string(cfg), "\n") {
		k, v, _ := strings.Cut(line, " ")
		if strings.EqualFold(k, "knownhostscommand") && v != "" && !strings.EqualFold(v, "none") {
			fmt.Fprintln(stderr, "serverdock servers install: your ssh configuration sets KnownHostsCommand, which can add host keys of its own; --host-key cannot be pinned with it. Remove it for this host or use the known_hosts mode.")
			return nil, 1
		}
		if (strings.EqualFold(k, "proxyjump") || strings.EqualFold(k, "proxycommand")) && v != "" && !strings.EqualFold(v, "none") {
			fmt.Fprintln(stderr, "serverdock servers install: --host-key cannot be checked through a jump host (ssh-keyscan does not follow it): add the host to known_hosts and leave --host-key out")
			return nil, 1
		}
	}
	scan, err := exec.CommandContext(ctx, "ssh-keyscan", "-T", "10", "-p", port, "-t", "ed25519,ecdsa,rsa", o.host).Output()
	if err != nil || len(bytes.TrimSpace(scan)) == 0 {
		fmt.Fprintf(stderr, "serverdock servers install: could not read the host's keys with ssh-keyscan (%v). Is the address and port right, and is SSH running?\n", err)
		return nil, 1
	}
	var offered []string
	var match string
	for _, line := range strings.Split(string(scan), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// OpenSSH's own tool prints the fingerprint in OpenSSH's own format.
		kg := exec.CommandContext(ctx, "ssh-keygen", "-lf", "-")
		kg.Stdin = strings.NewReader(line + "\n")
		fpOut, err := kg.Output()
		if err != nil {
			continue
		}
		f := strings.Fields(string(fpOut))
		if len(f) < 2 {
			continue
		}
		offered = append(offered, f[1])
		if f[1] == o.HostKey && match == "" {
			match = line
		}
	}
	if match == "" {
		fmt.Fprintf(stderr, "serverdock servers install: the host's keys do not match --host-key (it offered: %s). Nothing was sent.\n", strings.Join(offered, ", "))
		return nil, 1
	}
	kh := filepath.Join(tmp, "known_hosts")
	if err := os.WriteFile(kh, []byte(match+"\n"), 0o600); err != nil {
		fmt.Fprintln(stderr, "serverdock servers install:", err)
		return nil, 1
	}
	return append(opts, "-o", "UserKnownHostsFile="+kh, "-o", "GlobalKnownHostsFile=/dev/null"), 0
}

// sshCmd builds one ssh command with the fixed options. They are -o options on the command line,
// and OpenSSH takes the first value it sees for an option with the command line first, so they win
// over the admin's own configuration files. -t only for stage B (it needs a terminal for sudo);
// -T for the others.
func (o *sshInstallOpts) sshCmd(ctx context.Context, env sshEnv, opts []string, tty bool, remote string) *exec.Cmd {
	args := append([]string{}, opts...)
	if tty {
		args = append(args, "-t")
	} else {
		args = append(args, "-T")
	}
	args = append(args, o.user+"@"+o.host, remote)
	return exec.CommandContext(ctx, "ssh", args...)
}

// cleanRemote is the best-effort removal of what stage A left, for a directory that matched the
// exact pattern (and so may be named safely).
func (o *sshInstallOpts) cleanRemote(ctx context.Context, env sshEnv, opts []string, dir string) {
	if !remoteDirRE().MatchString(dir) {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	c := o.sshCmd(cctx, env, opts, false, remoteClean(dir))
	c.Stdout, c.Stderr = io.Discard, env.Stderr
	if err := c.Run(); err != nil {
		fmt.Fprintf(env.Stderr, "serverdock servers install: could not remove %s on the server; remove it yourself (it holds the one-time token): rm -f %s/token %s/install.sh; rmdir %s\n", dir, dir, dir, dir)
	}
}

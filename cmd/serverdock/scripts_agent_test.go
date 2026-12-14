package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// Tests of build/install.sh --agent (plan 0032 step 4). The option checks run anywhere; the
// download, verify and hand-over tests run in the container harness like the rest of the script's
// tests (they need Docker and are off unless SERVERDOCK_CONTAINER_TESTS is set).

const agentFP = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func runScript(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"../../build/install.sh"}, args...)...)
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestScriptAgentOptionsAreValidatedBeforeAnything: the agent options are checked by the script
// itself, before it reads the host or the network, and the agent-only options are refused without
// --agent.
func TestScriptAgentOptionsAreValidatedBeforeAnything(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--agent"}, "--agent needs --server and --ca-fingerprint"},
		{[]string{"--server", "ws://hub.example/agent/connect"}, "--server must be a wss:// URL"},
		{[]string{"--server", "wss://hub.example:7443/agent/connect x"}, "--server must be a wss:// URL"},
		{[]string{"--server", "wss://hub.example/a'b"}, "--server must be a wss:// URL"},
		{[]string{"--ca-fingerprint", "sha256:xyz"}, "--ca-fingerprint must be"},
		{[]string{"--enroll-token-file", "rel/token"}, "--enroll-token-file must be an absolute path"},
		{[]string{"--enroll-token-file", "/tmp/a b"}, "--enroll-token-file must be an absolute path"},
		{[]string{"--cleanup", "/tmp/x"}, "--cleanup must be the staging directory"},
		{[]string{"--cleanup", "/tmp/serverdock-root.12345678901/../x"}, "--cleanup must be the staging directory"},
		{[]string{"--proxy"}, "options of --agent"},
		{[]string{"--force"}, "options of --agent"},
		{[]string{"--server", "wss://hub.example:7443/agent/connect"}, "options of --agent"},
	}
	for _, c := range cases {
		out, err := runScript(t, c.args...)
		if err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%v: want a refusal with %q, got %v\n%s", c.args, c.want, err, out)
		}
	}
	out, _ := runScript(t, "--help")
	if !strings.Contains(out, "--agent") {
		t.Errorf("--help does not mention --agent:\n%s", out)
	}
}

// stubAgentText stands in for serverdock-agent and for `serverdock agent` in a worker/edge test:
// it logs its arguments and answers --check from the /stub/check-rc knob.
func stubAgentText(arch string) []byte {
	return []byte(`#!/bin/sh
# test stand-in for the verified agent binary (` + arch + `)
mkdir -p /out
{ echo "AGENTARGV $*"; echo "EUID $(id -u)"; } >>/out/stub.log
for a in "$@"; do
	if [ "$a" = --check ]; then
		[ -f /etc/apt/keyrings/docker.asc ] && exit "$(cat /stub/check-rc-after-docker 2>/dev/null || echo 0)"
		exit "$(cat /stub/check-rc 2>/dev/null || echo 0)"
	fi
done
prev=; stage=
for a in "$@"; do [ "$prev" = --stage ] && stage=$a; prev=$a; done
echo "STAGELS $(ls -A "$stage" 2>/dev/null | tr '\n' ' ')" >>/out/stub.log
case $stage in /var/lib/.serverdock-install.*) rm -rf "$stage" ;; esac
exit 0
`)
}

// addAgentRelease adds the slim agent's files and its separately signed manifest to rel (the same
// keys and version as the main manifest).
func addAgentRelease(t *testing.T, rel *testRelease) {
	t.Helper()
	for _, arch := range []string{"amd64", "arm64"} {
		rel.write(release.AgentBinaryName("linux", arch), stubAgentText(arch))
	}
	m, err := release.GenerateAgent(rel.version, rel.floor, rel.dir)
	if err != nil {
		t.Fatal(err)
	}
	rel.write(release.AgentManifestName, m)
	rel.write(release.AgentSigName, rel.key.Sign(t, m))
}

const agentArgs = "--agent --server wss://hub.example:7443/agent/connect --ca-fingerprint " + agentFP +
	" --enroll-token-file /tmp/serverdock-root.AbCdEfGh12/token --cleanup /tmp/serverdock-root.AbCdEfGh12"

// agentToken is a token of the enrollment shape that each step writes where agentArgs names it
// (install.sh copies it into its root stage and removes the original at the hand-over, W4).
const agentToken = "sde_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

func agentStep(name, base, extra string) string {
	return "mkdir -p /out /tmp/serverdock-root.AbCdEfGh12; (umask 077; echo " + agentToken + " >/tmp/serverdock-root.AbCdEfGh12/token)\n" +
		"echo 'STEP " + name + "' >>/out/stub.log\nrun " + name + " sh /in/install.sh --base-url " + shq(base) + " " + agentArgs + " " + extra + "\nls -d /var/lib/.serverdock-install.* >/out/" + name + ".stages 2>/dev/null\n" +
		"[ -e /tmp/serverdock-root.AbCdEfGh12/token ] && echo kept >/out/" + name + ".token\n"
}

func TestScriptAgentWorkerVerifiesThenHandsOver(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		addAgentRelease(t, rel)
		srv := newRelServer(t, rel)
		r := srv.scenario(agentStep("worker", srv.base(), "")).run(t, img)
		log := segment(r.file("stub.log"), "worker")
		if r.status("worker") != 0 {
			t.Fatalf("the worker install failed:\n%s\n%s", r.text("worker"), log)
		}
		// The agent manifest and the agent binary were fetched; the main binary was not.
		if !srv.asked("", release.AgentManifestName) || !srv.asked("", release.AgentSigName) || srv.asked("", "serverdock-linux-amd64") || srv.asked("", "serverdock-linux-arm64") {
			t.Errorf("requests: %v", srv.requests())
		}
		// The check ran first, then the install, both with root and the same arguments; the token is a
		// path, never a value.
		if strings.Count(log, "AGENTARGV install ") != 2 || !strings.Contains(log, " --check") {
			t.Errorf("want a check and an install:\n%s", log)
		}
		for _, want := range []string{"--server wss://hub.example:7443/agent/connect", "--ca-fingerprint " + agentFP, "--enroll-token-file /var/lib/.serverdock-install.",
			"--cleanup /tmp/serverdock-root.AbCdEfGh12", "EUID 0"} {
			if !strings.Contains(log, want) {
				t.Errorf("the hand-over lacks %q:\n%s", want, log)
			}
		}
		// No manifest pair is stored for the agent: its upgrades check the root-owned key set (Q10, P1).
		if strings.Contains(log, "--manifest") || strings.Contains(log, "--sig ") {
			t.Errorf("the manifest pair is handed over although nothing uses it:\n%s", log)
		}
		// The step names --base-url, so the verified installer is told to record it for the agent's upgrades.
		if !strings.Contains(log, "--release-base-url "+srv.base()) {
			t.Errorf("--base-url was not handed over as --release-base-url:\n%s", log)
		}
		// The staging directory is the verified installer's to remove: it is gone once the stub ran.
		if st := strings.TrimSpace(r.file("worker.stages")); st != "" {
			t.Errorf("a staging directory was left: %s", st)
		}
		// The installer reads root's copy in the stage (W4); the original goes at the hand-over.
		if strings.Contains(log, "--enroll-token-file /tmp/") {
			t.Errorf("the original token file was handed over instead of the stage copy:\n%s", log)
		}
		if r.file("worker.token") != "" {
			t.Error("the original token file was left after the hand-over")
		}
	})
}

func TestScriptAgentEdgeUsesTheMainManifestAndBinary(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		addAgentRelease(t, rel)
		srv := newRelServer(t, rel)
		r := srv.scenario(agentStep("edge", srv.base(), "--proxy")).run(t, img)
		if r.status("edge") != 0 {
			t.Fatalf("%s\n%s", r.text("edge"), r.file("stub.log"))
		}
		if srv.asked("", release.AgentManifestName) || !srv.asked("", "serverdock-release.txt") {
			t.Errorf("an edge install reads the main manifest only: %v", srv.requests())
		}
		log := segment(r.file("stub.log"), "edge")
		if !strings.Contains(log, "ARGV agent install --proxy ") && !strings.Contains(log, "agent install --proxy") {
			t.Errorf("the edge hand-over is `serverdock agent install --proxy`:\n%s", log)
		}
	})
}

func TestScriptAgentRefusesATamperedAgentManifest(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		addAgentRelease(t, rel)
		srv := newRelServer(t, rel)
		bad := srv.variant(t, "m", releaseOpts{}, func(r *testRelease) {
			addAgentRelease(t, r)
			r.write(release.AgentManifestName, flipByte(r.read(release.AgentManifestName), 40))
		})
		wrongFormat := srv.variant(t, "f", releaseOpts{}, func(r *testRelease) {
			addAgentRelease(t, r)
			// A validly signed MAIN manifest in the agent manifest's place: the format check refuses it.
			r.write(release.AgentManifestName, r.manifest)
			r.write(release.AgentSigName, r.sig)
		})
		body := agentStep("flipped", bad, "") + agentStep("format", wrongFormat, "")
		r := srv.scenario(body).run(t, img)
		for _, step := range []string{"flipped", "format"} {
			if r.status(step) == 0 {
				t.Errorf("%s: a bad agent manifest was accepted:\n%s", step, r.text(step))
			}
			if strings.Contains(segment(r.file("stub.log"), step), "AGENTARGV") {
				t.Errorf("%s: the agent binary was started although the manifest was refused", step)
			}
			if st := strings.TrimSpace(r.file(step + ".stages")); st != "" {
				t.Errorf("%s: a staging directory was left", step)
			}
		}
		if srv.asked("m", "serverdock-agent-linux-amd64") || srv.asked("m", "serverdock-agent-linux-arm64") {
			t.Error("the agent was downloaded although its manifest did not verify")
		}
	})
}

func TestScriptAgentDockerOnlyWithInstallDocker(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		addAgentRelease(t, rel)
		srv := newRelServer(t, rel)
		r := srv.scenario("mkdir -p /stub; echo 10 >/stub/check-rc; echo 0 >/stub/check-rc-after-docker\n"+
			agentStep("nodocker", srv.base(), "")+"cp /out/apt.log /out/apt.nodocker 2>/dev/null; rm -f /out/apt.log\n"+agentStep("withdocker", srv.base(), "--install-docker")).run(t, img)
		if r.status("nodocker") == 0 || !strings.Contains(r.text("nodocker"), "Docker is not installed") {
			t.Errorf("no --install-docker must stop:\n%s", r.text("nodocker"))
		}
		if strings.Contains(r.file("apt.nodocker"), "docker-ce") {
			t.Error("docker was installed without --install-docker")
		}
		if !strings.Contains(r.file("apt.log"), "apt-get install -y docker-ce") {
			t.Errorf("--install-docker ran no apt install:\n%s", r.file("apt.log"))
		}
		if r.status("withdocker") != 0 || !strings.Contains(r.text("withdocker"), "Installing Docker Engine") {
			t.Errorf("--install-docker should install Docker (docker.asc comes from the main manifest) and then the agent:\n%s", r.text("withdocker"))
		}
	})
}

// K5: the options of the server install are refused with --agent, not dropped.
func TestScriptAgentRefusesServerInstallOptions(t *testing.T) {
	for _, opt := range [][]string{{"--reinstall"}, {"--allow-below-floor"}, {"--yes"}, {"--skip-check", "os"}, {"--downgrade-to", "0.0.1"}} {
		args := append([]string{"--agent", "--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", agentFP}, opt...)
		out, err := runScript(t, args...)
		if err == nil || !strings.Contains(out, "options of the server install, not of --agent") {
			t.Errorf("%v: %v\n%s", opt, err, out)
		}
	}
}

// stageTokenFunc returns the text of install.sh's stage_token function.
func stageTokenFunc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../build/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "\nstage_token() {")
	if i < 0 {
		t.Fatal("install.sh has no stage_token")
	}
	j := strings.Index(src[i+1:], "\n}\n")
	return src[i+1 : i+1+j+3]
}

// runStageToken runs stage_token as this user with STAGE and A_TOKEN set; it prints "A_TOKEN|T_ORIG".
func runStageToken(t *testing.T, stage, token string) (string, error) {
	t.Helper()
	script := "die() { printf 'install.sh: %s\\n' \"$*\" >&2; exit 1; }\n" + stageTokenFunc(t) + "\nSTAGE=$1; A_TOKEN=$2; stage_token && printf '%s|%s\\n' \"$A_TOKEN\" \"$T_ORIG\"\n"
	cmd := exec.Command("sh", "-c", script, "sh", stage, token)
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// TestScriptAgentCopiesTheTokenIntoTheRootStage (W4): an on-host install passes a token file that
// its author owns. The installer (root) reads only a root-owned file, so install.sh hands it a copy
// that root made in the staging directory; a token owned by another user must work, one that is not
// a token must not.
func TestScriptAgentCopiesTheTokenIntoTheRootStage(t *testing.T) {
	const tok = "sde_Zq7-Xw2_Lm9KpR4tVb8NcY1HdJ5sFg3AeUo6iTxWz0Q"
	stage, dir := t.TempDir(), t.TempDir()
	orig := filepath.Join(dir, "token")
	if err := os.WriteFile(orig, []byte(tok+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(orig, 12345, 12345); err != nil { // another user's file
			t.Fatal(err)
		}
		if _, err := agentcmd.ReadTokenFile("--enroll-token-file", orig, 0, agentcmd.ValidEnrollToken); err == nil {
			t.Fatal("the installer's reader accepted a token owned by another user: the premise is wrong")
		}
	}
	out, err := runStageToken(t, stage, orig)
	if err != nil || out != filepath.Join(stage, "token")+"|"+orig {
		t.Fatalf("%v %q", err, out)
	}
	got, err := agentcmd.ReadTokenFile("--enroll-token-file", filepath.Join(stage, "token"), os.Geteuid(), agentcmd.ValidEnrollToken)
	if err != nil || got != tok {
		t.Errorf("the installer cannot read the copy: %v", err)
	}
	// Refusals: not a token, a link, too large. None leaves a copy that could be taken for one.
	bad := filepath.Join(dir, "notes")
	os.WriteFile(bad, []byte("my notes\n"), 0o600)
	link := filepath.Join(dir, "link")
	os.Symlink(orig, link)
	big := filepath.Join(dir, "big")
	os.WriteFile(big, []byte(strings.Repeat("a", 2000)), 0o600)
	for _, p := range []string{bad, link, big, filepath.Join(dir, "missing")} {
		if out, err := runStageToken(t, t.TempDir(), p); err == nil {
			t.Errorf("%s was accepted: %s", p, out)
		}
	}
	// The wiring: the copy is made before the arguments are built, the original goes just before exec.
	b, _ := os.ReadFile("../../build/install.sh")
	src := string(b)
	a := strings.Index(src, "\nagent_main() {")
	agentMain := src[a : a+strings.Index(src[a:], "\n}\n")]
	iStage := strings.Index(src, `[ -z "$A_TOKEN" ] || stage_token`)
	iArg := strings.Index(src, `--enroll-token-file "$A_TOKEN"`)
	iRm := strings.Index(src, `rm -f -- "$T_ORIG"`)
	if iStage < 0 || iStage > iArg || iRm < iArg || !strings.Contains(src, "rm -f -- \"$T_ORIG\"\n\texec \"$BIN\"") || strings.Contains(agentMain, "--manifest") {
		t.Error("stage_token is not wired before the arguments, or the manifest pair is still handed over")
	}
}

// TestScriptRetiredListsOfServerAndAgentBothCount: a key id on the agent's own retired list
// (/etc/serverdock-agent/keys/retired) is refused by install.sh like one on the server's.
func TestScriptRetiredListsOfServerAndAgentBothCount(t *testing.T) {
	b, err := os.ReadFile("../../build/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "\nretired() {")
	if i < 0 {
		t.Fatal("no retired function")
	}
	line := src[i+1 : i+1+strings.Index(src[i+1:], "\n")]
	root := t.TempDir()
	line = strings.ReplaceAll(line, "/etc/", root+"/etc/")
	for _, d := range []string{"serverdock", "serverdock-agent"} {
		if err := os.MkdirAll(filepath.Join(root, "etc", d, "keys"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string) bool {
		return exec.Command("sh", "-c", line+"\nretired "+id).Run() == nil
	}
	if check("0123456789abcdef") {
		t.Fatal("an id is retired with no list")
	}
	os.WriteFile(filepath.Join(root, "etc", "serverdock", "keys", "retired"), []byte("1111111111111111\n"), 0o644)
	os.WriteFile(filepath.Join(root, "etc", "serverdock-agent", "keys", "retired"), []byte(" 0123456789abcdef \r\n"), 0o644)
	if !check("1111111111111111") || !check("0123456789abcdef") || check("2222222222222222") {
		t.Error("the two lists are not both read")
	}
	// Only the agent's list exists.
	os.Remove(filepath.Join(root, "etc", "serverdock", "keys", "retired"))
	if !check("0123456789abcdef") {
		t.Error("the agent's list is not read alone")
	}
}

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
)

// TestGuardRollbackBeforeStartLimit (plan 0032 D5, Q5) runs the installed unit under real systemd in a
// privileged container. The new program exits at once; the guard (ExecStartPre of the OLD program)
// counts three starts and rolls back at the fourth, which must come before the unit's start limit
// (6 starts in 60 s) and leave the unit not failed. It also checks that ExecStartPre= with its "-"
// logs no error once .prev is gone (the rollback removed it).
//
// It needs Docker with --privileged and cgroup v2, so it is off unless SERVERDOCK_CONTAINER_TESTS is set,
// and it was NOT RUN in the container this was written in (no Docker, no systemd there). It is a
// release blocker for M10c (plan 0032, "Open items before release").
func TestGuardRollbackBeforeStartLimit(t *testing.T) {
	images := containerImages(t) // skips without SERVERDOCK_CONTAINER_TESTS
	base := images[0]
	work := t.TempDir()
	oldBin := filepath.Join(work, "old")
	newBin := filepath.Join(work, "new")
	build := func(out string, args ...string) {
		t.Helper()
		cmd := exec.Command("go", append([]string{"build", "-o", out}, args...)...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, b)
		}
	}
	// The old program is the real slim agent (it runs `upgrade-guard`); the new one exits 1 at once.
	build(oldBin, "-ldflags", "-X main.version=0.1.0 -X main.floor=0.0.0", "../serverdock-agent")
	if err := os.WriteFile(filepath.Join(work, "fail.go"), []byte("package main\n\nimport \"os\"\n\nfunc main() { os.Exit(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build(newBin, filepath.Join(work, "fail.go"))

	dockerfile := "FROM " + base + "\nRUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus >/dev/null && rm -rf /var/lib/apt/lists/*\n"
	tag := "serverdock-systemd-test:" + strings.NewReplacer(":", "-", "/", "-").Replace(base)
	if exec.Command("docker", "image", "inspect", tag).Run() != nil {
		cmd := exec.Command("docker", "build", "-q", "-t", tag, "-")
		cmd.Stdin = strings.NewReader(dockerfile)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("docker build: %v\n%s", err, b)
		}
	}
	name := fmt.Sprintf("sdguard-%d", os.Getpid())
	if b, err := exec.Command("docker", "run", "-d", "--name", name, "--privileged", "--cgroupns=host",
		"-v", "/sys/fs/cgroup:/sys/fs/cgroup:rw", "--tmpfs", "/run", "--tmpfs", "/run/lock", tag, "/lib/systemd/systemd").CombinedOutput(); err != nil {
		t.Fatalf("docker run: %v\n%s", err, b)
	}
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	sh := func(script string) (string, error) {
		var out bytes.Buffer
		cmd := exec.Command("docker", "exec", name, "sh", "-c", script)
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	must := func(script string) string {
		t.Helper()
		out, err := sh(script)
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
		return out
	}
	// systemd is up ("degraded" is fine in a container).
	for i := 0; ; i++ {
		out, _ := sh("systemctl is-system-running")
		if s := strings.TrimSpace(out); s == "running" || s == "degraded" {
			break
		}
		if i > 60 {
			t.Fatalf("systemd did not come up: %s", out)
		}
		time.Sleep(time.Second)
	}

	// The layout an upgrade that is on trial leaves: the new program as the program, the old one as .prev.
	must("useradd --system --user-group --no-create-home --home-dir " + agentcmd.DataDir + " --shell /usr/sbin/nologin " + agentcmd.InstallUser +
		" && mkdir -p " + agentcmd.BinDir + " " + agentcmd.EtcDir)
	cp := func(src, dst, mode string) {
		t.Helper()
		if b, err := exec.Command("docker", "cp", src, name+":"+dst).CombinedOutput(); err != nil {
			t.Fatalf("docker cp: %v\n%s", err, b)
		}
		must("chmod " + mode + " " + dst)
	}
	bin := agentcmd.BinDir + "/serverdock-agent"
	cp(newBin, bin, "0755")
	cp(oldBin, bin+".prev", "0755")
	state := `{"from":"0.1.0","to":"0.2.0","floor":"0.0.0","phase":"trial","attempts":0,"started_at":"2026-01-01T00:00:00Z"}`
	must("printf '%s\\n' '" + state + "' > " + agentcmd.DataDir + "/upgrade.json && chmod 0600 " + agentcmd.DataDir + "/upgrade.json")
	must("chown -R " + agentcmd.InstallUser + ":" + agentcmd.InstallUser + " " + agentcmd.DataDir)
	flags := "--server wss://127.0.0.1:1/agent/connect --ca-fingerprint sha256:" + strings.Repeat("ab", 32)
	must("printf '%s' '" + agentcmd.EnvText(flags, "https://example.invalid/releases") + "' > " + agentcmd.EnvFile)
	// The unit names the Docker socket's group by number; on a real host that group exists. systemd 249
	// (Ubuntu 22.04) refuses a number with no group entry (216/GROUP), newer systemd does not.
	must("getent group 998 >/dev/null || groupadd -g 998 sd-docker-test")
	must("printf '%s' '" + agentcmd.UnitText(agentcmd.Shape{}, 998) + "' > " + agentcmd.UnitFile)
	must("systemctl daemon-reload")
	sh("systemctl start --no-block " + agentcmd.UnitName)

	// The fourth start rolls back: upgrade.json says so, and the old program is the program again.
	deadline := time.Now().Add(90 * time.Second)
	var st string
	for time.Now().Before(deadline) {
		st, _ = sh("cat " + agentcmd.DataDir + "/upgrade.json")
		if strings.Contains(st, `"phase":"rolled_back"`) {
			break
		}
		time.Sleep(time.Second)
	}
	if !strings.Contains(st, `"phase":"rolled_back"`) {
		j, _ := sh("journalctl -u " + agentcmd.UnitName + " --no-pager | tail -40")
		t.Fatalf("no rollback within 90 s: %s\n%s", st, j)
	}
	// .prev was renamed back: the program reports the old version, and there is no .prev any more.
	if v := must(bin + " version --json"); !strings.Contains(v, `"version":"0.1.0"`) {
		t.Errorf("the program after the rollback reports %s", v)
	}
	if _, err := sh("test -e " + bin + ".prev"); err == nil {
		t.Error(".prev is still there after the rollback")
	}
	// Before the start limit: the unit is not in "start-limit-hit".
	show := must("systemctl show " + agentcmd.UnitName + " -p Result -p NRestarts")
	if strings.Contains(show, "start-limit-hit") {
		t.Errorf("the unit hit its start limit before the guard rolled back:\n%s", show)
	}
	// With .prev gone, a start must not log an error for ExecStartPre= (the "-" tolerates it).
	sh("systemctl reset-failed " + agentcmd.UnitName + "; systemctl restart " + agentcmd.UnitName)
	time.Sleep(3 * time.Second)
	if j, _ := sh("journalctl -u " + agentcmd.UnitName + " -p err --no-pager"); strings.Contains(strings.ToLower(j), "start-pre") || strings.Contains(j, "ExecStartPre") {
		t.Errorf("an error is logged for the missing .prev:\n%s", j)
	}
}

package e2e

import (
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
	"github.com/Docker-Hunterpedia/serverdock/internal/installsteps"
)

// A "scenario" is one TestE2E* function: the workflow gives each its own fresh VM. Checks that share one install
// are subtests of one scenario (h.sub), so a VM is not made for a check that needs only what the others already
// built. Every check is kept.

// ---- 11a: a fresh install and what is true of it ----

// analyzeBaseline is compiled in, so the test binary runs anywhere (the job runs it with no checkout).
//
//go:embed testdata/analyze-security-baseline.txt
var analyzeBaseline string

// noBaselineCeiling bounds `systemd-analyze security` on a runner that has no line in the baseline file (the
// ubuntu-22.04 runner until its first value is recorded): the units of 24.04 score 1.8, and an older systemd scores
// other directives differently, so this is a ceiling for "the unit did not get much less safe", not a baseline.
const noBaselineCeiling = 2.5

// A fresh install reaches READY, prints the first-run steps, holds the panel on :443 and writes the setup token to a
// file that nothing prints; doctor reports it clean; only :80 and :443 are held; `systemd-analyze security` is not
// worse than step 1 recorded; and a support bundle holds none of the secrets the install knows.
func TestE2EFreshInstallChecks(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	r := h.fresh(relset.New)

	h.sub("ready", func() {
		h.expectText(r, "the install printout", "First run", "ssh -L 8443:127.0.0.1:443", "https://localhost:8443/setup",
			"sudo cat "+dataDir+"/setup-token", "is not printed here", "More: https://serverdock.oday-bakkour.com/install/")
		// The token file: present, owned by the service user, private; its text is in no output.
		if got := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "stat", "-c", "%a %U", dataDir+"/setup-token").Out); got != "600 serverdock" {
			h.t.Errorf("setup-token is %q, want \"600 serverdock\"", got)
		}
		h.setupToken() // registers it; finish() looks for it in the transcript and the journal
		// The panel answers on :443 and waits for its first administrator.
		p := newPanel(&account{})
		if req, err := p.setupRequired(); err != nil || !req {
			h.t.Errorf("the panel on :443 does not ask for setup: %v %v", req, err)
		}
		if got := h.active(); got != "active" {
			h.t.Errorf("systemctl is-active: %q", got)
		}
		if got := strings.TrimSpace(h.run(opts{Silent: true}, "systemctl", "is-enabled", "serverdock").Out); got != "enabled" {
			h.t.Errorf("systemctl is-enabled: %q", got)
		}
		d, _ := h.status()
		if d.Program.Version != relset.New || d.Service.State != "running" {
			h.t.Errorf("status says version %q, service %q", d.Program.Version, d.Service.State)
		}
		if n := h.lifecycleRowsAtLeast(relset.New, "", 1); n != 1 {
			h.t.Errorf("%d system.lifecycle_recorded rows for the install of %s, want 1", n, relset.New)
		}
		// Footprint (reported, not a gate): idle RSS after READY, and the wrapper's cache.
		time.Sleep(30 * time.Second)
		d, _ = h.status()
		h.summary("idle RSS of the server 30 s after READY: %d kB (pid %d)", h.processRSSkB(d.Service.MainPID), d.Service.MainPID)
		h.sd("version") // makes sure the cache is filled
		h.summary("wrapper cache %s: %s", cliDir, strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "du", "-sh", cliDir).Out))
	})

	// The install is checked by `doctor`: no problem is reported.
	h.sub("doctor-clean", func() {
		rep, r := h.doctor()
		var notes []string
		for _, x := range rep.Results {
			switch x.State {
			case "refuse":
				h.t.Errorf("doctor: %s is a problem: %s %s", x.ID, x.Title, x.Detail)
			case "warn", "unknown":
				notes = append(notes, x.State+" "+x.ID+": "+x.Detail)
			}
		}
		h.expectCode(r, 0, "doctor")
		if len(notes) > 0 {
			h.summary("doctor warnings and unknown results on this runner: %s", strings.Join(notes, " | "))
		}
		// The plain text form agrees.
		h.expectCode(h.sd("doctor"), 0, "doctor (text)")
	})

	// Only :80 and :443 are held by the server (TCP and UDP).
	h.sub("only-ports-80-and-443", func() {
		r := h.run(opts{Silent: true}, "sudo", "-n", "ss", "-H", "-ltnup")
		n := 0
		for _, l := range strings.Split(r.Out, "\n") {
			if !strings.Contains(l, `"serverdock"`) {
				continue
			}
			f := strings.Fields(l)
			if len(f) < 6 {
				continue
			}
			n++
			local := f[4]
			port := local[strings.LastIndex(local, ":")+1:]
			if port != "80" && port != "443" {
				h.t.Errorf("serverdock holds %s: %s", local, l)
			}
		}
		if n == 0 {
			h.t.Errorf("no listener of serverdock was found at all:\n%s", r.Out)
		}
		h.logf("listeners of serverdock: %d, all on :80 or :443", n)
	})

	// `systemd-analyze security` is not worse than step 1 recorded.
	h.sub("analyze-security-not-worse", func() {
		r := h.run(opts{Silent: true, Timeout: 2 * time.Minute}, "systemd-analyze", "security", "serverdock.service", "--no-pager")
		score, ok := parseAnalyzeScore(r.All())
		if !ok {
			h.t.Fatalf("no overall exposure level in the output of systemd-analyze security:\n%s", tail(r.All(), 2000))
		}
		h.summary("systemd-analyze security serverdock.service: overall exposure %.1f (%s)", score, strings.TrimSpace(h.run(opts{Silent: true}, "systemctl", "--version").Out))
		_ = os.WriteFile(h.logDir+"/"+t.Name()+".analyze.txt", []byte(r.All()), 0o644)
		runner := os.Getenv("SERVERDOCK_E2E_RUNNER")
		base, known := parseBaseline(analyzeBaseline)[runner]
		if !known {
			// No line to compare with: a ceiling still catches a unit that got much less safe. Add the value this
			// run printed to internal/e2e/testdata/analyze-security-baseline.txt.
			h.logf("no baseline for runner %q: the value %.1f is recorded in the summary; add it to internal/e2e/testdata/analyze-security-baseline.txt", runner, score)
			if score > noBaselineCeiling {
				h.t.Errorf("the exposure level is %.1f on %q, which has no baseline line; the ceiling for that case is %.1f", score, runner, noBaselineCeiling)
			}
			return
		}
		if score > base+0.05 {
			h.t.Errorf("the exposure level is %.1f, step 1 recorded %.1f for %s: the unit got less safe", score, base, runner)
		}
	})

	// The support bundle of a real install holds none of the secrets the install knows (the sentinels).
	h.sub("bundle-sentinels", func() {
		h.setServerEnv(appFlags)
		h.restartAndWait()
		p, _ := h.firstAdmin()
		const appSecret = "E2E-SENTINEL-APP-SECRET-0123456789abcdef"
		h.addSecret("app secret", appSecret)
		if _, err := p.createApp("web", 18080, "/", false); err != nil {
			h.t.Fatal(err)
		}
		setEnv := func() error {
			return p.action("services.env_set", map[string]any{"service": project + "/web", "base_version": 0,
				"vars": []map[string]any{{"name": "E2E_SECRET", "secret": true, "value": appSecret}}}, nil)
		}
		if err := setEnv(); err != nil {
			// The action may want a fresh step-up; try again with one.
			if rerr := p.reauth(); rerr != nil {
				h.t.Fatalf("env_set: %v; step-up: %v", err, rerr)
			}
			if err := setEnv(); err != nil {
				h.t.Fatalf("env_set: %v", err)
			}
		}
		// The files the install holds: each is a secret that must not be in the bundle, in every form it could be written in.
		if tok := strings.TrimSpace(h.readRoot(dataDir + "/agent.token")); tok != "" {
			h.addSecret("agent token", tok)
		} else {
			h.logf("DATA/agent.token does not exist on this install: no sentinel for it")
		}
		if ca := h.readRoot(dataDir + "/pki/ca.key"); ca != "" {
			h.addSecret("CA private key", ca)
		}
		if raw := h.readRoot(dataDir + "/keys/master.key"); raw != "" {
			h.addSecret("master key", raw)
			h.addSecret("master key (hex)", hex.EncodeToString([]byte(raw)))
			h.addSecret("master key (base64)", base64.StdEncoding.EncodeToString([]byte(raw)))
			h.addSecret("master key (base64url)", base64.URLEncoding.EncodeToString([]byte(raw)))
		} else {
			h.t.Error("keys/master.key is empty or unreadable")
		}
		out := "/var/tmp/e2e-bundle.tar.gz"
		h.sudo("rm", "-f", out)
		r := h.sd("doctor", "--bundle", out)
		if r.Code != 0 && r.Code != 1 { // 1 is a doctor problem; the bundle is still written
			h.t.Fatalf("doctor --bundle: exit %d\n%s", r.Code, tail(r.All(), 2000))
		}
		h.must(h.sudo("chown", h.user, out), "chown bundle")
		files, err := tarGzContents(out)
		if err != nil {
			h.t.Fatal(err)
		}
		if len(files) < 3 {
			h.t.Errorf("the bundle holds only %d files: %v", len(files), keys(files))
		}
		h.mu.Lock()
		secrets := map[string]string{}
		for k, v := range h.secrets {
			secrets[k] = v
		}
		h.mu.Unlock()
		// The sentinels that must exist, by name: a bundle check with fewer proves little.
		for _, name := range []string{"setup token", "admin password", "TOTP seed", "app secret", "master key"} {
			if secrets[name] == "" {
				h.t.Errorf("the sentinel %q is not registered; the bundle check proves less than it claims", name)
			}
		}
		for name, content := range files {
			for sname, v := range secrets {
				if strings.Contains(string(content), v) {
					h.t.Errorf("the bundle file %s holds the %s", name, sname)
				}
			}
		}
		// The bundle's own printed summary must not hold them either (the transcript check in finish() covers it).
		h.logf("bundle: %d files: %v; %d sentinels", len(files), keys(files), len(secrets))
	})
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---- 11a: install.sh and upgrade on an install that already exists ----

// install.sh and `serverdock upgrade --reinstall` on an install that exists: a complete one is left alone and the
// script points to `serverdock upgrade`; a removed binary and a changed binary are repaired, by the two commands
// the messages name. The rows of system.lifecycle_recorded are counted exactly: one per install or repair.
func TestE2EInstallRepairAndTamper(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	rows := 1 // the install
	expectRows := func(label string) {
		h.t.Helper()
		n := h.lifecycleRowsAtLeast(relset.New, "", rows)
		h.logf("lifecycle rows with to=%s after %s: %d (want %d)", relset.New, label, n, rows)
		if n != rows {
			h.t.Errorf("%s: %d lifecycle rows with to=%s, want exactly %d", label, n, relset.New, rows)
		}
	}

	// install.sh on a complete install changes nothing and points to `serverdock upgrade`.
	h.sub("install.sh-on-complete-install-points-to-upgrade", func() {
		before := h.systemctlShow("InvocationID", "MainPID")
		shaBefore := h.sha(dataBin)
		r := h.installSh(relset.New, "--version", relset.New, "--yes")
		h.expectCode(r, 1, "install.sh on a complete install")
		h.expectText(r, "install.sh", "is installed and complete", "sudo serverdock update", "sudo serverdock upgrade --reinstall", "Nothing was changed")
		// The setup token is still in its file (no one signed in): the refusal says where, and does not print it.
		h.expectText(r, "install.sh", "sudo cat "+dataDir+"/setup-token")
		h.setupToken()
		after := h.systemctlShow("InvocationID", "MainPID")
		if before["InvocationID"] != after["InvocationID"] || before["MainPID"] != after["MainPID"] {
			h.t.Errorf("the service was restarted: %v -> %v", before, after)
		}
		if h.sha(dataBin) != shaBefore {
			h.t.Error("the installed binary changed")
		}
		// With --reinstall the script still refuses while the binary passes the wrapper's check.
		r = h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
		h.expectCode(r, 1, "install.sh --reinstall on a working install")
		h.expectText(r, "install.sh --reinstall", "sudo serverdock upgrade --reinstall")
		expectRows("the refusals") // a refusal writes no row
	})

	// `install.sh --reinstall` repairs an install whose binary was removed.
	h.sub("install.sh-reinstall-repairs-removed-binary", func() {
		h.must(h.sudo("rm", "-f", dataBin), "removing the binary")
		h.must(h.sudo("rm", "-rf", cliDir+"/cache"), "emptying the wrapper's cache")
		// The wrapper no longer finds a program to run, so install.sh does not take this for a working install.
		if r := h.sd("version"); r.Code == 0 {
			h.t.Fatalf("the wrapper still answers without a binary or a cache: %s", r.All())
		}
		r := h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
		h.must(r, "install.sh --reinstall")
		h.expectText(r, "install.sh --reinstall", "No installed binary passes the check", "and running")
		h.waitReady(2 * time.Minute)
		if h.sha(dataBin) != h.set.ArtifactSHA(relset.New) {
			h.t.Error("the binary was not put back")
		}
		h.expectCode(h.sd("doctor"), 0, "doctor after the repair")
		rows++
		expectRows("the repair of a removed binary")
	})

	// `serverdock upgrade --reinstall` repairs a working install.
	h.sub("upgrade-reinstall-repairs", func() {
		r := h.upgrade("--version", relset.New, "--yes")
		h.expectCode(r, 0, "upgrade on a complete install")
		h.expectText(r, "upgrade", "already installed and complete", "Nothing was changed")
		expectRows("the upgrade that found nothing to do")

		// Damage what a repair puts back: the floor file.
		h.must(h.sudo("rm", "-f", etcDir+"/floor"), "removing the floor file")
		before := h.systemctlShow("InvocationID")["InvocationID"]
		r = h.upgrade("--version", relset.New, "--yes", "--reinstall")
		h.must(r, "upgrade --reinstall")
		h.expectText(r, "upgrade --reinstall", "is repaired and running")
		h.waitReady(2 * time.Minute)
		if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.1.0" {
			h.t.Errorf("the floor file holds %q after the repair, want 0.1.0", got)
		}
		if after := h.systemctlShow("InvocationID")["InvocationID"]; after == before {
			h.t.Error("the repair did not restart the service")
		}
		h.expectCode(h.sd("doctor"), 0, "doctor after the repair")
		rows++
		expectRows("upgrade --reinstall")
	})

	// A binary changed on disk is refused by the wrapper once its cache is gone, and `doctor` reports it before that.
	h.sub("tampered-binary-refused-by-wrapper-and-doctor", func() {
		h.must(h.sd("version"), "filling the cache")
		h.tamperBinary()

		// Cache hit: root runs the verified cached copy, and doctor and status say the installed file is wrong.
		rep, r := h.doctor()
		h.expectCode(r, 1, "doctor with a tampered binary")
		found := false
		for _, x := range rep.Results {
			if x.ID == "binary-hash" {
				found = true
				if x.State != "refuse" {
					h.t.Errorf("doctor's binary-hash check is %q, want refuse: %s", x.State, x.Detail)
				}
			}
		}
		if !found {
			h.t.Errorf("doctor has no binary-hash result:\n%s", tail(r.Out, 2000))
		}
		d, _ := h.status()
		if d.Program.Binary != "refuse" {
			h.t.Errorf("status says the binary check is %q, want refuse", d.Program.Binary)
		}

		// Cache miss: the wrapper hashes the file, and refuses.
		h.must(h.sudo("rm", "-rf", cliDir+"/cache"), "emptying the cache")
		r = h.sd("version")
		h.expectCode(r, 1, "the wrapper with a tampered binary")
		h.expectText(r, "the wrapper", "does not match a signed manifest", "install.sh --reinstall")

		// Repair: install.sh --reinstall (the wrapper's check fails, so it is allowed), then doctor is clean again.
		r = h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
		h.must(r, "install.sh --reinstall")
		h.waitReady(2 * time.Minute)
		h.expectCode(h.sd("doctor"), 0, "doctor after the repair")
		rows++
		expectRows("the repair of a changed binary")
	})
}

// An older release is refused without consent; a database newer than the release's schema is refused with it.
func TestE2EUpgradeRefusesOlderAndNewerSchema(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New) // schema base+1
	ver := func() string { d, _ := h.status(); return d.Program.Version }

	r := h.upgrade("--version", relset.Old, "--yes")
	h.expectCode(r, 1, "upgrade to an older release")
	h.expectText(r, "older refused", "is older", "--downgrade-to "+relset.Old, "Nothing was changed")
	if ver() != relset.New {
		t.Errorf("the version changed to %s", ver())
	}

	// With consent the release is accepted by the floor and the version rule, and the database stops it: its schema is
	// one step newer than the old release knows.
	inv := h.systemctlShow("InvocationID")["InvocationID"]
	r = h.upgrade("--downgrade-to", relset.Old, "--yes")
	h.expectCode(r, 1, "downgrade over a newer schema")
	h.expectText(r, "newer schema refused", "cannot be used by version "+relset.Old, "Nothing was changed")
	if ver() != relset.New || h.active() != "active" {
		t.Errorf("after the refusal the version is %s and the service %s", ver(), h.active())
	}
	if got := h.systemctlShow("InvocationID")["InvocationID"]; got != inv {
		t.Error("the refused downgrade restarted the service")
	}
}

// A re-run during a deploy: the jobs are shown first, no terminal is refused, --yes settles.
func TestE2ERerunDuringDeploy(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.Old)
	h.setServerEnv(appFlags)
	h.restartAndWait()
	p, _ := h.firstAdmin()
	// A health path that answers 502 until a peer exists: the deploy keeps running. The health limit is the longest
	// allowed (600 s), so the deploy is still running when the scenario acts and does not fail for time first.
	if _, err := p.createAppWithTimeout("slow", 18081, "/cgi-bin/peer?name=nobody", true, 600); err != nil {
		t.Fatal(err)
	}
	h.waitFor("a running job", time.Minute, 2*time.Second, func() bool {
		d, _ := h.status()
		return d.Jobs.Known && d.Jobs.Running+d.Jobs.Queued > 0
	})

	r := h.upgrade() // no --yes, no terminal
	h.expectCode(r, 1, "upgrade during a deploy with no terminal")
	h.expectText(r, "upgrade during a deploy", "Jobs right now: 1 running", "deploy", "No terminal to ask on", "Nothing was changed")
	if i, j := strings.Index(r.All(), "Jobs right now"), strings.Index(r.All(), "Copy DATA off this server first"); i < 0 || j < 0 || i > j {
		t.Errorf("the jobs are not shown before the copy instruction (%d, %d)", i, j)
	}
	d, _ := h.status()
	if d.Program.Version != relset.Old {
		t.Errorf("the version changed to %s without consent", d.Program.Version)
	}
	r = h.upgrade("--yes")
	h.must(r, "upgrade --yes during a deploy")
	h.expectText(r, "upgrade --yes", "--yes was given", "is upgraded from "+relset.Old+" to "+relset.New)
	h.waitReady(3 * time.Minute)
}

// A release whose server never says READY is reported as failed, not as an install.
func TestE2ENeverReadyBinaryReportedFailed(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	r := h.upgrade("--version", relset.Bad, "--yes")
	h.expectCode(r, 1, "an upgrade to a release that cannot start")
	h.expectNoText(r, "the failed upgrade", "is upgraded from", "and running")
	h.expectText(r, "the failed upgrade", "refused to start")
	d, sr := h.status()
	if sr.Code != 3 || d.Service.State != "failed" || d.Service.ExecMainStatus != 78 {
		t.Errorf("status: exit %d, state %q, exit status %d (want 3, failed, 78)", sr.Code, d.Service.State, d.Service.ExecMainStatus)
	}
	// systemd does not restart a refusal.
	time.Sleep(12 * time.Second)
	if n := h.systemctlShow("NRestarts")["NRestarts"]; n != "0" {
		t.Errorf("systemd restarted a refused start %s times", n)
	}
	// A reboot while the unit is failed: the host starts it again at boot. A reboot cannot be done inside a job, so the
	// state a reboot clears (the failed state, the start counter) is cleared by hand: the start must be a NEW run
	// (another InvocationID), fail once more the same way, and not loop. This does not cover boot ORDERING (the unit's
	// After=network-online.target and docker.service); that needs a real boot.
	failedRun := h.invocation()
	h.must(h.sudo("systemctl", "stop", "serverdock"), "stop")
	h.must(h.sudo("systemctl", "reset-failed", "serverdock"), "reset-failed (what a boot clears)")
	h.must(h.sudo("systemctl", "start", "--no-block", "serverdock"), "start --no-block")
	h.waitFor("the second start to be refused", 3*time.Minute, 3*time.Second, func() bool {
		return h.systemctlShow("ActiveState")["ActiveState"] == "failed" && h.invocation() != failedRun
	})
	if now := h.invocation(); now == "" || now == failedRun {
		t.Errorf("the second start was not a new run: InvocationID %q, before %q", now, failedRun)
	}
	if n := h.systemctlShow("NRestarts", "ExecMainStatus"); n["NRestarts"] != "0" || n["ExecMainStatus"] != "78" {
		t.Errorf("after the simulated reboot: %v", n)
	}
	// And the way out works: back to the release that starts.
	r = h.upgrade("--downgrade-to", relset.New, "--yes")
	h.must(r, "upgrade --downgrade-to "+relset.New)
	h.waitReady(3 * time.Minute)
	h.expectCode(h.sd("doctor"), 0, "doctor after going back")
}

// A migration that outlasts TimeoutStartSec=120s (it waits 150 s) succeeds, because the server extends the timeout.
func TestE2ESlowMigrationPastTimeoutStartSec(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	start := time.Now()
	r := h.upgrade("--version", relset.Slow, "--yes")
	h.must(r, "upgrade to the slow release")
	took := time.Since(start)
	h.expectText(r, "slow upgrade", "is upgraded from "+relset.New+" to "+relset.Slow)
	if took < 150*time.Second {
		t.Errorf("the upgrade took %s: the migration cannot have run its 150 s", took.Round(time.Second))
	}
	h.waitReady(time.Minute)
	if n := h.systemctlShow("NRestarts")["NRestarts"]; n != "0" {
		t.Errorf("the slow start was restarted %s times: systemd timed it out", n)
	}
	if got, want := h.schemaNumber(), h.set.Base+2; got != want {
		t.Errorf("schema %d, want %d", got, want)
	}
	h.summary("a 150 s migration under TimeoutStartSec=120s: the upgrade took %s", took.Round(time.Second))
}

// ---- 11a: memory and the exec rule ----

// shmemKBErr is Shmem from /proc/meminfo. It never fails the test, so a goroutine can call it.
func shmemKBErr() (int, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "Shmem:" {
			var n int
			_, err := fmt.Sscanf(f[1], "%d", &n)
			return n, err
		}
	}
	return 0, fmt.Errorf("no Shmem line in /proc/meminfo")
}

// Three root commands at once on an empty cache leave Shmem (tmpfs) unchanged: the wrapper's copy lives on disk. /tmp
// is a tmpfs for this scenario, so a wrapper that copied the program into /tmp would show in Shmem (and as a file).
func TestE2EParallelRootCommandsLeaveShmemUnchanged(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.must(h.sudo("mount", "-t", "tmpfs", "-o", "size=512m,mode=1777", "tmpfs", "/tmp"), "mounting a tmpfs on /tmp")
	t.Cleanup(func() { h.run(opts{Silent: true}, "sudo", "-n", "umount", "/tmp") })
	before, err := shmemKBErr()
	if err != nil {
		t.Fatal(err)
	}

	peak := before
	var readErr error
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() { // reads and records only; it calls nothing that can end the test
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			v, err := shmemKBErr()
			if err != nil {
				readErr = err
				return
			}
			if v > peak {
				peak = v
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	for round := 0; round < 5; round++ {
		h.must(h.sudo("rm", "-rf", cliDir+"/cache"), "emptying the cache")
		res := make(chan result, 3)
		for i := 0; i < 3; i++ {
			go func() { res <- h.sd("status", "--json") }()
		}
		for i := 0; i < 3; i++ {
			if r := <-res; r.Code != 0 {
				t.Errorf("a parallel root command failed (round %d): exit %d\n%s", round, r.Code, tail(r.All(), 1500))
			}
		}
	}
	close(stop)
	<-stopped // the goroutine is done: peak and readErr are safe to read
	if readErr != nil {
		t.Fatal(readErr)
	}
	after, err := shmemKBErr()
	if err != nil {
		t.Fatal(err)
	}
	// The binary is about 55 MB: a copy in tmpfs would show as thousands of kB. A little noise is allowed.
	const slackKB = 8 * 1024
	if peak-before > slackKB || after-before > slackKB {
		t.Errorf("Shmem went from %d kB to %d kB (peak %d kB)", before, after, peak)
	}
	if r := h.run(opts{Silent: true}, "sudo", "-n", "find", "/tmp", "-xdev", "-type", "f", "-size", "+1M"); strings.TrimSpace(r.Out) != "" {
		t.Errorf("a file larger than 1 MB is in the tmpfs /tmp:\n%s", r.Out)
	}
	h.summary("Shmem before %d kB, peak %d kB, after %d kB; wrapper cache %s", before, peak, after,
		strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "du", "-sh", cliDir+"/cache").Out))
}

// Root never executes DATA/bin/serverdock: with a fake program in its place that records the user id it runs as,
// root's commands (the wrapper, doctor, status, upgrade) never run it as root (no line of the record is 0), and
// `execve` never names the file as a root call.
func TestE2ERootNeverExecsDataBinary(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	if h.run(opts{Silent: true}, "sh", "-c", "command -v strace").Code != 0 {
		t.Fatal("strace is needed for this scenario (apt-get install strace)")
	}
	h.must(h.sd("version"), "filling the cache")
	real := h.sha(dataBin)
	h.must(h.rootSh("cp -p "+dataBin+" /var/tmp/e2e-real-binary"), "keeping the real binary")
	const fakeLog = "/var/tmp/e2e-fake-euid.log"
	fake := "#!/bin/sh\nid -u >> " + fakeLog + "\nexit 0\n"
	h.must(h.run(opts{Stdin: fake}, "sudo", "-n", "sh", "-c",
		"cat > "+dataBin+".new && chmod 0755 "+dataBin+".new && chown serverdock:serverdock "+dataBin+".new && mv "+dataBin+".new "+dataBin), "putting the fake in place")
	h.sudo("rm", "-f", fakeLog)

	trace := func(label string, args ...string) result {
		log := "/var/tmp/e2e-execve-" + label + ".log"
		a := append([]string{"-n", "strace", "-f", "-qq", "-e", "trace=execve,execveat", "-o", log, wrapper}, args...)
		r := h.run(opts{Timeout: 5 * time.Minute}, "sudo", a...)
		got := h.readRoot(log)
		if strings.Contains(got, `"`+dataBin+`"`) {
			t.Errorf("%s: root called execve on %s:\n%s", label, dataBin, tail(got, 1500))
		}
		if !strings.Contains(got, "execve(") {
			t.Errorf("%s: the trace holds no execve at all; the audit proves nothing:\n%s", label, tail(got, 500))
		}
		return r
	}
	// Cache hit.
	trace("status", "status", "--json")
	trace("doctor", "doctor")
	trace("upgrade", "upgrade", "--base-url", h.srv.URL(), "--version", relset.New, "--yes")
	// Cache miss: the wrapper hashes the fake, finds it wrong and refuses; it does not run it either.
	h.must(h.sudo("rm", "-rf", cliDir+"/cache"), "emptying the cache")
	r := trace("miss", "version")
	h.expectCode(r, 1, "the wrapper with the fake and no cache")
	// The fake may legitimately run as the service user (a command that drops to it); never as root.
	if h.exists(fakeLog) {
		for _, line := range strings.Fields(h.readRoot(fakeLog)) {
			if line == "0" {
				t.Errorf("the fake program ran as root (a line of its record is 0):\n%s", h.readRoot(fakeLog))
				break
			}
		}
	}

	// Put the real binary back.
	h.must(h.rootSh("cp -p /var/tmp/e2e-real-binary "+dataBin+".new && chown serverdock:serverdock "+dataBin+".new && mv -f "+dataBin+".new "+dataBin), "restoring the binary")
	if h.sha(dataBin) != real {
		t.Error("the real binary was not restored")
	}
	// The service still runs the file that was moved away, and doctor says so: start it from the restored one.
	h.restartAndWait()
	h.expectCode(h.sd("doctor"), 0, "doctor after the restore")
}

// ---- 11a: killed after each step, then re-run ----

// cutAt runs the command with the test build set to SIGKILL its process group right after `step`, and requires the
// command to end that way (exit 137). A run that ended any other way was not cut where the scenario meant to cut it.
func (h *host) cutAt(step string, cmd func() result) result {
	h.t.Helper()
	h.setKillAfter(step)
	defer h.clearKillAfter()
	r := cmd()
	h.logf("cut after step %q: the command ended with exit %d", step, r.Code)
	if r.Code != 137 {
		h.t.Errorf("the run was not killed after %q (exit %d, want 137):\n%s", step, r.Code, tail(r.All(), 2000))
	}
	return r
}

// assertConverged checks everything an install must hold once a cut run has been finished by its re-run command.
// keysBefore and envBefore are the hashes taken before the cut (upgrade points; empty for a fresh install).
// wantRows is the exact number of lifecycle rows with to=NEW: always 1 (see below).
func (h *host) assertConverged(label string, upgrade bool, keysBefore, envBefore string, wantRows int) {
	h.t.Helper()
	t := h.t
	h.waitReady(3 * time.Minute)
	d, _ := h.status()
	if d.Program.Version != relset.New {
		t.Errorf("%s: the version is %q, want %s", label, d.Program.Version, relset.New)
	}
	if got, want := h.sha(dataBin), h.set.ArtifactSHA(relset.New); got != want {
		t.Errorf("%s: DATA/bin/serverdock is %s, want the release's %s", label, got, want)
	}
	// Exactly one manifest pair (the one of the release), and no leftover of an interrupted placement.
	names := strings.Fields(h.run(opts{Silent: true}, "sudo", "-n", "ls", "-A", dataDir+"/bin").Out)
	var manifests []string
	for _, n := range names {
		switch {
		case strings.HasPrefix(n, ".serverdock.new."):
			t.Errorf("%s: a leftover of an interrupted run is in bin/: %s", label, n)
		case strings.HasPrefix(n, "serverdock-release-"):
			manifests = append(manifests, n)
		}
	}
	wantPair := fmt.Sprintf("serverdock-release-%s.txt serverdock-release-%s.txt.sig", relset.New, relset.New)
	if got := strings.Join(sortedStrings(manifests), " "); got != wantPair {
		t.Errorf("%s: the manifest files in bin/ are [%s], want exactly [%s]", label, got, wantPair)
	}
	if r := h.run(opts{Silent: true}, "sudo", "-n", "sh", "-c", "ls -A "+dataDir+" | grep -c '^\\.serverdock\\.new\\.' || true"); strings.TrimSpace(r.Out) != "0" {
		t.Errorf("%s: %s leftovers of an interrupted run are in DATA", label, strings.TrimSpace(r.Out))
	}
	for _, id := range h.testKeyIDs() {
		if !h.exists(etcDir + "/keys/" + id + ".pem") {
			t.Errorf("%s: %s/keys/%s.pem is missing", label, etcDir, id)
		}
	}
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.1.0" {
		t.Errorf("%s: the floor file holds %q, want 0.1.0", label, got)
	}
	h.expectDoctorOK(label, "wrapper", "unit-overrides", "binary-hash", "database", "data-modes")

	if got, want := h.schemaNumber(), h.set.Base+1; got != want {
		t.Errorf("%s: schema %d, want %d", label, got, want)
	}
	if ic := h.dbScalar("PRAGMA integrity_check"); ic != "ok" {
		t.Errorf("%s: integrity_check says %q", label, ic)
	}
	if upgrade {
		if got := h.treeHashExisting("keys", "pki"); got != keysBefore {
			t.Errorf("%s: DATA/keys or DATA/pki changed:\nbefore:\n%s\nafter:\n%s", label, keysBefore, got)
		}
		if got := h.sha(serverEnv); got != envBefore {
			t.Errorf("%s: /etc/serverdock/server.env changed", label)
		}
	}
	// The server records the install in its audit log while it starts: exactly wantRows rows. It is 1 at every cut point, restart-issued included: a re-run waits for a start that an
	// earlier run queued (the unit is "activating") instead of stopping it, so the server records the event once. A second
	// row would mean a duplicate event or a replayed record, which is the bug this count exists to catch.
	if n := h.lifecycleRowsAtLeast(relset.New, "", wantRows); n != wantRows {
		t.Errorf("%s: %d system.lifecycle_recorded rows with to=%s, want exactly %d", label, n, relset.New, wantRows)
	} else {
		h.logf("%s: %d system.lifecycle_recorded rows with to=%s", label, n, relset.New)
	}
	// The re-run command, once more, finds the install complete. (install.sh calls an install complete only when no
	// event is pending, and the server clears it while it starts.)
	time.Sleep(3 * time.Second)
	h.expectText(h.installSh(relset.New, "--version", relset.New, "--yes"), label+": install.sh on the converged install", "is installed and complete")
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// killedCommandLimit caps each install.sh and upgrade run of the two cut scenarios. A normal run takes about two
// minutes; a hang fails its own subtest after this and the loop goes on with the next point.
const killedCommandLimit = 5 * time.Minute

// killedPoints runs fn for each of steps as a subtest of the scenario, with the command cap, the duration of each
// point in the job summary, the staging directories a cut leaves counted, and the transcript written after each.
func (h *host) killedPoints(prefix string, steps []string, fn func(step string)) {
	h.cmdLimit = killedCommandLimit
	defer func() { h.cmdLimit = 0 }()
	for _, step := range steps {
		step := step
		start := time.Now()
		h.sub(prefix+step, func() { fn(step) })
		n, size := h.stageDirs()
		note := ""
		if n > 1 {
			note = " (a cut leaves at most one: more is reported, not failed)"
		}
		h.summary("%s%s: %s; %d staging dir(s) /var/lib/.serverdock-install.*, %s%s", prefix, step, time.Since(start).Round(time.Second), n, size, note)
	}
}

// stageDirs counts the staging directories a cut run leaves in /var/lib (the installer removes its own when it
// ends; a killed one cannot) and their size.
func (h *host) stageDirs() (int, string) {
	out := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "sh", "-c",
		"ls -d /var/lib/.serverdock-install.* 2>/dev/null | wc -l; du -sch /var/lib/.serverdock-install.* 2>/dev/null | tail -n 1").Out)
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, "0"
	}
	n, _ := strconv.Atoi(f[0])
	size := "0"
	if len(f) > 1 {
		size = f[1]
	}
	return n, size
}

// A fresh install cut after each step (the product's own list of steps, internal/installsteps, and the moment the
// restart was issued): the same install.sh command, run again at once, finishes it. The cut after restart-issued
// is re-run too: the start was queued, so the re-run finds the install complete or repairs it, and either way the
// install converges.
func TestE2EKilledAfterEachStepFresh(t *testing.T) {
	h := newHost(t)
	h.killedPoints("fresh-", installsteps.All(), func(step string) {
		h.wipe()
		h.srv.SetLatest(relset.New)
		args := []string{"--version", relset.New, "--yes"}
		h.cutAt(step, func() result { return h.installSh(relset.New, args...) })
		// Where DATA/bin exists, leftovers named .serverdock.new.x are planted in it and in /etc/systemd/system
		// (nothing else is created), and must be gone after the re-run. Not after restart-issued: the service may
		// already run, and install.sh then says the install is complete and sweeps nothing.
		var planted []string
		if h.exists(dataDir+"/bin") && step != installsteps.RestartIssued {
			planted = []string{dataDir + "/bin/.serverdock.new.x", filepath.Dir(unitFile) + "/.serverdock.new.x"}
			for _, p := range planted {
				h.must(h.rootSh("printf stale > "+shq(p)), "planting "+p)
			}
		}
		rr := h.installSh(relset.New, args...)
		h.logf("re-run: install.sh %s: exit %d", strings.Join(args, " "), rr.Code)
		if complete := strings.Contains(rr.All(), "is installed and complete"); step == installsteps.RestartIssued && rr.Code == 1 && complete {
			h.logf("the queued start had already finished the install: install.sh changed nothing")
		} else if rr.Code != 0 {
			h.t.Fatalf("install.sh, run again after a cut at %q, failed: exit %d\n%s", step, rr.Code, tail(rr.All(), 2500))
		}
		h.assertConverged("fresh/"+step, false, "", "", 1)
		for _, p := range planted {
			if h.exists(p) {
				h.t.Errorf("fresh/%s: the planted leftover %s is still there after the re-run", step, p)
			}
		}
	})
}

// halves splits the product's list of steps in two, by length (nothing here names a step).
func halves() (first, second []string) {
	all := installsteps.All()
	mid := (len(all) + 1) / 2
	return all[:mid], all[mid:]
}

// upgradeRefusalAllowed lists the steps at which the wrapper may refuse the re-run with "does not match a signed
// manifest" (it names install.sh --reinstall) without that being a failure. It is empty: the re-run of the same
// command is meant to work at every point, and a refusal is an error everywhere.
var upgradeRefusalAllowed = map[string]bool{}

// An upgrade cut after each step: the same `sudo serverdock upgrade --version NEW --yes`, run again, finishes it.
// Any failure of that command is an error at that point, including the wrapper's refusal ("does not match a signed
// manifest"); install.sh --reinstall is then run only so that the convergence of the host is still reported.
// Leftovers named .serverdock.new.x are planted in DATA/bin and /etc/systemd/system before the re-run, and must be
// gone after it. The steps are split in two scenarios (the first and the second half of installsteps.All()), each
// of which fits the 50 minute test timeout.
func killedAfterEachStepUpgrade(t *testing.T, steps []string) {
	h := newHost(t)
	h.killedPoints("upgrade-", steps, func(step string) {
		h.wipe()
		h.fresh(relset.Old)
		h.srv.SetLatest(relset.New)
		keysBefore := h.treeHashExisting("keys", "pki")
		envBefore := h.sha(serverEnv)
		if h.schemaNumber() != h.set.Base {
			h.t.Fatalf("schema %d before the upgrade, want %d", h.schemaNumber(), h.set.Base)
		}
		h.cutAt(step, func() result { return h.upgrade("--version", relset.New, "--yes") })
		planted := []string{dataBin[:strings.LastIndex(dataBin, "/")] + "/.serverdock.new.x", filepath.Dir(unitFile) + "/.serverdock.new.x"}
		for _, p := range planted {
			h.must(h.rootSh("printf stale > "+shq(p)), "planting "+p)
		}
		rr := h.upgrade("--version", relset.New, "--yes")
		h.logf("re-run: sudo serverdock upgrade --version %s --yes: exit %d", relset.New, rr.Code)
		if rr.Code != 0 {
			if refused := strings.Contains(rr.All(), "does not match a signed manifest"); refused && upgradeRefusalAllowed[step] {
				h.logf("the wrapper refused after a cut at %q, which is allowed at this point", step)
			} else if refused {
				h.t.Errorf("the wrapper refused the re-run of the upgrade after a cut at %q (exit %d): the same command must finish the run\n%s", step, rr.Code, tail(rr.All(), 2500))
			} else {
				h.t.Errorf("sudo serverdock upgrade, run again after a cut at %q, failed: exit %d\n%s", step, rr.Code, tail(rr.All(), 2500))
			}
			// Only so that the convergence of the host is still reported.
			rr = h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
			if rr.Code != 0 {
				h.t.Fatalf("no re-run converged after %q: exit %d\n%s", step, rr.Code, tail(rr.All(), 2500))
			}
		}
		h.assertConverged("upgrade/"+step, true, keysBefore, envBefore, 1)
		for _, p := range planted {
			if h.exists(p) {
				h.t.Errorf("upgrade/%s: the planted leftover %s is still there after the re-run", step, p)
			}
		}
	})
}

// The first half of the points of an upgrade cut after each step (see killedAfterEachStepUpgrade).
func TestE2EKilledAfterEachStepUpgradeFirstHalf(t *testing.T) {
	first, _ := halves()
	killedAfterEachStepUpgrade(t, first)
}

// The second half of the points of an upgrade cut after each step, restart-issued last.
func TestE2EKilledAfterEachStepUpgradeSecondHalf(t *testing.T) {
	_, second := halves()
	killedAfterEachStepUpgrade(t, second)
}

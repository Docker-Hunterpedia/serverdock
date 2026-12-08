package e2e

import (
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// ---- 11a: install ----

// A fresh install reaches READY, prints the first-run steps, holds the panel on :443 and writes the setup token to a
// file that nothing prints.
func TestE2EFreshInstallReady(t *testing.T) {
	h := newHost(t)
	r := h.fresh(relset.New)
	h.expectText(r, "the install printout", "First run", "ssh -L 8443:127.0.0.1:443", "https://localhost:8443/setup",
		"sudo cat "+dataDir+"/setup-token", "is not printed here", "More: docs/install.md")

	// The token file: present, owned by the service user, private; its text is in no output.
	if got := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "stat", "-c", "%a %U", dataDir+"/setup-token").Out); got != "600 serverdock" {
		t.Errorf("setup-token is %q, want \"600 serverdock\"", got)
	}
	h.setupToken() // registers it; finish() looks for it in the transcript and the journal

	// The panel answers on :443 and waits for its first administrator.
	p := newPanel(&account{})
	if req, err := p.setupRequired(); err != nil || !req {
		t.Errorf("the panel on :443 does not ask for setup: %v %v", req, err)
	}
	if got := h.active(); got != "active" {
		t.Errorf("systemctl is-active: %q", got)
	}
	if got := strings.TrimSpace(h.run(opts{Silent: true}, "systemctl", "is-enabled", "serverdock").Out); got != "enabled" {
		t.Errorf("systemctl is-enabled: %q", got)
	}
	d, _ := h.status()
	if d.Program.Version != relset.New || d.Service.State != "running" {
		t.Errorf("status says version %q, service %q", d.Program.Version, d.Service.State)
	}
	if n := h.lifecycleRows(relset.New, ""); n != 1 {
		t.Errorf("%d system.lifecycle_recorded rows for the install of %s, want 1", n, relset.New)
	}

	// Footprint (reported, not a gate): idle RSS after READY, and the wrapper's cache.
	time.Sleep(30 * time.Second)
	d, _ = h.status()
	h.summary("idle RSS of the server 30 s after READY: %d kB (pid %d)", h.processRSSkB(d.Service.MainPID), d.Service.MainPID)
	h.sd("version") // makes sure the cache is filled
	h.summary("wrapper cache %s: %s", cliDir, strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "du", "-sh", cliDir).Out))
}

// analyzeBaseline is compiled in, so the test binary runs anywhere (the job runs it with no checkout).
//
//go:embed testdata/analyze-security-baseline.txt
var analyzeBaseline string

// The install is checked by `doctor`: no problem is reported.
func TestE2EDoctorClean(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	r := h.sd("doctor", "--json")
	var rep struct {
		Exit    int                                         `json:"exit"`
		Results []struct{ ID, State, Title, Detail string } `json:"results"`
	}
	if err := json.Unmarshal([]byte(r.Out), &rep); err != nil {
		t.Fatalf("doctor --json: %v\n%s", err, tail(r.All(), 2000))
	}
	var warns []string
	for _, x := range rep.Results {
		switch x.State {
		case "refuse":
			t.Errorf("doctor: %s is a problem: %s %s", x.ID, x.Title, x.Detail)
		case "warn":
			warns = append(warns, x.ID+": "+x.Detail)
		}
	}
	h.expectCode(r, 0, "doctor")
	if len(warns) > 0 {
		h.summary("doctor warnings on this runner: %s", strings.Join(warns, " | "))
	}
	// The plain text form agrees.
	h.expectCode(h.sd("doctor"), 0, "doctor (text)")
}

// Only :80 and :443 are held by the server (TCP and UDP).
func TestE2EOnlyPorts80And443(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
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
			t.Errorf("serverdock holds %s: %s", local, l)
		}
	}
	if n == 0 {
		t.Errorf("no listener of serverdock was found at all:\n%s", r.Out)
	}
	h.logf("listeners of serverdock: %d, all on :80 or :443", n)
}

// `systemd-analyze security` is not worse than step 1 recorded.
func TestE2EAnalyzeSecurityNotWorse(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	r := h.run(opts{Silent: true, Timeout: 2 * time.Minute}, "systemd-analyze", "security", "serverdock.service", "--no-pager")
	score, ok := parseAnalyzeScore(r.All())
	if !ok {
		t.Fatalf("no overall exposure level in the output of systemd-analyze security:\n%s", tail(r.All(), 2000))
	}
	h.summary("systemd-analyze security serverdock.service: overall exposure %.1f (%s)", score, strings.TrimSpace(h.run(opts{Silent: true}, "systemctl", "--version").Out))
	_ = os.WriteFile(h.logDir+"/"+t.Name()+".analyze.txt", []byte(r.All()), 0o644)
	raw := analyzeBaseline
	runner := os.Getenv("SERVERDOCK_E2E_RUNNER")
	base, known := parseBaseline(raw)[runner]
	if !known {
		t.Logf("no baseline for runner %q: the value %.1f is recorded in the summary; add it to internal/e2e/testdata/analyze-security-baseline.txt", runner, score)
		return
	}
	if score > base+0.05 {
		t.Errorf("the exposure level is %.1f, step 1 recorded %.1f for %s: the unit got less safe", score, base, runner)
	}
}

// The support bundle of a real install holds none of the secrets the install knows (the sentinels).
func TestE2EBundleSentinels(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartAndWait()
	p, acc := h.firstAdmin()
	const appSecret = "E2E-SENTINEL-APP-SECRET-0123456789abcdef"
	h.addSecret("app secret", appSecret)
	if _, err := p.createApp("web", 18080, "/", false); err != nil {
		t.Fatal(err)
	}
	if err := p.action("services.env_set", map[string]any{"service": project + "/web", "base_version": 0,
		"vars": []map[string]any{{"name": "E2E_SECRET", "secret": true, "value": appSecret}}}, nil); err != nil {
		// The action may want a fresh step-up; try again with one.
		if rerr := p.reauth(); rerr != nil {
			t.Fatalf("env_set: %v; step-up: %v", err, rerr)
		}
		if err := p.action("services.env_set", map[string]any{"service": project + "/web", "base_version": 0,
			"vars": []map[string]any{{"name": "E2E_SECRET", "secret": true, "value": appSecret}}}, nil); err != nil {
			t.Fatalf("env_set: %v", err)
		}
	}
	_ = acc
	// The files the install holds: each is a secret that must not be in the bundle, in every form it could be written in.
	if tok := strings.TrimSpace(h.readRoot(dataDir + "/agent.token")); tok != "" {
		h.addSecret("agent token", tok)
	}
	if raw := h.readRoot(dataDir + "/keys/master.key"); raw != "" {
		h.addSecret("master key", raw)
		h.addSecret("master key (hex)", hex.EncodeToString([]byte(raw)))
		h.addSecret("master key (base64)", base64.StdEncoding.EncodeToString([]byte(raw)))
		h.addSecret("master key (base64url)", base64.URLEncoding.EncodeToString([]byte(raw)))
	} else {
		t.Error("keys/master.key is empty or unreadable")
	}
	out := "/var/tmp/e2e-bundle.tar.gz"
	h.sudo("rm", "-f", out)
	r := h.sd("doctor", "--bundle", out)
	if r.Code != 0 && r.Code != 1 { // 1 is a doctor problem; the bundle is still written
		t.Fatalf("doctor --bundle: exit %d\n%s", r.Code, tail(r.All(), 2000))
	}
	h.must(h.sudo("chown", h.user, out), "chown bundle")
	files, err := tarGzContents(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 3 {
		t.Errorf("the bundle holds only %d files: %v", len(files), keys(files))
	}
	h.mu.Lock()
	secrets := map[string]string{}
	for k, v := range h.secrets {
		secrets[k] = v
	}
	h.mu.Unlock()
	if len(secrets) < 4 {
		t.Errorf("only %d sentinels are registered; the check proves little", len(secrets))
	}
	for name, content := range files {
		for sname, v := range secrets {
			if strings.Contains(string(content), v) {
				t.Errorf("the bundle file %s holds the %s", name, sname)
			}
		}
	}
	// The bundle's own printed summary must not hold them either (the transcript check in finish() covers it).
	h.logf("bundle: %d files: %v", len(files), keys(files))
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---- 11a: install.sh and upgrade on an install that already exists ----

// install.sh on a complete install changes nothing and points to `serverdock upgrade`.
func TestE2EInstallShOnCompleteInstallPointsToUpgrade(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	before := h.systemctlShow("InvocationID", "MainPID")
	shaBefore := h.sha(dataBin)
	r := h.installSh(relset.New, "--version", relset.New, "--yes")
	h.expectCode(r, 1, "install.sh on a complete install")
	h.expectText(r, "install.sh", "is installed and complete", "sudo serverdock upgrade", "sudo serverdock upgrade --reinstall", "Nothing was changed")
	// The setup token is still in its file (no one signed in): the refusal says where, and does not print it.
	h.expectText(r, "install.sh", "sudo cat "+dataDir+"/setup-token")
	h.setupToken()
	after := h.systemctlShow("InvocationID", "MainPID")
	if before["InvocationID"] != after["InvocationID"] || before["MainPID"] != after["MainPID"] {
		t.Errorf("the service was restarted: %v -> %v", before, after)
	}
	if h.sha(dataBin) != shaBefore {
		t.Error("the installed binary changed")
	}
	// With --reinstall the script still refuses while the binary passes the wrapper's check.
	r = h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
	h.expectCode(r, 1, "install.sh --reinstall on a working install")
	h.expectText(r, "install.sh --reinstall", "sudo serverdock upgrade --reinstall")
}

// `serverdock upgrade --reinstall` repairs a working install.
func TestE2EUpgradeReinstallRepairs(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	r := h.upgrade("--version", relset.New, "--yes")
	h.expectCode(r, 0, "upgrade on a complete install")
	h.expectText(r, "upgrade", "already installed and complete", "Nothing was changed")

	// Damage what a repair puts back: the floor file and the wrapper.
	h.must(h.sudo("rm", "-f", etcDir+"/floor"), "removing the floor file")
	before := h.systemctlShow("InvocationID")["InvocationID"]
	r = h.upgrade("--version", relset.New, "--yes", "--reinstall")
	h.must(r, "upgrade --reinstall")
	h.expectText(r, "upgrade --reinstall", "is repaired and running")
	h.waitReady(2 * time.Minute)
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.1.0" {
		t.Errorf("the floor file holds %q after the repair, want 0.1.0", got)
	}
	if after := h.systemctlShow("InvocationID")["InvocationID"]; after == before {
		t.Error("the repair did not restart the service")
	}
	if n := h.lifecycleRows(relset.New, relset.New); n != 1 {
		t.Errorf("%d lifecycle rows for the repair (from and to %s), want 1", n, relset.New)
	}
	h.expectCode(h.sd("doctor"), 0, "doctor after the repair")
}

// `install.sh --reinstall` repairs an install whose binary was removed.
func TestE2EInstallShReinstallRepairsRemovedBinary(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.must(h.sudo("rm", "-f", dataBin), "removing the binary")
	h.must(h.sudo("rm", "-rf", cliDir+"/cache"), "emptying the wrapper's cache")
	// The wrapper no longer finds a program to run, so install.sh does not take this for a working install.
	if r := h.sd("version"); r.Code == 0 {
		t.Fatalf("the wrapper still answers without a binary or a cache: %s", r.All())
	}
	r := h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
	h.must(r, "install.sh --reinstall")
	h.expectText(r, "install.sh --reinstall", "No installed binary passes the check", "and running")
	h.waitReady(2 * time.Minute)
	if h.sha(dataBin) == "" {
		t.Error("the binary was not put back")
	}
	h.expectCode(h.sd("doctor"), 0, "doctor after the repair")
	if n := h.lifecycleRows(relset.New, ""); n < 1 {
		t.Errorf("no lifecycle row for the repair")
	}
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
	// A health path that answers 502 until a peer exists: the deploy keeps running.
	ref, err := p.createApp("slow", 18081, "/cgi-bin/peer?name=nobody", true)
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor("a running job", time.Minute, 2*time.Second, func() bool {
		d, _ := h.status()
		return d.Jobs.Known && d.Jobs.Running+d.Jobs.Queued > 0
	})
	_ = ref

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
	if r.Code == 0 {
		t.Fatalf("an upgrade to a release that cannot start ended with exit 0:\n%s", tail(r.All(), 2500))
	}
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
	// A reboot while the unit is failed: the host starts it again at boot. A reboot cannot be done inside a job, so
	// the state a reboot clears is cleared by hand: it must fail once more, the same way, and not loop.
	h.must(h.sudo("systemctl", "stop", "serverdock"), "stop")
	h.sudo("systemctl", "reset-failed", "serverdock")
	h.sudo("systemctl", "start", "--no-block", "serverdock")
	h.waitFor("the second start to be refused", 3*time.Minute, 3*time.Second, func() bool {
		return h.systemctlShow("ActiveState")["ActiveState"] == "failed"
	})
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

// ---- 11a: tampering, memory and the exec rule ----

// A binary changed on disk is refused by the wrapper once its cache is gone, and `doctor` reports it before that.
func TestE2ETamperedBinaryRefusedByWrapperAndDoctor(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.must(h.sd("version"), "filling the cache")
	h.tamperBinary()

	// Cache hit: root runs the verified cached copy, and doctor and status say the installed file is wrong.
	r := h.sd("doctor", "--json")
	h.expectCode(r, 1, "doctor with a tampered binary")
	var rep struct {
		Results []struct{ ID, State, Detail string }
	}
	_ = json.Unmarshal([]byte(r.Out), &rep)
	found := false
	for _, x := range rep.Results {
		if x.ID == "binary-hash" {
			found = true
			if x.State != "refuse" {
				t.Errorf("doctor's binary-hash check is %q, want refuse: %s", x.State, x.Detail)
			}
		}
	}
	if !found {
		t.Errorf("doctor has no binary-hash result:\n%s", tail(r.Out, 2000))
	}
	d, _ := h.status()
	if d.Program.Binary != "refuse" {
		t.Errorf("status says the binary check is %q, want refuse", d.Program.Binary)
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
}

// Three root commands at once on an empty cache leave Shmem (tmpfs) unchanged: the wrapper's copy lives on disk.
func TestE2EParallelRootCommandsLeaveShmemUnchanged(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.must(h.sudo("rm", "-rf", cliDir+"/cache"), "emptying the cache")
	before := h.shmemKB()
	peak := before
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				if v := h.shmemKB(); v > peak {
					peak = v
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}()
	res := make(chan result, 3)
	for i := 0; i < 3; i++ {
		go func() { res <- h.sd("status", "--json") }()
	}
	for i := 0; i < 3; i++ {
		if r := <-res; r.Code != 0 {
			t.Errorf("a parallel root command failed: exit %d\n%s", r.Code, tail(r.All(), 1500))
		}
	}
	close(done)
	after := h.shmemKB()
	// The binary is about 55 MB: a copy in tmpfs would show as thousands of kB. A little noise is allowed.
	const slackKB = 8 * 1024
	if peak-before > slackKB || after-before > slackKB {
		t.Errorf("Shmem went from %d kB to %d kB (peak %d kB)", before, after, peak)
	}
	h.summary("Shmem before %d kB, peak %d kB, after %d kB; wrapper cache %s", before, peak, after,
		strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "du", "-sh", cliDir+"/cache").Out))
}

// Root never executes DATA/bin/serverdock: with a fake program in its place that records the user id it runs as,
// root's commands (the wrapper, doctor, status, upgrade) leave the record empty and `execve` never names the file.
func TestE2ERootNeverExecsDataBinary(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	if h.run(opts{Silent: true}, "sh", "-c", "command -v strace").Code != 0 {
		t.Fatal("strace is needed for this scenario (apt-get install strace)")
	}
	h.must(h.sd("version"), "filling the cache")
	real := h.sha(dataBin)
	h.must(h.rootSh("cp -p "+dataBin+" /var/tmp/e2e-real-binary"), "keeping the real binary")
	fake := "#!/bin/sh\nid -u >> /var/tmp/e2e-fake-euid.log\nexit 0\n"
	h.must(h.run(opts{Stdin: fake}, "sudo", "-n", "sh", "-c",
		"cat > "+dataBin+".new && chmod 0755 "+dataBin+".new && chown serverdock:serverdock "+dataBin+".new && mv "+dataBin+".new "+dataBin), "putting the fake in place")
	h.sudo("rm", "-f", "/var/tmp/e2e-fake-euid.log")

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
	if h.exists("/var/tmp/e2e-fake-euid.log") {
		t.Errorf("the fake program ran: it recorded %q", strings.TrimSpace(h.readRoot("/var/tmp/e2e-fake-euid.log")))
	}

	// Put the real binary back.
	h.must(h.rootSh("cp -p /var/tmp/e2e-real-binary "+dataBin+".new && chown serverdock:serverdock "+dataBin+".new && mv -f "+dataBin+".new "+dataBin), "restoring the binary")
	if h.sha(dataBin) != real {
		t.Error("the real binary was not restored")
	}
	h.expectCode(h.sd("doctor"), 0, "doctor after the restore")
}

// ---- 11a: killed after each step, then re-run ----

type killPoint struct {
	name string
	cond string // a shell test, run as root every few milliseconds
}

var freshKillPoints = []killPoint{
	{"user", `id -u serverdock >/dev/null 2>&1`},
	{"data-dirs", `test -d ` + dataDir + `/bin`},
	{"keys", `ls ` + etcDir + `/keys/*.pem >/dev/null 2>&1`},
	{"server-env", `test -f ` + serverEnv},
	{"manifest-pair", `ls ` + dataDir + `/bin/serverdock-release-*.txt.sig >/dev/null 2>&1`},
	{"binary", `test -s ` + dataBin},
	{"unit", `test -f ` + unitFile},
	{"wrapper", `test -f ` + wrapper},
	{"floor", `test -f ` + etcDir + `/floor`},
	{"setup-token-written", `test -f ` + dataDir + `/setup-token`},
}

var upgradeKillPoints = []killPoint{
	{"stopped", `! systemctl is-active --quiet serverdock`},
	{"new-manifest", `test -f ` + dataDir + `/bin/serverdock-release-` + relset.New + `.txt.sig`},
	{"new-binary", `[ "$(sha256sum ` + dataBin + ` | cut -d' ' -f1)" = "@NEWSHA@" ]`},
	{"old-pair-removed", `test -f ` + dataDir + `/bin/serverdock-release-` + relset.New + `.txt.sig && ! test -e ` + dataDir + `/bin/serverdock-release-` + relset.Old + `.txt`},
}

// killWhen runs the command and, from a root shell, SIGKILLs every installer process the moment cond holds. The kill
// lands at or a few milliseconds after the named step: what is left on the host is an interrupted install, whichever
// step it was cut in. The returned string says whether the condition was seen.
func (h *host) killWhen(cond string, cmd func() result) (result, bool) {
	fired := make(chan bool, 1)
	script := `end=$(( $(date +%s) + 600 ))
until ` + cond + `; do [ "$(date +%s)" -lt "$end" ] || exit 3; sleep 0.003; done
pkill -KILL -f '[i]nstall --stage'; pkill -KILL -f '[u]pgrade --base-url'; pkill -KILL -f '[i]nstall.sh --base-url'; exit 0`
	go func() {
		r := h.run(opts{Silent: true, Timeout: 11 * time.Minute}, "sudo", "-n", "sh", "-c", script)
		fired <- r.Code == 0
	}()
	r := cmd()
	// The command ended: stop a watcher that is still waiting.
	h.run(opts{Silent: true}, "sudo", "-n", "pkill", "-f", "[u]ntil .*sleep 0.003")
	return r, <-fired
}

// After a kill at each step, the real re-run commands converge to a complete, running install.
func TestE2EKilledAfterEachStepThenRerunConverges(t *testing.T) {
	h := newHost(t)
	parent := t
	defer func() { h.t = parent }()
	converged := func(label, version string) {
		h.t.Helper()
		t := h.t
		h.waitReady(3 * time.Minute)
		d, _ := h.status()
		if d.Program.Version != version {
			t.Errorf("%s: the version is %q, want %s", label, d.Program.Version, version)
		}
		if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got == "" {
			t.Errorf("%s: no floor file", label)
		}
		h.expectCode(h.sd("doctor"), 0, label+": doctor")
		// The server records the install in its audit log while it starts, and then clears the event from lifecycle.json;
		// install.sh calls an install complete only when no event is pending.
		h.lifecycleRows(version, "")
		time.Sleep(3 * time.Second)
		h.expectText(h.installSh(version, "--version", version, "--yes"), label+": install.sh on the converged install", "is installed and complete")
	}
	for _, kp := range freshKillPoints {
		kp := kp
		t.Run("fresh-"+kp.name, func(t *testing.T) {
			h.wipe()
			h.t = t
			h.srv.SetLatest(relset.New)
			args := append([]string{"--version", relset.New, "--yes"}, h.skipFlags()...)
			r, fired := h.killWhen(kp.cond, func() result { return h.installSh(relset.New, args...) })
			h.logf("killed at %q: the condition was seen: %v; the cut-off run ended with exit %d", kp.name, fired, r.Code)
			if !fired && r.Code == 0 {
				// The run was too quick for the watcher; it ended as a complete install. The next points still cut it.
				t.Logf("the install finished before the watcher saw %q", kp.name)
			}
			// The re-run: through the wrapper when there is a usable one, install.sh otherwise (the two commands the
			// installer's own messages name).
			var rr result
			if h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", wrapper, "version").Code == 0 && h.exists(unitFile) {
				rr = h.upgrade("--version", relset.New, "--yes", "--reinstall")
				h.logf("re-run: sudo serverdock upgrade --reinstall")
			} else {
				rr = h.installSh(relset.New, args...)
				h.logf("re-run: install.sh")
			}
			if rr.Code != 0 {
				t.Fatalf("the re-run after %q failed: exit %d\n%s", kp.name, rr.Code, tail(rr.All(), 2500))
			}
			converged("fresh/"+kp.name, relset.New)
		})
	}
	newSHA := h.set.ArtifactSHA(relset.New)
	for _, kp := range upgradeKillPoints {
		kp := kp
		t.Run("upgrade-"+kp.name, func(t *testing.T) {
			h.wipe()
			h.t = t
			h.fresh(relset.Old)
			cond := strings.ReplaceAll(kp.cond, "@NEWSHA@", newSHA)
			r, fired := h.killWhen(cond, func() result { return h.upgrade("--version", relset.New, "--yes") })
			h.logf("killed at %q: seen %v; the cut-off upgrade ended with exit %d", kp.name, fired, r.Code)
			rr := h.upgrade("--version", relset.New, "--yes")
			if rr.Code != 0 {
				// The wrapper may refuse a half-placed install; the other real command is install.sh.
				h.logf("sudo serverdock upgrade after %q: exit %d; trying install.sh --reinstall", kp.name, rr.Code)
				rr = h.installSh(relset.New, "--version", relset.New, "--yes", "--reinstall")
			}
			if rr.Code != 0 {
				t.Fatalf("no re-run converged after %q: exit %d\n%s", kp.name, rr.Code, tail(rr.All(), 2500))
			}
			converged("upgrade/"+kp.name, relset.New)
		})
	}
}

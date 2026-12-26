package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// ---- 11b: the documented copy, and the two restore forms ----

const (
	portOld = 18080 // the app that exists in the copy
	portNew = 18081 // the app deployed after the copy: a restore must remove its container
)

// restoreRun is the state both restore forms start from: OLD installed, one app (and an admin) in it, the documented
// copy command run on the printout of an update, then NEW installed, a second app deployed, the service stopped.
type restoreRun struct {
	dir     string // the client's directory: the encrypted copy and the decrypted tar
	tar     string
	newSHA  string
	oldSHA  string
	printed string
	acc     *account // the administrator in the copy
	// newAppID is the container of the app deployed after the copy: a restore must remove it.
	newAppID string
}

func (h *host) need(tool string) {
	h.t.Helper()
	if h.run(opts{Silent: true}, "sh", "-c", "command -v "+tool).Code != 0 {
		h.t.Fatalf("%s is needed for this scenario; the workflow installs it (apt-get install %s)", tool, tool)
	}
}

// prepareRestore does everything up to the point where an operator would restore.
func (h *host) prepareRestore() *restoreRun {
	h.t.Helper()
	h.need("age")
	h.need("ssh")
	h.prepareApp()
	if r := h.run(opts{Silent: true, Timeout: 30 * time.Second}, "ssh", "-o", "BatchMode=yes", "root@localhost", "true"); r.Code != 0 {
		h.t.Fatalf("ssh root@localhost does not work, and the documented copy command needs it (the workflow sets up sshd, a key and root login for it):\n%s", r.All())
	}
	run := &restoreRun{oldSHA: h.set.ArtifactSHA(relset.Old), newSHA: h.set.ArtifactSHA(relset.New)}
	home, _ := os.UserHomeDir()
	run.dir = filepath.Join(home, "e2e-client")
	h.must(h.sh("rm -rf "+shq(run.dir)+" && mkdir -m 700 "+shq(run.dir)), "making the client directory")

	h.fresh(relset.Old)
	h.setServerEnv(appFlags)
	h.restartAndWait()
	p, _ := h.firstAdmin()
	run.acc = p.acc
	h.appWithDomain(p, "oldapp", portOld, "old.example.com")
	h.waitServing("the old app", time.Minute, publicPortGet(portOld))
	inCopy := map[string]bool{} // the containers that exist when the copy is made
	for _, c := range h.managedContainers() {
		inCopy[c.ID] = true
	}

	// The printout of an update holds the copy command. No terminal, so nothing is changed.
	r := h.upgrade("--version", relset.New)
	h.expectCode(r, 1, "upgrade printout without a terminal")
	h.expectText(r, "the update printout", "Copy DATA off this server first", "This command stops the service", "ssh root@SERVER systemctl start serverdock", "--exclude=./bin")
	run.printed = r.All()
	cmd, err := extractCopyCommand(run.printed)
	if err != nil {
		h.t.Fatal(err)
	}

	// The documented command, run on the client: only SERVER and the age key are filled in.
	kg := h.run(opts{Dir: run.dir}, "age-keygen", "-o", filepath.Join(run.dir, "key.txt"))
	m := regexp.MustCompile(`age1[0-9a-z]+`).FindString(kg.All())
	if m == "" {
		h.t.Fatalf("age-keygen printed no public key: %s", kg.All())
	}
	cmd = strings.ReplaceAll(strings.ReplaceAll(cmd, "SERVER", "localhost"), "AGE_PUBLIC_KEY", m)
	before := h.dataNames()
	cp := h.run(opts{Dir: run.dir, Timeout: 10 * time.Minute}, "sh", "-c", cmd)
	h.must(cp, "the documented copy command")
	if got := h.active(); got == "active" {
		h.t.Error("the copy command left the service running; its printout says it stops it")
	}
	files, _ := filepath.Glob(filepath.Join(run.dir, "serverdock-data-*.tar.age"))
	if len(files) != 1 {
		h.t.Fatalf("the copy command wrote %d files in the client directory, want 1: %v", len(files), files)
	}
	if st, err := os.Stat(files[0]); err != nil || st.Size() < 1000 {
		h.t.Fatalf("the copy is too small: %v %v", st, err)
	}
	// It leaves no file on the server: nothing named like the copy anywhere outside the client directory, and DATA holds
	// the same names as before (the stop closes the database, which removes its -wal and -shm).
	if r := h.run(opts{Silent: true, Timeout: 2 * time.Minute}, "sudo", "-n", "find", "/root", "/tmp", "/var/tmp", "/var/lib", "/etc", "-name", "serverdock-data-*", "-not", "-path", run.dir+"/*"); strings.TrimSpace(r.Out) != "" {
		h.t.Errorf("the copy command left files on the server:\n%s", r.Out)
	}
	after := h.dataNames()
	for n := range after {
		if !before[n] && !strings.HasPrefix(n, "serverdock.db") {
			h.t.Errorf("a new entry in DATA after the copy: %s", n)
		}
	}
	run.tar = filepath.Join(run.dir, "copy.tar")
	h.must(h.run(opts{Dir: run.dir}, "sh", "-c", "age -d -i key.txt "+shq(files[0])+" > copy.tar"), "decrypting the copy")
	if r := h.sh("tar -tf " + shq(run.tar) + " | grep -c '^\\./bin' || true"); strings.TrimSpace(r.Out) != "0" {
		h.t.Errorf("the copy holds bin/ (%s entries): an old program could come back with a restore", strings.TrimSpace(r.Out))
	}
	if h.sh("tar -tf "+shq(run.tar)+" | grep -q 'serverdock.db'").Code != 0 {
		h.t.Error("the copy holds no database")
	}

	// Start again, as the printout says for an operator who stops here, then update for real and deploy a second app.
	h.must(h.sudo("systemctl", "start", "serverdock"), "starting again after the copy")
	h.waitReady(3 * time.Minute)
	h.srv.SetLatest(relset.New)
	h.must(h.upgrade("--version", relset.New, "--yes"), "upgrade to "+relset.New)
	h.waitReady(3 * time.Minute)
	p2 := newPanel(p.acc)
	if err := p2.login(); err != nil {
		h.t.Fatalf("sign-in after the update: %v", err)
	}
	ref, err := p2.createApp("newapp", portNew, "/", true)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := p2.waitDeploy(ref, 5*time.Minute); err != nil {
		h.t.Fatal(err)
	}
	h.waitServing("the new app", time.Minute, publicPortGet(portNew))
	for _, c := range h.managedContainers() {
		if !inCopy[c.ID] {
			if run.newAppID != "" {
				h.t.Fatalf("two containers appeared after the copy: %s and %s", run.newAppID, c.ID)
			}
			run.newAppID = c.ID
		}
	}
	if run.newAppID == "" {
		h.t.Fatal("the app deployed after the copy has no container")
	}
	return run
}

// dataNames is the set of top-level names in DATA.
func (h *host) dataNames() map[string]bool {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "ls", "-A", dataDir)
	out := map[string]bool{}
	for _, n := range strings.Fields(r.Out) {
		out[n] = true
	}
	return out
}

// leaveAStrayWAL makes sure a -wal is on disk when the restore starts, whatever the server does on a clean stop. A
// sign-in writes to the database; the live write-ahead log is copied while the server runs (it must not be empty),
// the server is stopped (which removes its -wal and -shm), and the copy is put back: a stray -wal, as a crash leaves.
func (h *host) leaveAStrayWAL(acc *account) {
	h.t.Helper()
	if err := newPanel(acc).login(); err != nil {
		h.t.Fatalf("a sign-in, to write to the database: %v", err)
	}
	const keep = "/var/tmp/e2e-live-wal"
	h.must(h.rootSh("cp -p "+dataDir+"/serverdock.db-wal "+keep), "copying the live write-ahead log")
	size := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "stat", "-c", "%s", keep).Out)
	if size == "" || size == "0" {
		h.t.Fatalf("the live serverdock.db-wal is empty (%q bytes): the case would not show a stray log", size)
	}
	h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping before the restore")
	h.must(h.rootSh("cp -p "+keep+" "+dataDir+"/serverdock.db-wal && rm -f "+keep), "putting the log back")
	if back := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "stat", "-c", "%s", dataDir+"/serverdock.db-wal").Out); back != size {
		h.t.Fatalf("the stray serverdock.db-wal is %q bytes, want %s", back, size)
	}
	h.logf("a stray serverdock.db-wal of %s bytes is on disk before the restore", size)
}

// afterRestore checks what both forms must leave: the old release running on the old data, the newer app's container
// removed, the floor from NEW not in the way, root commands working.
func (h *host) afterRestore(run *restoreRun, from string) {
	h.t.Helper()
	h.waitReady(3 * time.Minute)
	d, _ := h.status()
	if d.Program.Version != relset.Old {
		h.t.Errorf("the installed version is %q, want %s", d.Program.Version, relset.Old)
	}
	if h.sha(dataBin) != run.oldSHA {
		h.t.Error("the installed binary is not the old release's")
	}
	if got, want := h.schemaNumber(), h.set.Base; got != want {
		h.t.Errorf("schema %d after the restore, want %d", got, want)
	}
	// The copy brings back the first install's own row, which is also "to OLD from unknown".
	rows := 1
	if from == "unknown" {
		rows = 2
	}
	if n := h.lifecycleRowsAtLeast(relset.Old, from, rows); n != rows {
		h.t.Errorf("%d lifecycle rows to %s from %q, want %d", n, relset.Old, from, rows)
	}
	// The container of the app deployed after the copy is removed by the first start; the old app is back.
	h.waitFor("the newer app's container to be removed", 3*time.Minute, 3*time.Second, func() bool {
		return !strings.Contains(h.run(opts{Silent: true}, "sudo", "-n", "docker", "ps", "-a", "-q", "--no-trunc").Out, run.newAppID)
	})
	h.waitServing("the old app after the restore", 3*time.Minute, publicPortGet(portOld))
	// NEW left /etc/serverdock/floor: OLD is at or above it, so it did not block.
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.1.0" {
		h.t.Errorf("floor file %q, want 0.1.0", got)
	}
	// Root commands work afterwards, through the wrapper and its cache.
	h.expectCode(h.sd("status"), 0, "status after the restore")
	h.expectCode(h.sd("doctor"), 0, "doctor after the restore")
	r := h.sd("version", "--json")
	h.expectText(r, "version", `"version": "`+relset.Old+`"`)
	h.expectCode(h.run(opts{}, "sudo", "-n", "-u", "serverdock", dataBin, "audit", "verify", "--data", dataDir), 0, "audit verify")
	// The old admin still signs in with the same TOTP seed: the account came back with the database.
	p := newPanel(run.acc)
	if err := p.login(); err != nil {
		h.t.Errorf("sign-in after the restore: %v", err)
	}
}

// Restore form 1: remove the database files, extract the copy over DATA, then upgrade --downgrade-to. A stray -wal is
// removed by the documented steps; a tampered release is refused first.
func TestE2ERestoreForm1ThenDowngrade(t *testing.T) {
	h := newHost(t)
	run := h.prepareRestore()
	h.leaveAStrayWAL(run.acc) // and stops the service

	// The documented steps.
	h.must(h.rootSh("cd "+dataDir+" && rm -f serverdock.db serverdock.db-wal serverdock.db-shm"), "removing the database files")
	for _, n := range []string{"serverdock.db", "serverdock.db-wal", "serverdock.db-shm"} {
		if h.exists(dataDir + "/" + n) {
			t.Errorf("%s is still there after the removal", n)
		}
	}
	h.must(h.sudo("tar", "-C", dataDir, "-xf", run.tar), "extracting the copy over DATA")
	if h.exists(dataDir + "/serverdock.db-wal") {
		t.Error("a -wal came back with the extract")
	}
	binary := "serverdock-linux-" + h.set.Arch

	// A tampered artifact is refused first, and nothing changes: the service stays stopped, NEW stays installed.
	for _, name := range []string{binary, "serverdock-release.txt.sig", "serverdock-release.txt"} {
		h.srv.Tamper(relset.Old, name, true)
		r := h.upgrade("--downgrade-to", relset.Old, "--yes")
		h.srv.Tamper(relset.Old, name, false)
		if r.Code == 0 {
			t.Fatalf("a tampered %s was accepted:\n%s", name, tail(r.All(), 2000))
		}
		h.expectText(r, "tampered "+name, "Nothing was changed")
		if h.sha(dataBin) != run.newSHA {
			t.Errorf("after the refused %s the installed binary changed", name)
		}
		if h.active() == "active" {
			t.Errorf("after the refused %s the service was started", name)
		}
	}

	// Then the real one.
	r := h.upgrade("--downgrade-to", relset.Old, "--yes")
	h.must(r, "upgrade --downgrade-to "+relset.Old)
	h.expectText(r, "the downgrade", "downgraded from "+relset.New+" to "+relset.Old+" and running")
	h.afterRestore(run, relset.New)
}

// Restore form 2: empty DATA, extract the copy, then install.sh --reinstall --version OLD (there is no program left to run).
func TestE2ERestoreForm2ThenInstallShReinstall(t *testing.T) {
	h := newHost(t)
	run := h.prepareRestore()
	h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping before the restore")
	h.must(h.rootSh("find "+dataDir+" -mindepth 1 -maxdepth 1 -exec rm -rf {} +"), "emptying DATA")
	h.must(h.sudo("tar", "-C", dataDir, "-xf", run.tar), "extracting the copy into the empty DATA")
	if h.exists(dataBin) {
		t.Fatal("the copy brought a program back")
	}
	h.srv.SetLatest(relset.Old)
	binary := "serverdock-linux-" + h.set.Arch

	for _, name := range []string{binary, "serverdock-release.txt.sig", "serverdock-release.txt"} {
		h.srv.Tamper(relset.Old, name, true)
		r := h.installSh(relset.Old, "--version", relset.Old, "--yes", "--reinstall")
		h.srv.Tamper(relset.Old, name, false)
		if r.Code == 0 {
			t.Fatalf("a tampered %s was accepted by install.sh:\n%s", name, tail(r.All(), 2000))
		}
		h.expectText(r, "tampered "+name, "install.sh")
		if h.exists(dataBin) {
			t.Errorf("after the refused %s a program was placed", name)
		}
		if h.active() == "active" {
			t.Errorf("after the refused %s the service was started", name)
		}
	}
	r := h.installSh(relset.Old, "--version", relset.Old, "--yes", "--reinstall")
	h.must(r, "install.sh --reinstall --version "+relset.Old)
	h.expectText(r, "install.sh --reinstall", "No installed binary passes the check", "installed over the existing data and running")
	h.afterRestore(run, "unknown")
}

// ---- 11b: the floor ----

// The floor file is lowered only by --allow-below-floor, and the override is recorded.
func TestE2EFloorLoweredOnlyByAllowBelowFloor(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.HighFloor)
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.2.5" {
		t.Fatalf("the floor file is %q after installing %s, want 0.2.5", got, relset.HighFloor)
	}
	r := h.upgrade("--downgrade-to", relset.New, "--yes")
	h.expectCode(r, 1, "downgrade below the floor")
	h.expectText(r, "below the floor", "below the security floor 0.2.5", "--allow-below-floor", "Nothing was changed")
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.2.5" {
		t.Errorf("the refused downgrade changed the floor file to %q", got)
	}
	d, _ := h.status()
	if d.Program.Version != relset.HighFloor {
		t.Errorf("the version is %q after the refusal", d.Program.Version)
	}

	r = h.upgrade("--downgrade-to", relset.New, "--allow-below-floor", "--yes")
	h.must(r, "downgrade with --allow-below-floor")
	h.waitReady(3 * time.Minute)
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.1.0" {
		t.Errorf("the floor file is %q after the override, want 0.1.0 (the floor of %s)", got, relset.New)
	}
	var found bool
	for _, row := range h.dbQuery(`SELECT args_json FROM audit_log WHERE action='system.lifecycle_recorded' AND phase='outcome' AND result='ok'`) {
		var a struct {
			To              string `json:"to"`
			AllowBelowFloor bool   `json:"allow_below_floor"`
		}
		if json.Unmarshal([]byte(row[0]), &a) == nil && a.To == relset.New && a.AllowBelowFloor {
			found = true
		}
	}
	if !found {
		t.Error("the audit log does not record that the floor was overridden")
	}
	// Going up again raises the floor to the release's own.
	h.srv.SetLatest(relset.HighFloor)
	h.must(h.upgrade("--version", relset.HighFloor, "--yes"), "upgrade to "+relset.HighFloor)
	h.waitReady(3 * time.Minute)
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != "0.2.5" {
		t.Errorf("the floor file is %q after going up, want 0.2.5", got)
	}
}

// ---- 11b: the migration cap ----

// A migration that never ends is cut at the cap: exit 78, no restart, and `status` says so. It takes a little over 10 minutes.
func TestE2EMigrationCapReachedExit78(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	start := time.Now()
	r := h.upgrade("--version", relset.Cap, "--yes")
	took := time.Since(start)
	h.expectCode(r, 1, "an upgrade whose migration never ends")
	h.expectNoText(r, "the capped upgrade", "is upgraded from", "and running")
	h.expectText(r, "the capped upgrade", "refused to start")
	if took < 9*time.Minute || took > 14*time.Minute {
		t.Errorf("the upgrade ended after %s; the cap is 10 minutes", took.Round(time.Second))
	}
	d, sr := h.status()
	if sr.Code != 3 || d.Service.State != "failed" || d.Service.ExecMainStatus != 78 {
		t.Errorf("status: exit %d, state %q, exit status %d (want 3, failed, 78)", sr.Code, d.Service.State, d.Service.ExecMainStatus)
	}
	h.expectText(h.sd("status"), "status", "refused to start (exit status 78)")
	// No restart: systemd leaves a refusal alone (RestartPreventExitStatus=78).
	time.Sleep(20 * time.Second)
	if m := h.systemctlShow("NRestarts", "ActiveState"); m["NRestarts"] != "0" || m["ActiveState"] != "failed" {
		t.Errorf("after the refusal: %v", m)
	}
	jr := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "journalctl", "-u", "serverdock", "--no-pager", "-n", "200")
	if !strings.Contains(jr.Out, "did not finish within") {
		t.Errorf("the journal has no cap message:\n%s", tail(jr.Out, 1500))
	}
	if got, want := h.schemaNumber(), h.set.Base+1; got != want {
		t.Errorf("schema %d after the cap, want %d (the cut migration is rolled back)", got, want)
	}
	h.summary("the cap: the upgrade command ended %s after it started", took.Round(time.Second))
	// The way out: the release that fits the database.
	h.srv.SetLatest(relset.New)
	h.must(h.upgrade("--downgrade-to", relset.New, "--yes"), "going back after the cap")
	h.waitReady(3 * time.Minute)
}

// ---- 11b: lost TOTP ----

// Lost TOTP: stop, `sudo -u serverdock serverdock admin reset --data /var/lib/serverdock`, start, a new setup token, sign in.
func TestE2ELostTOTPAdminResetNewSetupToken(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	first := h.setupToken()
	p, acc := h.firstAdmin()
	if err := newPanel(acc).login(); err != nil {
		t.Fatalf("sign-in before the reset: %v", err)
	}
	// The TOTP device is lost. The reset works on a stopped server.
	r := h.run(opts{Silent: true}, "sudo", "-n", "-u", "serverdock", wrapper, "admin", "reset", "--data", dataDir, "--yes")
	if r.Code == 0 {
		t.Fatal("admin reset worked on a running server")
	}
	h.expectText(r, "admin reset on a running server", "stop it first")
	h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping before the reset")
	// The documented form, with a terminal: it asks to type "reset".
	r = h.runWithPTY("sudo -n -u serverdock serverdock admin reset --data "+dataDir, "reset", 3*time.Second)
	h.must(r, "admin reset")
	h.expectText(r, "admin reset", "setup-token")
	h.must(h.sudo("systemctl", "start", "serverdock"), "start")
	h.waitReady(3 * time.Minute)
	tok := h.setupToken()
	h.expectNoText(r, "admin reset", tok)
	if tok == first {
		t.Error("the setup token did not change after the reset")
	}
	// The old session and the old TOTP are no good.
	if err := p.action("system.info", nil, nil); err == nil {
		t.Error("the old session still works after the reset")
	}
	if err := newPanel(acc).login(); err == nil {
		t.Error("the old password and TOTP still sign in after the reset")
	}
	// A new administrator, with the new token, signs in.
	acc2 := &account{}
	p2 := newPanel(acc2)
	if req, err := p2.setupRequired(); err != nil || !req {
		t.Fatalf("the panel does not ask for setup after the reset: %v %v", req, err)
	}
	if err := p2.setup(tok); err != nil {
		t.Fatalf("setup with the new token: %v", err)
	}
	h.registerSecrets(p2, acc2)
	if err := newPanel(acc2).login(); err != nil {
		t.Fatalf("sign-in with the new TOTP: %v", err)
	}
	h.expectCode(h.sd("doctor"), 0, "doctor after the reset")
}

// ---- 11b: uninstall ----

func TestE2EUninstall(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartAndWait()
	p, _ := h.firstAdmin()
	ref, err := p.createApp("keep", portOld, "/", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.waitDeploy(ref, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	h.waitServing("the app", time.Minute, publicPortGet(portOld))
	app := h.onlyManagedContainer()
	appIP := h.containerIP(app.ID)
	h.waitServing("the container itself", time.Minute, containerGet(appIP))
	h.must(h.rootSh("printf '0123456789abcdef\\n' > "+etcDir+"/keys/retired"), "writing a retired-keys list")
	floor := strings.TrimSpace(h.readRoot(etcDir + "/floor"))

	// A dry run changes nothing.
	r := h.sd("uninstall", "--dry-run")
	h.must(r, "uninstall --dry-run")
	h.expectText(r, "dry run", "This will remove:", "This will keep:", "Dry run: nothing was changed", "checked on the real run")
	if h.active() != "active" || !h.exists(unitFile) || !h.exists(wrapper) || !h.exists(dataBin) {
		t.Error("the dry run changed the host")
	}
	if got := h.run(opts{Silent: true}, "docker", "ps", "-q", "--filter", "label=serverdock.managed=1").Out; strings.TrimSpace(got) == "" {
		t.Error("no app container before the real run")
	}

	// The default removes the program, the service and the wrapper, and keeps DATA, server.env, the user, the floor and the retired list.
	r = h.sd("uninstall", "--yes")
	h.must(r, "uninstall --yes")
	h.expectText(r, "uninstall", "ServerDock is uninstalled", "are kept", "docker ps -a --filter")
	for _, gone := range []string{unitFile, wrapper, dataBin, cliDir + "/cache"} {
		if h.exists(gone) {
			t.Errorf("%s is still there after the uninstall", gone)
		}
	}
	if st := h.run(opts{Silent: true}, "systemctl", "is-active", "serverdock"); strings.TrimSpace(st.Out) == "active" {
		t.Error("the service is still active")
	}
	for _, kept := range []string{dataDir + "/serverdock.db", dataDir + "/keys/master.key", serverEnv, etcDir + "/floor", etcDir + "/keys/retired"} {
		if !h.exists(kept) {
			t.Errorf("%s was removed by a plain uninstall", kept)
		}
	}
	if got := strings.TrimSpace(h.readRoot(etcDir + "/keys/retired")); got != "0123456789abcdef" {
		t.Errorf("keys/retired holds %q", got)
	}
	if got := strings.TrimSpace(h.readRoot(etcDir + "/floor")); got != floor {
		t.Errorf("the floor file is %q, was %q", got, floor)
	}
	if h.run(opts{Silent: true}, "id", "-u", "serverdock").Code != 0 {
		t.Error("the user was removed by a plain uninstall")
	}
	if r := h.rootSh("ls " + etcDir + "/keys/*.pem"); r.Code == 0 {
		t.Errorf("release key files remain: %s", r.Out)
	}
	// The apps keep running but nothing manages them. The public port is served by ServerDock, so it is gone with it;
	// the container itself is what is checked.
	if got := h.inspect(app.ID, "{{.State.Running}}"); got != "true" {
		t.Errorf("the app's container is not running after the uninstall (State.Running = %s)", got)
	}
	if err := containerGet(appIP)(); err != nil {
		t.Errorf("the app's container stopped answering with the uninstall: %v", err)
	}

	// A re-run finds nothing to do. The wrapper is gone, so the verified program from the release directory runs it.
	bin := filepath.Join(h.set.ArtifactDir(relset.New), "serverdock-linux-"+h.set.Arch)
	r = h.sudo(bin, "uninstall", "--yes")
	h.expectCode(r, 0, "a re-run of uninstall")
	h.expectText(r, "the re-run", "not installed here", "Nothing to do")

	// DATA was kept: install.sh puts a program over it, and the old admin is still there.
	h.srv.SetLatest(relset.New)
	r = h.installSh(relset.New, "--version", relset.New, "--yes")
	h.must(r, "install.sh over the kept data")
	h.expectText(r, "install.sh over kept data", "and running")
	h.waitReady(3 * time.Minute)
	if d, _ := h.status(); !d.DB.AdminSetUp {
		t.Error("the administrator is gone after reinstalling over the kept data")
	}

	// --purge: it asks for the host name on the terminal.
	host, _ := os.Hostname()
	r = h.runWithPTY("sudo -n "+wrapper+" uninstall --purge --yes", "not-the-host-name", 3*time.Second)
	h.expectText(r, "purge with a wrong name", "not this server's host name")
	if !h.exists(dataDir + "/serverdock.db") {
		t.Fatal("a purge with the wrong host name removed DATA")
	}
	r = h.runWithPTY("sudo -n "+wrapper+" uninstall --purge --yes", host, 3*time.Second)
	h.must(r, "uninstall --purge")
	h.expectText(r, "purge", "ServerDock is removed, and so are its data, its configuration and its user")
	for _, gone := range []string{dataDir, etcDir, cliDir, wrapper, unitFile} {
		if h.exists(gone) {
			t.Errorf("%s is still there after the purge", gone)
		}
	}
	if h.run(opts{Silent: true}, "id", "-u", "serverdock").Code == 0 {
		t.Error("the user is still there after the purge")
	}
	// A re-run after the purge finds nothing to do (the verified program from the release directory runs it: the
	// wrapper is gone), and changes nothing.
	r = h.sudo(bin, "uninstall", "--yes")
	h.expectCode(r, 0, "a re-run of uninstall after --purge")
	h.expectText(r, "the re-run after --purge", "not installed here", "Nothing to do")
	for _, gone := range []string{dataDir, etcDir, cliDir, wrapper, unitFile} {
		if h.exists(gone) {
			t.Errorf("%s came back after the re-run", gone)
		}
	}
}

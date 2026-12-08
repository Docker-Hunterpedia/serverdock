package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// Tests for the batch F review fixes (plan 0009 Revision 8).

// ---- doctor --bundle ----

func TestDoctorJSONBundleKeepsStdoutValidJSON(t *testing.T) {
	data := t.TempDir()
	path := filepath.Join(t.TempDir(), "b.tgz")
	var out, errb bytes.Buffer
	doctorMain([]string{"--json", "--bundle", path, "--data", data}, &out, &errb)
	var v map[string]any
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("stdout is not JSON (%v):\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "Support bundle") {
		t.Fatal("the bundle message is on stdout")
	}
	if !strings.Contains(errb.String(), "Support bundle written to "+path) {
		t.Fatalf("stderr: %q", errb.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestBundleLeavesJournalOutWhenDataIsNotFound(t *testing.T) {
	const sentinel = "SENTINEL-journal-line-wrong-data-31337"
	h, journal := bundleRoot(t)
	h.Run = journalRun{journal + "2026-12-08T10:00:09+0000 h serverdock[1]: " + sentinel + "\n"}
	h.DataDir = filepath.Join(t.TempDir(), "no-such-data")
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	if _, ok := files["journal.txt"]; ok {
		t.Fatal("a missing DATA must leave the journal out")
	}
	if !strings.Contains(files["README.txt"], "DATA was not found at") || !strings.Contains(files["README.txt"], "journal is left out") {
		t.Fatalf("it must say why:\n%s", files["README.txt"])
	}
	for name, body := range files {
		if strings.Contains(body, sentinel) {
			t.Errorf("%s holds the journal sentinel", name)
		}
	}
	if bytes.Contains(b, []byte(sentinel)) {
		t.Error("the raw bytes hold the sentinel")
	}
}

func TestBundleLeavesJournalOutWhenDataHasNoDatabaseButTheUnitExists(t *testing.T) {
	h, _ := bundleRoot(t)
	os.Remove(filepath.Join(h.Root, instData, "serverdock.db"))
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	if _, ok := files["journal.txt"]; ok || !strings.Contains(files["README.txt"], "has no serverdock.db") {
		t.Fatalf("journal must be out and say why:\n%s", files["README.txt"])
	}
	// No unit and no database (for example after a purge that kept DATA as a mount point):
	// the journal can still hold an earlier install's lines, so it stays out.
	h2, _ := bundleRoot(t)
	os.Remove(filepath.Join(h2.Root, instData, "serverdock.db"))
	os.Remove(filepath.Join(h2.Root, instUnit))
	_, b2 := makeBundle(t, h2)
	f2, _ := untar(t, b2)
	if _, ok := f2["journal.txt"]; ok || !strings.Contains(f2["README.txt"], "nothing to check the journal against") {
		t.Fatalf("with no database the journal must be out and say why:\n%s", f2["README.txt"])
	}
}

func TestBundleUnitIsVerbatimOnlyWhenItIsOurs(t *testing.T) {
	const sentinel = "SENTINEL-smtp-in-unit-8842"
	h, _ := bundleRoot(t)
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	if files["unit.txt"] != unitText("docker") {
		t.Fatalf("our own unit is included as it is:\n%s", files["unit.txt"])
	}
	os.WriteFile(filepath.Join(h.Root, instUnit), []byte(unitText("docker")+"Environment=SMTP_PASS="+sentinel+"\n"), 0o644)
	_, b2 := makeBundle(t, h)
	f2, _ := untar(t, b2)
	if strings.Contains(f2["unit.txt"], sentinel) || bytes.Contains(b2, []byte(sentinel)) || !strings.Contains(f2["unit.txt"], "Environment=") {
		t.Fatalf("an edited unit is reduced to names:\n%s", f2["unit.txt"])
	}
}

func TestBundleWriteStopsWhenInterruptedAndLeavesNoTemp(t *testing.T) {
	h, _ := bundleRoot(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "b.tgz")
	data := filepath.Join(h.Root, instData)
	env, closeDocker := serviceEnv(data)
	defer closeDocker()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errb bytes.Buffer
	rep := &checks.Report{Format: 1, Mode: checks.ModeDoctor}
	if code := writeSupportBundleCtx(ctx, env, path, data, rep, &errb); code != 1 || !strings.Contains(errb.String(), "no bundle was written") {
		t.Fatalf("%d %q", code, errb.String())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("something was left: %v", ents)
	}
}

func TestBundleIsLinkedIntoPlaceAndNoTempRemains(t *testing.T) {
	h, _ := bundleRoot(t)
	src := h.source(context.Background(), &checks.Report{Format: 1, Mode: checks.ModeDoctor})
	dir := t.TempDir()
	if err := writeBundleFile(filepath.Join(dir, "b.tgz"), src); err != nil {
		t.Fatal(err)
	}
	// An existing name (also a dangling link) fails, and the temp name is removed on failure.
	os.WriteFile(filepath.Join(dir, "keep"), []byte("old"), 0o600)
	os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(dir, "dangling"))
	for _, name := range []string{"keep", "dangling", "b.tgz"} {
		if err := writeBundleFile(filepath.Join(dir, name), src); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
	var names []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "b.tgz,dangling,keep" {
		t.Fatalf("directory holds %v", names)
	}
}

// ---- upgrade ----

func TestUpgradeDowngradeToImpliesVersion(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.2.0", "0.0.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.0.0", h.key)
	f.publish("0.3.0", "0.0.0", h.key) // "latest" is newer than what is installed
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, DowngradeTo: "0.1.0", Yes: true})
	if code != 0 || len(f.ran) != 1 {
		t.Fatalf("%d\n%s", code, out)
	}
	if f.requested("/releases/download/v0.1.0/serverdock-release.txt") == 0 {
		t.Fatalf("the 0.1.0 manifest was not fetched: %v", f.reqs)
	}
	if f.requested("/latest/") != 0 {
		t.Fatalf("latest was fetched: %v", f.reqs)
	}
	if !strings.Contains(strings.Join(f.ran[0], " "), "--downgrade-to 0.1.0") {
		t.Fatalf("args: %v", f.ran[0])
	}
}

func TestUpgradeDowngradeToWithADifferentVersionIsRefused(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.2.0", "0.0.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.0.0", h.key)
	before := h.snapshot()
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Version: "0.3.0", DowngradeTo: "0.1.0", Yes: true})
	if code != 2 || !strings.Contains(out, "different releases") || len(f.reqs) != 0 || len(f.ran) != 0 || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
	// The same value twice is fine.
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Version: "0.1.0", DowngradeTo: "0.1.0", Yes: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeFloorFileAloneRefusesADowngrade(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.3.0", "0.2.0") // writes the floor file: 0.2.0
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.0.0", h.key)
	h.env.Life.Floor = "0.0.0" // this build's own floor is 0.0.0
	if got := strings.TrimSpace(h.read(instFloor)); got != "0.2.0" {
		t.Fatalf("floor file %q", got)
	}
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, DowngradeTo: "0.1.0", Yes: true})
	if code != 1 || !strings.Contains(out, "below the security floor 0.2.0") || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeChildKilledBySignalIsReported(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	h.env.Life.RunNew = func(context.Context, string, []string, io.Writer) (int, error) {
		return 0, signalExit{Sig: syscall.SIGKILL}
	}
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 1 || !strings.Contains(out, "cut off by signal 9") || !strings.Contains(out, "the service may be stopped") ||
		!strings.Contains(out, "sudo serverdock status") || !strings.Contains(out, "safe to repeat") {
		t.Fatalf("%d\n%s", code, out)
	}
	if strings.Contains(out, "upgraded") {
		t.Fatalf("it must not claim success:\n%s", out)
	}
}

func TestExecNewDetectsAChildThatKillsItself(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "child")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nkill -KILL $$\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, err := execNew(context.Background(), p, nil, io.Discard)
	var se signalExit
	if err == nil && code == 0 {
		t.Skip("could not run a script here")
	}
	if !asSignalExit(err, &se) || se.Sig != syscall.SIGKILL {
		t.Fatalf("code %d err %v", code, err)
	}
	// A plain non-zero exit is still an exit status.
	os.WriteFile(p, []byte("#!/bin/sh\nexit 7\n"), 0o700)
	if code, err := execNew(context.Background(), p, nil, io.Discard); err != nil || code != 7 {
		t.Fatalf("code %d err %v", code, err)
	}
}

func asSignalExit(err error, out *signalExit) bool {
	se, ok := err.(signalExit)
	if ok {
		*out = se
	}
	return ok
}

func TestUpgradeSpaceRefusalNamesOldStagesAndDeletesNone(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	oldStage := h.p(instVarLib + "/" + instStagePrefix + "OLD123")
	freshStage := h.p(instVarLib + "/" + instStagePrefix + "FRESH9")
	for _, d := range []string{oldStage, freshStage} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	two := h.clock.Add(-2 * time.Hour)
	os.Chtimes(oldStage, two, two)
	h.env.Life.FreeSpace = func(string) (uint64, uint64, error) { return 10, 1, nil }
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 1 || !strings.Contains(out, "Not enough free space") {
		t.Fatalf("%d\n%s", code, out)
	}
	if !strings.Contains(out, instStagePrefix+"OLD123") || !strings.Contains(out, "sudo rm -rf --") {
		t.Fatalf("the old stage must be named with the command:\n%s", out)
	}
	if strings.Contains(out, "FRESH9") {
		t.Fatalf("a fresh stage must not be named:\n%s", out)
	}
	for _, d := range []string{oldStage, freshStage} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s was deleted", d)
		}
	}
}

// ---- uninstall: signals ----

func TestUninstallStepsFinishAfterASignalMidRun(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	sigCtx, signalled := context.WithCancel(context.Background())
	h.env.NotifyCtx = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }
	// The caller's own context ends too: the steps must not be cut short by it.
	runCtx, cancelRun := context.WithCancel(context.Background())
	h.env.Hook = func(step string) error {
		if step == "stop" {
			signalled()
			cancelRun()
		}
		return nil
	}
	h.out.Reset()
	code := runUninstall(runCtx, h.env, uninstallOpts{Yes: true})
	if code != 0 {
		t.Fatalf("%d\n%s", code, h.out.String())
	}
	for _, gone := range []string{instUnit, instWrapper, instCLI, instData + "/bin/serverdock"} {
		if h.exists(gone) {
			t.Errorf("%s is still there after a signal mid-run", gone)
		}
	}
	if !strings.Contains(h.out.String(), "is uninstalled") {
		t.Fatalf("%s", h.out.String())
	}
}

func TestUninstallSignalBeforeTheStopChangesNothing(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	sigCtx, signalled := context.WithCancel(context.Background())
	signalled()
	h.env.NotifyCtx = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }
	before := h.snapshot()
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 1 || !strings.Contains(out, "Nothing was stopped or removed") || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.logIndex("systemctl stop") >= 0 {
		t.Fatal("it stopped the service")
	}
}

func TestUninstallSignalDuringTheStopIsNotKnown(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	sigCtx, signalled := context.WithCancel(context.Background())
	h.env.NotifyCtx = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }
	h.onStop = signalled
	h.stopFail = true
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 1 || !strings.Contains(out, "not known whether the service stopped") || strings.Contains(out, "step stop failed") {
		t.Fatalf("%d\n%s", code, out)
	}
}

// ---- SIGPIPE ----

func TestSayToAClosedPipeDoesNotPanic(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	pr.Close()
	defer pw.Close()
	e := &installEnv{Out: pw}
	e.say("a line %d", 1)
	e.say("another")
}

// A child process writes to a dead pipe on stdout. With holdSIGPIPE it goes on; without it,
// it dies (the control that shows the test means something).
func TestHoldSIGPIPEKeepsAProcessAliveOnADeadPipe(t *testing.T) {
	if mode := os.Getenv("SD_SIGPIPE_CHILD"); mode != "" {
		if mode == "hold" {
			defer holdSIGPIPE()()
		}
		_, _ = os.Stdout.WriteString("into a dead pipe\n")
		os.WriteFile(os.Getenv("SD_SIGPIPE_MARK"), []byte("alive"), 0o600)
		return
	}
	run := func(mode string) bool {
		mark := filepath.Join(t.TempDir(), "mark")
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestHoldSIGPIPEKeepsAProcessAliveOnADeadPipe$")
		cmd.Env = append(os.Environ(), "SD_SIGPIPE_CHILD="+mode, "SD_SIGPIPE_MARK="+mark)
		cmd.Stdout = pw
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pr.Close() // nobody reads: the child's writes hit a dead pipe
		pw.Close()
		_ = cmd.Wait()
		_, err = os.Stat(mark)
		return err == nil
	}
	if !run("hold") {
		t.Fatal("the process died on a dead pipe although SIGPIPE was held")
	}
	if run("bare") {
		t.Log("note: the control process survived a dead pipe on this host")
	}
}

func TestNotifyHoldsSIGPIPEAndDoesNotTreatItAsAStopSignal(t *testing.T) {
	h := newHost(t) // NotifyCtx is nil: the real notify
	ctx, stop := h.env.notify(context.Background())
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGPIPE); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("SIGPIPE ended the signal context")
	}
}

// ---- uninstall: purge ----

func (h *fakeHost) realData() string {
	h.t.Helper()
	real, err := filepath.EvalSymlinks(h.p(instData))
	if err != nil {
		h.t.Fatal(err)
	}
	return real
}

func TestPurgeRefusesAMountPointInsideData(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	os.MkdirAll(h.p(instData+"/backups"), 0o700) // a same-file-system bind mount looks like this
	h.env.Mounts = func() ([]string, error) { return []string{"/", h.realData() + "/backups"}, nil }
	h.answers = []string{"myhost", "y"}
	before := h.snapshot()
	code, out := h.uninstall(uninstallOpts{Purge: true})
	if code != 1 || !strings.Contains(out, "backups is a mount point") || h.snapshot() != before || h.logIndex("systemctl stop") >= 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestPurgeRefusesWhenMountPointsCannotBeRead(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	h.env.Mounts = func() ([]string, error) { return nil, os.ErrPermission }
	h.answers = []string{"myhost", "y"}
	before := h.snapshot()
	code, out := h.uninstall(uninstallOpts{Purge: true})
	if code != 1 || !strings.Contains(out, "mount points of this host could not be read") || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
}

type errReadDirFS struct {
	fs.FS
	bad string
}

func (f errReadDirFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.bad {
		return nil, fs.ErrPermission
	}
	return fs.ReadDir(f.FS, name)
}

type errInfoEntry struct{ fs.DirEntry }

func (errInfoEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrPermission }

type errInfoFS struct{ fs.FS }

func (f errInfoFS) ReadDir(name string) ([]fs.DirEntry, error) {
	ents, err := fs.ReadDir(f.FS, name)
	for i, e := range ents {
		if e.Name() == "odd" {
			ents[i] = errInfoEntry{e}
		}
	}
	return ents, err
}

func TestCheckTreeRefusesWhatItCannotLookAt(t *testing.T) {
	m := fstest.MapFS{"sub/f": {Data: []byte("x")}, "odd": {Data: []byte("y")}}
	if other, unchecked := checkTree(m, 0); other != "" || unchecked != "" {
		t.Fatalf("a clean tree: %q %q", other, unchecked)
	}
	if _, unchecked := checkTree(errReadDirFS{m, "sub"}, 0); unchecked != "sub" {
		t.Fatalf("a directory that cannot be read: %q", unchecked)
	}
	if _, unchecked := checkTree(errInfoFS{m}, 0); unchecked != "odd" {
		t.Fatalf("an entry whose info fails: %q", unchecked)
	}
}

func TestPurgeChecksAgainRightBeforeDeleting(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	os.MkdirAll(h.p(instData+"/backups"), 0o700)
	calls := 0
	h.env.Mounts = func() ([]string, error) {
		calls++
		if calls == 1 {
			return []string{"/"}, nil // the first check is clean
		}
		return []string{"/", h.realData() + "/backups"}, nil // then something is mounted
	}
	h.answers = []string{"myhost", "y"}
	code, out := h.uninstall(uninstallOpts{Purge: true})
	if code != 1 || !strings.Contains(out, "Nothing in DATA was removed") || !strings.Contains(out, "step purge-data failed") {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.exists(instData+"/serverdock.db") || !h.exists(instData+"/bin/serverdock") {
		t.Fatal("DATA was touched")
	}
}

func TestPurgeWhenDataIsAMountPointEmptiesItAndSaysSo(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	h.env.Mounts = func() ([]string, error) { return []string{"/", h.realData()}, nil }
	h.answers = []string{"myhost", "y"}
	code, out := h.uninstall(uninstallOpts{Purge: true})
	if code != 0 || !strings.Contains(out, "stays as an empty mount point") {
		t.Fatalf("%d\n%s", code, out)
	}
	ents, err := os.ReadDir(h.p(instData))
	if err != nil || len(ents) != 0 {
		t.Fatalf("DATA must stay, empty: %v %v", err, ents)
	}
	if h.exists(instEtc) || len(h.users) != 0 {
		t.Fatal("the rest of the purge did not finish")
	}
}

func TestParseMountInfo(t *testing.T) {
	in := `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
36 22 98:0 /sub /var/lib/server\040dock rw master:1 - ext3 /dev/x rw
bad line
`
	got, err := parseMountInfo(strings.NewReader(in))
	if err != nil || len(got) != 2 || got[0] != "/" || got[1] != "/var/lib/server dock" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestPurgeAlwaysStopsTheServiceFirst(t *testing.T) {
	// The unit file is gone, but the service may still be loaded and running.
	h := newHost(t)
	h.uninstallSetup()
	os.Remove(h.p(instUnit))
	h.answers = []string{"myhost"}
	code, out := h.uninstall(uninstallOpts{Purge: true, Yes: true})
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if i, j := h.logIndex("systemctl stop"), h.logIndex("purge "); i < 0 || j < 0 || i > j {
		t.Fatalf("the stop must come first: %v", h.log)
	}
	// Stop fails because the unit is not loaded and nothing runs: go on.
	h2 := newHost(t)
	h2.uninstallSetup()
	os.Remove(h2.p(instUnit))
	h2.active, h2.stopFail = false, true
	h2.answers = []string{"myhost"}
	if code, out := h2.uninstall(uninstallOpts{Purge: true, Yes: true}); code != 0 || h2.exists(instData) {
		t.Fatalf("%d\n%s", code, out)
	}
	// Stop fails and the service is active: refuse, DATA stays.
	h3 := newHost(t)
	h3.uninstallSetup()
	os.Remove(h3.p(instUnit))
	h3.stopFail = true
	h3.answers = []string{"myhost"}
	code, out = h3.uninstall(uninstallOpts{Purge: true, Yes: true})
	if code != 1 || !strings.Contains(out, "step stop failed") || !h3.exists(instData+"/serverdock.db") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUninstallPurgeRerunFinishes(t *testing.T) {
	steps := []string{"stop", "disable", "unit", "daemon-reload", "purge-data", "purge-etc", "user",
		"bin", "keys", "cache", "wrapper", "rmdir-data", "rmdir-etc"}
	group := "bin" // the first step of the wrapper group
	ref := newHost(t)
	ref.uninstallSetup()
	ref.answers = []string{"myhost"}
	if code, out := ref.uninstall(uninstallOpts{Purge: true, Yes: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	want := ref.snapshot()
	beforeGroup := true
	for _, killAfter := range steps {
		if killAfter == group {
			beforeGroup = false
		}
		t.Run(killAfter, func(t *testing.T) {
			h := newHost(t)
			h.uninstallSetup()
			h.env.Hook = func(step string) error {
				if step == killAfter {
					return killedError{step}
				}
				return nil
			}
			h.answers = []string{"myhost"}
			if code, _ := h.uninstall(uninstallOpts{Purge: true, Yes: true}); code != 1 {
				t.Fatalf("killed after %s: exit %d", killAfter, code)
			}
			if beforeGroup {
				// The root wrapper's inputs are all still there, so a re-run goes through it.
				for _, p := range []string{instData + "/bin/serverdock", instData + "/bin/serverdock-release-0.1.0.txt",
					instData + "/bin/serverdock-release-0.1.0.txt.sig", instKeys, instCLI, instWrapper} {
					if !h.exists(p) {
						t.Fatalf("after %s the wrapper's input %s is gone", killAfter, p)
					}
				}
				if ents, _ := os.ReadDir(h.p(instKeys)); len(ents) == 0 {
					t.Fatalf("after %s the keys are gone", killAfter)
				}
			}
			// A kill point inside the group (bin, keys, cache, wrapper) and after it cannot be
			// re-run through the wrapper on a real host: the wrapper needs the files that
			// are being removed. The fake host has no wrapper, so the re-run below only shows
			// that every step can be repeated; the printed by-hand commands cover the real case.
			h.env.Hook = nil
			h.answers = []string{"myhost"}
			code, out := h.uninstall(uninstallOpts{Purge: true, Yes: true})
			if code != 0 {
				t.Fatalf("re-run: %d\n%s", code, out)
			}
			if got := h.snapshot(); got != want {
				t.Fatalf("after the re-run the host differs:\n%s\n--- want\n%s", got, want)
			}
		})
	}
}

func TestUninstallFailureInTheWrapperGroupNamesWhatIsLeft(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	// A file where the cache directory should be: removing the cache fails.
	os.RemoveAll(h.p(instCLI))
	os.WriteFile(h.p(instCLI), []byte("x"), 0o600)
	h.answers = []string{"myhost"}
	code, out := h.uninstall(uninstallOpts{Purge: true, Yes: true})
	if code != 1 || !strings.Contains(out, "step cache failed") {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, want := range []string{
		"sudo rm -rf -- '" + instCLI + "'", "sudo rm -f -- '" + instWrapper + "'",
		"sudo rmdir -- '" + instData + "'", "sudo rmdir -- '" + instEtc + "'",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "plan above") {
		t.Fatalf("the vague advice is back:\n%s", out)
	}
}

func TestUninstallDryRunDoesNotAskTheInstalledProgram(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	code, out := h.uninstall(uninstallOpts{DryRun: true})
	if code != 0 || !strings.Contains(out, "not checked in a dry run") || !strings.Contains(out, "checked on the real run") {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, x := range h.execs {
		if strings.Contains(x, "status") {
			t.Fatalf("a dry run ran the wrapper: %q", x)
		}
	}
}

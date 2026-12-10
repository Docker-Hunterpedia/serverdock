package main

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/installsteps"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func ver(v string, flr string, caps ...string) *versionInfo {
	return &versionInfo{Format: 1, Version: v, Floor: flr, Capabilities: caps}
}

func TestGuardTable(t *testing.T) {
	good := target{Version: "0.2.0"}
	base := func() hostState {
		return hostState{UnitExists: true, UnitKind: "file", UnitOurs: true, UserExists: true, User: userInfo{UID: 5},
			DataExists: true, DataKind: "dir", DataUID: 5, DataMode: 0o700, BinKind: "dir", BinFileKind: "file", HasDB: true,
			Installed: ver("0.1.0", "0.1.0")}
	}
	cases := []struct {
		name   string
		mut    func(*hostState)
		opts   installOpts
		tgt    target
		guard  string // "" = accepted
		want   string // the printed name when accepted
		inText string
	}{
		{"fresh", func(s *hostState) { *s = hostState{} }, installOpts{}, good, "", caseFresh, ""},
		{"upgrade", func(*hostState) {}, installOpts{}, good, "", caseUpgrade, ""},
		{"repair", func(s *hostState) { s.Installed = ver("0.2.0", "0.1.0") }, installOpts{}, good, "", caseRepair, ""},
		{"downgrade with consent", func(s *hostState) { s.Installed = ver("0.3.0", "0.1.0") }, installOpts{DowngradeTo: "0.2.0"}, good, "", caseDowngr, ""},
		{"install over data", func(s *hostState) { s.Installed = nil }, installOpts{}, good, "", caseOverData, ""},
		{"foreign unit", func(s *hostState) { s.UnitOurs = false }, installOpts{}, good, guardOwnership, "", "not written by ServerDock"},
		{"unit is a link", func(s *hostState) { s.UnitKind = "other" }, installOpts{}, good, guardOwnership, "", "not a plain file"},
		{"data owner", func(s *hostState) { s.DataUID = 9 }, installOpts{}, good, guardOwnership, "", "sudo chown -R serverdock:serverdock /var/lib/serverdock"},
		{"data mode", func(s *hostState) { s.DataMode = 0o755 }, installOpts{}, good, guardOwnership, "", "chmod 0700"},
		{"verification", func(*hostState) {}, installOpts{}, target{Version: "0.2.0", VerifyErr: errors.New("bad signature")}, guardVerification, "", "bad signature"},
		{"floor file", func(s *hostState) { s.FloorFile = "0.2.0" }, installOpts{}, target{Version: "0.1.5"}, guardFloor, "", "0.2.0"},
		{"floor of the installed binary", func(s *hostState) { s.Installed = ver("0.3.0", "0.3.0") }, installOpts{DowngradeTo: "0.2.0"}, good, guardFloor, "", "0.3.0"},
		{"floor allowed", func(s *hostState) { s.FloorFile = "0.2.0" }, installOpts{AllowBelowFloor: true}, target{Version: "0.1.5"}, "", caseUpgrade, ""},
		{"compatibility", func(s *hostState) { s.Compat = errors.New("database is newer") }, installOpts{}, good, guardCompatibility, "", "newer"},
		{"compatibility unknown is no refusal", func(s *hostState) { s.Compat = fmt.Errorf("%w: wal", store.ErrCompatibilityUnknown) }, installOpts{}, good, "", caseUpgrade, ""},
		{"consent", func(s *hostState) { s.Installed = ver("0.3.0", "0.1.0") }, installOpts{}, good, guardConsent, "", "--downgrade-to 0.2.0"},
		{"consent names another version", func(s *hostState) { s.Installed = ver("0.3.0", "0.1.0") }, installOpts{DowngradeTo: "0.1.0"}, good, guardConsent, "", ""},
		{"self-update", func(s *hostState) { s.Installed = ver("0.1.0", "0.1.0", "self-update") }, installOpts{}, good, guardM7b, "", "serverdock update"},
		{"self-update repair is fine", func(s *hostState) { s.Installed = ver("0.2.0", "0.1.0", "self-update") }, installOpts{}, good, "", caseRepair, ""},
		{"trial", func(s *hostState) { s.UpdatePhase = "trial" }, installOpts{}, good, guardM7b, "", "trial"},
		{"rolling back", func(s *hostState) { s.UpdatePhase = "rolling_back" }, installOpts{}, good, guardM7b, "", ""},
		{"update done", func(s *hostState) { s.UpdatePhase = "done" }, installOpts{}, good, "", caseUpgrade, ""},
		{"no user but data has a database", func(s *hostState) { s.UserExists = false; s.Installed = nil }, installOpts{}, good, guardUncovered, "", "useradd"},
		{"wrong home", func(s *hostState) { s.HomeMismatch = true }, installOpts{}, good, guardUncovered, "", "home"},
		{"bin is a link", func(s *hostState) { s.BinKind = "link" }, installOpts{}, good, guardUncovered, "", "link"},
		{"data is a link", func(s *hostState) { s.DataKind = "link" }, installOpts{}, good, guardUncovered, "", "link"},
		{"bad floor file", func(s *hostState) { s.FloorBad = true }, installOpts{}, good, guardUncovered, "", "floor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := base()
			c.mut(&s)
			pl, ref := decide(s, c.opts, c.tgt)
			if c.guard == "" {
				if ref != nil || pl.Case != c.want {
					t.Fatalf("want %q accepted, got %q, %v", c.want, pl.Case, ref)
				}
				return
			}
			if ref == nil || ref.Guard != c.guard || !strings.Contains(ref.Msg, c.inText) {
				t.Fatalf("want guard %s with %q, got %+v", c.guard, c.inText, ref)
			}
			if !strings.Contains(ref.Msg, "Nothing was changed") && c.guard != guardUncovered && c.guard != guardOwnership {
				t.Fatalf("a refusal says nothing was changed: %q", ref.Msg)
			}
		})
	}
}

func TestUserCreatedWithDataAsHome(t *testing.T) {
	h := newHost(t)
	o := h.release("0.1.0", "0.1.0")
	h.run(o)
	var call string
	for _, c := range h.calls {
		if strings.HasPrefix(c, "useradd") {
			call = c
		}
	}
	for _, want := range []string{"--system", "--user-group", "--home-dir /var/lib/serverdock", "--no-create-home", "--shell /usr/sbin/nologin", "serverdock"} {
		if !strings.Contains(call, want) {
			t.Fatalf("useradd lacks %q: %q", want, call)
		}
	}
	// A user with another home is refused, not changed.
	h2 := newHost(t)
	h2.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: "/home/serverdock"}
	if code, out := h2.run(h2.release("0.1.0", "0.1.0")); code == 0 || !strings.Contains(out, "home directory") || h2.exists(instEtc) {
		t.Fatalf("wrong home: %d %s", code, out)
	}
}

func TestCompleteInstallRule(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	complete := func() bool {
		st, err := h.env.gather(t.Context(), installOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return st.complete(target{ManifestFlr: "0.1.0"})
	}
	if complete() {
		t.Fatal("a stopped service is not complete")
	}
	os.Remove(h.p(instData + "/" + lifecycleFileName)) // the server records and removes it at its first start
	h.active, h.enabled = true, true
	if !complete() {
		t.Fatal("our current unit, enabled, active, a usable binary and no pending event is complete")
	}
	h.enabled = false
	if complete() {
		t.Fatal("not enabled")
	}
	h.enabled = true
	h.wrapperFail = true
	if complete() {
		t.Fatal("no usable binary")
	}
	h.wrapperFail = false
	// An old unit text is not current.
	old := h.read(instUnit)
	os.WriteFile(h.p(instUnit), []byte(strings.Replace(old, "RestartSec=5s", "RestartSec=9s", 1)), 0o644)
	if complete() {
		t.Fatal("a unit that differs from ours is not current")
	}
	os.WriteFile(h.p(instUnit), []byte(old), 0o644)
	if !complete() {
		t.Fatal("restored")
	}
	// A pending event for the installed version.
	os.WriteFile(h.p(instData+"/"+lifecycleFileName), []byte(`{"format":1,"events":[{"id":"00000000000000000000000000000001","kind":"upgrade","from":"0.0.9","to":"0.1.0","schema":6,"time":"2026-12-07T00:00:00Z"}],"dropped":0}`), 0o600)
	if complete() {
		t.Fatal("a pending lifecycle event for the installed version means not complete")
	}
	// Complete and the same version: install says so and changes nothing, unless --reinstall.
	os.Remove(h.p(instData + "/" + lifecycleFileName))
	o := h.release("0.1.0", "0.1.0")
	before := h.snapshot()
	code, out := h.run(o)
	if code != 0 || !strings.Contains(out, "Nothing was changed") || h.snapshot() != before {
		t.Fatalf("complete: %d %s", code, out)
	}
	o = h.release("0.1.0", "0.1.0")
	o.Reinstall = true
	if code, out = h.run(o); code != 0 || !strings.Contains(out, "REPAIR") {
		t.Fatalf("reinstall: %d %s", code, out)
	}
}

func TestRootNeverExecsDataBinDirectly(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	o := h.release("0.2.0", "0.1.0")
	h.run(o)
	if len(h.execs) == 0 {
		t.Fatal("the installed binary was never asked for its version")
	}
	wrapper := h.p(instWrapper)
	for _, e := range h.execs {
		if !strings.HasPrefix(e, wrapper+" ") {
			t.Fatalf("root ran something other than the wrapper: %q", e)
		}
	}
	// With no wrapper yet, the probe runs as the service user with no capabilities.
	h2 := newHost(t)
	h2.installed("0.1.0", "0.1.0")
	os.Remove(h2.p(instWrapper))
	h2.run(h2.release("0.2.0", "0.1.0"))
	var probe string
	for _, c := range h2.calls {
		if strings.Contains(c, "/bin/serverdock version") {
			probe = c
		}
	}
	for _, want := range []string{"setpriv ", "--reuid=serverdock", "--inh-caps=-all", "--bounding-set=-all", "--no-new-privs"} {
		if !strings.Contains(probe, want) {
			t.Fatalf("the unprivileged probe lacks %q: %q", want, probe)
		}
	}
	if len(h2.execs) != 0 {
		t.Fatalf("root exec'd directly: %v", h2.execs)
	}
	// The only place that starts a process is execFile (the wrapper) and the runner.
	for _, name := range []string{"installenv.go", "installstate.go", "installplace.go"} {
		b, _ := os.ReadFile(name)
		n := strings.Count(string(b), "exec.Command")
		if (name == "installenv.go") != (n == 1) || (name != "installenv.go" && n != 0) {
			t.Fatalf("%s starts %d processes", name, n)
		}
	}
}

func TestManifestPairWrittenBeforeBinaryOldPairAfter(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	h.run(h.release("0.2.0", "0.1.0"))
	w := h.logIndex("write bin/serverdock-release-0.2.0.txt")
	r := h.logIndex("rename bin/serverdock")
	rm := h.logIndex("remove bin/serverdock-release-0.1.0.txt")
	if w < 0 || r < 0 || rm < 0 || !(w < r && r < rm) {
		t.Fatalf("order: write %d, rename %d, remove old %d\n%v", w, r, rm, h.log)
	}
	for _, f := range []string{"serverdock-release-0.1.0.txt", "serverdock-release-0.1.0.txt.sig"} {
		if h.exists(instData + "/bin/" + f) {
			t.Fatalf("the old pair %s is still there", f)
		}
	}
	for _, f := range []string{"serverdock-release-0.2.0.txt", "serverdock-release-0.2.0.txt.sig"} {
		if !h.exists(instData + "/bin/" + f) {
			t.Fatalf("%s missing", f)
		}
	}
}

func TestLifecycleEventWrittenBeforePlacement(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	o := h.release("0.2.0", "0.1.0")
	var atHook string
	h.env.Hook = func(step string) error {
		if step == "lifecycle" {
			atHook = h.read(instData + "/" + lifecycleFileName)
			if h.logIndex("systemctl stop") >= 0 && strings.Contains(strings.Join(h.log, "|"), "step sweep|") && h.logIndex("rename bin/serverdock") >= 0 {
				t.Error("placement began before the event was written")
			}
			if strings.Contains(h.read(instData+"/bin/serverdock"), "0.2.0") {
				t.Error("the new binary is already in place")
			}
		}
		return nil
	}
	h.run(o)
	if !strings.Contains(atHook, `"to":"0.2.0"`) || !strings.Contains(atHook, `"kind":"upgrade"`) || !strings.Contains(atHook, `"from":"0.1.0"`) {
		t.Fatalf("the event was not in the file before placement: %q", atHook)
	}
	if fi, _ := os.Stat(h.p(instData + "/" + lifecycleFileName)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestFloorFileHoldsTheSecurityFloorAndOnlyAllowBelowFloorLowersIt(t *testing.T) {
	h := newHost(t)
	h.installed("0.3.0", "0.2.0")
	floor := func() string { return strings.TrimSpace(h.read(instFloor)) }
	if floor() != "0.2.0" {
		t.Fatalf("floor %q", floor())
	}
	// A downgrade at or above the floor does not lower it.
	o := h.release("0.2.5", "0.1.0")
	o.DowngradeTo = "0.2.5"
	h.run(o)
	if floor() != "0.2.0" {
		t.Fatalf("an ordinary downgrade changed the floor to %q", floor())
	}
	// Below the floor: refused, the floor unchanged.
	o = h.release("0.1.5", "0.1.0")
	o.DowngradeTo = "0.1.5"
	if code, out := h.run(o); code == 0 || !strings.Contains(out, "below the security floor") || floor() != "0.2.0" {
		t.Fatalf("below floor: %d %s %s", code, out, floor())
	}
	// Only --allow-below-floor lowers it, and the event records it.
	o = h.release("0.1.5", "0.1.0")
	o.DowngradeTo, o.AllowBelowFloor = "0.1.5", true
	h.run(o)
	if floor() != "0.1.0" {
		t.Fatalf("allowed: floor %q", floor())
	}
	if !strings.Contains(h.read(instData+"/"+lifecycleFileName), `"allow_below_floor":true`) {
		t.Fatal("the override was not recorded in the lifecycle event")
	}
	// Raising: a newer release with a higher floor raises it.
	h.run(h.release("0.4.0", "0.4.0"))
	if floor() != "0.4.0" {
		t.Fatalf("raised: %q", floor())
	}
}

func TestDowngradeNeverReaddsARetiredKey(t *testing.T) {
	h := newHost(t)
	// Two keys are trusted; the one that signs the release is current, the other is retired.
	ks, err := release.NewKeySet(h.key.PublicPEM, releasetest.NewKey(t).PublicPEM)
	if err != nil {
		t.Fatal(err)
	}
	h.env.Keys = ks
	id := ks.Keys[1].ID
	if err := os.MkdirAll(h.p(instKeys), 0o755); err != nil {
		t.Fatal(err)
	}
	other := "0123456789abcdef"
	os.WriteFile(h.p(instRetired), []byte(id+"\n"+other+"\n"), 0o644)
	os.WriteFile(h.p(instKeys+"/"+id+".pem"), []byte("old"), 0o644) // a stale file of a retired key
	h.run(h.release("0.1.0", "0.1.0"))
	if h.exists(instKeys + "/" + id + ".pem") {
		t.Fatal("a retired key was added back")
	}
	if !strings.Contains(h.read(instRetired), id) {
		t.Fatal("the retired list was changed")
	}
	if !h.exists(instKeys + "/" + ks.Keys[0].ID + ".pem") {
		t.Fatal("the key that is not retired was not written")
	}
	// Without the retirement the key is written, with the exact PEM.
	h2 := newHost(t)
	h2.run(h2.release("0.1.0", "0.1.0"))
	got := h2.read(instKeys + "/" + h2.keys.Keys[0].ID + ".pem")
	if got != string(h2.key.PublicPEM) {
		t.Fatalf("key file: %q", got)
	}
}

func TestCLICacheDirRootOnlyOutsideData(t *testing.T) {
	h := newHost(t)
	h.run(h.release("0.1.0", "0.1.0"))
	fi, err := os.Lstat(h.p(instCLI))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 || statUID(fi) != os.Geteuid() {
		t.Fatalf("cache dir: %v %v", fi, err)
	}
	if rel, _ := filepath.Rel(instData, instCLI); !strings.HasPrefix(rel, "..") {
		t.Fatalf("the cache %s is inside DATA", instCLI)
	}
	// A looser mode is tightened; a link is refused.
	os.Chmod(h.p(instCLI), 0o755)
	os.WriteFile(h.p(instData+"/serverdock.db"), nil, 0o600) // the server ran: a running unit has a database
	h.run(h.release("0.1.0", "0.1.0"))
	if fi, _ = os.Lstat(h.p(instCLI)); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", fi.Mode())
	}
	h3 := newHost(t)
	os.Symlink(h3.root, h3.p(instCLI))
	code, out := h3.run(h3.release("0.1.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "nothing is followed") || h3.exists(instUnit) {
		t.Fatalf("link: %d %s", code, out)
	}
}

func TestScriptAndGoAgreeOnFresh(t *testing.T) {
	f, err := os.Open("testdata/fresh/cases.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Fields(line)
		if len(c) != 5 {
			t.Fatalf("bad fixture line %q", line)
		}
		h := newHost(t)
		if c[1] == "yes" {
			os.WriteFile(h.p(instUnit), []byte("x"), 0o644)
		}
		if c[2] == "yes" {
			os.MkdirAll(h.p(instData), 0o700)
		}
		if c[3] == "yes" {
			h.users[serviceUser] = userInfo{UID: 1, Home: instData}
		}
		st, err := h.env.gather(t.Context(), installOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if got := st.isFresh(); got != (c[4] == "fresh") {
			t.Errorf("%s: Go says fresh=%v, the fixture says %s", c[0], got, c[4])
		}
		n++
	}
	if n != 8 {
		t.Fatalf("the fixture has %d cases, want all 8 combinations", n)
	}
}

func TestIncompleteFreshFinishedAsFresh(t *testing.T) {
	// The user and an empty DATA exist (killed after the first steps); our unit exists too.
	h := newHost(t)
	h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	if err := os.MkdirAll(h.p(instData), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(h.p(instUnit), []byte(unitText("docker")), 0o644)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "FRESH") || !strings.Contains(out, "finished as a fresh install") {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "useradd") {
			t.Fatal("the existing user was created again")
		}
	}
	if !h.exists(instData+"/bin/serverdock") || !h.exists(instWrapper) {
		t.Fatal("not finished")
	}
}

func TestUncoveredStateRefusedWithExplanation(t *testing.T) {
	h := newHost(t)
	os.MkdirAll(h.p(instData), 0o700)
	os.WriteFile(h.p(instData+"/serverdock.db"), []byte("x"), 0o600)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "does not exist") || !strings.Contains(out, "useradd") || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.exists(instEtc) || len(h.calls) > 0 && strings.HasPrefix(h.calls[len(h.calls)-1], "useradd") {
		t.Fatal("something was changed")
	}
	// A bad floor file.
	h2 := newHost(t)
	os.MkdirAll(h2.p(instEtc), 0o755)
	os.WriteFile(h2.p(instFloor), []byte("garbage"), 0o644)
	if code, out = h2.run(h2.release("0.1.0", "0.1.0")); code == 0 || !strings.Contains(out, "does not hold a version") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestDowngradeConsentOnlyWithUsableNewerBinary(t *testing.T) {
	h := newHost(t)
	h.installed("0.3.0", "0.1.0")
	o := h.release("0.2.0", "0.1.0")
	if code, out := h.run(o); code == 0 || !strings.Contains(out, "--downgrade-to 0.2.0") {
		t.Fatalf("no consent: %d %s", code, out)
	}
	o = h.release("0.2.0", "0.1.0")
	o.DowngradeTo = "0.2.0"
	if code, out := h.run(o); code != 0 || !strings.Contains(out, "DOWNGRADE") {
		t.Fatalf("with consent: %d %s", code, out)
	}
	// An installed binary that is not usable gives no newer version, so no consent is asked.
	h2 := newHost(t)
	h2.installed("0.3.0", "0.1.0")
	h2.wrapperFail = true
	if code, out := h2.run(h2.release("0.2.0", "0.1.0")); code != 0 || !strings.Contains(out, "OVER EXISTING DATA") && !strings.Contains(out, "FRESH") {
		t.Fatalf("unusable binary: %d %s", code, out)
	}
}

func makeDB(t *testing.T, h *fakeHost, newer bool) {
	t.Helper()
	dir := h.p(instData)
	os.MkdirAll(dir, 0o700)
	s, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if newer {
		db, err := sql.Open("sqlite", filepath.Join(dir, "serverdock.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (999, 'x', 'x', 'x')`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstallOverDataWithoutBinaryNeedsNoConsent(t *testing.T) {
	h := newHost(t)
	h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	makeDB(t, h, false)
	os.Chmod(h.p(instData), 0o700)
	h.env.Compat = store.CheckCompatible
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "INSTALL OVER EXISTING DATA") {
		t.Fatalf("%d\n%s", code, out)
	}
	doc := h.read(instData + "/" + lifecycleFileName)
	if !strings.Contains(doc, `"kind":"install-over-data"`) || !strings.Contains(doc, `"from":"unknown"`) {
		t.Fatalf("event: %s", doc)
	}
}

func TestCompatibilityGuardUsesCheckCompatible(t *testing.T) {
	env, err := realInstallEnv(os.Stderr, installOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if reflect.ValueOf(env.Compat).Pointer() != reflect.ValueOf(store.CheckCompatible).Pointer() {
		t.Fatal("the installer must use store.CheckCompatible, the server's own check")
	}
	h := newHost(t)
	h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	makeDB(t, h, true)
	h.env.Compat = store.CheckCompatible
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "cannot be used by version 0.1.0") || !strings.Contains(out, "Nothing was changed") || h.exists(instEtc) {
		t.Fatalf("%d\n%s", code, out)
	}
	// "Unknown" (a database that cannot be read now) is not a refusal.
	h2 := newHost(t)
	h2.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	makeDB(t, h2, false)
	h2.env.Compat = func(string) error { return fmt.Errorf("%w: unmerged wal", store.ErrCompatibilityUnknown) }
	if code, out = h2.run(h2.release("0.1.0", "0.1.0")); code != 0 || strings.Contains(out, "cannot be used") {
		t.Fatalf("unknown: %d %s", code, out)
	}
}

func TestBelowFloorRefusedUnlessAllowed(t *testing.T) {
	h := newHost(t)
	h.installed("0.3.0", "0.3.0")
	o := h.release("0.2.0", "0.1.0")
	o.DowngradeTo = "0.2.0"
	if code, out := h.run(o); code == 0 || !strings.Contains(out, "below the security floor 0.3.0") {
		t.Fatalf("%d %s", code, out)
	}
	o = h.release("0.2.0", "0.1.0")
	o.DowngradeTo, o.AllowBelowFloor = "0.2.0", true
	if code, out := h.run(o); code != 0 || !strings.Contains(out, "DOWNGRADE") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestNoUsableBinaryOnVersionTimeout(t *testing.T) {
	h := newHost(t)
	h.installed("0.3.0", "0.1.0")
	h.execBlock = true
	h.env.ProbeTimeout = 50 * time.Millisecond
	st, err := h.env.gather(t.Context(), installOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Installed != nil || !strings.Contains(st.NoUsableWhy, "in time") {
		t.Fatalf("a timeout must mean no usable binary: %+v", st)
	}
	// So an older release needs no consent (nothing usable reports a newer one).
	if code, out := h.run(h.release("0.2.0", "0.1.0")); code != 0 || strings.Contains(out, "If you mean to go back") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestForeignUnitRefused(t *testing.T) {
	h := newHost(t)
	os.WriteFile(h.p(instUnit), []byte("[Unit]\nDescription=mine\n"), 0o644)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "not written by ServerDock") || h.read(instUnit) != "[Unit]\nDescription=mine\n" || h.exists(instEtc) || len(h.calls) != 0 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestDataOwnedByAnotherUIDRefusedWithTheCommand(t *testing.T) {
	h := newHost(t)
	h.users[serviceUser] = userInfo{UID: os.Getuid() + 4242, GID: os.Getgid(), Home: instData}
	os.MkdirAll(h.p(instData), 0o700)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "sudo chown -R serverdock:serverdock /var/lib/serverdock && sudo chmod 0700 /var/lib/serverdock") || h.exists(instEtc) {
		t.Fatalf("%d %s", code, out)
	}
	for _, c := range h.calls {
		if strings.Contains(c, "chown") {
			t.Fatal("the installer ran chown")
		}
	}
}

func TestServiceStoppedBeforePlacement(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	h.active = true
	h.env.Hook = func(step string) error {
		if step == "stop" && h.active {
			t.Error("the service was still running after the stop step")
		}
		return nil
	}
	h.run(h.release("0.2.0", "0.1.0"))
	stop, pair, bin := h.logIndex("systemctl stop serverdock"), h.logIndex("write bin/serverdock-release-0.2.0.txt"), h.logIndex("rename bin/serverdock")
	if !(stop >= 0 && stop < pair && pair < bin) {
		t.Fatalf("stop %d, manifest %d, binary %d\n%v", stop, pair, bin, h.log)
	}
}

func TestModeSetOnDescriptorAndHashedThroughIt(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	h := newHost(t)
	h.run(h.release("0.1.0", "0.1.0"))
	if fi, err := os.Stat(h.p(instData + "/bin/serverdock")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v %v (umask 077 must not matter)", fi, err)
	}
	// Bytes changed between the copy and the hash are caught: nothing is placed.
	h2 := newHost(t)
	h2.installed("0.1.0", "0.1.0")
	before := h2.read(instData + "/bin/serverdock")
	h2.env.AfterCopy = func(tmp string) {
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			f.WriteString("evil")
			f.Close()
		}
	}
	code, out := h2.run(h2.release("0.2.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "does not match the manifest") || h2.read(instData+"/bin/serverdock") != before {
		t.Fatalf("%d %s", code, out)
	}
	ents, _ := os.ReadDir(h2.p(instData + "/bin"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), instTempPrefix) {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestSymlinkedBinOrTargetRefused(t *testing.T) {
	for _, tc := range []struct{ name, link string }{{"bin", "/bin"}, {"binary", "/bin/serverdock"}, {"data", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
			elsewhere := t.TempDir()
			switch tc.name {
			case "data":
				os.Symlink(elsewhere, h.p(instData))
			case "bin":
				os.MkdirAll(h.p(instData), 0o700)
				os.Symlink(elsewhere, h.p(instData+"/bin"))
			case "binary":
				os.MkdirAll(h.p(instData+"/bin"), 0o755)
				os.WriteFile(elsewhere+"/f", []byte("x"), 0o755)
				os.Symlink(elsewhere+"/f", h.p(instData+"/bin/serverdock"))
			}
			code, out := h.run(h.release("0.1.0", "0.1.0"))
			if code == 0 || !strings.Contains(out, "link") || h.exists(instEtc) || h.exists(instUnit) {
				t.Fatalf("%d %s", code, out)
			}
			if ents, _ := os.ReadDir(elsewhere); len(ents) > 1 {
				t.Fatalf("something was written through the link: %v", ents)
			}
		})
	}
}

func TestManifestAndSigPlacedBesideBinary(t *testing.T) {
	h := newHost(t)
	o := h.release("0.1.0", "0.1.0")
	mb, _ := os.ReadFile(o.Manifest)
	sb, _ := os.ReadFile(o.Sig)
	h.run(o)
	if h.read(instData+"/bin/serverdock-release-0.1.0.txt") != string(mb) || h.read(instData+"/bin/serverdock-release-0.1.0.txt.sig") != string(sb) {
		t.Fatal("the pair is not the verified one")
	}
	if _, _, err := release.Check([]byte(h.read(instData+"/bin/serverdock-release-0.1.0.txt")), []byte(h.read(instData+"/bin/serverdock-release-0.1.0.txt.sig")), h.keys); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"serverdock-release-0.1.0.txt", "serverdock-release-0.1.0.txt.sig"} {
		if fi, _ := os.Stat(h.p(instData + "/bin/" + f)); fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s mode %v", f, fi.Mode())
		}
	}
}

func TestServerEnvWrittenOnceNeverTouched(t *testing.T) {
	h := newHost(t)
	h.run(h.release("0.1.0", "0.1.0"))
	if h.read(instServerEnv) != serverEnvTemplate {
		t.Fatal("template not written")
	}
	if fi, _ := os.Stat(h.p(instServerEnv)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	mine := "SERVERDOCK_FLAGS=--panel-host panel.example.com\n"
	os.WriteFile(h.p(instServerEnv), []byte(mine), 0o640)
	os.Chmod(h.p(instServerEnv), 0o640)
	fi1, _ := os.Stat(h.p(instServerEnv))
	h.run(h.release("0.2.0", "0.1.0"))
	fi2, _ := os.Stat(h.p(instServerEnv))
	if h.read(instServerEnv) != mine || fi2.Mode().Perm() != 0o640 || !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Fatalf("server.env was touched: %q %v %v %v", h.read(instServerEnv), fi2.Mode(), fi1.ModTime(), fi2.ModTime())
	}
}

func TestDropInsUntouched(t *testing.T) {
	h := newHost(t)
	d := h.p(instDropIns)
	os.MkdirAll(d, 0o755)
	os.WriteFile(d+"/override.conf", []byte("[Service]\nMemoryMax=1G\n"), 0o644)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(d+"/override.conf", old, old)
	h.run(h.release("0.1.0", "0.1.0"))
	h.run(h.release("0.2.0", "0.1.0"))
	fi, err := os.Stat(d + "/override.conf")
	if err != nil || !fi.ModTime().Equal(old) || h.read(instDropIns+"/override.conf") != "[Service]\nMemoryMax=1G\n" {
		t.Fatal("a drop-in was touched")
	}
	ents, _ := os.ReadDir(d)
	if len(ents) != 1 {
		t.Fatalf("drop-in directory changed: %v", ents)
	}
}

func TestSweepRemovesOnlyM7aLeftovers(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	bin := h.p(instData + "/bin")
	mk := func(p string) { os.WriteFile(p, []byte("x"), 0o600) }
	mk(bin + "/.serverdock.new.aaaa")
	mk(bin + "/serverdock.new")  // M7b's name: kept
	mk(bin + "/serverdock.prev") // M7b's name: kept
	mk(bin + "/other")
	oldStage := h.p(instVarLib + "/" + instStagePrefix + "OLD")
	newStage := h.p(instVarLib + "/" + instStagePrefix + "NEW")
	os.MkdirAll(oldStage, 0o700)
	os.MkdirAll(newStage, 0o700)
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(oldStage, old, old)
	os.MkdirAll(h.p(instVarLib+"/unrelated"), 0o755)
	os.MkdirAll(h.p(instCLI+"/tmp.stale"), 0o700)
	os.Chtimes(h.p(instCLI+"/tmp.stale"), old, old)
	os.MkdirAll(h.p(instCLI+"/cache"), 0o700)
	o := h.release("0.2.0", "0.1.0")
	h.env.Hook = func(step string) error {
		if step == "sweep" { // this run's own staging directory is never swept (Go removes it at the end)
			if _, err := os.Lstat(o.Stage); err != nil {
				t.Errorf("the sweep removed this run's own staging directory: %v", err)
			}
		}
		return nil
	}
	h.run(o)
	for _, gone := range []string{bin + "/.serverdock.new.aaaa", oldStage, h.p(instCLI + "/tmp.stale")} {
		if _, err := os.Lstat(gone); err == nil {
			t.Fatalf("%s should have been swept", gone)
		}
	}
	for _, kept := range []string{bin + "/serverdock.new", bin + "/serverdock.prev", bin + "/other", newStage, h.p(instVarLib + "/unrelated"), h.p(instCLI + "/cache")} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("%s must be kept: %v", kept, err)
		}
	}
}

func TestKilledAfterEachStepThenRerunConverges(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		clean := newHost(t)
		if upgrade {
			clean.installed("0.1.0", "0.1.0")
		}
		if code, out := clean.run(clean.release("0.2.0", "0.1.0")); code != 0 || !strings.Contains(out, "is running") {
			t.Fatalf("clean run: %d %s", code, out)
		}
		want := normalizeRoot(clean.snapshot(), clean.root)
		for _, step := range installSteps {
			t.Run(fmt.Sprintf("upgrade=%v/%s", upgrade, step), func(t *testing.T) {
				h := newHost(t)
				if upgrade {
					h.installed("0.1.0", "0.1.0")
				}
				o := h.release("0.2.0", "0.1.0")
				h.env.Hook = func(s string) error {
					if s == step {
						return killedError{step: s}
					}
					return nil
				}
				if code, out := h.run(o); code != 1 || !strings.Contains(out, "ended after step "+step) {
					t.Fatalf("the kill did not stop the run: %d %s", code, out)
				}
				h.env.Hook = nil
				o = h.release("0.2.0", "0.1.0") // the re-run command stages the release again
				code, out := h.run(o)
				if code != 0 || !strings.Contains(out, "is running") {
					t.Fatalf("the re-run did not finish: %d %s", code, out)
				}
				if !upgrade {
					// No database means the server never ran: a fresh install whatever the binary answers.
					if !strings.Contains(out, "This run is: FRESH.") || strings.Contains(out, "REPAIR") || !strings.Contains(out, "First run") || !strings.Contains(out, "sudo cat /var/lib/serverdock/setup-token") {
						t.Fatalf("after a kill at %q the re-run is not finished as a fresh install with the first-run text:\n%s", step, out)
					}
				}
				if got := normalizeRoot(h.snapshot(), h.root); got != want {
					t.Fatalf("after a kill at %q the re-run did not converge:\n--- clean\n%s\n--- re-run\n%s", step, want, got)
				}
			})
		}
	}
}

var keyNameRe = regexp.MustCompile(`[0-9a-f]{16}\.pem`)

func normalizeRoot(s, root string) string {
	return keyNameRe.ReplaceAllString(strings.ReplaceAll(s, root, ""), "<id>.pem")
}

func TestSecondInstallerRefusedByLock(t *testing.T) {
	h := newHost(t)
	unlock, ref := h.env.acquireLock()
	if ref != nil {
		t.Fatal(ref)
	}
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "Another ServerDock install") || h.exists(instEtc) {
		t.Fatalf("%d %s", code, out)
	}
	unlock()
	if code, _ = h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("after release: %d", code)
	}
}

func TestSelfUpdateCapabilityRefusesUpgrade(t *testing.T) {
	h := newHost(t)
	h.installed("0.1.0", "0.1.0", "self-update")
	code, out := h.run(h.release("0.2.0", "0.1.0"))
	if code == 0 || !strings.Contains(out, "serverdock update") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestUpdateJSONTrialOrRollingBackRefusesEveryMode(t *testing.T) {
	for _, phase := range []string{"trial", "rolling_back"} {
		modes := map[string]func(h *fakeHost) installOpts{
			"upgrade":   func(h *fakeHost) installOpts { return h.release("0.2.0", "0.1.0") },
			"repair":    func(h *fakeHost) installOpts { return h.release("0.1.0", "0.1.0") },
			"downgrade": func(h *fakeHost) installOpts { o := h.release("0.0.9", "0.0.1"); o.DowngradeTo = "0.0.9"; return o },
			"over-data": func(h *fakeHost) installOpts {
				os.Remove(h.p(instData + "/bin/serverdock"))
				return h.release("0.2.0", "0.1.0")
			},
		}
		for name, mk := range modes {
			h := newHost(t)
			h.installed("0.1.0", "0.1.0")
			os.WriteFile(h.p(instData+"/update.json"), []byte(`{"phase":"`+phase+`"}`), 0o600)
			o := mk(h)
			o.Reinstall, o.AllowBelowFloor = true, true
			before := h.snapshot()
			if code, out := h.run(o); code == 0 || !strings.Contains(out, "update is under way") || h.snapshot() != before {
				t.Fatalf("%s/%s: %d %s", phase, name, code, out)
			}
		}
	}
	// A fresh install has no update.json and is not affected.
	h := newHost(t)
	if code, _ := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatal(code)
	}
}

// ---- the unit and the wrapper ----

func TestUnitMatchesDoctorsExpectations(t *testing.T) {
	vals := map[string][]string{}
	for _, l := range strings.Split(unitText("docker"), "\n") {
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "[") {
			continue
		}
		k, v, _ := strings.Cut(l, "=")
		vals[k] = append(vals[k], v)
	}
	norm := func(k, v string) string {
		switch k {
		case "MemoryHigh":
			return "268435456"
		case "MemoryMax":
			return "402653184"
		case "SystemCallErrorNumber":
			return map[string]string{"EPERM": "1"}[v]
		case "ExecPaths":
			return strings.TrimSuffix(v, "/")
		case "AmbientCapabilities", "CapabilityBoundingSet":
			return strings.ToLower(strings.TrimPrefix(v, "CAP_")[:0] + v)
		}
		return v
	}
	sortedWords := func(s string) string { f := strings.Fields(s); sortStrings(f); return strings.Join(f, " ") }
	for _, kv := range checks.UnitWanted() {
		got, ok := vals[kv[0]]
		if !ok {
			t.Errorf("the unit has no %s=, doctor expects %q", kv[0], kv[1])
			continue
		}
		g := norm(kv[0], got[0])
		if kv[0] == "RestrictAddressFamilies" {
			g, kv[1] = sortedWords(g), sortedWords(kv[1])
		}
		if g != kv[1] {
			t.Errorf("%s=%s in the unit, doctor expects %s", kv[0], g, kv[1])
		}
	}
	if vals["Group"][0] != "serverdock" {
		t.Error("the unit must keep Group=serverdock")
	}
	if !strings.HasPrefix(unitText("docker"), unitHeader+"\n") {
		t.Error("the unit lacks our header")
	}
}

func sortStrings(s []string) {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
}

func TestUnitGroupOnlyFromTheDockerCheck(t *testing.T) {
	// C1: the group comes from a non-empty, valid Report.DockerGroup; never a default "docker".
	for _, tc := range []struct {
		group string
		ok    bool
	}{{"dockerx", true}, {"docker", true}, {"", false}, {"sudo", false}, {"root", false}, {"wheel", false}, {"adm", false}, {"bad group", false}, {"x\nExecStartPre=/bin/sh", false}, {"Docker", false}} {
		h := newHost(t)
		h.reports = []*checks.Report{okReport(tc.group)}
		code, out := h.run(h.release("0.1.0", "0.1.0"))
		if tc.ok {
			if !strings.Contains(h.read(instUnit), "\nSupplementaryGroups="+tc.group+"\n") {
				t.Errorf("group %q: unit %s", tc.group, h.read(instUnit))
			}
			continue
		}
		if code == 0 || h.exists(instUnit) || h.exists(instData) || strings.Contains(out, "installed") {
			t.Errorf("group %q: code %d, unit written=%v\n%s", tc.group, code, h.exists(instUnit), out)
		}
	}
}

func TestChecksRunAgainBeforeTheUnitIsWritten(t *testing.T) {
	// C2: Docker not there yet (exit 10): nothing is written. After Docker is installed
	// the same command runs the checks again, and again right before the unit is written.
	h := newHost(t)
	h.reports = []*checks.Report{{Format: 1, Mode: checks.ModeInstall, Exit: checks.ExitDocker}}
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != checks.ExitDocker || h.exists(instUnit) || h.exists(instEtc) || h.exists(instData) {
		t.Fatalf("exit 10 must stop before anything is written: %d\n%s", code, out)
	}
	h.reports, h.checkCalls = []*checks.Report{okReport("docker")}, 0
	if code, _ = h.run(h.release("0.1.0", "0.1.0")); code != 0 || !h.exists(instUnit) {
		t.Fatalf("after Docker: %d", code)
	}
	if h.checkCalls != 2 {
		t.Fatalf("the checks ran %d times, want once at the guards and once before the unit", h.checkCalls)
	}
	// If the answer changes between the guards and the unit (Docker went away), no unit is written.
	h2 := newHost(t)
	h2.reports = []*checks.Report{okReport("docker"), {Format: 1, Mode: checks.ModeInstall, Exit: checks.ExitDocker}}
	code, out = h2.run(h2.release("0.1.0", "0.1.0"))
	if code == 0 || h2.exists(instUnit) || !strings.Contains(out, "The service is stopped") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestWrapperTemplateIsPOSIXAndSmall(t *testing.T) {
	lines := strings.Count(wrapperScript, "\n")
	if lines > 80 {
		t.Fatalf("the wrapper has %d lines, the limit is 80", lines)
	}
	if !strings.HasPrefix(wrapperScript, "#!/bin/sh\n") || strings.Contains(wrapperScript, "SD_") || strings.Contains(wrapperScript, "bash") {
		t.Fatal("the wrapper must be plain sh with no SD_* override")
	}
	if !strings.Contains(wrapperScript, "\nPATH=/usr/sbin:/usr/bin:/sbin:/bin\n") || strings.Index(wrapperScript, "PATH=") > strings.Index(wrapperScript, "DATA=") {
		t.Fatal("the fixed PATH must be set first")
	}
	// The installer writes it executable and root-owned at the path the docs name.
	h := newHost(t)
	h.run(h.release("0.1.0", "0.1.0"))
	fi, err := os.Stat(h.p(instWrapper))
	if err != nil || fi.Mode().Perm() != 0o755 || h.read(instWrapper) != wrapperScript {
		t.Fatalf("wrapper: %v %v", fi, err)
	}
}

// The step "restart-issued" is reported once, after the last step of the write order, when systemd has accepted
// the restart and before the wait says the service is running (the install end-to-end job cuts a run there).
func TestRestartIssuedIsReportedAfterTheLastStepAndBeforeTheWait(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		h := newHost(t)
		if upgrade {
			h.installed("0.1.0", "0.1.0")
		}
		var seen []string
		h.env.Hook = func(s string) error { seen = append(seen, s); return nil }
		if code, out := h.run(h.release("0.2.0", "0.1.0")); code != 0 || !strings.Contains(out, "is running") {
			t.Fatalf("upgrade=%v: %d %s", upgrade, code, out)
		}
		want := installsteps.All()
		if strings.Join(seen, ",") != strings.Join(want, ",") {
			t.Fatalf("upgrade=%v: the hook saw %v, want %v", upgrade, seen, want)
		}
	}
	// A hook that stops the run at restart-issued ends it with exit 1, before the success text.
	h := newHost(t)
	h.env.Hook = func(s string) error {
		if s == installsteps.RestartIssued {
			return killedError{step: s}
		}
		return nil
	}
	code, out := h.run(h.release("0.2.0", "0.1.0"))
	if code != 1 || !strings.Contains(out, "ended after step restart-issued") || strings.Contains(out, "is installed and running") {
		t.Fatalf("%d %s", code, out)
	}
}

// On a kernel that can restrict unprivileged user namespaces (the sysctl exists), the
// install writes the BuildKit AppArmor profile and loads it; a load that fails is
// said and does not fail the install; elsewhere nothing is written.
func TestInstallWritesAndLoadsTheBuildKitAppArmorProfile(t *testing.T) {
	for _, c := range []struct {
		name            string
		sysctl, failRun bool
	}{{"restricting kernel", true, false}, {"parser fails", true, true}, {"no such sysctl", false, false}} {
		t.Run(c.name, func(t *testing.T) {
			h := newHost(t)
			os.MkdirAll(h.p("/etc/apparmor.d"), 0o755)
			if c.sysctl {
				os.MkdirAll(h.p("/proc/sys/kernel"), 0o755)
				os.WriteFile(h.p(build.UserNSRestrictSysctl), []byte("1\n"), 0o644)
			}
			if c.failRun {
				h.failCalls = append(h.failCalls, "apparmor_parser")
			}
			code, out := h.run(h.release("0.2.0", "0.1.0"))
			if code != 0 {
				t.Fatalf("%d %s", code, out)
			}
			b, err := os.ReadFile(h.p(build.AppArmorProfilePath))
			loaded := strings.Contains(strings.Join(h.calls, "\n"), "apparmor_parser -r "+h.p(build.AppArmorProfilePath))
			if !c.sysctl {
				if err == nil || loaded {
					t.Fatalf("written or loaded without the sysctl: %v %v", err, loaded)
				}
				return
			}
			if err != nil || string(b) != build.AppArmorProfileText || !loaded {
				t.Fatalf("profile %q %v loaded=%v", b, err, loaded)
			}
			if c.failRun != strings.Contains(out, "sudo apparmor_parser -r "+build.AppArmorProfilePath) {
				t.Fatalf("failRun=%v but the output is:\n%s", c.failRun, out)
			}
			if !c.failRun != strings.Contains(out, "aa-exec") || !c.failRun != strings.Contains(out, "kernel.apparmor_restrict_unconfined=1") {
				t.Fatalf("the local-user note: failRun=%v, output:\n%s", c.failRun, out)
			}
		})
	}
}

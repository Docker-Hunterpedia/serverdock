package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// upFix is a fake release server (HTTPS, a local test certificate) and a fake new program.
type upFix struct {
	t    *testing.T
	h    *fakeHost
	srv  *httptest.Server
	base string

	mu    sync.Mutex
	files map[string][]byte // URL path -> body
	reqs  []string
	// binary overrides
	endless string // a path that streams for ever

	ran      [][]string // args RunNew was given
	ranStage []string
	runCode  int
	onRun    func(path string, args []string)
}

func newUpFix(t *testing.T, h *fakeHost) *upFix {
	t.Helper()
	f := &upFix{t: t, h: h, files: map[string][]byte{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.base = f.srv.URL + "/releases"
	h.env.Life = lifeHooks{
		HTTP:      f.srv.Client(),
		Floor:     "0.0.0",
		FreeSpace: func(string) (uint64, uint64, error) { return 1 << 40, 1, nil },
		RunNew: func(ctx context.Context, path string, args []string, out io.Writer) (int, error) {
			f.mu.Lock()
			f.ran = append(f.ran, args)
			f.ranStage = append(f.ranStage, path)
			f.mu.Unlock()
			if f.onRun != nil {
				f.onRun(path, args)
			}
			return f.runCode, nil
		},
	}
	return f
}

func (f *upFix) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r.URL.Path)
	body, ok := f.files[r.URL.Path]
	endless := f.endless
	f.mu.Unlock()
	if r.URL.Path == endless {
		buf := bytes.Repeat([]byte("x"), 32<<10)
		for {
			if _, err := w.Write(buf); err != nil {
				return
			}
		}
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Write(body)
}

func (f *upFix) requested(sub string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if strings.Contains(r, sub) {
			n++
		}
	}
	return n
}

// publish makes release ver (floor flr) available under "latest" and under "v<ver>", signed by key.
func (f *upFix) publish(ver, flr string, key releasetest.Key, caps ...string) (bin []byte) {
	f.t.Helper()
	bin = []byte(fmt.Sprintf("FAKE %s %s %s\n%s\n", ver, flr, strings.Join(caps, ","), strings.Repeat("y", 300)))
	sum := sha256.Sum256(bin)
	m := release.Manifest{Version: ver, Floor: flr, Files: []release.File{{Name: release.NameAMD64, OS: "linux", Arch: "amd64", Size: int64(len(bin)), SHA256: hex.EncodeToString(sum[:])}}}
	mb, err := m.Marshal()
	if err != nil {
		f.t.Fatal(err)
	}
	sig := key.Sign(f.t, mb)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, dir := range []string{"/releases/latest/download/", "/releases/download/v" + ver + "/"} {
		f.files[dir+"serverdock-release.txt"] = mb
		f.files[dir+"serverdock-release.txt.sig"] = sig
		f.files[dir+release.NameAMD64] = bin
	}
	return bin
}

func (h *fakeHost) completeAt(ver, flr string, caps ...string) {
	h.t.Helper()
	h.installed(ver, flr, caps...)
	os.Remove(h.p(instData + "/" + lifecycleFileName))
	h.active, h.enabled = true, true
}

func (h *fakeHost) upgrade(o upgradeOpts) (int, string) {
	h.t.Helper()
	h.out.Reset()
	code := runUpgrade(context.Background(), h.env, o)
	return code, h.out.String()
}

func TestUpgradeVerifiesWithInstalledKeysBeforeRunningNew(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", releasetest.NewKey(t)) // signed by a key nobody trusts
	before := h.snapshot()
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 1 || !strings.Contains(out, "could not be verified") || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("%d\n%s", code, out)
	}
	if len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 || h.snapshot() != before {
		t.Fatalf("the new program must not be fetched or run: ran=%v", f.ran)
	}
}

func TestUpgradeRefusesARetiredSigner(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	// The retired file is written with spaces, tabs and a CR: it must still match.
	os.WriteFile(h.p(instRetired), []byte("\n \t"+h.keys.Keys[0].ID+" \r\n"), 0o644)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 1 || !strings.Contains(out, "retired") || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestVerifyManifestCommandRefusesARetiredKey(t *testing.T) {
	e := newVM(t, "0.1.0", "0.1.0")
	old := retiredListPath
	retiredListPath = filepath.Join(t.TempDir(), "retired")
	t.Cleanup(func() { retiredListPath = old })
	if code, _, errs := e.run(e.base()...); code != 0 {
		t.Fatalf("no retired list: %d %s", code, errs)
	}
	ks, _ := e.keys()
	os.WriteFile(retiredListPath, []byte("  "+ks.Keys[0].ID+"\t\r\n\n"), 0o644)
	code, _, errs := e.run(e.base()...)
	if code != 1 || !strings.Contains(errs, "retired") {
		t.Fatalf("%d %s", code, errs)
	}
}

func TestReadRetiredFileNormalisesLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "retired")
	os.WriteFile(p, []byte(" aaaaaaaaaaaaaaaa \r\n\n\t\nbb bbbbbbbbbbbbbb\t\n"), 0o644)
	got, err := readRetiredFile(p)
	if err != nil || len(got) != 2 || !got["aaaaaaaaaaaaaaaa"] || !got["bbbbbbbbbbbbbbbb"] {
		t.Fatalf("%v %v", got, err)
	}
}

func TestUpgradeLatestResolvesFromManifest(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 0 || len(f.ran) != 1 {
		t.Fatalf("%d\n%s", code, out)
	}
	if f.requested("/releases/latest/download/serverdock-release.txt.sig") != 1 || f.requested("/releases/download/") != 0 {
		t.Fatalf("latest must come from /latest/download/: %v", f.reqs)
	}
	args := strings.Join(f.ran[0], " ")
	if !strings.HasPrefix(args, "install --stage ") || !strings.Contains(args, "--manifest ") || !strings.Contains(args, "--yes") {
		t.Fatalf("args: %s", args)
	}
	// A named version comes from /download/vV/, and the manifest must be for that version.
	f.publish("0.3.0", "0.1.0", h.key)
	f.mu.Lock()
	f.reqs = nil
	f.files["/releases/download/v0.2.5/serverdock-release.txt"] = f.files["/releases/download/v0.3.0/serverdock-release.txt"]
	f.files["/releases/download/v0.2.5/serverdock-release.txt.sig"] = f.files["/releases/download/v0.3.0/serverdock-release.txt.sig"]
	f.mu.Unlock()
	code, out = h.upgrade(upgradeOpts{BaseURL: f.base, Version: "0.2.5", Yes: true})
	if code != 1 || !strings.Contains(out, "you asked for 0.2.5") {
		t.Fatalf("a manifest for another version: %d\n%s", code, out)
	}
	if code, out = h.upgrade(upgradeOpts{BaseURL: f.base, Version: "0.3.0", Yes: true}); code != 0 || f.requested("/releases/download/v0.3.0/serverdock-linux-amd64") != 1 {
		t.Fatalf("%d\n%s\n%v", code, out, f.reqs)
	}
}

func TestUpgradeSameVersionSaysAlreadyInstalledOnlyWhenComplete(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.1.0", h.key)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 0 || !strings.Contains(out, "already installed") || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 {
		t.Fatalf("complete: %d\n%s", code, out)
	}
	h.active = false // not complete: it is repaired
	code, out = h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 0 || strings.Contains(out, "is already installed and complete") || len(f.ran) != 1 || !strings.Contains(out, "not complete") {
		t.Fatalf("incomplete: %d\n%s", code, out)
	}
}

func TestUpgradeReinstallRepairsSameVersion(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.1.0", h.key)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Reinstall: true, Yes: true})
	if code != 0 || len(f.ran) != 1 || !strings.Contains(strings.Join(f.ran[0], " "), "--reinstall") {
		t.Fatalf("%d\n%s\n%v", code, out, f.ran)
	}
}

func TestUpgradeBelowFloorRefusedUnlessAllowed(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.3.0", "0.2.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.1.0", h.key)
	h.env.Life.Floor = "0.2.0"
	// --downgrade-to names the target, and it is still below the installed floor.
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, DowngradeTo: "0.1.0", Yes: true})
	if code != 1 || !strings.Contains(out, "below the security floor") || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	code, out = h.upgrade(upgradeOpts{BaseURL: f.base, DowngradeTo: "0.1.0", AllowBelowFloor: true, Yes: true})
	if code != 0 || len(f.ran) != 1 || !strings.Contains(strings.Join(f.ran[0], " "), "--allow-below-floor") {
		t.Fatalf("%d\n%s", code, out)
	}
	// An older release without consent is refused before anything is downloaded.
	f.ran = nil
	h.env.Life.Floor = "0.0.0"
	os.WriteFile(h.p(instFloor), []byte("0.0.0\n"), 0o644)
	if code, out = h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 1 || !strings.Contains(out, "--downgrade-to 0.1.0") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeRefusesBeforeDownloadWhenSpaceIsShort(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	bin := f.publish("0.2.0", "0.1.0", h.key)
	h.env.Life.FreeSpace = func(string) (uint64, uint64, error) { return uint64(len(bin)*2 + 100), 1, nil } // less than 2.5 x
	before := h.snapshot()
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 1 || !strings.Contains(out, "Not enough free space") || f.requested(release.NameAMD64) != 0 || len(f.ran) != 0 || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeSpaceCheckCountsDatabase(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	bin := f.publish("0.2.0", "0.1.0", h.key)
	os.WriteFile(h.p(instData+"/serverdock.db"), make([]byte, 5000), 0o600)
	os.WriteFile(h.p(instData+"/serverdock.db-wal"), make([]byte, 700), 0o600)
	need := uint64((len(bin)*5+1)/2 + 5000 + 700)
	h.env.Life.FreeSpace = func(string) (uint64, uint64, error) { return need - 1, 1, nil }
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 1 || !strings.Contains(out, "Not enough free space") || f.requested(release.NameAMD64) != 0 {
		t.Fatalf("one byte short: %d\n%s", code, out)
	}
	h.env.Life.FreeSpace = func(string) (uint64, uint64, error) { return need, 1, nil }
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 0 {
		t.Fatalf("exactly enough: %d\n%s", code, out)
	}
	// Another file system for DATA is checked as well.
	h.env.Life.FreeSpace = func(p string) (uint64, uint64, error) {
		if strings.HasSuffix(p, instData) {
			return 10, 2, nil
		}
		return need, 1, nil
	}
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 1 || !strings.Contains(out, "Not enough free space on the file system of "+instData) {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeDownloadCaps(t *testing.T) {
	// Each download stops at its cap + 1: a source that never ends is refused, not read for ever.
	for _, which := range []string{"manifest", "sig", "binary"} {
		t.Run(which, func(t *testing.T) {
			h := newHost(t)
			h.completeAt("0.1.0", "0.1.0")
			f := newUpFix(t, h)
			f.publish("0.2.0", "0.1.0", h.key)
			name := map[string]string{"manifest": "serverdock-release.txt", "sig": "serverdock-release.txt.sig", "binary": release.NameAMD64}[which]
			f.mu.Lock()
			f.endless = "/releases/latest/download/" + name
			f.mu.Unlock()
			code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
			if code != 1 || !strings.Contains(out, "larger than") || len(f.ran) != 0 {
				t.Fatalf("%d\n%s", code, out)
			}
		})
	}
	// A binary one byte longer than the manifest says, and one that is cut short.
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	bin := f.publish("0.2.0", "0.1.0", h.key)
	f.mu.Lock()
	f.files["/releases/latest/download/"+release.NameAMD64] = append(append([]byte(nil), bin...), 'z')
	f.mu.Unlock()
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 1 || !strings.Contains(out, "larger than") {
		t.Fatalf("%d\n%s", code, out)
	}
	f.mu.Lock()
	f.files["/releases/latest/download/"+release.NameAMD64] = bin[:len(bin)-1]
	f.mu.Unlock()
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 1 || !strings.Contains(out, "cut off") || len(f.ran) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	// Wrong bytes of the right size.
	wrong := append([]byte(nil), bin...)
	wrong[0] = 'G'
	f.mu.Lock()
	f.files["/releases/latest/download/"+release.NameAMD64] = wrong
	f.mu.Unlock()
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 1 || !strings.Contains(out, "SHA-256") || len(f.ran) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeRefusesHTTPSToHTTPRedirect(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	var hits int
	var mu sync.Mutex
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Write([]byte("x"))
	}))
	defer plain.Close()
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/serverdock-release.txt", http.StatusFound)
	}))
	defer redir.Close()
	h.env.Life.HTTP = redir.Client()
	code, out := h.upgrade(upgradeOpts{BaseURL: redir.URL + "/releases", Yes: true})
	mu.Lock()
	defer mu.Unlock()
	if code != 1 || !strings.Contains(out, "https to http") || hits != 0 || len(f.ran) != 0 {
		t.Fatalf("%d hits=%d\n%s", code, hits, out)
	}
}

func TestUpgradeStagesUnderVarLib(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	bin := f.publish("0.2.0", "0.1.0", h.key)
	var staged string
	f.onRun = func(path string, args []string) {
		staged = filepath.Dir(path)
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, bin) {
			t.Errorf("the staged program: %v", err)
		}
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o700 {
			t.Errorf("mode %v", st.Mode())
		}
		for _, n := range []string{"serverdock-release.txt", "serverdock-release.txt.sig"} {
			if _, err := os.Stat(filepath.Join(staged, n)); err != nil {
				t.Errorf("%s not staged: %v", n, err)
			}
		}
	}
	if code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if filepath.Dir(staged) != h.p(instVarLib) || !strings.HasPrefix(filepath.Base(staged), instStagePrefix) {
		t.Fatalf("staged in %s", staged)
	}
	if _, err := os.Lstat(staged); err == nil {
		t.Fatal("the staging directory was not removed")
	}
	// A refusal removes it too.
	f.publish("0.2.0", "0.1.0", releasetest.NewKey(t))
	h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	ents, _ := os.ReadDir(h.p(instVarLib))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), instStagePrefix) && e.Name() != instStagePrefix+"cur" {
			t.Errorf("left behind: %s", e.Name())
		}
	}
}

func TestUpgradeBaseURLHTTPSOrLoopbackOnly(t *testing.T) {
	good := []string{"https://example.com/releases", "https://example.com/a/b/", "http://localhost:8080/releases", "http://127.0.0.1:9/r", "http://[::1]:9/r", "https://127.0.0.1/r"}
	bad := []string{"http://example.com/releases", "http://127.0.0.1.evil.com/r", "http://localhost.evil.com/r", "ftp://example.com/r", "file:///etc/passwd",
		"https://user:pw@example.com/r", "https://user@example.com/r", "https://example.com/r?x=1", "https://example.com/r#f", "https://", "example.com/r", "http://10.0.0.1/r", "//example.com/r"}
	for _, s := range good {
		if _, err := validateBaseURL(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range bad {
		_, err := validateBaseURL(s)
		if err == nil {
			t.Errorf("%q was accepted", s)
		} else if strings.Contains(err.Error(), "pw@") || strings.Contains(err.Error(), "pw:") {
			t.Errorf("the error repeats a password: %v", err)
		}
	}
	if u, _ := validateBaseURL(""); u != "https://github.com/Docker-Hunterpedia/serverdock/releases" {
		t.Errorf("default %q", u)
	}
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	before := h.snapshot()
	if code, out := h.upgrade(upgradeOpts{BaseURL: "http://example.com/r", Yes: true}); code != 2 || !strings.Contains(out, "Nothing was changed") || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
	// Plain http on loopback works end to end.
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	plain := httptest.NewServer(http.HandlerFunc(f.serve))
	defer plain.Close()
	h.env.Life.HTTP = plain.Client()
	if code, out := h.upgrade(upgradeOpts{BaseURL: plain.URL + "/releases", Yes: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeHandsOverToUpdateWithSelfUpdate(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0", "self-update")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	before := h.snapshot()
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 1 || !strings.Contains(out, "sudo serverdock update") || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUpgradeMustRunAsRoot(t *testing.T) {
	h := newHost(t)
	h.env.EUID = h.env.RootUID + 1
	if code, out := h.upgrade(upgradeOpts{}); code != 1 || !strings.Contains(out, "must run as root") {
		t.Fatalf("%d\n%s", code, out)
	}
}

// The whole path on the fake root: the old program verifies, downloads and stages; the
// new program's install does the rest.
func TestUpgradeThenInstallEndToEnd(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	f.onRun = func(path string, args []string) {
		o := installOpts{Stage: args[2], Manifest: args[4], Sig: args[6], Yes: true}
		h.env.Version, h.env.SelfPath = "0.2.0", path
		var sub bytes.Buffer
		old := h.env.Out
		h.env.Out = &sub
		code := runInstall(context.Background(), h.env, o)
		h.env.Out = old
		f.runCode = code
		fmt.Fprint(old, sub.String())
	}
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 0 || !strings.Contains(out, "upgraded from 0.1.0 to 0.2.0") {
		t.Fatalf("%d\n%s", code, out)
	}
	if got := h.read(instData + "/bin/serverdock"); !strings.HasPrefix(got, "FAKE 0.2.0") {
		t.Fatalf("installed: %q", got[:20])
	}
	if h.exists(instData + "/bin/serverdock-release-0.1.0.txt") {
		t.Fatal("old manifest pair was not removed")
	}
}

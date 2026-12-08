package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

const (
	vmInstallHash = "7d4e3b2a1f0e9d8c7b6a59483726150f4e3d2c1b0a99887766554433221100ff"
	vmBinHash     = "2dc9e58454a2134275c7f12f9c708e44d5081b7a20681e51bae2037e0eb8c84a"
)

func vmManifest(version, floor string) string {
	return "serverdock-release-manifest 1\nversion " + version + "\nfloor " + floor + "\n" +
		"file serverdock-linux-amd64 linux amd64 56664224 " + vmBinHash + "\n" +
		"file serverdock-linux-arm64 linux arm64 55000000 " + vmBinHash + "\n" +
		"file install.sh any any 9000 " + vmInstallHash + "\n"
}

type vmEnv struct {
	dir      string
	manifest string
	sig      string
	keys     func() (*release.KeySet, error)
	key      releasetest.Key
}

func newVM(t *testing.T, version, floorLine string) *vmEnv {
	t.Helper()
	k, next := releasetest.NewKey(t), releasetest.NewKey(t)
	ks, err := release.NewKeySet(k.PublicPEM, next.PublicPEM)
	if err != nil {
		t.Fatal(err)
	}
	e := &vmEnv{dir: t.TempDir(), key: k, keys: func() (*release.KeySet, error) { return ks, nil }}
	e.manifest, e.sig = filepath.Join(e.dir, "m.txt"), filepath.Join(e.dir, "m.sig")
	m := []byte(vmManifest(version, floorLine))
	os.WriteFile(e.manifest, m, 0o644)
	os.WriteFile(e.sig, k.Sign(t, m), 0o644)
	return e
}

func (e *vmEnv) run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := verifyManifestMain(args, &out, &errb, e.keys)
	return code, out.String(), errb.String()
}

func (e *vmEnv) base(extra ...string) []string {
	return append([]string{"--manifest", e.manifest, "--sig", e.sig, "--version", "0.1.0", "--os", "linux", "--arch", "amd64"}, extra...)
}

func setFloor(t *testing.T, v string) {
	old := floor
	floor = v
	t.Cleanup(func() { floor = old })
}

func TestVerifyManifestCommandChecksVersionOSArchHash(t *testing.T) {
	setFloor(t, "0.1.0")
	e := newVM(t, "0.1.0", "0.1.0")
	idRe := regexp.MustCompile(`^[0-9a-f]{16}\n$`)

	// Good: prints the key id, and only that.
	if code, out, errb := e.run(e.base()...); code != 0 || !idRe.MatchString(out) || errb != "" {
		t.Fatalf("good: exit %d out %q err %q", code, out, errb)
	}
	if code, out, _ := e.run(e.base("--file", "install.sh", "--sha256", vmInstallHash)...); code != 0 || !idRe.MatchString(out) {
		t.Fatalf("good with a file hash: %d %q", code, out)
	}
	if code, _, _ := e.run("--manifest", e.manifest, "--sig", e.sig, "--version", "0.1.0", "--os", "linux", "--arch", "arm64"); code != 0 {
		t.Fatalf("arm64: %d", code)
	}

	// Each check refuses, naming the reason.
	refused := []struct {
		name string
		args []string
		want string
	}{
		{"another version", []string{"--manifest", e.manifest, "--sig", e.sig, "--version", "0.2.0", "--os", "linux", "--arch", "amd64"}, "not 0.2.0"},
		{"a version with a leading v", []string{"--manifest", e.manifest, "--sig", e.sig, "--version", "v0.1.0", "--os", "linux", "--arch", "amd64"}, "not v0.1.0"},
		{"another os", []string{"--manifest", e.manifest, "--sig", e.sig, "--version", "0.1.0", "--os", "darwin", "--arch", "amd64"}, "no binary for darwin amd64"},
		{"another arch", []string{"--manifest", e.manifest, "--sig", e.sig, "--version", "0.1.0", "--os", "linux", "--arch", "riscv64"}, "no binary for linux riscv64"},
		{"a wrong file hash", e.base("--file", "install.sh", "--sha256", vmBinHash), "does not have the hash"},
		{"a file the manifest lacks", e.base("--file", "docker.asc", "--sha256", vmBinHash), "does not list"},
		{"a file name that is not an artifact", e.base("--file", "../etc/passwd", "--sha256", vmBinHash), "does not list"},
		{"an upper-case hash", e.base("--file", "install.sh", "--sha256", strings.ToUpper(vmInstallHash)), "does not have the hash"},
		{"a missing manifest", []string{"--manifest", filepath.Join(e.dir, "none"), "--sig", e.sig, "--version", "0.1.0", "--os", "linux", "--arch", "amd64"}, "no such file"},
	}
	for _, c := range refused {
		code, out, errb := e.run(c.args...)
		if code != 1 || out != "" || !strings.Contains(errb, c.want) {
			t.Errorf("%s: exit %d out %q err %q (want %q)", c.name, code, out, errb, c.want)
		}
	}

	// Usage errors are 2.
	for _, args := range [][]string{nil, {"--manifest", e.manifest}, e.base("--file", "install.sh"), e.base("--sha256", vmInstallHash), append(e.base(), "extra"), {"--nope"}} {
		if code, _, _ := e.run(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestVerifyManifestCommandRefusesBadFilesAndSignatures(t *testing.T) {
	setFloor(t, "0.1.0")
	e := newVM(t, "0.1.0", "0.1.0")
	good, _ := os.ReadFile(e.manifest)
	goodSig, _ := os.ReadFile(e.sig)
	try := func(name string, m, s []byte, want string) {
		t.Helper()
		os.WriteFile(e.manifest, m, 0o644)
		os.WriteFile(e.sig, s, 0o644)
		if code, out, errb := e.run(e.base()...); code != 1 || out != "" || !strings.Contains(errb, want) {
			t.Errorf("%s: exit %d out %q err %q (want %q)", name, code, out, errb, want)
		}
	}
	try("a changed manifest", bytes.Replace(good, []byte("56664224"), []byte("56664225"), 1), goodSig, "does not match any release key")
	try("a manifest over 16 KiB", append(bytes.Clone(good), bytes.Repeat([]byte("x"), release.MaxManifestSize)...), goodSig, "larger than")
	try("a signature over 80 bytes", good, append(bytes.Clone(goodSig), make([]byte, 20)...), "larger than")
	try("an empty signature", good, nil, "empty")
	try("a signature by another key", good, releasetest.NewKey(t).Sign(t, good), "does not match any release key")
	// A signed manifest in a format the parser refuses is refused after the signature: floor above version.
	bad := []byte(vmManifest("0.1.0", "0.1.0"))
	bad = bytes.Replace(bad, []byte("floor 0.1.0"), []byte("floor 0.3.0"), 1)
	try("a signed but malformed manifest", bad, e.key.Sign(t, bad), "above the version")

	// A link, a directory and a FIFO are not read.
	os.WriteFile(e.manifest, good, 0o644)
	os.WriteFile(e.sig, goodSig, 0o644)
	link := filepath.Join(e.dir, "link")
	os.Symlink(e.manifest, link)
	fifo := filepath.Join(e.dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"symbolic link": link, "directory": e.dir, "fifo": fifo} {
		if code, _, errb := e.run("--manifest", p, "--sig", e.sig, "--version", "0.1.0", "--os", "linux", "--arch", "amd64"); code != 1 {
			t.Errorf("%s accepted as the manifest: exit %d %s", name, code, errb)
		}
	}
}

func TestVerifyManifestCommandEnforcesItsFloor(t *testing.T) {
	e := newVM(t, "0.1.0", "0.1.0")
	setFloor(t, "0.2.0")
	code, _, errb := e.run(e.base()...)
	if code != 1 || !strings.Contains(errb, "below this binary's security floor 0.2.0") {
		t.Fatalf("a release below the floor: exit %d %s", code, errb)
	}
	if code, out, _ := e.run(e.base("--allow-below-floor")...); code != 0 || out == "" {
		t.Fatalf("--allow-below-floor: exit %d", code)
	}
	// A release at the floor, and a pre-release of it (which is below it).
	setFloor(t, "0.1.0")
	if code, _, _ := e.run(e.base()...); code != 0 {
		t.Fatalf("at the floor: %d", code)
	}
	setFloor(t, "0.1.0-rc.1")
	if code, _, _ := e.run(e.base()...); code != 0 {
		t.Fatalf("above a pre-release floor: %d", code)
	}
	// A floor that is not a version stops everything, closed (a bad -ldflags stamp).
	setFloor(t, "latest")
	if code, _, errb := e.run(e.base()...); code != 1 || !strings.Contains(errb, "not a version") {
		t.Fatalf("a bad floor stamp: %d %s", code, errb)
	}
}

func TestVerifyManifestCommandFailsClosedWithPlaceholderKeys(t *testing.T) {
	setFloor(t, "0.1.0")
	e := newVM(t, "0.1.0", "0.1.0")
	e.keys = func() (*release.KeySet, error) {
		return release.NewKeySet([]byte(release.PlaceholderMarker), []byte(release.PlaceholderMarker))
	}
	if code, out, errb := e.run(e.base()...); code != 1 || out != "" || !strings.Contains(errb, "no release keys") {
		t.Fatalf("exit %d out %q err %q", code, out, errb)
	}
	// Through run(): this test binary's embedded keys are the committed ones.
	var out, errb bytes.Buffer
	ks, _ := release.ProductionKeys()
	if code := run(append([]string{"verify-manifest"}, e.base()...), &out, &errb); ks.Usable() == (code != 0) && !ks.Usable() {
		t.Fatalf("run() with placeholder keys verified: exit %d", code)
	}
}

// ---- the floor stamp ----

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func buildTo(t *testing.T, root, out string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", append([]string{"build", "-trimpath", "-o", out}, append(args, "./cmd/serverdock")...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
}

func versionJSON(t *testing.T, bin string, env ...string) map[string]any {
	t.Helper()
	cmd := exec.Command(bin, "version", "--json")
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The floor in the binary and the floor line in the manifest come from one file,
// build/FLOOR (plan 0009 D3): the Makefile stamps the first with -ldflags and gives
// the second to the manifest generator.
func TestStampedFloorEqualsManifestFloor(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "build", "FLOOR"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(raw))
	if _, err := release.ParseSemVer(want); err != nil || string(raw) != want+"\n" {
		t.Fatalf("build/FLOOR must be one SemVer and a line feed: %q %v", raw, err)
	}
	// A development build is not stamped.
	if floor != "0.0.0" {
		t.Errorf("the default floor is %q, want 0.0.0 for an unstamped build", floor)
	}
	// What the Makefile hands to the compiler and to the manifest generator.
	if make, err := exec.LookPath("make"); err == nil {
		dry := func(target string) string {
			cmd := exec.Command(make, "-n", target, "VERSION=0.1.0")
			cmd.Dir = root
			b, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("make -n %s: %v\n%s", target, err, b)
			}
			return string(b)
		}
		if out := dry("build"); !strings.Contains(out, "-X main.floor="+want+" ") && !strings.Contains(out, "-X main.floor="+want+"\"") {
			t.Errorf("make build does not stamp the floor from build/FLOOR:\n%s", out)
		}
		if out := dry("release-manifest"); !strings.Contains(out, `--floor "`+want+`"`) {
			t.Errorf("make release-manifest does not pass the floor from build/FLOOR:\n%s", out)
		}
	}
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "serverdock")
	buildTo(t, root, bin, "-ldflags", "-s -w -X main.version=0.1.0 -X main.floor="+want)
	v := versionJSON(t, bin)
	if v["floor"] != want {
		t.Fatalf("the stamped floor is %v, build/FLOOR says %s", v["floor"], want)
	}
	// The manifest generated with the same file has the same floor.
	dir := t.TempDir()
	for _, n := range release.AllowedNames() {
		os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644)
	}
	mb, err := release.Generate("0.1.0", want, dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := release.ParseManifest(mb)
	if err != nil || m.Floor != v["floor"] {
		t.Fatalf("manifest floor %q, binary floor %v (%v)", m.Floor, v["floor"], err)
	}
}

// A release build has no way to take another key set; a binary built with -tags releasetestkeys
// does, so tests can run the real command (plan 0009 step 3).
func TestReleaseBuildEmbedsOnlyProductionKeyIDs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	const envName = "SERVERDOCK_RELEASE_TEST_KEYS"
	plain, err := os.ReadFile(testbin.Bin(t))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(plain, []byte(envName)) {
		t.Fatal("the normal build contains the test key override")
	}
	// The install end-to-end job's test hooks (plan 0009 step 11) are in the same test-only build.
	testHooks := []string{"/etc/serverdock-e2e/test-keys.pem", "/etc/serverdock-e2e/kill-after", "serverdock-e2e", "e2e_sleep"}
	for _, hook := range testHooks {
		if bytes.Contains(plain, []byte(hook)) {
			t.Fatalf("the normal build contains the test hook %q", hook)
		}
	}

	root := repoRoot(t)
	tagged := filepath.Join(t.TempDir(), "serverdock-testkeys")
	buildTo(t, root, tagged, "-tags", "releasetestkeys")
	raw, _ := os.ReadFile(tagged)
	if !bytes.Contains(raw, []byte(envName)) {
		t.Fatal("the releasetestkeys build lacks the override: the end-to-end check below proves nothing")
	}
	// The tagged build holds every test hook the end-to-end job relies on (and the check above is not vacuous).
	for _, hook := range testHooks[:2] {
		if !bytes.Contains(raw, []byte(hook)) {
			t.Fatalf("the releasetestkeys build lacks the test hook %q", hook)
		}
	}
	if !bytes.Contains(raw, []byte("e2e_sleep")) {
		t.Fatal("the releasetestkeys build lacks the e2e_sleep function")
	}

	k := releasetest.NewKey(t)
	dir := t.TempDir()
	m := []byte(vmManifest("0.1.0", "0.1.0"))
	mp, sp, kp := filepath.Join(dir, "m"), filepath.Join(dir, "m.sig"), filepath.Join(dir, "keys.pem")
	os.WriteFile(mp, m, 0o644)
	os.WriteFile(sp, k.Sign(t, m), 0o644)
	os.WriteFile(kp, k.PublicPEM, 0o644)
	args := []string{"verify-manifest", "--manifest", mp, "--sig", sp, "--version", "0.1.0", "--os", "linux", "--arch", "amd64"}
	run := func(bin string, env ...string) (string, string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), env...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		return out.String(), errb.String(), err
	}
	// The tagged build verifies with the throwaway key, and prints its id.
	pub, _ := release.ParsePublicKey(k.PublicPEM)
	id, _ := release.KeyID(pub)
	if out, errb, err := run(tagged, envName+"="+kp); err != nil || strings.TrimSpace(out) != id {
		t.Fatalf("tagged build with the test key: %v out %q err %q", err, out, errb)
	}
	// Without the variable the tagged build has only the committed (placeholder) keys.
	if _, errb, err := run(tagged); err == nil {
		t.Fatalf("the tagged build verified without a test key: %s", errb)
	}
	// The normal build ignores the variable.
	if out, errb, err := run(testbin.Bin(t), envName+"="+kp); err == nil {
		t.Fatalf("the normal build accepted a test key: %q %s", out, errb)
	}
}

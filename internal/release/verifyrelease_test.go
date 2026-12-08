package release

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	commitA = "1111111111111111111111111111111111111111"
	commitB = "2222222222222222222222222222222222222222"
)

// manifestFor writes the four artifacts and returns the manifest bytes for version v.
func manifestFor(t *testing.T, version string, tweak byte) []byte {
	t.Helper()
	dir := t.TempDir()
	writeArtifacts(t, dir)
	if tweak != 0 {
		os.WriteFile(filepath.Join(dir, NameInstaller), []byte{tweak}, 0o644)
	}
	b, err := Generate(version, "0.0.0", dir)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeGit answers like a clean clone at commit with a signed tag, unless a field says otherwise.
type fakeGit struct {
	tagType     string // "tag" or "commit"
	verifyErr   error
	tagCommit   string
	head        string
	status      string
	verifyCalls int
}

func (f *fakeGit) run(dir string, args ...string) (string, string, error) {
	switch args[0] {
	case "cat-file":
		return f.tagType + "\n", "", nil
	case "verify-tag":
		f.verifyCalls++
		return "", "gpg: Good signature from \"Maintainer\"\n", f.verifyErr
	case "rev-parse":
		if strings.HasPrefix(args[len(args)-1], "refs/tags/") {
			return f.tagCommit + "\n", "", nil
		}
		return f.head + "\n", "", nil
	case "status":
		return f.status, "", nil
	}
	return "", "", errors.New("unexpected git " + strings.Join(args, " "))
}

func okFake() *fakeGit { return &fakeGit{tagType: "tag", tagCommit: commitA, head: commitA} }

func input(t *testing.T, f *fakeGit) VerifyInput {
	m := manifestFor(t, "0.1.0-rc.1", 0)
	return VerifyInput{Repo: ".", Tag: "v0.1.0-rc.1", DraftCommit: commitA + "\n", DraftManifest: m, LocalManifest: append([]byte(nil), m...), Git: f.run}
}

// One changed byte in either manifest stops the release, wherever it is (a file's hash, the size,
// the floor line), and so does a manifest that is not the same length.
func TestReleaseVerifyDiffsManifests(t *testing.T) {
	f := okFake()
	in := input(t, f)
	if _, err := VerifyRelease(in); err != nil {
		t.Fatalf("identical manifests must pass: %v", err)
	}
	for i := range in.DraftManifest {
		// Flip each byte in turn to another valid-looking one: the check must never pass.
		l := append([]byte(nil), in.LocalManifest...)
		if l[i] == 'X' {
			l[i] = 'Y'
		} else {
			l[i] = 'X'
		}
		in2 := in
		in2.LocalManifest = l
		if _, err := VerifyRelease(in2); err == nil {
			t.Fatalf("a manifest that differs at byte %d passed", i)
		}
	}
	// A different build (one artifact differs) gives a different manifest, and the message names the line.
	in3 := in
	in3.LocalManifest = manifestFor(t, "0.1.0-rc.1", 'z')
	_, err := VerifyRelease(in3)
	if err == nil || !strings.Contains(err.Error(), "differ") || !strings.Contains(err.Error(), "line") || !strings.Contains(err.Error(), "do not sign") {
		t.Fatalf("a different build must stop with the line named: %v", err)
	}
	// A shorter or longer one.
	for _, l := range [][]byte{in.LocalManifest[:len(in.LocalManifest)-1], append(append([]byte(nil), in.LocalManifest...), '\n'), nil} {
		in4 := in
		in4.LocalManifest = l
		if _, err := VerifyRelease(in4); err == nil {
			t.Fatal("a manifest of another length passed")
		}
	}
	// Both manifests naming another version than the tag stop it too.
	in5 := input(t, f)
	in5.DraftManifest = manifestFor(t, "0.1.0", 0)
	in5.LocalManifest = in5.DraftManifest
	if _, err := VerifyRelease(in5); err == nil || !strings.Contains(err.Error(), "0.1.0") {
		t.Fatalf("a manifest of another version passed: %v", err)
	}
}

// The tag must verify, the draft must name the tag's commit, and the clone must be at it and clean.
// (git verify-tag is faked here; TestReleaseVerifyWithARealSignedTag runs the real git.)
func TestReleaseVerifyNeedsVerifiedTagAndSameCommit(t *testing.T) {
	type tc struct {
		name string
		edit func(f *fakeGit, in *VerifyInput)
		want string
	}
	for _, c := range []tc{
		{"verify-tag fails", func(f *fakeGit, in *VerifyInput) { f.verifyErr = errors.New("exit status 1") }, "verify-tag"},
		{"lightweight tag", func(f *fakeGit, in *VerifyInput) { f.tagType = "commit" }, "lightweight"},
		{"draft built another commit", func(f *fakeGit, in *VerifyInput) { in.DraftCommit = commitB }, "do not sign"},
		{"draft commit is not a commit id", func(f *fakeGit, in *VerifyInput) { in.DraftCommit = "main" }, "40 digit"},
		{"draft commit is empty", func(f *fakeGit, in *VerifyInput) { in.DraftCommit = "" }, "40 digit"},
		{"draft commit in capitals", func(f *fakeGit, in *VerifyInput) { in.DraftCommit = strings.Repeat("A", 40) }, "40 digit"},
		{"clone is at another commit", func(f *fakeGit, in *VerifyInput) { f.head = commitB }, "not at the tag's commit"},
		{"tracked file changed", func(f *fakeGit, in *VerifyInput) { f.status = " M Makefile\n" }, "changes to tracked files"},
		{"tag is not a version", func(f *fakeGit, in *VerifyInput) { in.Tag = "v1" }, "tag"},
		{"tag without v", func(f *fakeGit, in *VerifyInput) { in.Tag = "0.1.0-rc.1" }, "tag"},
	} {
		f := okFake()
		in := input(t, f)
		c.edit(f, &in)
		_, err := VerifyRelease(in)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error with %q, got %v", c.name, c.want, err)
		}
	}
	// The passing case checks the tag first and reports the signer.
	f := okFake()
	res, err := VerifyRelease(input(t, f))
	if err != nil || f.verifyCalls != 1 || res.Commit != commitA || !strings.Contains(res.SignerLog, "Good signature") {
		t.Fatalf("%+v %v %d", res, err, f.verifyCalls)
	}
	// No runner at all is a refusal, not a pass.
	in := input(t, f)
	in.Git = nil
	if _, err := VerifyRelease(in); err == nil {
		t.Fatal("no git runner passed")
	}
}

// The same checks with the real git and a throwaway OpenPGP key: a signed tag passes, an unsigned
// annotated tag, a lightweight tag and a tag signed by a key git does not know all fail.
func TestReleaseVerifyWithARealSignedTag(t *testing.T) {
	for _, tool := range []string{"git", "gpg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	short, err := os.MkdirTemp("", "rv") // gpg's agent socket path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	mkHome := func(name string) string {
		h := filepath.Join(short, name)
		if err := os.Mkdir(h, 0o700); err != nil {
			t.Fatal(err)
		}
		return h
	}
	env := func(home string) []string {
		return []string{"GNUPGHOME=" + home, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.test"}
	}
	gpgHome := mkHome("g1")
	otherHome := mkHome("g2")
	for _, h := range []string{gpgHome, otherHome} {
		h := h
		cmd := exec.Command("gpg", "--batch", "--pinentry-mode", "loopback", "--passphrase", "", "--quick-generate-key", "Test Maintainer <t@example.test>", "ed25519", "sign", "never")
		cmd.Env = append(os.Environ(), "GNUPGHOME="+h)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("gpg cannot make a test key here: %v\n%s", err, out)
		}
		t.Cleanup(func() {
			k := exec.Command("gpgconf", "--kill", "all")
			k.Env = append(os.Environ(), "GNUPGHOME="+h)
			_ = k.Run()
		})
	}
	g := ExecGit(env(gpgHome))
	repo := filepath.Join(short, "repo")
	must := func(args ...string) string {
		t.Helper()
		out, errs, err := g(repo, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s%s", args, err, out, errs)
		}
		return strings.TrimSpace(out)
	}
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	must("init", "-q", "-b", "main")
	must("config", "user.signingkey", "t@example.test")
	must("config", "commit.gpgsign", "false")
	must("config", "tag.gpgsign", "false")
	os.WriteFile(filepath.Join(repo, "f"), []byte("a\n"), 0o644)
	must("add", "f")
	must("commit", "-q", "-m", "one")
	must("tag", "-s", "-m", "signed", "v0.1.0-rc.1")
	must("tag", "-a", "-m", "annotated, not signed", "v0.1.0-rc.2")
	must("tag", "v0.1.0-rc.3")
	commit := must("rev-parse", "HEAD")

	m := manifestFor(t, "0.1.0-rc.1", 0)
	in := VerifyInput{Repo: repo, Tag: "v0.1.0-rc.1", DraftCommit: commit + "\n", DraftManifest: m, LocalManifest: m, Git: g}
	res, err := VerifyRelease(in)
	if err != nil {
		t.Fatalf("a signed tag on a clean checkout must pass: %v", err)
	}
	if res.Commit != commit || !strings.Contains(res.SignerLog, "Good signature") {
		t.Fatalf("%+v", res)
	}
	// The draft built another commit.
	in2 := in
	in2.DraftCommit = commitB
	if _, err := VerifyRelease(in2); err == nil || !strings.Contains(err.Error(), "do not sign") {
		t.Fatalf("another commit passed: %v", err)
	}
	// Unsigned annotated tag, lightweight tag.
	for _, tag := range []string{"v0.1.0-rc.2", "v0.1.0-rc.3"} {
		in3 := in
		in3.Tag = tag
		in3.DraftManifest, in3.LocalManifest = manifestFor(t, strings.TrimPrefix(tag, "v"), 0), manifestFor(t, strings.TrimPrefix(tag, "v"), 0)
		if _, err := VerifyRelease(in3); err == nil {
			t.Fatalf("%s passed without a signature", tag)
		}
	}
	// A missing tag.
	in4 := in
	in4.Tag = "v9.9.9"
	if _, err := VerifyRelease(in4); err == nil {
		t.Fatal("a missing tag passed")
	}
	// The same signed tag, checked by someone whose keyring does not hold the signer's key (git cannot
	// check the signature): a failure, never a pass.
	in5 := in
	in5.Git = ExecGit(env(otherHome))
	if _, err := VerifyRelease(in5); err == nil {
		t.Fatal("a tag whose signer's key is unknown passed")
	}
	// A new commit after the tag: the clone is no longer at the tag.
	os.WriteFile(filepath.Join(repo, "f"), []byte("b\n"), 0o644)
	must("commit", "-q", "-a", "-m", "two")
	if _, err := VerifyRelease(in); err == nil || !strings.Contains(err.Error(), "not at the tag") {
		t.Fatalf("a clone ahead of the tag passed: %v", err)
	}
	// Back at the tag with a tracked change.
	must("checkout", "-q", "v0.1.0-rc.1")
	os.WriteFile(filepath.Join(repo, "f"), []byte("dirty\n"), 0o644)
	if _, err := VerifyRelease(in); err == nil || !strings.Contains(err.Error(), "tracked files") {
		t.Fatalf("a dirty tree passed: %v", err)
	}
	must("checkout", "-q", "--", "f")
	if _, err := VerifyRelease(in); err != nil {
		t.Fatalf("clean again: %v", err)
	}
}

func TestFirstDifferenceNamesTheLine(t *testing.T) {
	a := []byte("x\ny\nz\n")
	b := []byte("x\nY\nz\n")
	if s := firstDifference(a, b); !strings.Contains(s, "line 2") {
		t.Fatal(s)
	}
	if s := firstDifference(a, bytes.TrimSuffix(a, []byte("z\n"))); !strings.Contains(s, "line 3") {
		t.Fatal(s)
	}
}

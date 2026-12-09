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

const fprB = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
const fprA = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// fakeGit answers like a clean clone at a commit on main with a good tag signed by the pinned key, unless a
// field says otherwise.
type fakeGit struct {
	tagType     string // "tag" or "commit"
	tagName     string // the `tag` line inside the tag object; "" means the right one (set by input)
	tagTypeLine string // the `type` line; "" means "type commit"
	signers     string // the committed signer list; "-" means the file is missing
	raw         string // what verify-tag --raw prints on stderr; "" means one good signature by fprA
	verifyErr   error
	tagCommit   string
	head        string
	status      string
	notOnMain   bool
	verifyCalls int
	tag         string
}

func (f *fakeGit) run(dir string, args ...string) (string, string, error) {
	switch args[0] {
	case "cat-file":
		switch args[1] {
		case "-t":
			return f.tagType + "\n", "", nil
		case "tag":
			name, typ := f.tagName, f.tagTypeLine
			if name == "" {
				name = f.tag
			}
			if typ == "" {
				typ = "type commit"
			}
			return "object " + f.tagCommit + "\n" + typ + "\ntag " + name + "\ntagger T <t@example.test> 1 +0000\n\nrelease\n", "", nil
		case "blob":
			if f.signers == "-" {
				return "", "fatal: path does not exist", errors.New("exit status 128")
			}
			if f.signers == "" {
				return "# signers\n" + fprA + " # the maintainer\n", "", nil
			}
			return f.signers, "", nil
		}
	case "verify-tag":
		f.verifyCalls++
		raw := f.raw
		if raw == "" {
			raw = goodRaw(fprA, fprA)
		}
		return "", raw, f.verifyErr
	case "rev-parse":
		if strings.HasPrefix(args[len(args)-1], "refs/tags/") {
			return f.tagCommit + "\n", "", nil
		}
		return f.head + "\n", "", nil
	case "merge-base":
		if f.notOnMain {
			return "", "", errors.New("exit status 1")
		}
		return "", "", nil
	case "status":
		return f.status, "", nil
	}
	return "", "", errors.New("unexpected git " + strings.Join(args, " "))
}

// goodRaw is what git verify-tag --raw prints for one good OpenPGP signature.
func goodRaw(signing, primary string) string {
	return "[GNUPG:] NEWSIG\n[GNUPG:] KEY_CONSIDERED " + primary + " 0\n[GNUPG:] SIG_ID abc 2026-01-01 1\n" +
		"[GNUPG:] GOODSIG 0123456789ABCDEF Test Maintainer <t@example.test>\n" +
		"[GNUPG:] VALIDSIG " + signing + " 2026-01-01 1 0 4 0 22 8 00 " + primary + "\n[GNUPG:] TRUST_ULTIMATE 0 pgp\n"
}

func okFake() *fakeGit {
	return &fakeGit{tagType: "tag", tagCommit: commitA, head: commitA, tag: "v0.1.0-rc.1"}
}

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
		{"untracked file", func(f *fakeGit, in *VerifyInput) { f.status = "?? stray.go\n" }, "vcs.modified"},
		{"untracked file names it", func(f *fakeGit, in *VerifyInput) { f.status = "?? go.work\n" }, "go.work"},
		{"tag commit is not on main", func(f *fakeGit, in *VerifyInput) { f.notOnMain = true }, "ancestor of your local main"},
		{"tag object has another name", func(f *fakeGit, in *VerifyInput) { f.tagName = "v0.1.0-rc.9" }, "is named \"v0.1.0-rc.9\" inside"},
		{"tag of a tag", func(f *fakeGit, in *VerifyInput) { f.tagTypeLine = "type tag" }, "does not point straight at a commit"},
		{"signer list empty (comments only)", func(f *fakeGit, in *VerifyInput) { f.signers = "# nobody yet\n\n" }, "lists no signer"},
		{"signer list missing", func(f *fakeGit, in *VerifyInput) { f.signers = "-" }, "no signer is pinned"},
		{"signer list malformed", func(f *fakeGit, in *VerifyInput) { f.signers = "maintainer@example.test\n" }, "not an OpenPGP fingerprint"},
		{"good signature by a key that is not pinned", func(f *fakeGit, in *VerifyInput) { f.raw = goodRaw(fprB, fprB) }, "not listed in " + SignersPath},
		{"ssh signature", func(f *fakeGit, in *VerifyInput) {
			f.raw = "Good \"git\" signature for t@example.test with ED25519 key SHA256:abc\n"
		}, "only a tag signed with gpg"},
		{"bad signature that git let through", func(f *fakeGit, in *VerifyInput) { f.raw = "[GNUPG:] BADSIG 0123 x\n" + goodRaw(fprA, fprA) }, "not good"},
		{"two signatures", func(f *fakeGit, in *VerifyInput) { f.raw = goodRaw(fprA, fprA) + goodRaw(fprA, fprA) }, "more than one"},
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
	// The pinned fingerprint may be the signing subkey or the primary key; lowercase and spaced lists are read.
	for _, sub := range []struct{ raw, signers string }{
		{goodRaw(fprB, fprA), ""},
		{goodRaw(fprA, fprB), fprB + "\n"},
		{goodRaw(fprA, fprA), strings.ToLower(strings.Join([]string{fprA[:20], fprA[20:]}, " ")) + "\n"},
	} {
		f := okFake()
		f.raw, f.signers = sub.raw, sub.signers
		if _, err := VerifyRelease(input(t, f)); err != nil {
			t.Errorf("%q with signers %q must pass: %v", sub.raw, sub.signers, err)
		}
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
	// The two keys' fingerprints. Key 1 is the maintainer's and is pinned; key 2 is only in the keyring.
	fpr := func(home string) string {
		cmd := exec.Command("gpg", "--batch", "--with-colons", "--fingerprint")
		cmd.Env = append(os.Environ(), "GNUPGHOME="+home)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "fpr:") {
				return strings.Split(l, ":")[9]
			}
		}
		t.Fatal("no fingerprint")
		return ""
	}
	fpr1, fpr2 := fpr(gpgHome), fpr(otherHome)
	// Key 2's public half goes into key 1's keyring: git can then verify its signatures, so only the pin stops them.
	pub := exec.Command("gpg", "--batch", "--export", fpr2)
	pub.Env = append(os.Environ(), "GNUPGHOME="+otherHome)
	pubBytes, err := pub.Output()
	if err != nil {
		t.Fatal(err)
	}
	imp := exec.Command("gpg", "--batch", "--import")
	imp.Env = append(os.Environ(), "GNUPGHOME="+gpgHome)
	imp.Stdin = bytes.NewReader(pubBytes)
	if out, err := imp.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	g2 := ExecGit(env(otherHome))

	must("init", "-q", "-b", "main")
	must("config", "user.signingkey", fpr1)
	must("config", "commit.gpgsign", "false")
	must("config", "tag.gpgsign", "false")
	// The first commit has a signer list with comments only; a tag on it must be refused.
	os.MkdirAll(filepath.Join(repo, "docs", "release-keys"), 0o755)
	os.WriteFile(filepath.Join(repo, SignersPath), []byte("# no signer yet\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "f"), []byte("a\n"), 0o644)
	must("add", "f", SignersPath)
	must("commit", "-q", "-m", "zero")
	must("tag", "-s", "-u", fpr1, "-m", "signed, nobody pinned", "v0.1.0-rc.8")
	os.WriteFile(filepath.Join(repo, SignersPath), []byte("# the maintainer\n"+fpr1+"\n"), 0o644)
	must("commit", "-q", "-a", "-m", "one")
	must("tag", "-s", "-m", "signed", "v0.1.0-rc.1")
	must("tag", "-a", "-m", "annotated, not signed", "v0.1.0-rc.2")
	must("tag", "v0.1.0-rc.3")
	// Signed by key 2, which is in the keyring but not pinned.
	if out, errs, err := g2(repo, "tag", "-s", "-u", fpr2, "-m", "signed by the other key", "v0.1.0-rc.4"); err != nil {
		t.Fatalf("%v\n%s%s", err, out, errs)
	}
	// A good tag by the pinned key, then the same tag object under another name.
	must("tag", "-s", "-m", "signed, will be renamed", "v0.1.0-rc.6")
	must("update-ref", "refs/tags/v0.1.0-rc.7", must("rev-parse", "refs/tags/v0.1.0-rc.6"))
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
	// A tag signed by a second key that git can verify but that is not pinned; the same tag under another
	// name than the one inside it; a tag at a commit whose signer list is empty.
	for tag, want := range map[string]string{
		"v0.1.0-rc.4": "not listed in " + SignersPath,
		"v0.1.0-rc.7": "is named \"v0.1.0-rc.6\" inside",
		"v0.1.0-rc.8": "lists no signer",
	} {
		in6 := in
		in6.Tag = tag
		in6.DraftManifest, in6.LocalManifest = manifestFor(t, strings.TrimPrefix(tag, "v"), 0), manifestFor(t, strings.TrimPrefix(tag, "v"), 0)
		if _, err := VerifyRelease(in6); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want an error with %q, got %v", tag, want, err)
		}
	}
	// The pinned key's own tag with the other name in it is the only difference: rc.6 itself passes its checks
	// up to the clone (HEAD is at rc.1's commit, the same commit).
	in7 := in
	in7.Tag = "v0.1.0-rc.6"
	in7.DraftManifest, in7.LocalManifest = manifestFor(t, "0.1.0-rc.6", 0), manifestFor(t, "0.1.0-rc.6", 0)
	if _, err := VerifyRelease(in7); err != nil {
		t.Fatalf("the pinned key's tag must pass: %v", err)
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
	// An untracked file stops it (Go records it in the binary and compiles a stray .go file); an ignored one does not.
	os.WriteFile(filepath.Join(repo, "stray.go"), []byte("package x\n"), 0o644)
	if _, err := VerifyRelease(in); err == nil || !strings.Contains(err.Error(), "untracked files (stray.go)") || !strings.Contains(err.Error(), "vcs.modified") {
		t.Fatalf("an untracked file passed: %v", err)
	}
	os.Remove(filepath.Join(repo, "stray.go"))
	os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored.txt\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "ignored.txt"), []byte("x\n"), 0o644)
	if _, err := VerifyRelease(in); err != nil {
		t.Fatalf("an ignored file must not stop it: %v", err)
	}
	// A signed tag of a commit that is not on main.
	must("checkout", "-q", "-b", "side", "v0.1.0-rc.1")
	os.WriteFile(filepath.Join(repo, "f"), []byte("side\n"), 0o644)
	must("commit", "-q", "-a", "-m", "side")
	must("tag", "-s", "-m", "signed, off main", "v0.1.0-rc.9")
	in8 := in
	in8.Tag = "v0.1.0-rc.9"
	in8.DraftCommit = must("rev-parse", "HEAD") + "\n"
	in8.DraftManifest, in8.LocalManifest = manifestFor(t, "0.1.0-rc.9", 0), manifestFor(t, "0.1.0-rc.9", 0)
	if _, err := VerifyRelease(in8); err == nil || !strings.Contains(err.Error(), "ancestor of your local main") {
		t.Fatalf("a commit off main passed: %v", err)
	}
}

func TestParseSigners(t *testing.T) {
	list, err := ParseSigners([]byte("# header\n\n  " + strings.ToLower(fprA[:4]) + " " + fprA[4:] + "  # me\n" + strings.Repeat("c", 64) + "\n"))
	if err != nil || len(list) != 2 || list[0] != fprA || list[1] != strings.Repeat("C", 64) {
		t.Fatalf("%v %v", list, err)
	}
	for _, bad := range []string{"abc\n", fprA + "00\n", "ZZZZ" + fprA[4:] + "\n", fprA + " " + fprB + "\n"} {
		if _, err := ParseSigners([]byte(bad)); err == nil {
			t.Errorf("%q was read as a fingerprint", bad)
		}
	}
	if l, err := ParseSigners(nil); err != nil || len(l) != 0 {
		t.Fatal(l, err)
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

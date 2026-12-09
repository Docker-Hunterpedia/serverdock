package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// GitRunner runs git in dir and returns what it wrote. It is a seam: the real one runs the git
// binary, tests can fake it. A non-zero exit is an error (stderr is still returned, because
// "git verify-tag" prints the signer there).
type GitRunner func(dir string, args ...string) (stdout, stderr string, err error)

// ExecGit returns the runner that runs the git binary with env added to the process's
// environment. It never prompts, has a 60 second limit and reads no standard input.
func ExecGit(env []string) GitRunner {
	return func(dir string, args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), env...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		return out.String(), errb.String(), err
	}
}

// VerifyInput is what `make release-verify` hands over (plan 0009 D21 item 3, SEC C1).
type VerifyInput struct {
	// Repo is the maintainer's local clone: the rebuild ran from it.
	Repo string
	// Tag is the release tag, "v" and a SemVer.
	Tag string
	// DraftCommit is the content of the draft's source-commit.txt: the commit CI built.
	DraftCommit string
	// DraftManifest is CI's serverdock-release.txt; LocalManifest is the one the maintainer's own rebuild wrote.
	DraftManifest, LocalManifest []byte
	Git                          GitRunner
}

// VerifyResult is what a passing check found.
type VerifyResult struct {
	Commit    string // the tag's commit, which the draft and the local clone agree on
	Version   string // the manifest's version
	SignerLog string // who signed: the signer's name and the fingerprint that matched the pinned list
}

// SignersPath is the committed list of OpenPGP fingerprints that may sign a release tag. The maintainer adds
// their own (RELEASING.md); until then the list is empty and release-verify refuses.
const SignersPath = "docs/release-keys/tag-signers"

var commitRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{40}$`) })
var fprRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(?:[0-9A-F]{40}|[0-9A-F]{64})$`) })

// ParseSigners reads the tag-signers file: one OpenPGP fingerprint per line (40 or 64 hex digits, spaces
// inside it allowed, as gpg prints them), `#` starts a comment. A line that is not a fingerprint is an
// error, never skipped. An empty result is not an error here; VerifyRelease refuses it.
func ParseSigners(b []byte) ([]string, error) {
	var out []string
	for i, line := range strings.Split(string(b), "\n") {
		if j := strings.IndexByte(line, '#'); j >= 0 {
			line = line[:j]
		}
		f := strings.ToUpper(strings.Join(strings.Fields(line), ""))
		if f == "" {
			continue
		}
		if !fprRE().MatchString(f) {
			return nil, fmt.Errorf("%s line %d is not an OpenPGP fingerprint (40 or 64 hex digits)", SignersPath, i+1)
		}
		out = append(out, f)
	}
	return out, nil
}

// VerifyRelease is `make release-verify`. Every one of these must hold, and the first that does not
// stops it with a message that says which:
//
//  1. the tag is an annotated tag whose own `tag` line is the ref's name, and git verify-tag --raw reports
//     one good OpenPGP signature whose fingerprint is listed in docs/release-keys/tag-signers at the tag's
//     commit (a good signature by any other key in the keyring is refused; an empty list refuses; SSH and
//     X.509 signed tags are refused, the release is signed with gpg only);
//  2. the tag, the draft's source-commit.txt and the local clone's HEAD name one commit, the tag's commit
//     is an ancestor of the local main branch, and the working tree has no change to a tracked file and no
//     untracked file (the rebuild must be of exactly that commit);
//  3. both manifests are well formed, name the tag's version, and are equal byte for byte.
//
// Only then is it right to sign the local manifest.
func VerifyRelease(in VerifyInput) (*VerifyResult, error) {
	if in.Git == nil {
		return nil, errors.New("release-verify: no git runner")
	}
	if len(in.Tag) < 2 || in.Tag[0] != 'v' {
		return nil, fmt.Errorf("release-verify: tag %q must be v followed by a version", in.Tag)
	}
	version := in.Tag[1:]
	if _, err := ParseSemVer(version); err != nil {
		return nil, fmt.Errorf("release-verify: tag %q: %w", in.Tag, err)
	}
	ref := "refs/tags/" + in.Tag

	// 1. The tag is a real annotated tag of this name, and a pinned key signed it.
	kind, _, err := in.Git(in.Repo, "cat-file", "-t", ref)
	if err != nil {
		return nil, fmt.Errorf("release-verify: the tag %s does not exist in %s (create it locally first, RELEASING.md): %w", in.Tag, in.Repo, err)
	}
	if strings.TrimSpace(kind) != "tag" {
		return nil, fmt.Errorf("release-verify: %s is a lightweight tag; the release tag must be a signed tag (git tag -s)", in.Tag)
	}
	obj, _, err := in.Git(in.Repo, "cat-file", "tag", ref)
	if err != nil {
		return nil, fmt.Errorf("release-verify: git cat-file tag %s: %w", in.Tag, err)
	}
	if err := checkTagHeader(obj, in.Tag); err != nil {
		return nil, err
	}
	tagCommit, err := revParse(in.Git, in.Repo, ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	signers, err := pinnedSigners(in.Git, in.Repo, tagCommit)
	if err != nil {
		return nil, err
	}
	vout, vlog, err := in.Git(in.Repo, "verify-tag", "--raw", ref)
	if err != nil {
		return nil, fmt.Errorf("release-verify: git verify-tag %s failed, so nothing is signed: %w\n%s", in.Tag, err, strings.TrimSpace(clip(vlog)))
	}
	signerLog, err := checkSigner(vout+"\n"+vlog, signers)
	if err != nil {
		return nil, err
	}

	// 2. One commit everywhere, on main, in a clean tree.
	draft := strings.TrimSpace(in.DraftCommit)
	if !commitRE().MatchString(draft) {
		return nil, errors.New("release-verify: the draft's source-commit.txt does not hold one 40 digit commit id")
	}
	if draft != tagCommit {
		return nil, fmt.Errorf("release-verify: the draft was built from commit %s but your local tag %s points at %s; do not sign", draft, in.Tag, tagCommit)
	}
	head, err := revParse(in.Git, in.Repo, "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	if head != tagCommit {
		return nil, fmt.Errorf("release-verify: your clone is at %s, not at the tag's commit %s; check out the tag and rebuild", head, tagCommit)
	}
	if _, _, err := in.Git(in.Repo, "merge-base", "--is-ancestor", tagCommit, "refs/heads/main"); err != nil {
		return nil, fmt.Errorf("release-verify: the tag's commit %s is not an ancestor of your local main branch (or there is no local main); a release is cut from reviewed code on main: fetch main, or retag from main (%v)", tagCommit, err)
	}
	status, _, err := in.Git(in.Repo, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("release-verify: git status: %w", err)
	}
	if err := checkClean(status); err != nil {
		return nil, err
	}

	// 3. The manifests.
	dm, err := ParseManifest(in.DraftManifest)
	if err != nil {
		return nil, fmt.Errorf("release-verify: the draft's manifest: %w", err)
	}
	lm, err := ParseManifest(in.LocalManifest)
	if err != nil {
		return nil, fmt.Errorf("release-verify: your local manifest: %w", err)
	}
	if dm.Version != version || lm.Version != version {
		return nil, fmt.Errorf("release-verify: the tag is %s, the draft's manifest says %s and yours says %s", version, dm.Version, lm.Version)
	}
	if !bytes.Equal(in.DraftManifest, in.LocalManifest) {
		return nil, fmt.Errorf("release-verify: the manifests differ, so the CI build and your rebuild are not the same; do not sign.\n%s", firstDifference(in.DraftManifest, in.LocalManifest))
	}
	return &VerifyResult{Commit: tagCommit, Version: version, SignerLog: signerLog}, nil
}

// checkTagHeader requires the tag object to be a tag of a commit that names itself `tag <name>`: a signed
// tag renamed with `git update-ref` still carries its old name inside the signed text.
func checkTagHeader(obj, name string) error {
	header, _, _ := strings.Cut(obj, "\n\n")
	var tagLine, typeLine bool
	for _, l := range strings.Split(header, "\n") {
		switch {
		case l == "tag "+name:
			tagLine = true
		case strings.HasPrefix(l, "tag "):
			return fmt.Errorf("release-verify: the tag object is named %q inside, not %q; a renamed or re-pointed tag is refused", strings.TrimPrefix(l, "tag "), name)
		case l == "type commit":
			typeLine = true
		}
	}
	if !tagLine {
		return fmt.Errorf("release-verify: the tag object has no `tag %s` line", name)
	}
	if !typeLine {
		return errors.New("release-verify: the tag object does not point straight at a commit")
	}
	return nil
}

// pinnedSigners reads the signer list as committed at the tag's commit (not the working tree).
func pinnedSigners(g GitRunner, repo, commit string) ([]string, error) {
	out, _, err := g(repo, "cat-file", "blob", commit+":"+SignersPath)
	if err != nil {
		return nil, fmt.Errorf("release-verify: %s is not in the tag's commit, so no signer is pinned and nothing can be verified: %w", SignersPath, err)
	}
	if len(out) > 16<<10 {
		return nil, fmt.Errorf("release-verify: %s is over 16 KiB", SignersPath)
	}
	list, err := ParseSigners([]byte(out))
	if err != nil {
		return nil, fmt.Errorf("release-verify: %w", err)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("release-verify: %s lists no signer, so nothing can be verified (the maintainer adds their OpenPGP fingerprint there, RELEASING.md)", SignersPath)
	}
	return list, nil
}

// checkSigner reads git's raw gpg status lines. It needs exactly one good OpenPGP signature, no failure line,
// and a VALIDSIG whose signing-key or primary-key fingerprint is pinned. A tag signed another way (an SSH
// signature, X.509) has no VALIDSIG line and is refused.
func checkSigner(raw string, pinned []string) (string, error) {
	var valid, user string
	var n int
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "[GNUPG:]" {
			continue
		}
		switch f[1] {
		case "BADSIG", "ERRSIG", "EXPSIG", "EXPKEYSIG", "REVKEYSIG", "NO_PUBKEY":
			return "", fmt.Errorf("release-verify: the tag's signature is not good (%s); nothing is signed", f[1])
		case "GOODSIG":
			if len(f) > 3 {
				user = strings.Join(f[3:], " ")
			}
		case "VALIDSIG":
			n++
			if len(f) < 3 {
				return "", errors.New("release-verify: git printed a VALIDSIG line without a fingerprint")
			}
			valid = line
		}
	}
	if n == 0 {
		return "", errors.New("release-verify: no OpenPGP signature was reported for the tag; only a tag signed with gpg is accepted (SSH and X.509 signed tags are refused, RELEASING.md)")
	}
	if n > 1 {
		return "", errors.New("release-verify: the tag carries more than one signature; refused")
	}
	f := strings.Fields(valid)
	signing := strings.ToUpper(f[2])
	primary := signing
	if len(f) >= 12 {
		primary = strings.ToUpper(f[11])
	}
	for _, p := range pinned {
		if p == primary || p == signing {
			return fmt.Sprintf("Good signature from %s, key %s (listed in %s)", user, primary, SignersPath), nil
		}
	}
	return "", fmt.Errorf("release-verify: the tag has a good signature, but by key %s, which is not listed in %s; refused (a key that is merely in your keyring does not count)", primary, SignersPath)
}

// checkClean refuses a changed tracked file and an untracked file alike.
func checkClean(status string) error {
	var untracked []string
	for _, l := range strings.Split(status, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if strings.HasPrefix(l, "?? ") {
			untracked = append(untracked, strings.TrimPrefix(l, "?? "))
			continue
		}
		return errors.New("release-verify: the working tree has changes to tracked files, so the rebuild is not of the tagged commit")
	}
	if len(untracked) > 0 {
		if len(untracked) > 5 {
			untracked = append(untracked[:5], "...")
		}
		return fmt.Errorf("release-verify: the working tree has untracked files (%s); Go records them in the binary (vcs.modified) and compiles stray .go files, so the rebuild is not of the tagged commit: remove them or use a clean clone", strings.Join(untracked, ", "))
	}
	return nil
}

func revParse(g GitRunner, repo, rev string) (string, error) {
	out, _, err := g(repo, "rev-parse", "--verify", "--end-of-options", rev)
	if err != nil {
		return "", fmt.Errorf("release-verify: git rev-parse %s: %w", rev, err)
	}
	c := strings.TrimSpace(out)
	if !commitRE().MatchString(c) {
		return "", fmt.Errorf("release-verify: git rev-parse %s gave %q, not a commit id", rev, c)
	}
	return c, nil
}

// firstDifference names the first line where two manifests differ (or that one ends first).
func firstDifference(draft, local []byte) string {
	a, b := strings.Split(string(draft), "\n"), strings.Split(string(local), "\n")
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if i >= len(a) || i >= len(b) || x != y {
			return fmt.Sprintf("first difference at line %d:\n  CI:    %s\n  local: %s", i+1, clip(x), clip(y))
		}
	}
	return "the files differ in their line ends"
}

func clip(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

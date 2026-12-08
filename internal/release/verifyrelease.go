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
	SignerLog string // what git verify-tag printed (names the signer)
}

var commitRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{40}$`) })

// VerifyRelease is `make release-verify`. Every one of these must hold, and the first that does not
// stops it with a message that says which:
//
//  1. git verify-tag passes for the tag (a signed, annotated tag; a lightweight tag fails);
//  2. the tag, the draft's source-commit.txt and the local clone's HEAD name one commit, and the working
//     tree has no change to a tracked file (the rebuild must be of exactly that commit);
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

	// 1. The tag is signed and the signature is good.
	kind, _, err := in.Git(in.Repo, "cat-file", "-t", ref)
	if err != nil {
		return nil, fmt.Errorf("release-verify: the tag %s does not exist in %s (create it locally first, RELEASING.md): %w", in.Tag, in.Repo, err)
	}
	if strings.TrimSpace(kind) != "tag" {
		return nil, fmt.Errorf("release-verify: %s is a lightweight tag; the release tag must be a signed tag (git tag -s)", in.Tag)
	}
	_, vlog, err := in.Git(in.Repo, "verify-tag", ref)
	if err != nil {
		return nil, fmt.Errorf("release-verify: git verify-tag %s failed, so nothing is signed: %w\n%s", in.Tag, err, strings.TrimSpace(vlog))
	}

	// 2. One commit everywhere.
	tagCommit, err := revParse(in.Git, in.Repo, ref+"^{commit}")
	if err != nil {
		return nil, err
	}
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
	status, _, err := in.Git(in.Repo, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return nil, fmt.Errorf("release-verify: git status: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return nil, errors.New("release-verify: the working tree has changes to tracked files, so the rebuild is not of the tagged commit")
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
	return &VerifyResult{Commit: tagCommit, Version: version, SignerLog: strings.TrimSpace(vlog)}, nil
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

// Command reltool holds the small checks of the release pipeline that must be testable Go
// and not shell (plan 0009 steps 10a and 10b). It is a build tool: it is not part of the
// serverdock binary and CI runs it with `go run`.
//
//	reltool check-version --tag vX.Y.Z --floor-file build/FLOOR
//	reltool notes --version X.Y.Z --changelog CHANGELOG.md --out FILE
//	reltool news --version X.Y.Z --changelog CHANGELOG.md --out FILE
//	reltool verify --repo DIR --tag vX.Y.Z --draft-dir DIR --local-manifest FILE
//
// Each prints its success line only after the check has passed.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, release.ExecGit(nil)))
}

const (
	maxChangelog = 4 << 20
	maxManifest  = 16 << 10
	maxCommit    = 128
)

func run(args []string, stdout, stderr io.Writer, git release.GitRunner) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: reltool check-version|notes|news|verify ... (see the file header)")
		return 2
	}
	var err error
	switch args[0] {
	case "check-version":
		err = checkVersion(args[1:], stdout, stderr)
	case "notes":
		err = notes(args[1:], stdout, stderr)
	case "news":
		err = news(args[1:], stdout, stderr)
	case "verify":
		err = verify(args[1:], stdout, stderr, git)
	default:
		fmt.Fprintf(stderr, "reltool: unknown command %q\n", args[0])
		return 2
	}
	var us usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &us):
		fmt.Fprintln(stderr, "reltool:", err)
		return 2
	default:
		fmt.Fprintln(stderr, "reltool:", err)
		return 1
	}
}

type usageError string

func (e usageError) Error() string { return string(e) }

func flags(name string, stderr io.Writer, args []string, set func(fs *flag.FlagSet)) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	set(fs)
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if fs.NArg() != 0 {
		return usageError("unexpected arguments")
	}
	return nil
}

func readCapped(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is over %d bytes", path, max)
	}
	return b, nil
}

func checkVersion(args []string, stdout, stderr io.Writer) error {
	var tag, floorFile string
	if err := flags("check-version", stderr, args, func(fs *flag.FlagSet) {
		fs.StringVar(&tag, "tag", "", "the release tag, vX.Y.Z or vX.Y.Z-rc.N")
		fs.StringVar(&floorFile, "floor-file", "build/FLOOR", "the file that holds the security floor")
	}); err != nil {
		return err
	}
	if tag == "" {
		return usageError("--tag is required")
	}
	raw, err := readCapped(floorFile, 64)
	if err != nil {
		return err
	}
	version, err := release.CheckReleaseVersion(tag, strings.TrimSpace(string(raw)))
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "release version %s (tag %s, floor %s) is acceptable\n", version, tag, strings.TrimSpace(string(raw)))
	return nil
}

func notes(args []string, stdout, stderr io.Writer) error {
	var version, changelog, out string
	if err := flags("notes", stderr, args, func(fs *flag.FlagSet) {
		fs.StringVar(&version, "version", "", "release version without the v")
		fs.StringVar(&changelog, "changelog", "CHANGELOG.md", "the changelog")
		fs.StringVar(&out, "out", "", "where to write the release notes")
	}); err != nil {
		return err
	}
	if version == "" || out == "" {
		return usageError("--version and --out are required")
	}
	b, err := readCapped(changelog, maxChangelog)
	if err != nil {
		return err
	}
	section, err := release.ChangelogSection(b, version)
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, section, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote the release notes of %s to %s (%d bytes, taken from %s)\n", version, out, len(section), changelog)
	return nil
}

// news writes the news file of a release from the "What you get." part of its changelog section
// (plan 0054 D10). A section without that part has no news file: an older one in the way is removed.
func news(args []string, stdout, stderr io.Writer) error {
	var version, changelog, out string
	if err := flags("news", stderr, args, func(fs *flag.FlagSet) {
		fs.StringVar(&version, "version", "", "release version without the v")
		fs.StringVar(&changelog, "changelog", "CHANGELOG.md", "the changelog")
		fs.StringVar(&out, "out", "", "where to write the news file")
	}); err != nil {
		return err
	}
	if version == "" || out == "" {
		return usageError("--version and --out are required")
	}
	b, err := readCapped(changelog, maxChangelog)
	if err != nil {
		return err
	}
	// A signature left from another build is not one of the file written now.
	if err := os.Remove(out + ".sig"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := release.NewsFromChangelog(b, version)
	if err != nil {
		return err
	}
	if file == nil {
		if err := os.Remove(out); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		fmt.Fprintf(stdout, "no news file: the section of %s has no \"What you get.\" part\n", version)
		return nil
	}
	if err := os.WriteFile(out, file, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s (%d bytes); read it, then sign it like a manifest\n%s", out, len(file), file)
	return nil
}

func verify(args []string, stdout, stderr io.Writer, git release.GitRunner) error {
	var repo, tag, draftDir, local, localAgent, localNews string
	if err := flags("verify", stderr, args, func(fs *flag.FlagSet) {
		fs.StringVar(&repo, "repo", ".", "the local clone the rebuild ran from")
		fs.StringVar(&tag, "tag", "", "the release tag, vX.Y.Z")
		fs.StringVar(&draftDir, "draft-dir", "", "a directory with the draft's serverdock-release.txt and source-commit.txt")
		fs.StringVar(&local, "local-manifest", "dist/serverdock-release.txt", "the manifest the local rebuild wrote")
		fs.StringVar(&localAgent, "local-agent-manifest", "", "the slim agent's manifest the local rebuild wrote (plan 0032); when set, the draft's serverdock-agent-release.txt must be byte for byte the same")
		fs.StringVar(&localNews, "local-news", "", "where the local rebuild wrote the news file (plan 0054); when set, the draft's serverdock-news.txt and it must be byte for byte the same, or both absent")
	}); err != nil {
		return err
	}
	if tag == "" || draftDir == "" {
		return usageError("--tag and --draft-dir are required")
	}
	dm, err := readCapped(filepath.Join(draftDir, "serverdock-release.txt"), maxManifest)
	if err != nil {
		return fmt.Errorf("the draft's manifest: %w", err)
	}
	dc, err := readCapped(filepath.Join(draftDir, "source-commit.txt"), maxCommit)
	if err != nil {
		return fmt.Errorf("the draft's commit id: %w", err)
	}
	lm, err := readCapped(local, maxManifest)
	if err != nil {
		return fmt.Errorf("your local manifest: %w", err)
	}
	if localAgent != "" {
		// The agent manifest is signed in the same session as the main one (ADR 0031), so the
		// draft's copy must be the rebuild's, byte for byte, before anything is signed.
		dam, err := readCapped(filepath.Join(draftDir, release.AgentManifestName), maxManifest)
		if err != nil {
			return fmt.Errorf("the draft's agent manifest: %w", err)
		}
		lam, err := readCapped(localAgent, maxManifest)
		if err != nil {
			return fmt.Errorf("your local agent manifest: %w", err)
		}
		if !bytes.Equal(dam, lam) {
			return errors.New("the draft's agent manifest differs from your rebuild's: do not sign either")
		}
	}
	if localNews != "" {
		// The news file is signed with the same key, so what is signed must be what was rebuilt.
		dn, derr := readCapped(filepath.Join(draftDir, release.NewsName), release.MaxNewsSize)
		ln, lerr := readCapped(localNews, release.MaxNewsSize)
		absent := errors.Is(derr, os.ErrNotExist) && errors.Is(lerr, os.ErrNotExist)
		if !absent && (derr != nil || lerr != nil || !bytes.Equal(dn, ln)) {
			return errors.New("the draft's news file differs from your rebuild's (or one of them is missing): do not sign")
		}
	}
	res, err := release.VerifyRelease(release.VerifyInput{Repo: repo, Tag: tag, DraftCommit: string(dc), DraftManifest: dm, LocalManifest: lm, Git: git})
	if err != nil {
		return err
	}
	if res.SignerLog != "" {
		fmt.Fprintln(stdout, res.SignerLog)
	}
	fmt.Fprintf(stdout, "release-verify: OK. Tag %s is signed, the draft and your clone are at commit %s, and the manifests are identical (%d bytes). You may now sign %s.\n",
		tag, res.Commit, len(lm), local)
	return nil
}

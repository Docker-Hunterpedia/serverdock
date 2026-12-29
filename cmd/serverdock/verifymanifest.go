package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// floor is this binary's security floor (plan 0009 D3): the lowest release version it
// will install or accept as an update without --allow-below-floor. The release build
// sets it with -ldflags "-X main.floor=X.Y.Z" from build/FLOOR, the file the manifest's
// floor line is generated from too (TestStampedFloorEqualsManifestFloor). A development build
// has 0.0.0.
var floor = "0.0.0"

// retiredListPath is the retired-keys list verify-manifest honours (a test points it elsewhere).
var retiredListPath = instRetired

// readCapped reads a regular file that is at most limit bytes. A larger file, a link, a
// FIFO or a device is refused; it never reads past limit + 1.
func readCapped(path string, limit int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(b) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return b, nil
}

// verifyManifestMain implements
//
//	serverdock verify-manifest --manifest F --sig F --version V --os linux --arch A
//	    [--file NAME --sha256 H] [--allow-below-floor] [--agent | --host]
//
// It checks the signature with this binary's embedded keys, parses the manifest strictly,
// and checks that its version is V, that V is not below this binary's floor, that it has
// a binary for OS and ARCH, and, with --file, that the file is one a release may have
// and has that SHA-256. It prints the id of the key that verified. Exit codes: 0 verified,
// 1 not verified (the reason is printed), 2 usage.
func verifyManifestMain(args []string, stdout, stderr io.Writer, keys func() (*release.KeySet, error)) int {
	fs := flag.NewFlagSet("verify-manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manifest := fs.String("manifest", "", "the manifest file, serverdock-release.txt")
	sig := fs.String("sig", "", "its signature file, serverdock-release.txt.sig")
	want := fs.String("version", "", "the release version the manifest must be for, X.Y.Z (no leading v)")
	goos := fs.String("os", "", "operating system the binary is for, linux")
	arch := fs.String("arch", "", "architecture the binary is for, amd64 or arm64")
	file := fs.String("file", "", "optional: an artifact name from the manifest to check against --sha256")
	sum := fs.String("sha256", "", "with --file: the SHA-256 (lower-case hex) the file must have")
	allowBelow := fs.Bool("allow-below-floor", false, "accept a release below this binary's security floor (recorded by the caller)")
	agentM := fs.Bool("agent", false, "the manifest of the agent's programs")
	hostM := fs.Bool("host", false, "the manifest of serverdock-host")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *manifest == "" || *sig == "" || *want == "" || *goos == "" || *arch == "" || (*file == "") != (*sum == "") || (*agentM && *hostM) {
		fmt.Fprintln(stderr, "usage: serverdock verify-manifest --manifest FILE --sig FILE --version X.Y.Z --os linux --arch amd64|arm64 [--file NAME --sha256 HEX] [--allow-below-floor] [--agent | --host]")
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "serverdock verify-manifest:", err)
		return 1
	}
	mb, err := readCapped(*manifest, release.MaxManifestSize)
	if err != nil {
		return fail(err)
	}
	sb, err := readCapped(*sig, release.MaxSignatureSize)
	if err != nil {
		return fail(err)
	}
	ks, err := keys()
	if err != nil {
		return fail(err)
	}
	check := release.Check
	switch {
	case *agentM:
		check = release.CheckAgent
	case *hostM:
		check = release.CheckHost
	}
	m, id, err := check(mb, sb, ks)
	if err != nil {
		return fail(err)
	}
	retired, err := readRetiredFile(retiredListPath)
	if err != nil {
		return fail(fmt.Errorf("the list of retired release keys could not be read: %v", err))
	}
	if retired[id] {
		return fail(fmt.Errorf("the manifest was signed by release key %s, which is listed in %s as retired", id, instRetired))
	}
	if m.Version != *want {
		return fail(fmt.Errorf("the manifest is for version %s, not %s", m.Version, *want))
	}
	if !*allowBelow {
		c, err := release.CompareVersions(m.Version, floor)
		if err != nil {
			return fail(fmt.Errorf("this binary's security floor %q is not a version: %w", floor, err))
		}
		if c < 0 {
			return fail(fmt.Errorf("version %s is below this binary's security floor %s; a floor protects against going back to a release with a known flaw (--allow-below-floor accepts it)", m.Version, floor))
		}
	}
	if _, ok := m.FindBinary(*goos, *arch); !ok {
		return fail(fmt.Errorf("the manifest has no binary for %s %s", *goos, *arch))
	}
	if *file != "" {
		f, ok := m.Find(*file)
		if !ok {
			return fail(fmt.Errorf("the manifest does not list %q", *file))
		}
		if f.SHA256 != *sum {
			return fail(fmt.Errorf("%s does not have the hash the manifest lists (manifest %s, file %s)", *file, f.SHA256, *sum))
		}
	}
	fmt.Fprintln(stdout, id)
	return 0
}

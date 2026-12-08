// Command stampscript writes the release copy of install.sh: the script with the security
// floor and the two committed public keys filled in (`make release-install-script`). It is
// a build tool, not part of the serverdock binary. It refuses while the committed keys are
// placeholders, because a script stamped with them would trust nothing (plan 0009 step 7).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, release.KeyFiles))
}

func run(args []string, stdout, stderr io.Writer, keys func() ([]byte, []byte, error)) int {
	fs := flag.NewFlagSet("stampscript", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", "build/install.sh", "the script to stamp")
	out := fs.String("out", "dist/install.sh", "where to write the stamped script")
	floor := fs.String("floor", "", "security floor, X.Y.Z (the file build/FLOOR)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *floor == "" {
		fmt.Fprintln(stderr, "usage: stampscript --floor X.Y.Z [--in build/install.sh] [--out dist/install.sh]")
		return 2
	}
	script, err := os.ReadFile(*in)
	if err != nil {
		fmt.Fprintln(stderr, "stampscript:", err)
		return 1
	}
	cur, next, err := keys()
	if err != nil {
		fmt.Fprintln(stderr, "stampscript:", err)
		return 1
	}
	stamped, err := release.StampInstaller(script, cur, next, *floor)
	if err != nil {
		fmt.Fprintln(stderr, "stampscript:", err, "(the maintainer commits both public keys before a release can be made: docs/decisions/0017-release-signing.md)")
		return 1
	}
	if err := os.WriteFile(*out, stamped, 0o755); err != nil {
		fmt.Fprintln(stderr, "stampscript:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (%d bytes) with floor %s and the two committed keys\n", *out, len(stamped), *floor)
	return 0
}

// Command mkrelease builds the local release directory of the install end-to-end job
// (plan 0009 step 11): `go run ./internal/e2e/mkrelease --out DIR`. See package relset. It needs only Go;
// it is a build tool and is not part of the serverdock binary.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

func main() {
	fs := flag.NewFlagSet("mkrelease", flag.ExitOnError)
	repo := fs.String("repo", ".", "the repository root")
	out := fs.String("out", "", "the directory to write (made if missing)")
	only := fs.String("only", "", "comma-separated versions to build (default: all)")
	spa := fs.Bool("spa", false, "embed the dashboard (needs npm); for TestWatchedUpdate")
	_ = fs.Parse(os.Args[1:])
	if *out == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: mkrelease --out DIR [--repo .] [--only 0.1.0,0.2.0]")
		os.Exit(2)
	}
	var o []string
	if *only != "" {
		o = strings.Split(*only, ",")
	}
	set, err := relset.Build(relset.Options{Repo: *repo, Out: *out, Log: os.Stderr, Only: o, SPA: *spa})
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkrelease:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d releases for %s into %s (base schema %d)\n", len(set.Releases), set.Arch, set.Dir, set.Base)
}

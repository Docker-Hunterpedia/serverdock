// Command mkmanifest writes the release manifest for the artifacts in a directory
// (`make release-manifest`). It is a build tool: it is not part of the serverdock binary.
// It refuses to run while the committed release keys are placeholders, because a manifest
// nobody can sign for a build that cannot verify is not a release.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, release.EmbeddedKeys))
}

func run(args []string, stdout, stderr io.Writer, keys func() (*release.KeySet, error)) int {
	fs := flag.NewFlagSet("mkmanifest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "release version, X.Y.Z or X.Y.Z-rc.N")
	floor := fs.String("floor", "", "security floor, X.Y.Z (the file build/FLOOR)")
	dir := fs.String("dir", "dist", "directory that holds the four artifacts")
	out := fs.String("out", "", "manifest path (default DIR/serverdock-release.txt, or DIR/serverdock-agent-release.txt with --agent)")
	agent := fs.Bool("agent", false, "write the slim agent's manifest (serverdock-agent-linux-amd64 and -arm64) instead")
	host := fs.Bool("host", false, "write the manifest of the connected server's root helper (serverdock-host-linux-amd64 and -arm64) instead")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *version == "" || *floor == "" || *agent && *host {
		fmt.Fprintln(stderr, "usage: mkmanifest --version X.Y.Z --floor X.Y.Z [--agent|--host] [--dir dist] [--out FILE]")
		return 2
	}
	ks, err := keys()
	if err != nil {
		fmt.Fprintln(stderr, "mkmanifest:", err)
		return 1
	}
	if !ks.Usable() || len(ks.Placeholders) > 0 {
		fmt.Fprintln(stderr, "mkmanifest: the committed release keys (internal/release/keys) are placeholders; the maintainer commits both public keys before a release can be made (docs/decisions/0017-release-signing.md)")
		return 1
	}
	gen, name, check := release.Generate, "serverdock-release.txt", ""
	if *agent {
		gen, name, check = release.GenerateAgent, release.AgentManifestName, " --agent"
	}
	if *host {
		gen, name, check = release.GenerateHost, release.HostManifestName, " --host"
	}
	b, err := gen(*version, *floor, *dir)
	if err != nil {
		fmt.Fprintln(stderr, "mkmanifest:", err)
		return 1
	}
	path := *out
	if path == "" {
		path = filepath.Join(*dir, name)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fmt.Fprintln(stderr, "mkmanifest:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (%d bytes); sign it with the hardware key and check it with: serverdock verify-manifest%s\n", path, len(b), check)
	return 0
}

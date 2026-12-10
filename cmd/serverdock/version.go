package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/web"
)

// versionFormat is the "format" of `version --json`. A reader that finds a higher
// number reads what it knows.
const versionFormat = 1

// capabilities are what this binary can do for the installer, which asks before
// it relies on one (plan 0009 D18). A capability is listed only when its code is in
// this binary.
var capabilities = []string{"lifecycle-v1", "verify-manifest", "upgrade-v1", "self-update"}

// versionInfo is the output of `serverdock version --json`.
type versionInfo struct {
	Format       int      `json:"format"`
	Version      string   `json:"version"`
	Floor        string   `json:"floor"`
	Commit       string   `json:"commit,omitempty"`
	CommitTime   string   `json:"commit_time,omitempty"`
	Go           string   `json:"go"`
	OS           string   `json:"os"`
	Arch         string   `json:"arch"`
	UI           string   `json:"ui"`
	Schema       int      `json:"schema"`
	Capabilities []string `json:"capabilities"`
}

func currentVersionInfo() versionInfo {
	v := versionInfo{
		Format: versionFormat, Version: version, Floor: floor, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		UI: web.UI, Schema: store.KnownSchema(), Capabilities: append([]string(nil), capabilities...),
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				v.Commit = s.Value
			case "vcs.time":
				v.CommitTime = s.Value
			}
		}
	}
	return v
}

// versionMain implements `serverdock version [--json]`. The plain line is what it
// always was; the bench and the release smoke read it.
func versionMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the version, build and capabilities as JSON")
	selfCheck := fs.Bool("self-check", false, "check that this program loads and initialises on this host, then print --json (the self-update runs this on a new program before it swaps)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock version: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *selfCheck {
		// What a start needs before it touches anything: the embedded release keys and
		// the migration list parse, and the embedded UI is there.
		if _, err := release.EmbeddedKeys(); err != nil {
			fmt.Fprintln(stderr, "serverdock version --self-check: the embedded release keys:", err)
			return 1
		}
		if store.KnownSchema() < 1 || web.FS() == nil {
			fmt.Fprintln(stderr, "serverdock version --self-check: the embedded migrations or UI are missing")
			return 1
		}
		*asJSON = true
	}
	if !*asJSON {
		// ui=spa|placeholder says whether the real app is embedded: the release and the
		// bench assert ui=spa, so a binary built without the web build cannot ship.
		fmt.Fprintln(stdout, "serverdock", version, "ui="+web.UI)
		return 0
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(currentVersionInfo()); err != nil {
		return 1
	}
	return 0
}

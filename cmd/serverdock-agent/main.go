// Command serverdock-agent is the slim worker agent: the part of `serverdock agent` that runs
// on a server without domains (plan 0032). It has no Caddy, no SQLite and no web panel, so it
// fits the 20 MB scenario 3 gate. A server that serves domains runs the full serverdock
// binary as `serverdock agent --proxy`.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// version and floor are stamped at build time, as for cmd/serverdock:
// -X main.version=... -X main.floor=...
var (
	version = "dev"
	floor   = "0.0.0"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: serverdock-agent [run] --server URL --ca-fingerprint sha256:... [--data DIR]
       serverdock-agent enroll --server URL --ca-fingerprint sha256:... --enroll-token-file FILE
       serverdock-agent upgrade [--version V] [--from DIR] [--downgrade-to V]
       serverdock-agent version [--json]
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	a := agentcmd.Agent{Prog: "serverdock-agent", Version: version, Floor: floor}
	if len(args) > 0 {
		switch args[0] {
		case "version", "--version":
			if len(args) > 1 && args[1] == "--self-check" {
				// What the agent's own upgrade runs on a new program before it swaps: the embedded
				// release keys parse, and the program starts far enough to answer.
				if _, err := release.EmbeddedKeys(); err != nil {
					fmt.Fprintln(stderr, "serverdock-agent version --self-check: the embedded release keys:", err)
					return 1
				}
				args = []string{"version", "--json"}
			}
			if len(args) > 1 && args[1] == "--json" {
				b, _ := json.Marshal(struct {
					Version string `json:"version"`
					Floor   string `json:"floor"`
				}{version, floor})
				fmt.Fprintln(stdout, string(b))
				return 0
			}
			fmt.Fprintln(stdout, "serverdock-agent", version)
			return 0
		case "help", "-h", "--help":
			usage(stdout)
			return 0
		}
	}
	return a.Main(args, stderr)
}

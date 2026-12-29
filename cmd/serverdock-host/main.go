// Command serverdock-host is the root helper of a connected server (plan 0062 D2). This
// version has its own check and `ping`, which the installer of a new version uses. It does
// not serve its sockets yet: that comes with the move of the root side out of the panel's
// program, and until then it is not released.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostroot"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, checks.HostReadSocket, checks.HostJobSocket))
}

func run(args []string, stdout, stderr io.Writer, sockets ...string) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: serverdock-host <version|selfcheck|ping>")
		return 2
	}
	var err error
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, version)
	case "selfcheck":
		// What the updater compares with the signed manifest before it puts a file in place.
		if _, err = release.ParseSemVer(version); err == nil {
			err = hostroot.CheckList()
		}
		if err == nil {
			fmt.Fprintln(stdout, version, runtime.GOOS, runtime.GOARCH)
		}
	case "ping":
		err = hostroot.PingSockets(context.Background(), sockets...)
	default:
		fmt.Fprintln(stderr, "usage: serverdock-host <version|selfcheck|ping>")
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "serverdock-host:", err)
		return 1
	}
	return 0
}

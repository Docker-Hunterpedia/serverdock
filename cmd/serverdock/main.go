// Command serverdock is the single ServerDock binary: server | app | agent | audit | admin | servers | state | install | upgrade | update | uninstall | ssh | host-jobs | host-shell | doctor | status | start | stop | bench | verify-manifest | version.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/appcli"
	"github.com/Docker-Hunterpedia/serverdock/internal/lockfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/netprobe"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	proxy.RegisterCertCheck()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "version":
		return versionMain(args[1:], stdout, stderr)
	case "server":
		return serverMain(args[1:], stderr)
	case "app":
		restrictUmask()
		return appcli.Main(args[1:], stdout, stderr)
	case "up":
		restrictUmask()
		return appcli.Up(args[1:], stdout, stderr)
	case "net-probe": // the helper of a connection test runs this program (plan 0053)
		return netprobe.Main(args[1:], stdout)
	case "agent":
		return agentMain(args[1:], stderr)
	case "audit":
		return auditMain(args[1:], stdout, stderr)
	case "admin":
		return adminResetMain(args[1:], os.Stdin, stdout, stderr)
	case "access":
		restrictUmask()
		return accessMain(args[1:], stdout, stderr)
	case "shield":
		restrictUmask()
		return shieldMain(args[1:], stdout, stderr)
	case "install":
		return installMain(args[1:], stdout, stderr)
	case "upgrade":
		return upgradeMain(args[1:], stdout, stderr)
	case "uninstall":
		return uninstallMain(args[1:], stdout, stderr)
	case "doctor":
		return doctorMain(args[1:], stdout, stderr)
	case "status":
		return statusMain(args[1:], stdout, stderr)
	case "start":
		return startMain(args[1:], stdout, stderr)
	case "stop":
		return stopMain(args[1:], stdout, stderr)
	case "bench":
		return benchMain(args[1:], stdout, stderr)
	case "servers":
		restrictUmask()
		return serversMain(args[1:], stdout, stderr)
	case "state":
		return stateMain(args[1:], os.Stdin, stdout, stderr)
	case "update":
		return updateMain(args[1:], stdout, stderr)
	case "host-update":
		return hostUpdateMain(args[1:], stdout, stderr)
	case "host-updates":
		return hostUpdatesMain(args[1:], stdout, stderr)
	case "ssh":
		return sshMain(args[1:], stdout, stderr)
	case "firewall":
		return firewallMain(args[1:], stdout, stderr)
	case "host-jobs":
		return hostJobsMain(args[1:], stdout, stderr)
	case "host-job", "host-read":
		return hostHelperMain(args[0], args[1:], stderr)
	case lockfile.ChildArg:
		return lockfile.ChildMain(os.Stdin, stdout)
	case vuln.ChildArg:
		return vuln.ChildMain(os.Stdin, stdout)
	case hostKeysChildArg:
		return hostKeysChildMain(os.Stdin, stdout)
	case "host-shell", "host-shell-session":
		return hostShellMain(args, stdout, stderr)
	case "verify-manifest":
		return verifyManifestMain(args[1:], stdout, stderr, release.ProductionKeys)
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "serverdock: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: serverdock <server|app|up|agent|audit|admin|access|shield|servers|state|install|upgrade|update|uninstall|host-updates|host-jobs|host-shell|firewall|ssh|doctor|status|start|stop|bench|verify-manifest|version> [flags]")
}

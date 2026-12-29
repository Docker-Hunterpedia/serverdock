package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// dockerAdapter answers the checks' Docker questions from the real client. It talks to
// the default socket only: a non-default DOCKER_HOST is refused before it is used.
type dockerAdapter struct{ c *dockerapi.Client }

func (d dockerAdapter) Facts(ctx context.Context) (checks.DockerFacts, error) {
	engine, _, err := d.c.Info(ctx)
	if err != nil {
		return checks.DockerFacts{}, mapDockerErr(err)
	}
	root, err := d.c.DataRoot(ctx)
	if err != nil {
		return checks.DockerFacts{}, mapDockerErr(err)
	}
	return checks.DockerFacts{Version: engine, DataRoot: root}, nil
}

func (d dockerAdapter) PublishedPorts(ctx context.Context) ([]checks.Published, error) {
	cs, err := d.c.ContainerPorts(ctx)
	if err != nil {
		return nil, mapDockerErr(err)
	}
	var out []checks.Published
	for _, c := range cs {
		for _, p := range c.Ports {
			out = append(out, checks.Published{Container: c.Name, HostIP: p.HostIP, HostPort: p.HostPort, Proto: p.Proto, Ours: c.Instance != ""})
		}
	}
	return out, nil
}

func (d dockerAdapter) Names(ctx context.Context) ([]string, []string, error) {
	cs, err := d.c.ContainerList(ctx, dockerapi.ListOptions{})
	if err != nil {
		return nil, nil, mapDockerErr(err)
	}
	var containers []string
	for _, c := range cs {
		containers = append(containers, c.Names...)
	}
	services, err := d.c.ServiceNames(ctx)
	if err != nil {
		return nil, nil, mapDockerErr(err)
	}
	return containers, services, nil
}

// mapDockerErr turns "this user may not open the socket" into checks.ErrPermission, so a
// non-root run says "unknown" and not "Docker is not running".
func mapDockerErr(err error) error {
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, os.ErrPermission) {
		return checks.ErrPermission
	}
	return err
}

// readDatabaseReadOnly is the checks' database look: store.OpenReadOnly, which never
// writes, takes no lock and creates no file, and applies the very check a start makes
// (the schema is one this program knows, no migration was edited, no gap).
func readDatabaseReadOnly(dir string) (checks.DBState, error) {
	ro, err := store.OpenReadOnly(dir, readOnlyOptions(dir))
	if err != nil {
		if store.IsRefusal(err) {
			return checks.DBState{Refused: err.Error()}, nil
		}
		if store.IsUnmergedWAL(err) {
			return checks.DBState{Unclean: true}, nil
		}
		return checks.DBState{}, err
	}
	defer ro.Close()
	return checks.DBState{Schema: ro.Schema}, nil
}

// systemEnv is the real host as the checks see it.
func systemEnv(mode checks.Mode, data, dockerGroup string, skip []string) (checks.Env, func()) {
	client := dockerapi.New(dockerapi.DefaultSocket)
	return checks.Env{
		Mode:        mode,
		FS:          checks.OSFS{},
		Run:         checks.ExecRunner{},
		Docker:      dockerAdapter{c: client},
		DB:          readDatabaseReadOnly,
		Getenv:      os.Getenv,
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		Data:        data,
		DockerGroup: dockerGroup,
		Skip:        skip,
	}, client.Close
}

// installMain implements `serverdock install --check [--json] [--data DIR]
// [--docker-group NAME] [--skip-check NAME]...`: the pre-flight of plan 0009 D11.
// It changes nothing. Exit codes: 0 nothing refused; 10 Docker missing or older than 25;
// 11 only containers hold ports 80 and 443 (--beside installs beside them); 1 any other refusal; 2 usage. Without --check it runs the guards, the prompts, the placement and the start.
func installMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	check := fs.Bool("check", false, "run the pre-flight checks and change nothing")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	group := fs.String("docker-group", "", "the group the Docker socket belongs to, when it is not docker")
	var skip stringList
	var io_ installOpts
	fs.BoolVar(&io_.Beside, "beside", false, "install beside another panel or container that holds ports 80 and 443: the panel is on port 8443 and nothing of it is changed")
	fs.StringVar(&io_.Stage, "stage", "", "the staging directory of the verified release (install.sh and upgrade set it)")
	fs.StringVar(&io_.Manifest, "manifest", "", "the release manifest to verify and keep")
	fs.StringVar(&io_.Sig, "sig", "", "the manifest's signature")
	fs.BoolVar(&io_.Yes, "yes", false, "answer the prompts with yes (the jobs and DATA-copy questions of an update)")
	fs.BoolVar(&io_.Reinstall, "reinstall", false, "repair: install again even when the install is complete")
	fs.StringVar(&io_.DowngradeTo, "downgrade-to", "", "consent to install this older version over a newer one")
	fs.BoolVar(&io_.AllowBelowFloor, "allow-below-floor", false, "accept a version below the security floor (recorded)")
	fs.BoolVar(&io_.NoHostUpdates, "no-host-updates", false, "do not set up server (Linux) updates from the panel, and turn them off if they are on")
	fs.BoolVar(&io_.NoHostJobs, "no-host-jobs", false, "do not set up the server buttons of the panel, and turn them off if they are on")
	fs.Var(&skip, "skip-check", "skip a check that refuses (repeatable; recorded). One of: "+strings.Join(checks.SkippableNames(), ", "))
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock install: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if err := checks.ValidateSkip(skip); err != nil {
		fmt.Fprintln(stderr, "serverdock install:", err)
		return 2
	}
	if !*check {
		if io_.Manifest == "" || io_.Sig == "" {
			fmt.Fprintln(stderr, "serverdock install: --manifest and --sig are required (install.sh and `serverdock upgrade` pass them). To only run the pre-flight checks: serverdock install --check. Nothing was changed.")
			return 2
		}
		io_.Skip, io_.DockerGroup, io_.Data = skip, *group, *data
		env, err := realInstallEnv(stdout, io_)
		if err != nil {
			fmt.Fprintln(stderr, "serverdock install:", err)
			return 1
		}
		installTestHook(env) // nothing in a release build
		return runInstall(context.Background(), env, io_)
	}
	env, closeDocker := systemEnv(checks.ModeInstall, *data, *group, skip)
	defer closeDocker()
	env.Beside = io_.Beside
	return printReport(checks.Run(context.Background(), env), *asJSON, stdout, stderr)
}

// doctorMain implements `serverdock doctor [--json] [--data DIR] [--docker-group NAME]`.
// It reads files, the database (read-only) and Docker, and never the control socket.
// Exit codes: 0 no problem; 1 at least one problem; 2 usage.
func doctorMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	group := fs.String("docker-group", "", "the group the Docker socket belongs to, when it is not docker (default: the service's own setting)")
	bundlePath := fs.String("bundle", "", "also write a redacted support bundle (tar.gz) to this new file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock doctor: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	env, closeDocker := systemEnv(checks.ModeDoctor, *data, *group, nil)
	defer closeDocker()
	rep := checks.Run(context.Background(), env)
	code := printReport(rep, *asJSON, stdout, stderr)
	writeHostStatus(rep, os.Geteuid(), checks.HostStateDir, time.Now(), stderr)
	if !*asJSON {
		doctorKeyNotes(*data, stdout)
	}
	if *bundlePath != "" {
		if bcode := writeSupportBundle(*bundlePath, *data, rep, stdout, stderr); bcode != 0 {
			return bcode
		}
	}
	return code
}

func printReport(rep *checks.Report, asJSON bool, stdout, stderr io.Writer) int {
	if asJSON {
		if err := rep.WriteJSON(stdout); err != nil {
			fmt.Fprintln(stderr, "serverdock:", err)
			return 1
		}
	} else {
		rep.WriteText(stdout)
	}
	return rep.Exit
}

// writeHostStatus records the doctor's root-only answers (sshd -T, the firewall) in the
// host status file the panel reads (plan 0015 D10, C2). Only root writes it: a doctor
// run as anyone else changes nothing. A failure is said on stderr and does not change
// the exit code, since the report itself is complete.
func writeHostStatus(rep *checks.Report, euid int, dir string, now time.Time, stderr io.Writer) bool {
	if euid != 0 {
		return false
	}
	if err := checks.WriteHostStatus(dir, checks.HostStatusFromReport(rep, now)); err != nil {
		fmt.Fprintf(stderr, "serverdock doctor: could not write the host status for the panel: %v\n", err)
		return false
	}
	return true
}

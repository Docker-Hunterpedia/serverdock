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
			out = append(out, checks.Published{Container: c.Name, HostPort: p.HostPort, Proto: p.Proto})
		}
	}
	return out, nil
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
// 1 any other refusal; 2 usage. The install itself comes in a later step.
func installMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	check := fs.Bool("check", false, "run the pre-flight checks and change nothing")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	group := fs.String("docker-group", "", "the group the Docker socket belongs to, when it is not docker")
	var skip stringList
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
	if !*check {
		fmt.Fprintln(stderr, "serverdock install: only `install --check` is available in this build; the installer itself is not built yet. Nothing was changed.")
		return 2
	}
	if err := checks.ValidateSkip(skip); err != nil {
		fmt.Fprintln(stderr, "serverdock install:", err)
		return 2
	}
	env, closeDocker := systemEnv(checks.ModeInstall, *data, *group, skip)
	defer closeDocker()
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
	return printReport(checks.Run(context.Background(), env), *asJSON, stdout, stderr)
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

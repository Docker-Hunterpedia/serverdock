package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// check.run (plan 0049 D4, D12): `doctor` as root, without the parts that open the database
// or read ServerDock's data, and what the two repairs would act on. It changes nothing and
// writes nothing.

func (h *hostJobEnv) doctor(ctx context.Context) *checks.Report {
	if h.Doctor != nil {
		return h.Doctor(ctx)
	}
	env, closeDocker := systemEnv(checks.ModeDoctor, instData, "", nil)
	defer closeDocker()
	env.Omit = checks.OwnIDs()
	return checks.Run(ctx, env)
}

// ownChecks are the checks that read ServerDock's data, made by the service as itself.
func ownChecks(data string) func(context.Context) []checks.Result {
	return func(ctx context.Context) []checks.Result {
		return checks.OwnResults(ctx, checks.Env{Mode: checks.ModeDoctor, FS: checks.OSFS{}, Data: data})
	}
}

func rootCheck(ctx context.Context, h *hostJobEnv) (any, string) {
	// What the repairs would act on is read first: the checks below may use up the time.
	out := hostjob.RootCheck{Packages: h.packagesState(ctx)}
	differs, foreign, ok := h.installDiff(ctx)
	out.Compared, out.Differs, out.Foreign = ok, differs, foreign
	if u, err := h.showUnit(ctx, "docker.service"); err == nil && u.ID != "" {
		out.DockerStopped = u.Active == "inactive" || u.Active == "failed"
	}
	if rep := h.doctor(ctx); rep != nil {
		out.Results = rep.Results
	}
	return out, ""
}

// halfDone are the states of a package that `dpkg --configure -a` is there to finish, or
// that show an installation that stopped.
var halfDone = map[string]bool{"unpacked": true, "half-configured": true, "half-installed": true,
	"triggers-awaited": true, "triggers-pending": true}

// packagesState says whether an installation of packages stopped part way. While another
// program holds dpkg's lock, half done is what an installation looks like.
func (h *hostJobEnv) packagesState(ctx context.Context) string {
	release, err := lockDpkg(h.Install.p(dpkgLock))
	if err != nil {
		return hostjob.PackagesBusy
	}
	release()
	names, err := os.ReadDir(h.Install.p(checks.DpkgUpdatesDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return hostjob.PackagesUnknown
	}
	if len(names) > 0 {
		return hostjob.PackagesInterrupted
	}
	lines, err := h.lines(ctx, hostProgEnv, "dpkg-query", "-W", "-f=${db:Status-Status}\n")
	if err != nil {
		return hostjob.PackagesUnknown
	}
	for _, l := range lines {
		if halfDone[strings.TrimSpace(l)] {
			return hostjob.PackagesInterrupted
		}
	}
	return hostjob.PackagesFine
}

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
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
	env.DockerWait = 3 * time.Second // of the few seconds that a read has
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
	out := hostpanel.RootCheck{Packages: h.packagesState(ctx)}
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

// halfDone are the states of a package that `dpkg --configure -a` finishes. A package that
// is "half-installed" has to be installed again, which only a person can decide.
var halfDone = map[string]bool{"unpacked": true, "half-configured": true, "triggers-awaited": true, "triggers-pending": true}

// dpkgBusy asks whether another program holds dpkg's lock, without taking it: an apt that
// starts at this moment must not fail because somebody looked.
func dpkgBusy(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0}
	return syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk) != nil || lk.Type != syscall.F_UNLCK
}

// packagesState says whether an installation of packages stopped part way. While another
// program holds dpkg's lock, half done is what an installation looks like.
func (h *hostJobEnv) packagesState(ctx context.Context) string {
	lock := h.Install.p(dpkgLock)
	if dpkgBusy(lock) {
		return hostjob.PackagesBusy
	}
	state := h.packagesFound(ctx)
	// An installation that began while this looked is no fault either.
	if state != hostjob.PackagesFine && dpkgBusy(lock) {
		return hostjob.PackagesBusy
	}
	return state
}

func (h *hostJobEnv) packagesFound(ctx context.Context) string {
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
	state := hostjob.PackagesFine
	for _, l := range lines {
		switch s := strings.TrimSpace(l); {
		case halfDone[s]:
			return hostjob.PackagesInterrupted
		case s == "half-installed":
			state = hostjob.PackagesBroken
		}
	}
	return state
}

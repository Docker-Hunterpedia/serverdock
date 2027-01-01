package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The two repairs (plan 0049 D12). repair.serverdock compares what is installed with what
// this program, which root has just verified, would install; only when something differs
// does it run `serverdock upgrade --reinstall` for this same version. repair.packages
// finishes what an interrupted installation of packages left. Neither takes a value: a
// caller decides only when, and nothing happens while nothing is wrong.

const (
	// maxInstalled bounds the installed program that is hashed.
	maxInstalled = 512 << 20
	// wrapperMark is how a wrapper of ServerDock begins.
	wrapperMark = "#!/bin/sh\n# Written by `serverdock install`"
)

// diff collects what differs and what is not ours. unknown: systemd did not answer, so
// nothing may be concluded.
type diff struct {
	differs, foreign []string
	unknown          bool
}

// enabled judges what systemd says of a unit that must be enabled. No answer is not "not
// enabled", unless a file is missing: then there is nothing it could answer about.
func (d *diff) enabled(ctx context.Context, e *installEnv, part, unit string, missing bool) {
	switch strings.TrimSpace(e.systemctlOut(ctx, "is-enabled", unit)) {
	case "enabled":
	case "":
		if !missing {
			d.unknown = true
			return
		}
		d.add(part)
	default:
		d.add(part)
	}
}

// file judges a file of root: missing and changed differ; a link, another kind of entry or
// a file that does not begin as ours do is foreign. mode is 0 where it does not matter.
func (d *diff) file(e *installEnv, part, abs, mark, want string, mode fs.FileMode) {
	kind, st, err := lstatKind(e.p(abs))
	switch {
	case err != nil || kind != "" && kind != "file":
		d.not(part)
		return
	case kind == "":
		d.add(part)
		return
	}
	b, err := readCapped(e.p(abs), 64<<10)
	switch {
	case err != nil || !strings.HasPrefix(string(b), mark) || statUID(st) != e.RootUID:
		d.not(part)
	case string(b) != want || mode != 0 && st.Mode().Perm() != mode:
		d.add(part)
	}
}

func (d *diff) add(part string) {
	if !slices.Contains(d.differs, part) {
		d.differs = append(d.differs, part)
	}
}

func (d *diff) not(part string) {
	if !slices.Contains(d.foreign, part) {
		d.foreign = append(d.foreign, part)
	}
}

// units judges a group of unit files that install writes. One foreign file leaves the whole
// group alone: install would not enable it. enabled are the units that must be enabled.
func (d *diff) units(ctx context.Context, e *installEnv, part string, files map[string]string, enabled []string) {
	var one diff
	for abs, text := range files {
		one.file(e, part, abs, unitHeader+"\n", text, 0)
	}
	if len(one.foreign) > 0 {
		d.not(part)
		return
	}
	for _, name := range enabled {
		one.enabled(ctx, e, part, name, len(one.differs) > 0)
	}
	d.unknown = d.unknown || one.unknown
	if len(one.differs) > 0 {
		d.add(part)
	}
}

// readInData reads a file below DATA, which the service can change: it does not wait on a
// FIFO and reaches nothing outside DATA. A link that stays inside DATA may be followed: what
// is read is only hashed or held against a signature.
func readInData(r *os.Root, rel string, limit int64, w io.Writer) error {
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return errors.New("not a plain file of a size that can be read")
	}
	n, err := io.Copy(w, io.LimitReader(f, limit+1))
	if err == nil && n > limit {
		err = errors.New("too large")
	}
	return err
}

// unitDockerGroup is the Docker group that install wrote in our unit, or "".
func (e *installEnv) unitDockerGroup() string {
	if exists, ours := e.ourUnitFile(instUnit); !exists || !ours {
		return ""
	}
	b, err := readCapped(e.p(instUnit), 64<<10)
	if err != nil {
		return ""
	}
	if m := unitGroupRe().FindSubmatch(b); m != nil && validDockerGroup(string(m[1])) {
		return string(m[1])
	}
	return ""
}

// signedProgram is the hash of this version's program and its floor, from the signed list
// kept beside the installed program. ok is false when that list is missing or not right.
func (e *installEnv) signedProgram(r *os.Root) (sum, floor string, ok bool) {
	var mb, sb strings.Builder
	name := path.Join("bin", "serverdock-release-"+e.Version+".txt")
	if readInData(r, name, release.MaxManifestSize, &mb) != nil || readInData(r, name+".sig", release.MaxSignatureSize, &sb) != nil {
		return "", "", false
	}
	m, err := e.verifySigned([]byte(mb.String()), []byte(sb.String()))
	if err != nil || m.Version != e.Version {
		return "", "", false
	}
	f, found := m.FindBinary(e.GOOS, e.GOARCH)
	return f.SHA256, m.Floor, found
}

// keysCurrent says the release keys on the host are what ensureKeys leaves: each key of this
// program with its own text, and no file of a retired one. Other keys are not judged.
func (e *installEnv) keysCurrent() bool {
	retired, err := e.readRetired()
	if err != nil {
		return false
	}
	for id := range retired {
		if kind, _, _ := lstatKind(e.p(path.Join(instKeys, id+".pem"))); keyIDRe().MatchString(id) && kind != "" {
			return false
		}
	}
	for _, k := range e.Keys.Keys {
		if retired[k.ID] {
			continue
		}
		want, err := keyPEM(k.Pub)
		if err != nil {
			return false
		}
		p := e.p(path.Join(instKeys, k.ID+".pem"))
		if have, err := readCapped(p, 16<<10); err != nil || string(have) != string(want) {
			return false
		}
	}
	return true
}

// installDiff holds what is installed against this program, which is the installed version.
// ok is false when that cannot be done: nothing may be concluded then. It changes nothing.
func (h *hostJobEnv) installDiff(ctx context.Context) (differs, foreign []string, ok bool) {
	e := h.Install
	if _, err := release.ParseSemVer(e.Version); err != nil || !e.hostSupported() {
		return nil, nil, false
	}
	var d diff

	// The program and its signed list. DATA and DATA/bin are real directories.
	for _, dir := range []string{instData, instData + "/bin"} {
		if kind, _, err := lstatKind(e.p(dir)); err != nil || kind != "dir" && kind != "" {
			d.not(hostjob.PartProgram)
		}
	}
	floor := ""
	if len(d.foreign) == 0 {
		r, err := e.dataRoot()
		if err != nil {
			return nil, nil, false
		}
		defer r.Close()
		want, f, signed := e.signedProgram(r)
		floor = f
		if !signed {
			d.add(hostjob.PartManifest)
			// The running helper is the verified copy of this version.
			if want, _, err = hashFileCapped(e.SelfPath, maxInstalled); err != nil {
				return nil, nil, false
			}
		}
		sum := sha256.New()
		switch kind, _, _ := lstatKind(e.p(instData + "/bin/serverdock")); {
		case kind == "":
			d.add(hostjob.PartProgram)
		case kind != "file":
			d.not(hostjob.PartProgram)
		case readInData(r, path.Join("bin", "serverdock"), maxInstalled, sum) != nil || hex.EncodeToString(sum.Sum(nil)) != want:
			d.add(hostjob.PartProgram)
		}
	}

	d.file(e, hostjob.PartWrapper, instWrapper, wrapperMark, wrapperScript, 0o755)

	// The service's unit: ours, with the Docker group that install chose.
	d.file(e, hostjob.PartUnit, instUnit, unitHeader+"\n", unitText(e.unitDockerGroup()), 0)
	unitKind, _, _ := lstatKind(e.p(instUnit))
	d.enabled(ctx, e, hostjob.PartAutostart, "serverdock", unitKind == "")

	if !e.keysCurrent() {
		d.add(hostjob.PartKeys)
	}
	switch b, err := readCapped(e.p(instFloor), 64); {
	case errors.Is(err, fs.ErrNotExist):
		d.add(hostjob.PartFloor)
	case err != nil:
		d.not(hostjob.PartFloor)
	default:
		have := strings.TrimSpace(string(b))
		if _, perr := release.ParseSemVer(have); perr != nil {
			d.not(hostjob.PartFloor)
		} else if floor != "" && versionOlder(have, floor) {
			d.add(hostjob.PartFloor)
		}
	}

	// The other units, unless the console turned them off.
	if !e.hostJobsMarker() {
		files := map[string]string{}
		for name, text := range hostJobUnits() {
			files[checks.HostJobsUnitPath(name)] = text
		}
		d.units(ctx, e, hostjob.PartButtonUnits, files, checks.HostJobsSockets)
	}
	// Server updates that were never set up are a state, not damage.
	if !e.hostMarker() && slices.ContainsFunc(slices.Collect(maps.Keys(hostUnitFiles())), func(abs string) bool {
		kind, _, err := lstatKind(e.p(abs))
		return err != nil || kind != ""
	}) {
		d.units(ctx, e, hostjob.PartUpdateUnits, hostUnitFiles(), hostPathUnits())
	}
	// The terminal's units are only there once it was turned on, and only ours are written.
	for abs, text := range hostShellUnits() {
		if exists, ours := e.ourUnitFile(abs); exists && ours {
			if b, err := readCapped(e.p(abs), 8<<10); err != nil || string(b) != text {
				d.add(hostjob.PartShellUnits)
			}
		}
	}
	// The profile for builds, where the installer writes it.
	if _, err := os.Lstat(e.p(build.UserNSRestrictSysctl)); err == nil {
		if fi, err := os.Stat(e.p(path.Dir(build.AppArmorProfilePath))); err == nil && fi.IsDir() {
			d.file(e, hostjob.PartBuildProfile, build.AppArmorProfilePath, "", build.AppArmorProfileText, 0)
		}
	}
	slices.Sort(d.differs)
	slices.Sort(d.foreign)
	return d.differs, d.foreign, !d.unknown && ctx.Err() == nil
}

// reinstall runs `serverdock upgrade --reinstall --yes` for the installed version, from the
// release page and never below the floor, as a person at the console would. started says the
// new program's install was run: before that nothing is changed. The install lock is kept
// over the download and given up only for that program, which takes it: an uninstall at the
// console that fitted in between would be undone.
func (h *hostJobEnv) reinstall(ctx context.Context) (code int, started bool) {
	e := *h.Install
	if e.Life.HTTP == nil {
		e.Life = realLifeHooks()
		installTestHook(&e) // nothing in a release build
	}
	run := e.Life.RunNew
	if run == nil {
		run = execNew
	}
	e.Life.RunNew = func(ctx context.Context, path string, args []string, out io.Writer) (int, error) {
		started = true
		h.releaseLock()
		return run(ctx, path, args, out)
	}
	// The unit's 0077 is for the job's own files; an install is made with the usual mask.
	defer syscall.Umask(syscall.Umask(0o022))
	code = runUpgrade(ctx, &e, upgradeOpts{Version: e.Version, Reinstall: true, Yes: true, BaseURL: repairBaseURL()})
	return code, started
}

func (h *hostJobEnv) serverDockActive(ctx context.Context) bool {
	lines, err := h.lines(ctx, hostProgEnv, "systemctl", "is-active", "--", hostjob.UnitServerDock)
	return err == nil && len(lines) > 0 && strings.TrimSpace(lines[0]) == "active"
}

func runRepair(ctx context.Context, h *hostJobEnv, _ map[string]string, step func(string), out *hostjob.Output) string {
	differs, foreign, ok := h.installDiff(ctx)
	if !ok {
		return hostjob.ReasonNoCompare
	}
	if i := slices.IndexFunc(foreign, hostjob.Blocking); i >= 0 {
		out.Detail = foreign[i]
		return hostjob.ReasonForeignFile
	}
	if len(differs) == 0 {
		// A file that is not ours is all that is wrong: that is not "nothing to repair".
		if len(foreign) > 0 {
			out.Detail = foreign[0]
			return hostjob.ReasonForeignFile
		}
		return ""
	}
	if !h.note(differs) {
		return hostjob.ReasonNoRecord
	}
	step(hostjob.StepWorking)
	if h.hook("compared") != nil {
		return hostjob.ReasonStopped
	}
	code, started := h.reinstall(ctx)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if code != 0 {
		if !started {
			return hostjob.ReasonDownload
		}
		// A repair that failed must not leave the dashboard down.
		if !h.serverDockActive(cctx) {
			_, _ = h.lines(cctx, hostProgEnv, "systemctl", "reset-failed", "--", hostjob.UnitServerDock)
			if err := h.do(cctx, out, "systemctl", "start", "--", hostjob.UnitServerDock); err != nil {
				h.Install.say("host-job: ServerDock could not be started again: %v", err)
			}
		}
		return hostjob.ReasonUnfinished
	}
	step(hostjob.StepChecking)
	left, _, ok := h.installDiff(cctx)
	switch {
	case !ok:
		return hostjob.ReasonStillDiffers
	case len(left) > 0:
		out.Detail = left[0]
		return hostjob.ReasonStillDiffers
	}
	h.pause(cctx, settle)
	if !h.serverDockActive(cctx) {
		return hostjob.ReasonCrashed
	}
	return ""
}

func runRepairPackages(ctx context.Context, h *hostJobEnv, _ map[string]string, step func(string), out *hostjob.Output) string {
	e := h.Install
	if !e.hostSupported() {
		return hostjob.ReasonUnsupported
	}
	// What the console turned off stays off: this is a server update.
	if e.hostMarker() && !e.hostMarkerByPanel() {
		return hostjob.ReasonUpdatesConsole
	}
	switch h.packagesState(ctx) {
	case hostjob.PackagesFine:
		return ""
	case hostjob.PackagesBusy:
		return hostjob.ReasonPackages
	case hostjob.PackagesBroken:
		return hostjob.ReasonPackagesBroken
	case hostjob.PackagesUnknown:
		return failedReason(ctx)
	}
	if !h.note([]string{hostjob.PartPackages}) {
		return hostjob.ReasonNoRecord
	}
	step(hostjob.StepWorking)
	// The options of the dashboard's updates (ADR 0028): settings that were changed stay.
	err := h.do(ctx, out, "dpkg", "--force-confdef", "--force-confold", "--configure", "-a")
	if ctx.Err() != nil {
		return hostjob.ReasonStopped
	}
	switch state := h.packagesState(ctx); {
	case state == hostjob.PackagesInterrupted || state == hostjob.PackagesBroken:
		return hostjob.ReasonPackagesBroken
	case err != nil || state == hostjob.PackagesUnknown:
		return hostjob.ReasonCommand
	}
	return "" // also when another program has begun to install packages since
}

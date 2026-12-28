package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The backup folders (plan 0049 D10): the only job that takes a path. The shape is narrow
// (checks.ValidFolder), root walks it from / through no link, and everything above the
// folder must be root's and closed to others, so that nobody else can move it afterwards.
// Root keeps the list, writes the drop-in from it and restarts ServerDock.

const (
	foldersHeader = "# Written by ServerDock: the folders the dashboard allowed for backups. Change them there.\n"
	lostAndFound  = "lost+found"
)

func foldersDropIn(list []string) string {
	b := strings.Builder{}
	b.WriteString(unitHeader + "\n# The backup folders allowed in the dashboard. With \"-\" a disk that is not mounted does not\n# keep ServerDock from starting.\n[Service]\n")
	for _, p := range list {
		b.WriteString("ReadWritePaths=-" + p + "\n")
	}
	return b.String()
}

// foldersDropInOurs says whether the drop-in is there and whether ServerDock wrote it.
func (e *installEnv) foldersDropInOurs() (exists, ours bool) {
	return e.ourUnitFile(checks.HostFoldersDropIn)
}

// foldersLeft says uninstall has something of the folders to remove.
func (e *installEnv) foldersLeft() bool {
	_, ours := e.foldersDropInOurs()
	_, err := os.Lstat(e.p(checks.HostFoldersPath))
	return ours || err == nil
}

// removeFolders is uninstall's part: the drop-in and the list. The folders stay.
func (e *installEnv) removeFolders(ctx context.Context) error {
	if err := removeIfExists(e.p(checks.HostFoldersPath)); err != nil {
		return err
	}
	if _, ours := e.foldersDropInOurs(); !ours {
		return nil
	}
	if err := removeIfExists(e.p(checks.HostFoldersDropIn)); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(e.p(checks.HostFoldersDropIn))) // only when nothing else is in it
	return e.daemonReload(ctx)
}

// writeFolders writes root's list and the drop-in that follows from it; an empty list takes
// both away. The list goes first: the drop-in is always made from it.
func (e *installEnv) writeFolders(list []string) error {
	if len(list) == 0 {
		if err := removeIfExists(e.p(checks.HostFoldersPath)); err != nil {
			return err
		}
		if err := removeIfExists(e.p(checks.HostFoldersDropIn)); err != nil {
			return err
		}
		_ = os.Remove(filepath.Dir(e.p(checks.HostFoldersDropIn)))
		return nil
	}
	if err := e.mkdirRoot(instEtc, 0o755); err != nil {
		return err
	}
	if err := e.writeSystemFile(checks.HostFoldersPath, []byte(foldersHeader+strings.Join(list, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	if err := e.mkdirRoot(path.Dir(checks.HostFoldersDropIn), 0o755); err != nil {
		return err
	}
	return e.writeSystemFile(checks.HostFoldersDropIn, []byte(foldersDropIn(list)), 0o644)
}

// restartServerDock reloads systemd, starts ServerDock anew and looks that it is up. The
// caller of the job goes away with it, and follows the record afterwards.
func (h *hostJobEnv) restartServerDock(ctx context.Context, out *hostjob.Output) error {
	if err := h.do(ctx, out, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	_, _ = h.lines(ctx, hostProgEnv, "systemctl", "reset-failed", "--", hostjob.UnitServerDock)
	if err := h.do(ctx, out, "systemctl", "restart", "--", hostjob.UnitServerDock); err != nil {
		return err
	}
	h.pause(ctx, settle)
	state, err := h.lines(ctx, hostProgEnv, "systemctl", "is-active", "--", hostjob.UnitServerDock)
	if err != nil || len(state) == 0 || strings.TrimSpace(state[0]) != "active" {
		return errExit
	}
	return nil
}

// foldersState is what the folder jobs read first.
func (e *installEnv) foldersState() ([]string, string) {
	if exists, ours := e.foldersDropInOurs(); exists && !ours {
		return nil, hostjob.ReasonForeignFile
	}
	list, err := checks.ReadHostFolders(checks.OSFS{Root: e.Root}, uint32(e.RootUID))
	if err != nil {
		return nil, hostjob.ReasonForeignFile
	}
	return list, ""
}

// takenFolders are the paths a new backup folder may not be, hold or lie in (D10), each
// also as it resolves. list is root's own, without the folder asked for.
func (h *hostJobEnv) takenFolders(ctx context.Context, list []string) ([]string, string) {
	e := h.Install
	taken := append([]string{instData, "/var/lib/docker", "/var/lib/containerd"}, list...)
	lines, err := h.lines(ctx, hostProgEnv, "docker", "info", "--format", "{{.DockerRootDir}}")
	if err != nil || len(lines) == 0 || !path.IsAbs(strings.TrimSpace(lines[0])) {
		return nil, hostjob.ReasonDockerRoot
	}
	taken = append(taken, path.Clean(strings.TrimSpace(lines[0])))
	env, err := readCapped(e.p(instServerEnv), 64<<10)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, hostjob.ReasonCommand
	}
	for _, flag := range []string{"bind-root", "backup-root"} {
		for _, p := range checks.FlagValues(env, flag) {
			if path.IsAbs(p) {
				taken = append(taken, path.Clean(p))
			}
		}
	}
	root, err := filepath.EvalSymlinks(e.p("/"))
	if err != nil {
		return nil, hostjob.ReasonCommand
	}
	for _, p := range slices.Clone(taken) {
		if real, err := filepath.EvalSymlinks(e.p(p)); err == nil {
			if rel, err := filepath.Rel(root, real); err == nil && !strings.HasPrefix(rel, "..") {
				taken = append(taken, path.Join("/", rel))
			}
		}
	}
	return taken, ""
}

func (h *hostJobEnv) chown(f *os.File, uid, gid int) error {
	if h.Chown != nil {
		return h.Chown(f, uid, gid)
	}
	return f.Chown(uid, gid)
}

// makeFolder walks p from / and makes or takes the last part for the service. undo gives
// back what was changed. Nothing above the last part is made or changed.
func (h *hostJobEnv) makeFolder(p string, svc userInfo) (undo func(), reason string) {
	e := h.Install
	parent, err := openRootChain(e.Root, path.Dir(p), e.RootUID)
	if err != nil {
		return nil, hostjob.ReasonFolderPath
	}
	name := path.Base(p)
	made := false
	switch err := unix.Mkdirat(int(parent.Fd()), name, 0o700); {
	case err == nil:
		made = true
	case !errors.Is(err, unix.EEXIST):
		parent.Close()
		return nil, hostjob.ReasonCommand
	}
	removeMade := func() {
		if made {
			_ = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
		}
	}
	fail := func(reason string) (func(), string) {
		removeMade()
		parent.Close()
		return nil, reason
	}
	dir, err := openDirAt(parent, name)
	if err != nil {
		return fail(hostjob.ReasonFolderPath)
	}
	st, err := fstat(dir)
	if err != nil {
		dir.Close()
		return fail(hostjob.ReasonCommand)
	}
	switch {
	case made || int(st.Uid) == svc.UID:
	case int(st.Uid) == e.RootUID:
		// Root's folder is taken over only while there is nothing in it to hand along.
		names, err := dir.Readdirnames(2)
		if err != nil && !errors.Is(err, io.EOF) {
			dir.Close()
			return fail(hostjob.ReasonCommand)
		}
		if len(names) > 1 || len(names) == 1 && names[0] != lostAndFound {
			dir.Close()
			return fail(hostjob.ReasonFolderFull)
		}
	default:
		dir.Close()
		return fail(hostjob.ReasonFolderOwner)
	}
	oldUID, oldGID, oldMode := int(st.Uid), int(st.Gid), os.FileMode(uint32(st.Mode)&0o777)
	undo = func() {
		if !made {
			_ = h.chown(dir, oldUID, oldGID)
			_ = dir.Chmod(oldMode)
		}
		removeMade()
		dir.Close()
		parent.Close()
	}
	if int(st.Uid) != svc.UID || made {
		err = h.chown(dir, svc.UID, svc.GID)
	}
	if err == nil {
		err = dir.Chmod(0o700)
	}
	if err != nil {
		undo()
		return nil, hostjob.ReasonCommand
	}
	return undo, ""
}

// applyFolders writes the new list and restarts ServerDock with it. When that fails, the
// bytes that were there are put back and ServerDock is started again.
func (h *hostJobEnv) applyFolders(ctx context.Context, old, next []string, out *hostjob.Output) string {
	e := h.Install
	oldDrop, derr := readCapped(e.p(checks.HostFoldersDropIn), 8<<10)
	oldList, lerr := readCapped(e.p(checks.HostFoldersPath), 8<<10)
	err := e.writeFolders(next)
	if err == nil {
		err = h.restartServerDock(ctx, out)
	}
	if err == nil {
		return ""
	}
	out.Add(err.Error())
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if berr := e.writeFolders(old); berr != nil {
		e.say("host-job: the earlier backup folders could not be written back: %v", berr)
	}
	// The very bytes, also where they differ from what this version would write.
	for abs, was := range map[string]struct {
		b   []byte
		err error
	}{checks.HostFoldersDropIn: {oldDrop, derr}, checks.HostFoldersPath: {oldList, lerr}} {
		if was.err == nil {
			if merr := e.mkdirRoot(path.Dir(abs), 0o755); merr == nil {
				merr = e.writeSystemFile(abs, was.b, 0o644)
				if merr != nil {
					e.say("host-job: %s could not be put back: %v", abs, merr)
				}
			}
		}
	}
	if rerr := h.restartServerDock(cctx, out); rerr != nil {
		e.say("host-job: ServerDock did not start again with the earlier settings: %v", rerr)
	}
	return hostjob.ReasonRestart
}

func runFolderAllow(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	e, p := h.Install, v["path"]
	if !checks.ValidFolder(p) {
		return hostjob.ReasonBadValue
	}
	list, reason := e.foldersState()
	if reason != "" {
		return reason
	}
	others := slices.DeleteFunc(slices.Clone(list), func(x string) bool { return x == p })
	if len(others) == checks.MaxFolders {
		return hostjob.ReasonFolderTaken
	}
	taken, reason := h.takenFolders(ctx, others)
	if reason != "" {
		return reason
	}
	if slices.ContainsFunc(taken, func(o string) bool { return inside(p, o) || inside(o, p) }) {
		return hostjob.ReasonFolderTaken
	}
	svc, ok, err := e.LookupUser(serviceUser)
	if err != nil || !ok {
		return hostjob.ReasonUnsupported
	}
	undo, reason := h.makeFolder(p, svc)
	if reason != "" {
		return reason
	}
	step(hostjob.StepRestarting)
	next := list
	if !slices.Contains(next, p) {
		next = append(slices.Clone(list), p)
		slices.Sort(next)
	}
	if reason = h.applyFolders(ctx, list, next, out); reason != "" {
		undo()
	}
	return reason
}

func runFolderRemove(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	e, p := h.Install, v["path"]
	list, reason := e.foldersState()
	if reason != "" {
		return reason
	}
	drop, _ := readCapped(e.p(checks.HostFoldersDropIn), 8<<10)
	// A job that was killed after the list was written left the drop-in: a repeat repairs it.
	if !slices.Contains(list, p) && !strings.Contains(string(drop), "ReadWritePaths=-"+p+"\n") {
		return hostjob.ReasonNoFolder
	}
	step(hostjob.StepRestarting)
	next := slices.DeleteFunc(slices.Clone(list), func(x string) bool { return x == p })
	return h.applyFolders(ctx, list, next, out)
}

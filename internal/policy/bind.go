package policy

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Bind mount rules (plan 0005, "Policy: Bind mounts"). Bind mounts are off
// until at least one bind root is configured. Everything here works on real
// paths (after EvalSymlinks) and treats the host's filesystem through BindFS, so
// tests can stand in owners and modes that a test process cannot create.

// BindStat is what the rules need to know about one directory.
type BindStat struct {
	IsDir bool
	// HasACL is true when the directory has a POSIX access ACL, which can grant
	// access the mode bits do not show. Such a directory is refused.
	HasACL   bool
	Mode     fs.FileMode // permission bits (the low nine)
	UID, GID uint32
}

// BindFS is the host filesystem as the bind rules see it.
type BindFS interface {
	// EvalSymlinks returns the real path (filepath.EvalSymlinks).
	EvalSymlinks(p string) (string, error)
	// Stat describes p, following symlinks.
	Stat(p string) (BindStat, error)
	// Exists reports whether p exists.
	Exists(p string) bool
}

// BindConfig is what NewBindRules needs.
type BindConfig struct {
	// Roots are the --bind-root directories. None means bind mounts are off.
	Roots []string
	// Data is ServerDock's data directory, the Docker socket's path and the
	// directory of the ServerDock binary: all denied. Empty ones are skipped.
	Data, DockerSocket, ExecDir string
	// ControlSocket and DebugSocket are the control plane's and the debug unix
	// sockets (--control-socket, --debug-socket). They may lie outside Data; the
	// directory of each is denied, since a container that could reach the control
	// socket would skip Caddy and its trusted forwarded headers.
	ControlSocket, DebugSocket string
	// DockerRootDir returns Docker's data root from the daemon's info, or "" while
	// it has not been read. While it is empty every bind source is refused: the
	// denied set is never checked partially.
	DockerRootDir func() string
	// InContainer is true when ServerDock itself runs in a container
	// (RunningInContainer). Bind roots are refused then: the paths a container sees
	// are not the host's paths that Docker would mount.
	InContainer bool
	// UID and GID are ServerDock's own user and group. A directory may be owned
	// by root or by UID, and may be group-writable only by group 0 or GID.
	// ServerDock's group must therefore be private to it: every member of GID can
	// then write into a directory the rules accept. (Chosen over refusing every
	// non-root group, which would also refuse the usual "own user, own group"
	// layout of a non-root install.)
	UID, GID uint32
	// LeaveOut keeps a root that cannot be used now (its disk is not mounted, or its folder
	// fails the owner and mode rules) out of the rules, in Unusable, instead of failing: every
	// source under it is refused. Roots that contradict something still fail.
	LeaveOut bool
	// FS is the filesystem; nil means the real one.
	FS BindFS
}

// BindRules judges bind sources. It has no goroutine, timer or cache: the
// denied set is resolved once at construction and the Docker root is asked for
// on each check.
type BindRules struct {
	fs          BindFS
	inContainer bool
	roots       []string // resolved
	unusable    []UnusableRoot
	denied      []string // resolved; "/" is denied as itself only
	dockerR     func() string
	uid         uint32
	gid         uint32
}

// UnusableRoot is a root that was left out (BindConfig.LeaveOut), as far as it resolves, and why.
type UnusableRoot struct{ Root, Reason string }

// errUnusableRoot is what a source under such a root is refused with. A failed deploy shows
// it to everybody who may read the app, so it names neither the root nor the reason.
var errUnusableRoot = errors.New("the bind root it is in could not be used when ServerDock started. Mount its disk, then restart ServerDock")

// RunningInContainer reports whether ServerDock runs in a container
// (/.dockerenv or /run/.containerenv exists).
func RunningInContainer(f BindFS) bool {
	return f.Exists("/.dockerenv") || f.Exists("/run/.containerenv")
}

// systemDenied are the fixed real paths that may never be mounted or be above a
// bind root.
var systemDenied = []string{
	"/var/lib/containerd", "/run", "/var/run",
	"/proc", "/sys", "/dev", "/boot", "/etc", "/usr", "/bin", "/sbin",
	"/lib", "/lib32", "/lib64", "/libx32", "/root",
}

// NewBindRules validates the configured roots and builds the rules. It is
// meant to run once, at start. A root is refused when it is not an existing
// directory (after EvalSymlinks), is equal to, an ancestor of or under a denied
// path, or fails the owner and mode rules on itself or any ancestor up to /.
func NewBindRules(cfg BindConfig) (*BindRules, error) {
	f := cfg.FS
	if f == nil {
		f = osBindFS{}
	}
	r := &BindRules{fs: f, inContainer: cfg.InContainer, dockerR: cfg.DockerRootDir, uid: cfg.UID, gid: cfg.GID}
	if len(cfg.Roots) > 0 && cfg.InContainer {
		return nil, errors.New("bind roots are not supported while ServerDock runs in a container: Docker would mount host paths, not the ones this container sees")
	}
	deny := append([]string{"/"}, systemDenied...)
	for _, p := range []string{cfg.Data, cfg.ExecDir} {
		if p != "" {
			deny = append(deny, p)
		}
	}
	for _, sock := range []string{cfg.DockerSocket, cfg.ControlSocket, cfg.DebugSocket} {
		if sock != "" {
			deny = append(deny, path.Dir(sock))
			// The directory of the real socket too, when the socket path is a link
			// (/var/run/docker.sock -> /run/docker.sock, or another directory entirely).
			if real, err := r.fs.EvalSymlinks(sock); err == nil && path.IsAbs(real) {
				deny = append(deny, path.Dir(path.Clean(real)))
			}
		}
	}
	for _, d := range deny {
		r.denied = appendUnique(r.denied, r.resolveLoose(d))
	}
	var seen []string // every root so far, the ones left out too
	for _, root := range cfg.Roots {
		if err := ValidateBindSourceShape(root); err != nil {
			return nil, fmt.Errorf("bind root %q: %w", shown(root), err)
		}
		real := r.resolveLoose(root)
		if err := r.againstDenied(real, r.denied); err != nil {
			return nil, fmt.Errorf("bind root %q: %w", shown(root), err)
		}
		unusable := r.usableRoot(root)
		if unusable != nil && !cfg.LeaveOut {
			return nil, fmt.Errorf("bind root %q: %w", shown(root), unusable)
		}
		// A root inside another root makes the owner and "other"-bit checks and the
		// overlap rule ambiguous (which root's rules does a source fall under?), so a
		// nested pair is refused at start, naming both. Two spellings of one real
		// path are one root.
		for _, other := range seen {
			if other != real && (within(real, other) || within(other, real)) {
				return nil, fmt.Errorf("bind roots %s and %s are nested: use roots that do not contain each other", shown(other), shown(real))
			}
		}
		if unusable == nil {
			r.roots = appendUnique(r.roots, real)
		} else if !slices.Contains(seen, real) {
			r.unusable = append(r.unusable, UnusableRoot{Root: real, Reason: unusable.Error()})
		}
		seen = appendUnique(seen, real)
	}
	return r, nil
}

// usableRoot says why a root cannot be used now, or nil.
func (r *BindRules) usableRoot(root string) error {
	real, err := r.resolveDir(root)
	if err != nil {
		return err
	}
	if err := r.checkChain(real); err != nil {
		return err
	}
	return r.checkRootLeaf(real)
}

// Unusable are the roots that were left out.
func (r *BindRules) Unusable() []UnusableRoot { return slices.Clone(r.unusable) }

// AllRoots are the usable roots and the ones left out: what may not overlap another
// setting, whether or not the disk is there today.
func (r *BindRules) AllRoots() []string {
	all := r.Roots()
	for _, u := range r.unusable {
		all = append(all, u.Root)
	}
	return all
}

// leftOut refuses a path in a root that was left out.
func (r *BindRules) leftOut(p string) error {
	for _, u := range r.unusable {
		if within(p, u.Root) {
			return errUnusableRoot
		}
	}
	return nil
}

// Roots returns the resolved bind roots (for the startup log).
func (r *BindRules) Roots() []string { return slices.Clone(r.roots) }

// On reports whether any bind root is configured, usable now or not.
func (r *BindRules) On() bool { return len(r.roots)+len(r.unusable) > 0 }

// CheckSource judges a bind source that is already a real path (the agent's
// CheckBindSource hook, which runs after its own EvalSymlinks). It must be an
// existing directory under a root; neither equal to, an ancestor of nor under
// any denied path, Docker's data root included; and it, and every ancestor up
// to /, must pass the owner and mode rules. The roots are judged against the
// denied set again each time, so a Docker root that becomes known later cannot
// leave a root in place that contains it.
func (r *BindRules) CheckSource(real string) error {
	return r.checkSource(real, r.dockerRoot())
}

// dockerRoot asks for Docker's data root (once per call; there is no cache).
func (r *BindRules) dockerRoot() string {
	if r.dockerR == nil {
		return ""
	}
	return r.dockerR()
}

// Checker returns the source check for ONE create or save: Docker's data root is
// read once, here, and every source it judges uses that value, instead of one
// /info call per bind mount (up to ten per create). Nothing is kept past the
// returned function.
func (r *BindRules) Checker() func(real string) error {
	dr := r.dockerRoot()
	return func(real string) error { return r.checkSource(real, dr) }
}

// ResolveMany is Resolve for several sources with one read of Docker's data root.
// It returns the real paths in the order given, or the first refusal.
func (r *BindRules) ResolveMany(srcs []string) ([]string, error) {
	check := r.Checker()
	out := make([]string, len(srcs))
	for i, src := range srcs {
		real, err := r.resolveDir(src)
		if err != nil {
			return nil, fmt.Errorf("bind source %q: %w", shown(src), err)
		}
		if err := check(real); err != nil {
			return nil, fmt.Errorf("bind source %q: %w", shown(src), err)
		}
		out[i] = real
	}
	return out, nil
}

// Outside judges a host path that is only read, never mounted (plan 0044, D: a folder or file
// an adoption copies): its real path, refused when it cannot be resolved or is equal to, above
// or below a denied path, Docker's data root included. No bind root is needed.
func (r *BindRules) Outside(src string) (string, error) {
	if r.inContainer {
		return "", errors.New("ServerDock runs in a container and does not see the host's folders, so none can be adopted (volumes can)")
	}
	if err := ValidateBindSourceShape(src); err != nil {
		return "", err
	}
	real, err := r.fs.EvalSymlinks(src)
	if err != nil {
		return "", errors.New("the path cannot be resolved as ServerDock's user (a private home folder, or /tmp, which ServerDock does not see)")
	}
	if err := ValidateBindSourceShape(real); err != nil {
		return "", err
	}
	dr := r.dockerRoot()
	if dr == "" {
		return "", errors.New("no path can be judged until Docker's data directory is known")
	}
	if err := r.againstDenied(real, appendUnique(slices.Clone(r.denied), r.resolveLoose(dr))); err != nil {
		return "", err
	}
	return real, nil
}

// Copyable is Outside for a path that is about to be read for a copy (plan 0044, D). Docker
// follows the path again when it reads, so a parent that any user can write into refuses it:
// that user could swap what is below it between the check and the read.
func (r *BindRules) Copyable(src string) (string, error) {
	real, err := r.Outside(src)
	if err != nil {
		return "", err
	}
	for cur := path.Dir(real); ; cur = path.Dir(cur) {
		st, err := r.fs.Stat(cur)
		if err != nil {
			return "", fmt.Errorf("%s cannot be checked", shown(cur))
		}
		if st.Mode&0o002 != 0 {
			return "", fmt.Errorf("%s is writable by every user of this server, so what is below it cannot be trusted while it is copied", shown(cur))
		}
		if cur == "/" {
			return real, nil
		}
	}
}

// Normalise is the freshly resolved form of a bind source that was recorded
// earlier: its real path when it still exists, otherwise the cleaned path. It
// never fails and never judges, so the overlap rule can still compare a source
// that has since become unreadable (it counts as itself).
func (r *BindRules) Normalise(p string) string { return r.resolveLoose(p) }

func (r *BindRules) checkSource(real, dr string) error {
	if !r.On() {
		return errors.New("bind mounts are off: no bind root is configured")
	}
	if err := r.leftOut(path.Clean(real)); err != nil {
		return err
	}
	if err := ValidateBindSourceShape(real); err != nil {
		return err
	}
	if dr == "" {
		return errors.New("bind mounts are refused until Docker's data directory is known")
	}
	denied := appendUnique(slices.Clone(r.denied), r.resolveLoose(dr))
	for _, root := range r.roots {
		if err := r.againstDenied(root, denied); err != nil {
			return fmt.Errorf("bind root %q: %w", shown(root), err)
		}
	}
	i := slices.IndexFunc(r.roots, func(root string) bool { return within(real, root) })
	if i < 0 {
		return errors.New("the bind source is not under a bind root")
	}
	root := r.roots[i]
	if real == root {
		// A container with a writable bind could chmod its own mount root open and
		// leave a setuid file or a device node there for host users. A directory the
		// container cannot chmod must sit between host users and the contents.
		return errors.New("the bind source may not be a bind root itself; use a directory inside it")
	}
	// The root is judged again on every check: it is the directory that keeps
	// other host users out of everything below it.
	if err := r.checkRootLeaf(root); err != nil {
		return fmt.Errorf("bind root %q: %w", shown(root), err)
	}
	if err := r.againstDenied(real, denied); err != nil {
		return err
	}
	st, err := r.fs.Stat(real)
	if err != nil || !st.IsDir {
		return errors.New("the bind source is not an existing directory")
	}
	return r.checkChain(real)
}

// Resolve is what the control plane runs at save and at the check stage: the
// shape rules, EvalSymlinks, an existing directory, and CheckSource on the
// result. It returns the real path, which is what a deploy records and Docker
// receives.
func (r *BindRules) Resolve(src string) (string, error) {
	real, err := r.resolveDir(src)
	if err != nil {
		return "", err
	}
	if err := r.CheckSource(real); err != nil {
		return "", err
	}
	return real, nil
}

func (r *BindRules) resolveDir(p string) (string, error) {
	if err := ValidateBindSourceShape(p); err != nil {
		return "", err
	}
	real, err := r.fs.EvalSymlinks(p)
	if err != nil {
		if err := r.leftOut(p); err != nil {
			return "", err // says more than that the path is missing
		}
		return "", errors.New("the path cannot be resolved")
	}
	if err := ValidateBindSourceShape(real); err != nil {
		return "", err
	}
	if st, err := r.fs.Stat(real); err != nil || !st.IsDir {
		return "", errors.New("the path is not an existing directory")
	}
	return real, nil
}

// resolveLoose resolves a denied path when it exists and otherwise keeps it
// cleaned (a denied path that is missing today may appear later).
func (r *BindRules) resolveLoose(p string) string {
	p = path.Clean(p)
	if real, err := r.fs.EvalSymlinks(p); err == nil && path.IsAbs(real) {
		return path.Clean(real)
	}
	return p
}

// againstDenied refuses p when it is equal to, an ancestor of or under a denied
// path. "/" is denied as itself only (every path is under it).
func (r *BindRules) againstDenied(p string, denied []string) error {
	for _, d := range denied {
		switch {
		case p == d:
			return fmt.Errorf("%s is a denied path", shown(d))
		case d == "/":
			// only "/" itself
		case within(p, d):
			return fmt.Errorf("the path is under the denied path %s", shown(d))
		case within(d, p):
			return fmt.Errorf("the path contains the denied path %s", shown(d))
		}
	}
	return nil
}

// checkChain applies the owner and mode rules to p and every ancestor up to /:
//   - owned by root or by ServerDock's user;
//   - not writable by "other" (and p itself has no "other" bit at all);
//   - not group-writable, unless the group is root's or ServerDock's own.
//
// A directory another user can write into lets that user swap what is below it
// for a symlink after the check.
func (r *BindRules) checkChain(p string) error {
	for cur := p; ; cur = path.Dir(cur) {
		st, err := r.fs.Stat(cur)
		if err != nil || !st.IsDir {
			return fmt.Errorf("%s cannot be checked", shown(cur))
		}
		leaf := cur == p
		switch {
		case st.HasACL:
			return fmt.Errorf("%s has a POSIX ACL, which the mode rules cannot judge", shown(cur))
		case st.UID != 0 && st.UID != r.uid:
			return fmt.Errorf("%s is owned by another user than root or ServerDock's", shown(cur))
		case leaf && st.Mode&0o007 != 0:
			return fmt.Errorf("%s has permission bits for other users (chmod o-rwx)", shown(cur))
		case st.Mode&0o002 != 0:
			return fmt.Errorf("%s is writable by other users", shown(cur))
		case st.Mode&0o020 != 0 && st.GID != 0 && st.GID != r.gid:
			return fmt.Errorf("%s is writable by a group that is neither root's nor ServerDock's", shown(cur))
		}
		if cur == "/" {
			return nil
		}
	}
}

// checkRootLeaf is the strict rule for a bind root, run at start and on every
// source check: no permission bits for "other", and group bits only for root's
// group or ServerDock's own.
func (r *BindRules) checkRootLeaf(root string) error {
	st, err := r.fs.Stat(root)
	if err != nil || !st.IsDir {
		return fmt.Errorf("%s cannot be checked", shown(root))
	}
	switch {
	case st.Mode&0o007 != 0:
		return fmt.Errorf("%s has permission bits for other users (chmod o-rwx)", shown(root))
	case st.Mode&0o070 != 0 && st.GID != 0 && st.GID != r.gid:
		return fmt.Errorf("%s has group permission bits for a group that is neither root's nor ServerDock's", shown(root))
	}
	return nil
}

// within reports whether p is base or under it. Both are clean absolute paths.
func within(p, base string) bool {
	if p == base {
		return true
	}
	if base == "/" {
		return strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, base+"/")
}

func appendUnique(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

// CheckBindOverlap refuses bind sources that overlap: no two may be equal to,
// an ancestor of or under one another, within candidate and between candidate
// and existing. All paths must be freshly resolved real paths. existing is the
// other services' sources and the mounts recorded by queued and running
// deploys; pairs inside existing are not judged here (they were checked when
// they were saved). Services may share nothing, so the same path in two
// services is refused too.
func CheckBindOverlap(candidate, existing []string) error {
	for i, a := range candidate {
		for _, b := range candidate[i+1:] {
			if within(a, b) || within(b, a) {
				return fmt.Errorf("bind sources %s and %s overlap", shown(a), shown(b))
			}
		}
		for _, b := range existing {
			if within(a, b) || within(b, a) {
				return fmt.Errorf("bind source %s overlaps %s, which is used elsewhere", shown(a), shown(b))
			}
		}
	}
	return nil
}

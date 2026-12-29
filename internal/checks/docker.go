package checks

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

const dockerCallTimeout = 10 * time.Second

// docker asks the daemon once for its facts.
func (r *runner) docker() (DockerFacts, error) {
	if !r.dockerDone {
		r.dockerDone = true
		switch {
		case r.env.Docker == nil:
			r.dockerErr = errors.New("Docker was not queried")
		case r.dockerNonDefault():
			r.dockerErr = errors.New("DOCKER_HOST is not the default")
		default:
			ctx, cancel := context.WithTimeout(r.ctx, r.dockerWait())
			defer cancel()
			r.dockerFacts, r.dockerErr = r.env.Docker.Facts(ctx)
		}
	}
	return r.dockerFacts, r.dockerErr
}

func (r *runner) dockerWait() time.Duration {
	if r.env.DockerWait > 0 {
		return r.env.DockerWait
	}
	return dockerCallTimeout
}

// dockerNonDefault reports a DOCKER_HOST that is set to anything but the default socket.
func (r *runner) dockerNonDefault() bool {
	h := r.env.getenv("DOCKER_HOST")
	return h != "" && h != dockerSocketURL
}

// validGroupName is a conservative group name: what useradd accepts, so one that can
// never carry a space or a newline into a unit file.
func validGroupName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c == '_':
		case i > 0 && (c >= '0' && c <= '9' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// groupNames finds every name that /etc/group gives a group id (a second line with the
// same gid is a second name for the same group, and the kernel does not care which one a
// tool looks up).
func (r *runner) groupNames(gid uint32) ([]string, error) {
	b, err := r.env.fs().ReadFile("/etc/group", 1<<20)
	if err != nil {
		return nil, err
	}
	want := strconv.FormatUint(uint64(gid), 10)
	var names []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[2] == want && f[0] != "" {
			names = append(names, f[0])
		}
	}
	return names, nil
}

// dockerHostScheme is the scheme of a DOCKER_HOST value, only when the value has "://" and
// the text before it is a short plain scheme; "" otherwise. Nothing else of the value is
// ever shown: it can carry a password, and a value without "://" (user:secret@host) is
// all secret.
func dockerHostScheme(h string) string {
	scheme, _, found := strings.Cut(h, "://")
	if !found || len(scheme) < 1 || len(scheme) > 10 {
		return ""
	}
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+') {
			return ""
		}
	}
	return scheme
}

// checkDockerSocket is D1's check of the Docker socket and of the group that will be
// given access to it (SEC-M2).
func (r *runner) checkDockerSocket() []Result {
	sock := Result{ID: IDDockerSocket, Title: titleOf(IDDockerSocket)}
	grp := Result{ID: IDDockerGroup, Title: titleOf(IDDockerGroup), State: Unknown, Detail: "Not checked, because the Docker socket check did not pass."}

	if h := r.env.getenv("DOCKER_HOST"); h != "" && h != dockerSocketURL {
		// The value is never shown: it can carry a password (tcp://user:pass@host).
		scheme := dockerHostScheme(h)
		switch {
		case strings.HasPrefix(h, "unix://") && (strings.Contains(h, "/run/user/") || strings.Contains(h, "/.docker/run/")):
			sock.Detail = "DOCKER_HOST points to a rootless Docker socket. ServerDock supports the standard Docker socket only."
		case strings.HasPrefix(h, "unix://"):
			sock.Detail = "DOCKER_HOST points to a socket other than " + dockerSocket + ". ServerDock supports the standard Docker socket only."
		default:
			if scheme != "" {
				sock.Detail = "DOCKER_HOST points to a network address (" + scheme + "://...). ServerDock supports the local Docker socket only."
			} else {
				sock.Detail = "DOCKER_HOST is set to an unsupported value. ServerDock supports the local Docker socket only."
			}
		}
		sock.State = Refuse
		sock.Fix = "Unset DOCKER_HOST (sudo drops it by default) so ServerDock uses " + dockerSocket + "."
		return []Result{sock, grp}
	}

	fsys := r.env.fs()
	st, err := fsys.Lstat(dockerSocket)
	switch {
	case err != nil && isNotExist(err):
		sock.State = Unknown
		sock.Detail = "There is no Docker socket at " + dockerSocket + ". The Docker check says what that means."
		return []Result{sock, grp}
	case err != nil:
		sock.State, sock.Detail = Unknown, "Could not look at "+dockerSocket+"."
		return []Result{sock, grp}
	case st.Mode.Type() != modeSocket:
		sock.State = Refuse
		sock.Detail = dockerSocket + " is not a socket (a link or a file stands there instead)."
		sock.Fix = "Docker's socket must be the real socket of Docker Engine."
		return []Result{sock, grp}
	case st.UID != 0:
		sock.State = Refuse
		sock.Detail = fmt.Sprintf("%s is owned by user id %d, not by root. Whoever owns it can control the host.", dockerSocket, st.UID)
		sock.Fix = "Use a normal Docker Engine install, whose socket belongs to root."
		return []Result{sock, grp}
	case st.Mode.Perm() != 0o660:
		sock.State = Refuse
		sock.Detail = fmt.Sprintf("%s has mode %04o. ServerDock needs exactly 0660 (root and one group).", dockerSocket, uint32(st.Mode.Perm()))
		sock.Fix = "Use a normal Docker Engine install (its socket is 0660 root:docker)."
		return []Result{sock, grp}
	}
	sock.State = Ok
	sock.Detail = dockerSocket + " is a socket owned by root with mode 0660."

	switch {
	case st.GID == 0:
		grp.State = Refuse
		grp.Detail = "The Docker socket belongs to root's group (gid 0). Giving ServerDock that group would give it far more than Docker access."
		grp.Fix = "Use a normal Docker Engine install, whose socket belongs to the group docker."
		return []Result{sock, grp}
	}
	want := r.wantedGroup()
	names, gerr := r.groupNames(st.GID)
	name := ""
	if len(names) > 0 {
		name = names[0]
		for _, n := range names {
			if n == want || want == "" && n == "docker" {
				name = n
			}
		}
	}
	banned := ""
	for _, n := range names {
		if bannedGroup(n) {
			banned = n
		}
	}
	switch {
	case gerr != nil:
		grp.State = Unknown
		grp.Detail = "Could not read /etc/group, so the socket's group name is not known."
		return []Result{sock, grp}
	case len(names) == 0:
		grp.State = Refuse
		grp.Detail = fmt.Sprintf("The Docker socket's group (gid %d) has no name in /etc/group.", st.GID)
		grp.Fix = "Give the group a name in /etc/group, then name it with --docker-group."
		return []Result{sock, grp}
	case banned != "":
		// Any name for this gid counts: a second line in /etc/group with the same gid is the same group.
		grp.State = Refuse
		grp.Detail = "The Docker socket belongs to a group that is also called " + clean(banned, 40) + ". That group grants far more than Docker access, so ServerDock will not run with it."
		grp.Fix = "Use a normal Docker Engine install, whose socket belongs to the group docker."
		return []Result{sock, grp}
	case !validGroupName(name):
		grp.State = Refuse
		grp.Detail = "The Docker socket's group name is not a plain name (lower case letters, digits, - and _)."
		return []Result{sock, grp}
	case want != "" && !validGroupName(want):
		grp.State = Refuse
		grp.Detail = "--docker-group is not a plain group name (lower case letters, digits, - and _)."
		return []Result{sock, grp}
	case r.unitGroupsProblem(name) != "":
		grp.State = Refuse
		grp.Detail = r.unitGroupsProblem(name)
		grp.Fix = "Make SupplementaryGroups in the unit (and in any drop-in: systemctl cat serverdock) name only " + clean(name, 40) + ", then restart ServerDock."
		return []Result{sock, grp}
	case want != "" && want != name:
		grp.State = Refuse
		grp.Detail = "The Docker socket belongs to the group " + clean(name, 40) + ", but --docker-group says " + clean(want, 40) + "."
		grp.Fix = "Name the socket's own group: --docker-group " + clean(name, 40)
		return []Result{sock, grp}
	case want == "" && name != "docker":
		grp.State = Refuse
		grp.Detail = "The Docker socket belongs to the group " + clean(name, 40) + ", not docker. ServerDock gives its user that group, so you must confirm it is the right one."
		grp.Fix = "If " + clean(name, 40) + " is the group you want to give Docker access, run again with --docker-group " + clean(name, 40) + "."
		return []Result{sock, grp}
	}
	grp.State = Ok
	grp.Detail = "The socket's group is " + name + " (gid " + strconv.FormatUint(uint64(st.GID), 10) + "). ServerDock's user will be added to it."
	r.dockerGroup = name
	return []Result{sock, grp}
}

// checkDocker is the engine itself: reachable, from Docker (not snap), and version 25 or later.
func (r *runner) checkDocker() []Result {
	res := Result{ID: IDDocker, Title: titleOf(IDDocker)}
	fsys := r.env.fs()

	// Docker from snap keeps its socket and data elsewhere and confines itself in ways
	// ServerDock was never tested with.
	for _, p := range []string{"/var/snap/docker", "/snap/docker"} {
		if st, err := fsys.Lstat(p); err == nil && st.IsDir() {
			res.State = Refuse
			res.Detail = "Docker is installed from snap. ServerDock does not support that build of Docker."
			res.Fix = "Remove the snap (snap remove docker) and install Docker Engine from Docker's own repository (docs/install.md)."
			return []Result{res}
		}
	}
	if r.dockerNonDefault() {
		res.State = Unknown
		res.Detail = "Not checked: DOCKER_HOST is set, and ServerDock supports the standard Docker socket only."
		return []Result{res}
	}
	if _, err := fsys.Lstat(dockerSocket); err != nil && isNotExist(err) {
		res.State = Refuse
		res.dockerExit = true
		res.Detail = "Docker is not installed, or not running: there is no socket at " + dockerSocket + "."
		res.Fix = "Install Docker Engine version 25 or later (the installer offers to), or start it: systemctl start docker"
		return []Result{res}
	}
	if r.env.Docker == nil {
		res.State, res.Detail = Unknown, "Docker was not queried."
		return []Result{res}
	}
	f, err := r.docker()
	if err != nil {
		if errors.Is(err, ErrPermission) {
			res.State = Unknown
			res.Detail = "This user may not use the Docker socket, so Docker was not queried. Run as root."
			return []Result{res}
		}
		if r.ctx.Err() != nil {
			// Not Docker's fault: advice to restart it would stop every app for nothing.
			res.State, res.Detail = Unknown, "Docker was not asked: the check ran out of time."
			return []Result{res}
		}
		// The socket is there, so Docker is installed: installing it again would not help (exit 1, not 10).
		res.State = Refuse
		res.Detail = "Docker is installed but not answering: " + clean(err.Error(), 160)
		res.Fix = "Check that Docker is running: systemctl status docker. If it is stuck, restart it: systemctl restart docker"
		return []Result{res}
	}
	if strings.Contains(f.DataRoot, "/snap/") {
		res.State = Refuse
		res.Detail = "Docker keeps its data under snap. ServerDock does not support that build of Docker."
		res.Fix = "Install Docker Engine from Docker's own repository (docs/install.md)."
		return []Result{res}
	}
	ver := clean(f.Version, 40)
	major, _, ok := dockerapi.ParseEngineVersion(f.Version)
	switch {
	case !ok:
		res.State = Unknown
		res.Detail = "Docker answered, but its version (" + ver + ") could not be read, so it is not known to be 25 or later."
	case major < 25:
		res.State = Refuse
		res.dockerExit = true
		res.Detail = "Docker " + ver + " is older than 25, the oldest ServerDock supports."
		res.Fix = "Update Docker Engine to version 25 or later (the installer offers to, from Docker's own repository)."
	case major < 28:
		res.State = Warn
		res.Detail = "Docker " + ver + " works, but before version 28 machines on the same local network may be able to reach app ports directly (accepted risk N13, docs/security.md)."
		res.Fix = "Update Docker to 28 or later when you can. Do not share this host's local network with machines you do not trust."
	default:
		res.State, res.Detail = Ok, "Docker "+ver+"."
	}
	return []Result{res}
}

// unitGroupsProblem is the problem with the unit's effective SupplementaryGroups=, only
// for `doctor` (it reads the installed unit) and only when systemd reported the unit.
func (r *runner) unitGroupsProblem(socketGroup string) string {
	if r.env.Mode != ModeDoctor {
		return ""
	}
	show, err := r.loadShow()
	if err != nil || show["LoadState"] == "not-found" {
		return ""
	}
	groups, present := show["SupplementaryGroups"]
	return unitGroupsProblem(groups, present, socketGroup)
}

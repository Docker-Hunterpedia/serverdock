package checks

import "strings"

// RunningInContainer reports whether this process looks like it runs in a container:
// /.dockerenv or /run/.containerenv exists, or PID 1's control groups name a container
// runtime. It is read once at start. In a container os.Hostname() is the container's
// id, not the host's name, so system.host leaves the name out (plan 0016 R4).
func RunningInContainer(fsys FS) bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := fsys.Lstat(p); err == nil {
			return true
		}
	}
	b, err := fsys.ReadFile("/proc/1/cgroup", 16<<10)
	if err != nil {
		return false
	}
	s := string(b)
	for _, m := range []string{"/docker/", "/docker-", "/kubepods", "/libpod-", "/lxc/", "containerd"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

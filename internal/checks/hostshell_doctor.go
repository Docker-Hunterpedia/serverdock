package checks

import "strings"

// hostShellConfPath is root's permission for the shell on the server (cmd/serverdock).
const hostShellConfPath = "/etc/serverdock/host-shell.conf"

// checkHostShell says whether the shell on the server is turned on (plan 0047), for which
// account, and whether that account could become root without a password then.
func (r *runner) checkHostShell() []Result {
	res := Result{ID: IDHostShell, Title: "Shell on the server"}
	b, err := r.env.fs().ReadFile(hostShellConfPath, 4<<10)
	switch {
	case isNotExist(err):
		res.State, res.Detail = Ok, "Off."
		return []Result{res}
	case err != nil:
		res.State, res.Detail = Unknown, "Could not read "+hostShellConfPath+"."
		return []Result{res}
	}
	var account string
	var canRoot bool
	for line := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "user":
			account = clean(v, 64)
		case "can_become_root":
			canRoot = v == "yes"
		}
	}
	res.State, res.Detail = Ok, "On, as "+account+". An administrator of the panel can open it with a one-time code."
	if canRoot {
		res.State = Warn
		res.Detail = "On, as " + account + ", which could become root without a password when it was turned on: an administrator of the panel has root on this server."
		res.Fix = "If that is not wanted: sudo serverdock host-shell disable"
	}
	return []Result{res}
}

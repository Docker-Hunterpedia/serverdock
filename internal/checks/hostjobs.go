package checks

import (
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// The root helper behind the server buttons (plan 0049, ADR 0054): two sockets that systemd
// holds, one process per connection, and the files by which the console turns things off.

const (
	// HostJobsOffMarker and HostShellOffMarker are written at the console (host-jobs disable,
	// --no-host-jobs, host-shell disable). No job removes them.
	HostJobsOffMarker = "/etc/serverdock/host-jobs.off"
	// HostUpdatesPanelOff is the first line of the marker of server updates when the
	// dashboard turned them off: the dashboard may then turn them on again.
	HostUpdatesPanelOff = "# Turned off in the ServerDock dashboard."
	HostShellOffMarker  = "/etc/serverdock/host-shell.off"
	// HostShellPanelOff is the first line of the terminal's marker when the dashboard turned
	// it off: the dashboard may then turn it on again. HostShellConfPath is root's permission.
	HostShellPanelOff = "# Turned off in the ServerDock dashboard."
	HostShellConfPath = "/etc/serverdock/host-shell.conf"
	// HostFoldersPath is root's list of the backup folders the dashboard allowed, and
	// HostFoldersDropIn the drop-in of ServerDock's unit that makes them writable.
	HostFoldersPath   = "/etc/serverdock/backup-folders"
	HostFoldersDropIn = "/etc/systemd/system/serverdock.service.d/60-serverdock-folders.conf"
	// JournalUser is the account the read helper gives up root to; JournalGroup is its only group.
	JournalUser  = hostbase.JournalUser
	JournalGroup = hostbase.JournalGroup

	// HostJobsDir holds the record of the jobs, written by root and read by the service.
	HostJobsDir = hostbase.HostJobsDir
	// HostJobAlivePath is locked by a running helper, as RunAlivePath is by an update run.
	HostJobAlivePath = hostbase.HostJobAlivePath

	HostReadSocket     = hostbase.HostReadSocket
	HostJobSocket      = hostbase.HostJobSocket
	HostReadSocketName = "serverdock-host-read.socket"
	HostJobSocketName  = "serverdock-host-job.socket"
)

// HostJobsSockets are the two socket units.
var HostJobsSockets = []string{HostReadSocketName, HostJobSocketName}

// HostJobsUnitPath is where a unit of the helpers lives.
func HostJobsUnitPath(name string) string { return "/etc/systemd/system/" + name }

// HostJobsWantsPath is the link that enables a socket unit.
func HostJobsWantsPath(name string) string {
	return "/etc/systemd/system/sockets.target.wants/" + name
}

// The states of the server buttons. "off" is the console's decision.
const (
	HostJobsOn          = "on"
	HostJobsOff         = "off"
	HostJobsNotSetUp    = "not_set_up"
	HostJobsUnavailable = "unavailable"
)

// HostJobsAvailability tells the four states apart from files only. The helpers go on the
// same systems as the server updates: Debian and Ubuntu, not in a container.
func HostJobsAvailability(fsys FS) string {
	if !HostUpdatesSupported(fsys) {
		return HostJobsUnavailable
	}
	if _, err := fsys.Lstat(HostJobsOffMarker); err == nil {
		return HostJobsOff
	}
	for _, s := range HostJobsSockets {
		head, err := fsys.ReadFile(HostJobsUnitPath(s), 4<<10)
		if err != nil || !strings.HasPrefix(string(head), UnitHeader) {
			return HostJobsNotSetUp
		}
		if _, err := fsys.Lstat(HostJobsWantsPath(s)); err != nil {
			return HostJobsNotSetUp
		}
	}
	return HostJobsOn
}

// journalUserExists says /etc/passwd has the read helper's account.
func journalUserExists(fsys FS) bool {
	b, err := fsys.ReadFile("/etc/passwd", 4<<20)
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(b)) {
		if name, _, ok := strings.Cut(line, ":"); ok && name == JournalUser {
			return true
		}
	}
	return false
}

// checkHostJobs says whether the server buttons are set up, and whether what they need is there.
func (r *runner) checkHostJobs() []Result {
	res := Result{ID: IDHostJobs, Title: "Server buttons"}
	fsys := r.env.fs()
	switch HostJobsAvailability(fsys) {
	case HostJobsUnavailable:
		res.State, res.Detail = Ok, "Not available on this system."
	case HostJobsOff:
		res.State, res.Detail = Ok, "Off (turned off at the console)."
	case HostJobsNotSetUp:
		res.State, res.Detail = Ok, "Not set up."
		res.Fix = "To use them: sudo serverdock host-jobs enable"
	default:
		res.State, res.Detail = Ok, "On."
		if !journalUserExists(fsys) {
			res.State = Warn
			res.Detail = "On, but the user " + JournalUser + " does not exist, so logs and services cannot be read."
			res.Fix = "sudo serverdock host-jobs enable"
		}
	}
	return []Result{res}
}

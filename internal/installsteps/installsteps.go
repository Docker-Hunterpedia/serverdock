// Package installsteps names the steps of the installer's write order (plan 0009 D5a). `serverdock install` calls
// its test hook after each of them; the install end-to-end scenarios (internal/e2e) cut a real run after each one.
// The names live here, so a step that is added, renamed or reordered reaches the scenarios without an edit there.
package installsteps

// Place is the write order of `serverdock install` and `serverdock upgrade`, in order. The step "stop" and the
// ones after it run only once the files are being replaced; on a fresh host "stop", "lifecycle",
// "floor-lowered" and "old-pair-removed" have nothing to do and are still reported.
var Place = []string{
	"user", "data-dirs", "front", "etc-dirs", "keys", "cli-cache", "server-env",
	"sweep", "stop", "lifecycle", "floor-lowered", "manifest-pair", "binary", "old-pair-removed",
	"unit", "wrapper", "host-units", "apparmor", "floor",
}

// RestartIssued is reported after the last of Place, the moment systemd has accepted the restart request and
// before the installer waits for the start.
const RestartIssued = "restart-issued"

// All is Place followed by RestartIssued: every point a run can be cut at.
func All() []string {
	return append(append([]string{}, Place...), RestartIssued)
}

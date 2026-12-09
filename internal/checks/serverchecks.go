package checks

// The three server checks the Overview shows (plan 0009 D16a, step 12), as single
// functions so that `doctor` and the `system.checks` action have one source of text.
// None of them runs a program, calls Docker or walks a directory.

// ClockFile is the one file the clock check reads: systemd-timesyncd creates it when
// it has synchronised the clock.
const ClockFile = "/run/systemd/timesync/synchronized"

// ClockResult is the clock check: Ok when the file exists (one Lstat), otherwise
// Unknown. Without the file it cannot tell "not synchronised" from "another service
// (chrony, ntpd) keeps time and ServerDock does not read it", so it never says "not
// synchronised". The error from the file system is not part of the text (it carries a path).
func ClockResult(fs FS) Result {
	res := Result{ID: IDClock, Title: titleOf(IDClock)}
	if _, err := fs.Lstat(ClockFile); err == nil {
		res.State, res.Detail = Ok, "systemd-timesyncd reports that the clock is synchronised."
		return res
	}
	res.State = Unknown
	res.Detail = "systemd-timesyncd does not report a synchronised clock. Either the clock is not synchronised, or another time service is used, which ServerDock does not read."
	res.Fix = "A wrong clock breaks HTTPS certificates and sign-in codes. Check with: timedatectl"
	return res
}

// DataDiskResult is the free-space result for the file system that holds DATA: the
// state comes from DataDiskState, the title and the fix are the CLI's. The text names
// no path.
func DataDiskResult(free uint64) Result {
	res := Result{ID: IDDiskData, Title: titleOf(IDDiskData), State: DataDiskState(free)}
	res.Detail = gib(free) + " free."
	switch res.State {
	case Warn:
		res.Detail += " ServerDock warns below " + gib(DataWarnBytes) + "."
	case Refuse:
		res.Detail += " ServerDock reports a problem below " + gib(DataRefuseBytes) + "."
	}
	res.Fix = diskFix(res.State)
	return res
}

// DiskUnknownResult is the result when the free space could not be read.
func DiskUnknownResult() Result {
	return Result{ID: IDDiskData, Title: titleOf(IDDiskData), State: Unknown, Detail: "Could not read the free space."}
}

// IDSupervised is the id of the supervision result.
const IDSupervised = "supervised"

// Supervised reports whether the environment looks like a run under systemd: either
// NOTIFY_SOCKET or INVOCATION_ID is set and not empty. The values are never kept.
func Supervised(getenv func(string) string) bool {
	return getenv("NOTIFY_SOCKET") != "" || getenv("INVOCATION_ID") != ""
}

// SupervisionResult is the result for a supervised flag captured at start. It does
// not name the environment variables.
func SupervisionResult(supervised bool) Result {
	res := Result{ID: IDSupervised, Title: "ServerDock does not look supervised"}
	if supervised {
		res.Title = "ServerDock runs under a service manager"
		res.State, res.Detail = Ok, "ServerDock looks like it runs under systemd."
		return res
	}
	res.State = Warn
	res.Detail = "It does not look like ServerDock runs under systemd, so nothing may restart it after a crash or a reboot."
	res.Fix = "Check with: sudo serverdock status"
	return res
}

package hostbase

// Names that the root helper of a connected server and the checks share.
const (
	// HostStateDir is root's folder, HostJobsDir the record of the jobs in it.
	HostStateDir = "/var/lib/serverdock-host"
	HostJobsDir  = HostStateDir + "/jobs"
	// JournalUser is the account the read helper gives up root to; JournalGroup is its only group.
	JournalUser  = "serverdock-journal"
	JournalGroup = "systemd-journal"
	// HostJobAlivePath is locked by a running helper.
	HostJobAlivePath = "/run/serverdock-host-job.alive"

	HostReadSocket = "/run/serverdock-host-read.sock"
	HostJobSocket  = "/run/serverdock-host-job.sock"
)

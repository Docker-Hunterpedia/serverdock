package hostpanel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The service's side (D3): an action queues one host_job; the job asks the helper, follows
// it, and settles by the request id. A file is read when an action is called or while a job
// follows; nothing runs otherwise.

// Action names.
const (
	ActionStatus   = "host.jobs_status"
	ActionEnable   = "host.jobs_enable"
	ActionRecorded = "host.job_recorded"

	ActionServices         = "host.services"
	ActionLogs             = "host.logs"
	ActionLogsFollow       = "host.logs_follow"
	ActionSettings         = "host.server_settings"
	ActionService          = "host.service_control"
	ActionServiceImportant = "host.service_control_important"
	ActionTimeZone         = "host.timezone_set"
	ActionCleanLogs        = "host.disk_clean_logs"
	ActionCleanPackages    = "host.disk_clean_packages"
	ActionSwapMake         = "host.swap_make"
	ActionSwapRemove       = "host.swap_remove"
	ActionAutoUpdates      = "host.autoupdates_set"
	ActionUpdatesSet       = "host.updates_set"

	bootIDPath = "/proc/sys/kernel/random/boot_id"

	// EnableCommand is the command the page shows where the panel cannot turn the buttons on.
	EnableCommand = "sudo serverdock host-jobs enable"

	pollEvery     = 2 * time.Second
	followFor     = 2*time.Hour + 5*time.Minute
	recordTimeout = 30 * time.Second
)

// The fixed texts.
const (
	TextNotOn       = "Server buttons are not on for this server."
	TextNotReached  = "The server's helper could not be reached, so nothing was asked of it. See `systemctl status serverdock-host-job.socket` on the server."
	TextUnknown     = "The outcome is not known: the server did not record how the job ended. See `journalctl -u 'serverdock-host-job@*'` on the server."
	TextInterrupted = "Interrupted: the server stopped during the job."
	TextActive      = "Another job on the server is running."
	TextUpdate      = "A server update is running."
	TextSelfUpdate  = "ServerDock is updating itself."
	TextPaused      = "ServerDock is paused (an update or a restore is under way)."
	TextDeadman     = "A firewall change is waiting for Keep. Keep it or go back first."
	TextSSHDeadman  = "A change of SSH sign-in is waiting for Keep. Keep it or go back first."
	TextUFWStillOn  = "Kept. ufw is still on: run sudo ufw disable on the server. That leaves the FORWARD policy at ACCEPT, so then run sudo iptables -P FORWARD DROP and sudo ip6tables -P FORWARD DROP."
	TextUFWForward  = "Kept, and ufw is off. Run on the server: sudo iptables -P FORWARD DROP and sudo ip6tables -P FORWARD DROP."
	TextAdopting    = "An app is being adopted. Try again when that has finished."
	TextOtherJobs   = "Another job is running. A restart would cut it short."
	TextAlreadyOn   = "Server buttons are already on."
	TextConsoleOff  = "Server buttons were turned off at the console. Only the console turns them on: " + EnableCommand
	TextNeedUpdates = "Server updates from the panel are not on, so the panel cannot do this. Run this on the server: " + EnableCommand
	TextUnsupported = "Server buttons are available on Debian and Ubuntu installs only."
	textForeign     = "A unit file that ServerDock did not write is in the way, so nothing was turned on. See /etc/systemd/system/serverdock-host-*."
	textSetupUpdate = "ServerDock's update was still on trial, so the buttons were not turned on. Try again."
	textSetupError  = "The server could not turn the buttons on. See `journalctl -u serverdock-host-update-check`."
	textSetupNone   = "The server did not turn the buttons on."

	TextUpdatesConsole = "Server updates were turned off at the console. Only the console turns them on: sudo serverdock host-updates enable"

	TextImportant     = "This service needs a two-factor code: use host.service_control_important."
	TextReadBusy      = "The server gave no answer: it may be busy with other readers. Try again in a moment."
	TextReadFailed    = "The server's helper could not be reached. See `systemctl status serverdock-host-read.socket` on the server."
	TextNoSecrets     = "ServerDock could not read its own secrets to hide them in these lines, so none are shown."
	TextChecking      = "The server is being checked already. Try again in a moment."
	TextFollowExpired = "These logs have not been followed for a while. Open them again."
)

// DeadmanText says which change waits, for what is refused while one does.
func DeadmanText(fsys checks.FS) string {
	if !checks.ChangeWaits(fsys, checks.HostFirewallChange) && checks.ChangeWaits(fsys, checks.HostSSHChange) {
		return TextSSHDeadman
	}
	return TextDeadman
}

// reasonText is the fixed text of a refusal or a failure of job ("" for a read).
func reasonText(job, reason string) string {
	switch reason {
	case ReasonBusy:
		return "The server is busy: an install, an upgrade, a server update or another job is running."
	case ReasonNoRecord:
		return "The server could not write its record of the job, so it did nothing. Check that the disk is not full and that " + checks.HostJobsDir + " is a directory of root."
	case ReasonDownload:
		return "The signed release of the installed version could not be downloaded or checked, so nothing was changed. See `journalctl -u 'serverdock-host-job@*'`."
	case ReasonUnfinished:
		return "The repair did not finish. Some files may have been put back already. `journalctl -u 'serverdock-host-job@*'` on the server says why; then repair again."
	case ReasonStillDiffers:
		return "The release was installed again and something still differs. On the server run `sudo serverdock doctor`."
	case ReasonNoCompare:
		return "ServerDock's files could not be compared with the signed release, so nothing was changed. On the server run `sudo serverdock upgrade --reinstall`."
	case ReasonPackagesBroken:
		return "The packages could not all be finished. On the server run `sudo apt-get -f install`."
	case ReasonCommand:
		return "The command failed on the server. See `journalctl -u 'serverdock-host-job@*'`."
	case ReasonStopped:
		switch job {
		case RootReadKeys:
			return "Reading the accounts and their keys took too long on the server, so nothing is shown. Try again."
		case JobUnitStart, JobUnitStop, JobUnitRestart:
			return "The job ran out of time. It may still be running on the server: check the service's state."
		case JobRepair:
			return "The job ran out of time. It may still be running on the server: check ServerDock again in a few minutes."
		case JobAutoUpdates, JobDiskClean, JobPackages:
			return "The job ran out of time. It may still be running on the server: check its state. If packages were being installed they may be half configured: run `sudo dpkg --configure -a` there."
		}
		return "The job ran out of time. It may still be running on the server: check its state."
	case ReasonConsoleOff:
		return "The server buttons are turned off at the console."
	case ReasonUnsupported:
		return "This server cannot do that from the panel."
	case ReasonProtected:
		return "ServerDock never does that to this service: it could lock you out or take down the server."
	case ReasonNoUnit:
		return "systemd has not loaded such a service from a file (it may be missing or masked)."
	case ReasonNotStartable:
		return "This service is not enabled and not running, so ServerDock does not start it."
	case ReasonNeedsCode:
		return "This service needs a two-factor code, under whatever name it is asked for."
	case ReasonPackages:
		if job == JobPackages {
			return "Packages are being installed right now, so nothing was done. Try again when that has finished."
		}
		return "Packages are being installed, so this service was left running. Try again when that has finished."
	case ReasonSSHConfig:
		return "The SSH configuration does not pass `sshd -t`, so SSH was not touched. Check it on the server."
	case ReasonZone:
		return "The server does not know this time zone."
	case ReasonSwapExists:
		return "The server already has swap. ServerDock leaves it as it is."
	case ReasonSwapOurs:
		return "ServerDock's swap file has another size. Remove it first."
	case ReasonSwapFS:
		return "A swap file needs an ext4 or XFS file system, and this server has another one."
	case ReasonSwapSpace:
		return "Not enough free space: 2 GB must stay free after the swap file is made."
	case ReasonSwapMemory:
		return "The swap is in use and what is in it would not fit in memory, so it was left on."
	case ReasonForeignFile:
		return "A file of the same name that ServerDock did not write is in the way, so nothing was changed."
	case ReasonByHand:
		return "Automatic updates are set by hand on the server. Choose to take them over, or change them there."
	case ReasonNotAsAsked:
		return "apt did not report the settings that were asked for, so ServerDock put back what was there before. A file on the server overrides them."
	case ReasonInstalled:
		return "The settings could not be applied, and ServerDock's own are as before. unattended-upgrades was installed by this job and stays installed: its own settings apply, which may already install updates by themselves. See `journalctl -u 'serverdock-host-job@*'`."
	case ReasonCrashed:
		return "It started and stopped again. Read its logs to see why."
	case ReasonUpdatesConsole:
		return TextUpdatesConsole
	case ReasonAccount:
		return "That account cannot be used: it has no login shell, is locked, belongs to ServerDock, or SSH does not let it sign in."
	case ReasonSSHUnknown:
		return "ServerDock cannot read the server's SSH settings (`sshd -T`), so no key was changed."
	case ReasonKeysElsewhere:
		return "SSH on this server takes keys from somewhere else (AuthorizedKeysFile or AuthorizedKeysCommand), so ServerDock shows them and changes none."
	case ReasonPubkeyOff:
		return "SSH on this server accepts no keys (PubkeyAuthentication no), so none was added."
	case ReasonKeyFile:
		return "The account's key file is not a plain file ServerDock can change safely (a link, another owner, too large, or changed during the job). Nothing was changed."
	case ReasonKeyModes:
		return "SSH would ignore a key there: the home directory, .ssh or authorized_keys is writable by others or belongs to someone else. Nothing was changed."
	case ReasonKeyThere:
		return "That key is in the file already, with restrictions, so a second line would do nothing. Nothing was changed."
	case ReasonNoKey:
		return "The account's authorized_keys does not hold that key."
	case ReasonKeyTwice:
		return "That key is on more than one line of the file. ServerDock takes out one line only: remove it on the server."
	case ReasonKeyFixed:
		return "That key is (also) in authorized_keys2, which ServerDock does not change. Remove it on the server."
	case ReasonLastKey:
		return "No key that is sure to work would be left, and password sign-in is off, so the key stays. Add another key first."
	case ReasonUnsureKey:
		return "ServerDock cannot tell who SSH lets in here (Match, AllowUsers, a forced command or a file it cannot read), and password sign-in is off or unknown, so no key is removed. Remove it on the server."
	case ReasonShellConsole:
		return TextShellConsole
	case ReasonNeedsRoot:
		return "That account is root on the server (sudo without a password, the docker group or the like). The terminal is turned on for it only when you say so: allow_root, and the server's name."
	case ReasonShellLeft:
		return "The terminal could not be turned off completely. No new shell opens. See `sudo serverdock host-shell status` on the server."
	case ReasonFolderPath:
		return "That folder cannot be used: every folder above it must exist, belong to root and be closed to writing by others, and no part may be a link."
	case ReasonFolderTaken:
		return "That folder is, holds or lies in a folder that is used already: ServerDock's data, Docker's, another backup folder or a bind root."
	case ReasonFolderOwner:
		return "That folder belongs to another user, so ServerDock does not take it."
	case ReasonFolderFull:
		return "That folder belongs to root and is not empty, so ServerDock does not take it over. Name a new folder inside it."
	case ReasonNoFolder:
		return "That folder is not one the dashboard allowed."
	case ReasonDockerRoot:
		return "Docker did not say where it keeps its data, so the folder could not be judged. Nothing was changed."
	case ReasonRestart:
		if job == JobFolderDrop {
			return "ServerDock did not come back without the folder, so the change was taken back."
		}
		return "ServerDock did not come back with the new folder, so the change was taken back."
	case ReasonRestartLeft:
		return "ServerDock did not come back, and taking the change back did not work either. On the server run `sudo systemctl status serverdock` and look at " + checks.HostFoldersDropIn + "."
	case ReasonTimerMasked:
		return "A timer that installs updates is masked on this server, so nothing was changed. On the server run: `sudo systemctl unmask apt-daily.timer apt-daily-upgrade.timer`"
	case ReasonSSHUnsure:
		return "ServerDock cannot tell who SSH lets in here (Match, AllowUsers, a forced command, arguments of the daemon or a file it cannot read), so nothing was changed. Change SSH on the server."
	case ReasonSSHUnloaded:
		return "SSH's settings were changed but not loaded: the port or address in its files is not the one it listens on. A reload would move SSH, so nothing was changed. Run `sudo systemctl reload ssh` on the server, or undo the change."
	case ReasonSSHNoAnswer:
		return "SSH is not running or does not answer on its own port, so nothing was changed."
	case ReasonSSHNoInclude:
		return "SSH did not take ServerDock's setting (its main file may set it before the files of sshd_config.d), so nothing was changed."
	case ReasonSSHNoKey:
		return "No account that can act as root has a key that is sure to work, so nothing was changed. Add a key first."
	case ReasonSSHRootOnly:
		return "No account but root has a key that works and may use `sudo`, so root's sign-in stays."
	case ReasonSSHMethods:
		return "A key alone is not enough to sign in here (PubkeyAuthentication or AuthenticationMethods), so passwords stay."
	case ReasonSSHLoosens:
		return "Root's sign-in is stricter than that already, so nothing was changed. From \"off\", choose the server's own setting first."
	case ReasonSSHChanged:
		return "The SSH settings are not the ones you saw, so nothing was changed. Look at them again."
	case ReasonSSHConsole:
		return "SSH protection was reset at the server, so only the server allows it again: sudo serverdock ssh enable"
	case ReasonChangeWaiting:
		return "A change of the server's protection waits for Keep, so nothing was changed."
	case ReasonSSHDied:
		return "SSH did not answer after the reload, so the old settings were put back."
	case ReasonSSHBackFailed:
		return "SSH does not answer, and going back did not bring it back. Do not close an open session. Use your provider's console and run: sudo serverdock ssh reset"
	case ReasonSSHNotRestored:
		return "The old settings could not be put back, or SSH did not load them. Do not close an open session. In it, or in your provider's console, run: sudo serverdock ssh reset"
	case ReasonSSHWasKept:
		return "The change had been kept already, so it was not taken back. Make another change to return to the old setting."
	case ReasonSSHGone:
		return "That change already went back."
	case hostfw.ReasonConsoleOff:
		return "The firewall was turned off at the server, so only the server turns it on again: sudo serverdock firewall enable"
	case hostfw.ReasonOther:
		return "Another firewall (ufw or firewalld) is on, so nothing was changed."
	case hostfw.ReasonPending:
		return "A firewall change already waits for Keep, so nothing was changed."
	case hostfw.ReasonIface:
		return "The way to the internet leaves by an interface these rules would let everything in from, so nothing was changed."
	case hostfw.ReasonGone:
		return "That change already went back."
	case hostfw.ReasonScan:
		return "The server could not read everything that listens, so nothing was changed. Try again."
	case hostfw.ReasonNft:
		return "nft is missing and the package nftables could not be installed."
	case hostfw.ReasonUFWChanged:
		return "ufw's rules are not the ones you saw, so nothing was changed. Look at them again."
	case hostfw.ReasonUFWUnread:
		return "ufw has something ServerDock cannot carry over, so ufw stays on. The Firewall tab names it."
	case hostfw.ReasonUFWDocker:
		return "ufw guards ports that Docker publishes, or its rules could not be read, so it is not replaced from here."
	case hostfw.ReasonUFWStillOn:
		return TextUFWStillOn
	case hostfw.ReasonUFWForward:
		return TextUFWForward
	case hostfw.ReasonSession, ReasonSSHSession:
		return "Only the session that made the change can keep it."
	case ReasonInstall:
		return "unattended-upgrades could not be installed. See `journalctl -u 'serverdock-host-job@*'`."
	}
	return "The server refused the request. ServerDock and its helper may be of different versions: run `sudo serverdock upgrade`."
}

// failureText is reasonText, with what the server named.
func failureText(job, reason, detail string) string {
	if reason == ReasonDockerRoot && detail == DetailNoDocker {
		return "The `docker` command was not found on the server (root looks in /usr/local/sbin, /usr/local/bin, /usr/sbin, /usr/bin, /sbin and /bin), so the folder could not be judged. Nothing was changed."
	}
	if job == JobRepair && PartText(detail) != "" {
		switch reason {
		case ReasonForeignFile:
			return "ServerDock did not write " + PartText(detail) + " (or it is a link), so nothing was repaired. Move it away on the server, then repair again."
		case ReasonStillDiffers:
			return "The release was installed again and " + PartText(detail) + " still differs. On the server run `sudo serverdock doctor`."
		}
	}
	text := reasonText(job, reason)
	if ValidDetail(detail) {
		text += " What differs: " + detail + "."
	}
	return text
}

// failure is a fixed text a job ends with.
type failure struct{ text string }

func (f failure) Error() string { return f.text }

// JobInfo is what the refusals and the status ask the jobs store.
type JobInfo interface {
	HostJobActive(ctx context.Context) (bool, error)
	HostUpdateActive(ctx context.Context) (bool, error)
	AdoptionUnderWay(ctx context.Context) (bool, error)
	OtherRunning(ctx context.Context, bootID string, except int64) ([]jobs.RunningJob, error)
	LatestHostJob(ctx context.Context) (jobs.HostJobRow, bool, error)
}

// Queue queues a host_job.
type Queue interface {
	EnqueueHostJob(ctx context.Context, payload json.RawMessage) (int64, error)
}

// ActionRunner is the SystemInvoker's Invoke.
type ActionRunner interface {
	Invoke(ctx context.Context, name string, raw json.RawMessage, opts actions.Options) (actions.Result, error)
}

// Deps are what the actions, the job and the settle pass need.
type Deps struct {
	FS checks.FS
	// Dir is the record's directory and Socket the job socket (the defaults are the
	// production paths).
	Dir    string
	Socket string
	// Own are the checks the service makes itself: those that read its own data.
	Own func(ctx context.Context) []checks.Result
	// UpdatesDir is where root writes the state of server updates (the default is the
	// production path).
	UpdatesDir string
	// ReadSocket is the read helper's socket (the default is the production path).
	ReadSocket string
	// Hide replaces ServerDock's known secrets in lines of the journal, keeping their number.
	// Nil or an error: no line is shown.
	Hide func(ctx context.Context, lines []string, follow bool) ([]string, error)
	// Hold stops new jobs of ServerDock from starting (nil: none are stopped).
	Hold interface {
		Pause()
		Resume()
	}
	checking sync.Mutex // one check at a time
	// followKey signs where a follow of the logs goes on; Register makes it.
	followKey []byte
	// DiskFree says the free space where ServerDock keeps its data.
	DiskFree func() (uint64, error)
	// UID and GID are the owner the record must have (root and the service's group).
	UID, GID uint32
	Queue    Queue
	Jobs     JobInfo
	Paused   func() bool
	// SelfUpdating says ServerDock is updating itself.
	SelfUpdating func(ctx context.Context) bool
	// BootID is the scheduler's boot id, for the "other jobs running" question.
	BootID func() string
	// Alive says a helper holds its lock. Nil: assumed alive.
	Alive func() bool
	// EnableUpdates queues the check that turns the buttons on (hostupdate).
	EnableUpdates func(ctx context.Context, requestedBy string) (int64, error)
	Act           ActionRunner
	// Codes checks the one-time codes of the actions that take their own (nil: refused).
	Codes Coder
	// Hostname is the server's name, typed to turn the terminal on for root.
	Hostname string
	// Terminal says whether the shell on the server is on, and for which account.
	Terminal func() (account string, on bool)
	// FolderInUse says a backup target is in the folder or below it (nil: cannot say).
	FolderInUse func(ctx context.Context, path string) (bool, error)
	// FolderProblem is why ServerDock does not use an allowed folder, or "".
	FolderProblem func(path string) string
	// FirewallAlert tells of a firewall that should be on and is not; "" resolves it.
	FirewallAlert func(title, detail string)
	// FirewallPortsAlert tells of a sync of the open ports that failed for good; "" resolves it.
	FirewallPortsAlert func(title, detail string)
	// PortApps names the apps behind ServerDock's own ports, by "tcp/N" (nil: none).
	PortApps func(ctx context.Context) map[string]PortApp
	// LocalNets are the networks of the container bridges (nil: the real ones).
	LocalNets func() []netip.Prefix
	// Mono is CLOCK_MONOTONIC (nil: the real one).
	Mono func() int64
	fw   firewallSide
	// Alert tells the administrators of a change that outlives a session.
	Alert func(job int64, title, detail string)
	// SSHAlerts tells of failed sign-ins (plan 0060 D5); nil: nothing is told.
	SSHAlerts interface {
		SSHGuessed(address, account string)
		SSHGuessedOver()
		SSHFailures(count int)
		SSHFailuresOver()
		SSHUnjudged()
		SSHJudged()
		SSHWayFailed(notice string)
		SSHWayFine()
	}
	// OwnNetworks reads this server's addresses and its containers' networks (nil: the
	// interfaces).
	OwnNetworks func() ([]netip.Prefix, error)
	signInCache signInCache
	Log         *slog.Logger
	Now         func() time.Time
	// Sleep waits d or until ctx ends (nil: a timer that exists only while a job follows).
	Sleep func(ctx context.Context, d time.Duration) error
}

func (d *Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (d *Deps) dir() string {
	if d.Dir != "" {
		return d.Dir
	}
	return checks.HostJobsDir
}

func (d *Deps) updatesDir() string {
	if d.UpdatesDir != "" {
		return d.UpdatesDir
	}
	return checks.HostUpdatesDir
}

func (d *Deps) socket() string {
	if d.Socket != "" {
		return d.Socket
	}
	return checks.HostJobSocket
}

func (d *Deps) sleep(ctx context.Context, dur time.Duration) error {
	if d.Sleep != nil {
		return d.Sleep(ctx, dur)
	}
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// currentBootID is this boot's id, "" when it cannot be read.
func (d *Deps) currentBootID() string {
	b, err := d.FS.ReadFile(bootIDPath, 64)
	if err != nil {
		return ""
	}
	id := string(b)
	for len(id) > 0 && (id[len(id)-1] == '\n' || id[len(id)-1] == ' ') {
		id = id[:len(id)-1]
	}
	return id
}

// lookup reads the record and applies the table of D3 to the job with this id.
func (d *Deps) lookup(id string) (string, Entry) {
	read := func() *Record {
		r, err := ReadRecord(d.FS, d.dir(), d.UID, d.GID)
		if err != nil {
			return nil
		}
		return r
	}
	boot := d.currentBootID()
	state, e := Decide(read(), id, boot, true)
	if state == StateRunning && d.Alive != nil && !d.Alive() {
		// Asked after the record was read: the helper may just have ended. Look once more.
		return Decide(read(), id, boot, false)
	}
	return state, e
}

// EnableOutcome is what root recorded about turning the buttons on since the time given.
func (d *Deps) EnableOutcome(since time.Time) (on bool, text string, found bool) {
	s, err := ReadSetup(d.FS, d.dir(), d.UID, d.GID)
	if err != nil || s.At.Before(since.Add(-time.Second)) {
		return false, "", false
	}
	if s.State == SetupOn {
		return true, "", true
	}
	return false, setupText(s.Reason), true
}

func setupText(reason string) string {
	switch reason {
	case SetupConsoleOff:
		return TextConsoleOff
	case SetupForeign:
		return textForeign
	case SetupSelfUpdate:
		return textSetupUpdate
	}
	return textSetupError
}

// Payload is the job's payload: the request, who asked, and whether the job only follows.
type Payload struct {
	Job         string            `json:"job"`
	Values      map[string]string `json:"values,omitempty"`
	RequestID   string            `json:"request_id"`
	RequestedBy string            `json:"requested_by"`
	// Weakens: the change of SSH's settings takes a limit away, which is told (plan 0060).
	Weakens bool `json:"weakens,omitempty"`
	// Follow: ServerDock restarted during the job. Ask for nothing; follow the record.
	Follow bool `json:"follow,omitempty"`
}

// maxPayload holds a public key of the largest RSA.
const maxPayload = 12 << 10

func decodePayload(b []byte) (Payload, error) {
	var p Payload
	bad := errors.New("the server job has no valid request")
	if len(b) > maxPayload || json.Unmarshal(b, &p) != nil || !ValidID(p.RequestID) {
		return Payload{}, bad
	}
	if _, _, err := CheckJob(Request{Job: p.Job, Values: Values(p.Values)}); err != nil {
		return Payload{}, bad
	}
	return p, nil
}

// Refuse returns the fixed text of the first reason a job cannot go ahead now, or "". jobID
// is the host_job asking at its own start (0 at the action).
func (d *Deps) Refuse(ctx context.Context, job string, values map[string]string, jobID int64) string {
	switch checks.HostJobsAvailability(d.FS) {
	case checks.HostJobsOn:
	case checks.HostJobsOff:
		return TextConsoleOff
	default:
		return TextNotOn
	}
	if text := d.busy(ctx, jobID); text != "" {
		return text
	}
	switch job {
	case JobFolderDrop:
		if d.FolderInUse == nil {
			return TextFolderUnknown
		}
		switch used, err := d.FolderInUse(ctx, values["path"]); {
		case err != nil:
			return TextFolderUnknown
		case used:
			return TextFolderInUse
		}
		return d.cutOff(ctx, UnitServerDock, jobID)
	case JobFolderAdd, JobRepair:
		// They restart ServerDock.
		return d.cutOff(ctx, UnitServerDock, jobID)
	case JobPackages:
		// A package's own script may restart Docker.
		return d.cutOff(ctx, "docker.service", jobID)
	}
	// Restarting Docker or ServerDock, or what they need, cuts off what runs, as restarting
	// the server does.
	if job == JobUnitRestart || job == JobUnitStop {
		return d.cutOff(ctx, values["unit"], jobID)
	}
	return ""
}

// cutOff refuses a restart or a stop that would cut off what runs while something runs.
func (d *Deps) cutOff(ctx context.Context, unit string, jobID int64) string {
	if d.Jobs == nil || d.BootID == nil {
		return TextOtherJobs
	}
	text := ""
	if adopting, err := d.Jobs.AdoptionUnderWay(ctx); err != nil || adopting {
		text = TextAdopting
	} else if others, err := d.Jobs.OtherRunning(ctx, d.BootID(), jobID); err != nil || len(others) > 0 {
		text = TextOtherJobs
	}
	if text == "" || CutsOff(unit) {
		return text
	}
	// Something runs: the server says whether Docker or ServerDock needs this unit. No
	// answer refuses.
	var list ServicesData
	if d.ask(ctx, ReadServices, nil, &list) != nil {
		return text
	}
	for _, s := range list.Services {
		if s.Name == unit {
			if s.CutsOff {
				return text
			}
			return ""
		}
	}
	if list.More {
		return text
	}
	return "" // not a unit systemd has loaded: root refuses it
}

// busy is what stops every job: a self-update, a pause, an armed deadman, another job on the
// server or a server update.
func (d *Deps) busy(ctx context.Context, jobID int64) string {
	switch {
	case d.SelfUpdating != nil && d.SelfUpdating(ctx):
		return TextSelfUpdate
	case d.Paused != nil && d.Paused():
		return TextPaused
	}
	// One past its time goes back first.
	d.EndOverdue(ctx)
	if checks.HostChangeArmed(d.FS) {
		d.watchWaiting()
		return DeadmanText(d.FS)
	}
	if jobID == 0 && d.Jobs != nil {
		if on, err := d.Jobs.HostJobActive(ctx); err != nil || on {
			return TextActive
		}
		if on, err := d.Jobs.HostUpdateActive(ctx); err != nil || on {
			return TextUpdate
		}
	}
	return ""
}

func (d *Deps) enqueue(ctx context.Context, c actions.Call, job string, values map[string]string) (EnqueueOut, error) {
	if d.Queue == nil {
		return EnqueueOut{}, actions.Unavailable("server buttons are not available on this server")
	}
	if text := d.Refuse(ctx, job, values, 0); text != "" {
		return EnqueueOut{}, actions.Conflict("%s", text+atConsole(job, values))
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return EnqueueOut{}, err
	}
	weak := false
	if job == JobSSHSet {
		old, ok := ReadSSHSettings(d.FS)
		weak = ok && weakens(old, SSHSettings{Password: values["password"], Root: values["root"]})
	}
	raw, _ := json.Marshal(Payload{Job: job, Values: values, RequestID: hex.EncodeToString(b), RequestedBy: c.Actor.ID(), Weakens: weak})
	id, err := d.Queue.EnqueueHostJob(ctx, raw)
	if other := (*jobs.HostBusyError)(nil); errors.As(err, &other) {
		return EnqueueOut{}, actions.Conflict("%s", busyText(other.Kind)+atConsole(job, values))
	}
	if err != nil {
		return EnqueueOut{}, err
	}
	return EnqueueOut{Job: id, Status: "queued"}, nil
}

// atConsole is what to do on the server when turning the terminal off, or taking a key
// out, cannot wait for the job that runs. There is no command of ours for a key.
func atConsole(job string, values map[string]string) string {
	switch {
	case job == JobTerminalSet && values["state"] == Off:
		return " To turn the terminal off now, run on the server: sudo serverdock host-shell disable"
	case job == JobKeyRemove:
		return " To take the key out now, delete its line in ~/.ssh/authorized_keys of that account on the server."
	}
	return ""
}

func busyText(kind string) string {
	switch kind {
	case jobs.KindUpdate:
		return TextSelfUpdate
	case jobs.KindHostUpdate:
		return TextUpdate
	}
	return TextActive
}

// RunJob is the scheduler's run function for a host_job.
func (d *Deps) RunJob(ctx context.Context, j jobs.Job) error {
	p, err := decodePayload(j.Payload)
	if err != nil {
		return err
	}
	if p.Follow {
		return d.end(ctx, j, p, d.follow(ctx, p))
	}
	if text := d.Refuse(ctx, p.Job, p.Values, j.ID); text != "" {
		return d.end(ctx, j, p, failure{text + atConsole(p.Job, p.Values)})
	}
	if p.Job == JobRepair && d.Hold != nil {
		// The download takes minutes, and ServerDock is stopped after it: nothing may start
		// meanwhile. What began since the question above is asked for once more.
		d.Hold.Pause()
		defer func() {
			if !errors.Is(context.Cause(ctx), jobs.ErrShutdown) {
				d.Hold.Resume()
			}
		}()
		if text := d.cutOff(ctx, UnitServerDock, j.ID); text != "" {
			return d.end(ctx, j, p, failure{text})
		}
	}
	cctx, cancel := context.WithTimeout(ctx, followFor)
	defer cancel()
	res, err := Call(cctx, d.socket(), Request{ID: p.RequestID, Job: p.Job, Values: Values(p.Values)}, nil)
	switch {
	case errors.Is(err, ErrNotReached):
		return d.end(ctx, j, p, failure{TextNotReached})
	case errors.Is(err, ErrNoAnswer) && d.neverBegun(p.RequestID):
		// systemd dropped the connection, or the helper ended before it wrote anything down:
		// root records a job before it changes anything.
		return d.end(ctx, j, p, failure{TextNotReached + atConsole(p.Job, p.Values)})
	case err != nil:
		if ctx.Err() != nil {
			return d.end(ctx, j, p, err)
		}
		// No result: root's record says what happened.
		return d.end(ctx, j, p, d.follow(ctx, p))
	case res.State == StateSucceeded:
		return d.end(ctx, j, p, nil)
	}
	text := failureText(p.Job, res.Reason, res.Detail)
	if res.Reason == ReasonBusy {
		text += atConsole(p.Job, p.Values)
	}
	return d.end(ctx, j, p, failure{text})
}

// neverBegun says root's record can be read, or is not there yet, and does not hold the
// request. A record that cannot be read says nothing.
func (d *Deps) neverBegun(id string) bool {
	r, err := ReadRecord(d.FS, d.dir(), d.UID, d.GID)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	_, _, found := r.Find(id)
	return !found
}

// follow reads the record until it says how the job ended, or that nobody can say.
func (d *Deps) follow(ctx context.Context, p Payload) error {
	start := d.now()
	for {
		state, e := d.lookup(p.RequestID)
		switch state {
		case StateSucceeded:
			return nil
		case StateFailed:
			return failure{failureText(p.Job, e.Reason, e.Detail)}
		case StateInterrupted:
			return failure{TextInterrupted}
		case StateRunning:
		default:
			return failure{TextUnknown}
		}
		if d.now().Sub(start) >= followFor {
			return failure{TextUnknown}
		}
		if err := d.sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}

// end records the outcome and returns err. A shutdown records nothing: the boot pass settles.
func (d *Deps) end(ctx context.Context, j jobs.Job, p Payload, err error) error {
	if err != nil && ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), jobs.ErrShutdown) {
			return err
		}
		if !errors.As(err, new(failure)) {
			err = failure{TextUnknown}
		}
	}
	state := StateSucceeded
	if err != nil {
		state = StateFailed
		if err.Error() == TextUnknown {
			state = StateUnknown
		}
	}
	// Also a success that was only found later, in root's record.
	if state == StateSucceeded && p.Job == JobFirewallSet {
		d.watchApplied()
	}
	d.record(j.ID, p, state)
	return err
}

// record raises the alert the job calls for, and writes its outcome to the activity log as
// the system actor.
func (d *Deps) record(job int64, p Payload, state string) {
	d.alert(job, p, state)
	if d.Act == nil {
		return
	}
	raw, _ := json.Marshal(RecordedIn{Job: p.Job, Values: Recorded(p.Job, p.Values), State: state, RequestID: p.RequestID})
	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()
	if _, err := d.Act.Invoke(ctx, ActionRecorded, raw, actions.Options{RequestID: jobs.RequestID(job, 1)}); err != nil {
		d.log().Warn("a server job could not be recorded", "job", job)
	}
}

// Settler is the part of the job store the boot pass uses.
type Settler interface {
	RunningHostJobs(ctx context.Context, bootID string) ([]jobs.RunningPayload, error)
	RequeueHostJob(ctx context.Context, id int64, payload json.RawMessage) (bool, error)
	SettleRunning(ctx context.Context, id int64, state, errText string) (bool, error)
}

// SettleInterrupted settles the host_job rows an earlier ServerDock left running, by the
// record (D3). A job whose helper still works is queued again to follow it: that is what a
// restart of ServerDock looks like, and it ends with its true outcome. It runs right after
// deploy.ResolveInterrupted, which skips the kind. It returns how many it looked after.
func (d *Deps) SettleInterrupted(ctx context.Context, s Settler, bootID string) int {
	rows, err := s.RunningHostJobs(ctx, bootID)
	if err != nil {
		d.log().Warn("the server jobs could not be looked at", "err", err.Error())
		return 0
	}
	n := 0
	for _, row := range rows {
		p, err := decodePayload(row.Payload)
		if err != nil {
			if ok, serr := s.SettleRunning(ctx, row.ID, jobs.StateFailed, "The server job could not be read."); serr == nil && ok {
				n++
			}
			continue
		}
		state, e := d.lookup(p.RequestID)
		if state == StateRunning {
			p.Follow = true
			raw, _ := json.Marshal(p)
			if ok, qerr := s.RequeueHostJob(ctx, row.ID, raw); qerr == nil && ok {
				n++
			} else if qerr != nil {
				d.log().Warn("a server job could not be followed after the restart", "err", qerr.Error())
			}
			continue
		}
		jobState, text := jobs.StateFailed, TextUnknown
		switch state {
		case StateSucceeded:
			jobState, text = jobs.StateSucceeded, ""
		case StateFailed:
			text = failureText(p.Job, e.Reason, e.Detail)
		case StateInterrupted:
			text = TextInterrupted
		}
		ok, serr := s.SettleRunning(ctx, row.ID, jobState, text)
		if serr != nil || !ok {
			continue
		}
		n++
		d.record(row.ID, p, state)
	}
	return n
}

// ---- the actions ----

// EnqueueOut is the output of the two request actions: queued, not done.
type EnqueueOut struct {
	Job    int64  `json:"job"`
	Status string `json:"status" doc:"queued: the server has not done it yet; follow host.jobs_status"`
}

// JobOut is the newest server job.
type JobOut struct {
	ID   int64  `json:"id"`
	Job  string `json:"job" doc:"the job's name, such as unit.restart"`
	Unit string `json:"unit,omitempty"`
	// Values are what the job was asked with.
	Values map[string]string `json:"values,omitempty"`
	State  string            `json:"state" doc:"the queue's state: queued, running, succeeded, failed or another end state"`
	Error  string            `json:"error,omitempty" doc:"the fixed text a failed job ended with"`
	// Outcome is what root's record says of it.
	Outcome    string `json:"outcome" doc:"running, succeeded, failed, interrupted or unknown: what the server recorded"`
	StartedAt  string `json:"started_at,omitempty" doc:"RFC 3339: when the server started it"`
	FinishedAt string `json:"finished_at,omitempty" doc:"RFC 3339"`
	// Found is what a repair found different, before it changed anything: put back only when
	// the outcome is succeeded. A repair that succeeded with none had nothing to repair.
	Found []Part `json:"found,omitempty" doc:"for a repair: what was found different; put back only when it succeeded; succeeded with none: there was nothing to repair"`
}

// SetupOut is the outcome of turning the buttons on from the panel.
type SetupOut struct {
	State   string `json:"state" doc:"on or failed"`
	Message string `json:"message,omitempty" doc:"why it failed"`
	At      string `json:"at" doc:"RFC 3339"`
}

// StatusOut is the output of host.jobs_status.
type StatusOut struct {
	State     string    `json:"state" doc:"on, off (turned off at the console), not_set_up or unavailable"`
	CanEnable bool      `json:"can_enable" doc:"host.jobs_enable can turn the buttons on"`
	Command   string    `json:"command,omitempty" doc:"the command to run on the server, when the panel cannot turn them on"`
	Busy      string    `json:"busy,omitempty" doc:"the fixed text of the reason every new job would be refused now"`
	Job       *JobOut   `json:"job,omitempty"`
	Setup     *SetupOut `json:"setup,omitempty"`
}

func iso(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (d *Deps) status(ctx context.Context) StatusOut {
	out := StatusOut{State: checks.HostJobsAvailability(d.FS)}
	switch out.State {
	case checks.HostJobsOff:
		out.Command = EnableCommand
	case checks.HostJobsNotSetUp:
		if checks.HostUpdatesAvailability(d.FS) == checks.HostUpdatesOn {
			out.CanEnable = true
		} else {
			out.Command = EnableCommand
		}
	}
	if out.State == checks.HostJobsOn {
		out.Busy = d.busy(ctx, 0)
	}
	if s, err := ReadSetup(d.FS, d.dir(), d.UID, d.GID); err == nil {
		out.Setup = &SetupOut{State: s.State, At: iso(s.At)}
		if s.State != SetupOn {
			out.Setup.Message = setupText(s.Reason)
		}
	}
	if d.Jobs == nil {
		return out
	}
	row, ok, err := d.Jobs.LatestHostJob(ctx)
	if err != nil || !ok {
		return out
	}
	p, err := decodePayload(row.Payload)
	if err != nil {
		return out
	}
	j := &JobOut{ID: row.ID, Job: p.Job, Unit: p.Values["unit"], Values: Recorded(p.Job, p.Values), State: row.State, Error: row.Error}
	state, e := d.lookup(p.RequestID)
	if len(e.Found) > 0 {
		j.Found = namedParts(e.Found)
	}
	j.Outcome, j.StartedAt, j.FinishedAt = state, iso(e.StartedAt), iso(e.FinishedAt)
	// Before the job has asked, there is nothing to say yet: not "unknown".
	if row.State == jobs.StateQueued && state == StateUnknown {
		j.Outcome = StateRunning
	}
	out.Job = j
	return out
}

// RecordedIn is the input of host.job_recorded.
type RecordedIn struct {
	Job       string            `json:"job"`
	Values    map[string]string `json:"values,omitempty" sd:"audit"`
	State     string            `json:"state" doc:"succeeded, failed, interrupted or unknown"`
	RequestID string            `json:"request_id"`
}

// Validate implements actions.Validator.
func (in RecordedIn) Validate() error {
	switch in.State {
	case StateSucceeded, StateFailed, StateInterrupted, StateUnknown:
	default:
		return errors.New("state must be succeeded, failed, interrupted or unknown")
	}
	if !validRecorded(in.Job, in.Values) || !ValidID(in.RequestID) {
		return errors.New("not a job that was asked for")
	}
	return nil
}

// RecordedOut is the output of host.job_recorded.
type RecordedOut struct {
	Recorded bool `json:"recorded"`
}

// Package agent is the agent runtime: the dial-out client, enrollment, the protocol and the
// enrolled identity. It links no proxy (plan 0032 D1).
package agent

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// Stream protocol v0 (the `logs` op, unchanged): the server opens a yamux
// stream and writes one JSON line, for example
// {"op":"logs","container":"abc","tail":100}\n. The agent answers with raw log
// bytes until the stream ends. Every other op speaks v1 (v1.go, ADR 0012).
const (
	// MaxOpLine bounds the v0 op line the agent will read.
	MaxOpLine = 4096
	// OpLogs streams container logs.
	OpLogs = "logs"
	// OpHello is the version handshake.
	OpHello = "hello"
	// The local-only v1 ops (plan 0004, ADR 0012). Their handlers live in
	// internal/agentops; the table below is the only place their limits are set.
	OpImagePull        = "image_pull"
	OpImageInspect     = "image_inspect"
	OpContainerCreate  = "container_create"
	OpContainerStart   = "container_start"
	OpContainerRestart = "container_restart"
	OpContainerInspect = "container_inspect"
	OpContainerStop    = "container_stop"
	OpContainerRemove  = "container_remove"
	OpContainerList    = "container_list"
	OpContainerPorts   = "container_ports"
	OpNetworkEnsure    = "network_ensure"
	OpNetworkInspect   = "network_inspect"
	OpHealthCheck      = "health_check"
	OpAppPassword      = "app_password"
	OpProxyApply       = "proxy_apply"
	// Plan 0005 step 3 (ADR 0012 addendum A): volumes and project networks.
	OpVolumeEnsure         = "volume_ensure"
	OpVolumeRemove         = "volume_remove"
	OpProjectNetworkEnsure = "project_network_ensure"
	OpNetworkRemove        = "network_remove"
	// Plan 0053: own and shared networks, leaving and joining them, and the connection test.
	OpOwnNetworkEnsure = "own_network_ensure"
	OpNetworkApply     = "network_apply"
	OpNetworkSweep     = "network_sweep"
	OpNetProbe         = "net_probe"
	// Plan 0006 step 5: uploaded certificates and certificate state. Local-only.
	OpTLSCertPut  = "tls_cert_put"
	OpTLSCertDrop = "tls_cert_drop"
	OpTLSCertList = "tls_cert_list"
	OpCertStatus  = "cert_status"
	// Plan 0008: database backups. Local-only: they carry secrets and change state.
	OpBackupRun     = "backup_run"
	OpBackupVerify  = "backup_verify"
	OpBackupRestore = "backup_restore"
	// Plan 0038 G: a backup restored into a throwaway database container and read back.
	// Local-only: the load carries the S3 secret and the data key.
	OpRestoreTestStart = "restore_test_start"
	OpRestoreTestLoad  = "restore_test_load"
	OpRestoreTestCheck = "restore_test_check"
	OpRestoreTestEnd   = "restore_test_end"
	// Plan 0037: task containers (scheduled jobs, commands before and after a deploy).
	OpTaskStart = "task_start"
	OpTaskWait  = "task_wait"
	OpTaskEnd   = "task_end"
	OpTaskList  = "task_list"
	// Plan 0038: config files, written into a container before its first start. A task that
	// has any is made in three steps instead of task_start's one.
	OpFilesPut   = "files_put"
	OpTaskCreate = "task_create"
	OpTaskBegin  = "task_begin"
	// Plan 0011 (M8): disk cleanup and the "update available" digest check. Local-only, but
	// image_remove is EnrolledOK (plan 0046 C).
	OpImageList         = "image_list"
	OpImageRemove       = "image_remove"
	OpImageDistribution = "image_distribution"
	// Plan 0019: the disk-use read of Housekeeping (one /system/df). EnrolledOK (plan 0046 C).
	OpDiskUsage = "disk_usage"
	// Plan 0022: the Docker page. They read Docker widely or change it; EnrolledOK under the
	// server's mode (plan 0046 C).
	OpDockerInventory    = "docker_inventory"
	OpDockerVolumeSizes  = "docker_volume_sizes"
	OpDockerPrunePreview = "docker_prune_preview"
	OpDockerRemove       = "docker_remove_foreign"
	// Plan 0031 (M10b): the server's own facts. EnrolledOK; see ServerInfoResult.
	OpServerInfo = "server_info"
	// Plan 0032 (M10c): the hub asks an enrolled agent to upgrade itself. EnrolledOK; the agent
	// serves it only when it was built with an upgrader (a remote agent installed by serverdock).
	OpAgentUpgrade = "agent_upgrade"
	// Plan 0033 (M10d): certificate renewal. EnrolledOK. identity_csr makes a new key on the agent
	// and returns its certificate request; identity_install checks and stores the certificate the
	// hub issued for it. Neither carries a secret (the key never leaves the agent).
	OpIdentityCSR     = "identity_csr"
	OpIdentityInstall = "identity_install"
	// Plan 0042, all local-only. volume_out and volume_in carry one volume's tar over the op's
	// own stream in frames (internal/agentops); B7 makes these two EnrolledOK (capability
	// volume_stream/1). The other seven are the server's own (internal/localops).
	OpVolumeOut = "volume_out"
	OpVolumeIn  = "volume_in"
	// Plan 0045: building on another server (build_run: an enrolled server that was made a
	// builder), and an image sent to one.
	OpBuildRun          = "build_run"
	OpImageIn           = "image_in"
	OpBuiltImagesRemove = "built_images_remove"
	OpDBReady           = "db_ready"
	OpDBSetPassword     = "db_set_password"
	OpDBScramSecret     = "db_scram_secret"
	OpConvertStart      = "convert_start"
	OpConvertDump       = "convert_dump"
	OpConvertLoad       = "convert_load"
	OpConvertEnd        = "convert_end"
	OpDBCheck           = "db_check"       // signs in to a live database (plan 0042)
	OpVolumeVersion     = "volume_version" // reads which database version a volume holds
	// Plan 0043, all local-only: static sites, public ports and the database CA.
	OpSitePut    = "site_put"
	OpSiteRemove = "site_remove"
	OpSiteList   = "site_list"
	OpPortsApply = "ports_apply"
	OpPortsRead  = "ports_read"
	OpDBCaRead   = "db_ca_read"
	// Plan 0046 D: a certificate whose key is made on the server that uses it. EnrolledOK and
	// local (capability site_certs/1). No key is in a request or an answer.
	OpSiteCertRequest = "site_cert_request"
	OpSiteCertInstall = "site_cert_install"
	// Plan 0047, all local-only. exec_tty is one terminal, both ways on its stream; exec_end
	// ends what a terminal left behind (at the panel's start); the two explorer ops read a
	// database and manage its read-only account. internal/localops serves them.
	OpExecTTY         = "exec_tty"
	OpExecEnd         = "exec_end"
	OpExplorerRead    = "explorer_read"
	OpExplorerAccount = "explorer_account"
	// MinTail and MaxTail bound the log tail.
	MinTail = 1
	MaxTail = 5000

	// Plan 0041. dns01_next is the hub's one open question for DNS-01 checks to answer
	// (capability dns01/1); tunnel_apply and tunnel_status run a tunnel there (tunnel/1).
	OpDNS01Next    = "dns01_next"
	OpTunnelApply  = "tunnel_apply"
	OpTunnelStatus = "tunnel_status"

	// Plan 0040 (capability guard/1): the protection of this server's apps, their request
	// logs and the network data files.
	OpGuardPut      = "guard_put"
	OpGuardRead     = "guard_read"
	OpGuardUnban    = "guard_unban"
	OpRequestsRead  = "requests_read"
	OpRequestsPrune = "requests_prune"
	OpNetdataPut    = "netdata_put"
	// Plan 0044, D: what a container ServerDock did not make is made of. Local-only.
	OpAdoptRead = "adopt_read"
	// Plan 0044, D: what an adoption does to a foreign container, and the copy of its data.
	// Local-only, like adopt_read.
	OpAdoptPolicy = "adopt_policy"
	OpAdoptStop   = "adopt_stop"
	OpAdoptStart  = "adopt_start"
	OpAdoptCopy   = "adopt_copy"
	OpAdoptFile   = "adopt_file"
	// Plan 0056: the values of another panel's apps, for a move. Local-only.
	OpOldValues = "old_values"
	// The report of what another panel runs, without any value. Local-only.
	OpOldLook = "old_look"
	// What the old panel's database says. Its answer holds secrets. Local-only.
	OpOldRecords = "old_records"
)

// OpSpec describes one stream op. The zero value is local-only: the hub refuses
// an op on a remote agent session unless RemoteOK is set (docs/security.md
// rule 9), or EnrolledOK is set and the session authenticated with a registry-held
// certificate (plan 0031 D2, ADR 0030 decision 3), so forgetting the fields
// fails safe.
//
// MaxResult, MaxProgressLines and Timeout apply to v1 ops (v1.go): MaxResult 0
// means DefaultMaxResult; MaxProgressLines 0 means the op sends no progress
// lines; Timeout 0 means the op is bounded by its context only (`events`), so
// every other op sets one.
type OpSpec struct {
	Name     string
	RemoteOK bool
	// EnrolledOK: served to an enrolled server's session (and the local agent),
	// never to a shared-token session. The agent serves it only in ModeEnrolled or
	// ModeLocal, so both ends enforce the scope. A new EnrolledOK op needs a
	// security review (TestEnrolledAllowlistPinned).
	EnrolledOK bool
	// MaxRequest bounds the request line when the op needs more than MaxRequestLine (0: not).
	MaxRequest int
	// Data marks an op whose handler writes raw frames before its result line (Out.Data).
	Data bool
	// Input: the hub sends the frames of its data after the request line (volume_in).
	Input bool
	// Duplex: after the request line both ends send frames until the handler returns
	// (exec_tty, plan 0047). See Out.Duplex and the hub's CallDuplex.
	Duplex           bool
	MaxResult        int
	MaxProgressLines int
	Timeout          time.Duration
}

// maxRequest is the longest request line of the op.
func (s OpSpec) maxRequest() int { return max(s.MaxRequest, MaxRequestLine) }

// opSpecs is the table of every op the agent protocol knows. `hello` and
// `logs` are the only ops with RemoteOK. A new op must stay local-only unless
// it is read-only and security-reviewed (a test pins the allowlist), and an
// EnrolledOK op is pinned the same way.
var opSpecs = []OpSpec{
	{Name: OpLogs, RemoteOK: true},
	{Name: OpHello, RemoteOK: true, MaxResult: MaxHelloResult, Timeout: HelloTimeout},

	// EnrolledOK (plan 0031 D2): only for a session with a registry-held certificate.
	{Name: OpServerInfo, EnrolledOK: true, MaxResult: MaxServerInfoResult, Timeout: serverInfoTimeout},

	// Plan 0032 D5: the agent downloads, verifies and swaps its own program, then ends. The
	// download of a program of 10 to 25 MB, its self-check and the swap fit in 10 minutes.
	{Name: OpAgentUpgrade, EnrolledOK: true, MaxResult: MaxAgentUpgradeResult, Timeout: AgentUpgradeTimeout},

	// Plan 0033 D2: a renewal's two steps. The agent serves them only when it has an identity
	// directory (an enrolled remote agent), and lists identity/1 in server_info.
	{Name: OpIdentityCSR, EnrolledOK: true, MaxResult: MaxIdentityCSRResult, Timeout: identityOpTimeout},
	{Name: OpIdentityInstall, EnrolledOK: true, MaxResult: MaxIdentityInstallResult, Timeout: identityOpTimeout},

	// Local-only (RemoteOK false): they change Docker state or read it widely.
	// Every one except `events` has a Timeout; `events` is bounded by its
	// context (the hub's reconnect loop owns it).
	{Name: OpImagePull, EnrolledOK: true, MaxProgressLines: MaxPullProgressLines, Timeout: 30 * time.Minute},
	{Name: OpImageInspect, EnrolledOK: true, MaxResult: 32 << 10, Timeout: shortOpTimeout},
	{Name: OpContainerCreate, EnrolledOK: true, Timeout: 3 * shortOpTimeout}, // network inspect + image inspect + create + 409 inspect, each ≤ 30 s
	{Name: OpContainerStart, EnrolledOK: true, Timeout: shortOpTimeout},
	{Name: OpContainerRestart, EnrolledOK: true, Timeout: stopOpTimeout},
	{Name: OpContainerInspect, EnrolledOK: true, Timeout: shortOpTimeout},
	{Name: OpContainerStop, EnrolledOK: true, Timeout: stopOpTimeout},
	{Name: OpContainerRemove, EnrolledOK: true, Timeout: shortOpTimeout},
	{Name: OpContainerList, EnrolledOK: true, MaxResult: 512 << 10, Timeout: shortOpTimeout},
	{Name: OpContainerPorts, MaxResult: 512 << 10, Timeout: shortOpTimeout},
	{Name: OpNetworkEnsure, EnrolledOK: true, Timeout: 3 * shortOpTimeout}, // host read + network list + create + inspect (was 45 s; plan 0031 D2)
	{Name: OpNetworkInspect, EnrolledOK: true, MaxResult: 64 << 10, Timeout: shortOpTimeout},
	// Plan 0037. A task runs what container_create could already run, under the same policy, so
	// an enrolled server serves these too. task_wait blocks for at most MaxTaskWait and is asked
	// again; its result carries at most 32 KiB of output (JSON may write a byte as six).
	{Name: OpTaskStart, EnrolledOK: true, Timeout: 4 * shortOpTimeout},
	{Name: OpTaskWait, EnrolledOK: true, MaxResult: 256 << 10, Timeout: MaxTaskWait + 2*shortOpTimeout},
	{Name: OpTaskEnd, EnrolledOK: true, MaxResult: 256 << 10, Timeout: stopOpTimeout + shortOpTimeout},
	{Name: OpTaskList, EnrolledOK: true, MaxResult: 256 << 10, Timeout: shortOpTimeout},
	// Plan 0038. files_put takes one file: it writes only into this install's own container
	// that was never started, and refuses every path that leaves that container's own files.
	{Name: OpFilesPut, EnrolledOK: true, Timeout: 3 * shortOpTimeout}, // an inspect, a look at each parent, the write
	{Name: OpTaskCreate, EnrolledOK: true, Timeout: 4 * shortOpTimeout},
	{Name: OpTaskBegin, EnrolledOK: true, Timeout: 2 * shortOpTimeout},
	{Name: OpEvents, MaxProgressLines: 1, Timeout: 0}, // one progress line: "the stream is open"
	{Name: OpHealthCheck, EnrolledOK: true, Timeout: shortOpTimeout},
	// Plan 0044 E. Local-only: it signs in to one app of a template and changes the password
	// the app was published with. Its requests are bounded to 30 s in all.
	{Name: OpAppPassword, Timeout: shortOpTimeout},
	// The agent owns Caddy (ADR 0004). 20 s covers provisioning, start and the
	// bind-failure retries (a reload does not wait for the old servers' grace).
	{Name: OpProxyApply, MaxRequest: MaxProxyApplyRequest, EnrolledOK: true, Timeout: ProxyApplyTimeout},
	// Plan 0005 step 3. Local-only like every state-changing op.
	{Name: OpVolumeEnsure, EnrolledOK: true, Timeout: 3 * shortOpTimeout},         // inspect + create + inspect
	{Name: OpVolumeRemove, EnrolledOK: true, Timeout: volumeRemoveOpTimeout},      // inspect + a remove of up to 5 min (dockerapi.VolumeRemoveTimeout)
	{Name: OpProjectNetworkEnsure, EnrolledOK: true, Timeout: 3 * shortOpTimeout}, // inspect + create + inspect
	{Name: OpNetworkRemove, EnrolledOK: true, Timeout: 3 * shortOpTimeout},        // inspect + container list + remove
	{Name: OpOwnNetworkEnsure, EnrolledOK: true, MaxResult: 4 << 10, Timeout: shortOpTimeout},
	{Name: OpNetworkApply, EnrolledOK: true, MaxResult: 32 << 10, Timeout: shortOpTimeout},
	{Name: OpNetworkSweep, EnrolledOK: true, MaxResult: 32 << 10, Timeout: shortOpTimeout},
	{Name: OpNetProbe, EnrolledOK: true, MaxResult: 4 << 10, Timeout: shortOpTimeout},
	// Plan 0006 step 5. They touch memory only (no Docker call): a short bound.
	{Name: OpTLSCertPut, Timeout: certOpTimeout},
	{Name: OpTLSCertDrop, Timeout: certOpTimeout},
	{Name: OpTLSCertList, MaxResult: 128 << 10, Timeout: certOpTimeout},
	{Name: OpCertStatus, EnrolledOK: true, MaxResult: 192 << 10, Timeout: certOpTimeout},
	{Name: OpDNS01Next, EnrolledOK: true, MaxResult: MaxDNS01Result, Timeout: MaxDNS01Wait + 2*shortOpTimeout},
	{Name: OpTunnelApply, EnrolledOK: true, MaxResult: MaxTunnelResult, Timeout: tunnelApplyTimeout},
	{Name: OpTunnelStatus, EnrolledOK: true, MaxResult: MaxTunnelResult, Timeout: shortOpTimeout},
	{Name: OpGuardPut, EnrolledOK: true, MaxResult: MaxGuardAck, Timeout: shortOpTimeout},
	{Name: OpGuardRead, EnrolledOK: true, MaxResult: MaxGuardRead, Timeout: shortOpTimeout},
	{Name: OpGuardUnban, EnrolledOK: true, MaxResult: MaxGuardAck, Timeout: shortOpTimeout},
	{Name: OpRequestsRead, EnrolledOK: true, MaxResult: MaxRequestsRead, Timeout: shortOpTimeout},
	{Name: OpRequestsPrune, EnrolledOK: true, MaxResult: MaxGuardAck, Timeout: shortOpTimeout},
	{Name: OpNetdataPut, EnrolledOK: true, MaxResult: MaxGuardAck, Timeout: shortOpTimeout},
	{Name: OpSiteCertRequest, EnrolledOK: true, MaxResult: MaxSiteCertRequestResult, Timeout: shortOpTimeout},
	{Name: OpSiteCertInstall, EnrolledOK: true, MaxResult: MaxSiteCertInstallResult, Timeout: shortOpTimeout},
	// Plan 0008. A dump, its upload and its verification are bounded by BackupOpTimeout.
	{Name: OpBackupRun, Timeout: BackupOpTimeout},
	{Name: OpBackupVerify, Timeout: BackupOpTimeout},
	{Name: OpBackupRestore, Timeout: BackupOpTimeout},
	// Plan 0038 G. The hub ends a test after 30 minutes; each op's own bound is a little more.
	{Name: OpRestoreTestStart, Timeout: restoreTestOpTimeout},
	// The caller's own limit is shorter, except for a try of an upgrade, which has a backup's.
	{Name: OpRestoreTestLoad, Timeout: BackupOpTimeout},
	{Name: OpRestoreTestCheck, Timeout: BackupOpTimeout},
	{Name: OpRestoreTestEnd, Timeout: 5 * time.Minute},
	// Plan 0011 (M8): removal changes Docker state, and the list and the digest check read it
	// widely. The removal and inventory ops of plan 0046 C are EnrolledOK: the enrolled agent itself limits
	// them by the mode its root set (agentops/dockermode.go). The digest check stays local.
	{Name: OpImageList, MaxResult: 1 << 20, Timeout: shortOpTimeout},
	{Name: OpImageRemove, EnrolledOK: true, Timeout: shortOpTimeout},
	{Name: OpImageDistribution, Timeout: shortOpTimeout},
	// Plan 0019 D8: at most 2,000 images at about 200 bytes each plus fixed aggregates fit
	// in 1 MiB. Docker measures every volume, so the call may take up to a minute.
	{Name: OpDiskUsage, EnrolledOK: true, MaxResult: 1 << 20, Timeout: diskUsageOpTimeout},
	// Plan 0022 D4: four streamed lists (each bounded at 30 s by the Docker client). The
	// worst case at the caps is measured (SD_MEASURE) to fit.
	{Name: OpDockerInventory, EnrolledOK: true, MaxResult: 4 << 20, Timeout: 2 * time.Minute},
	// One /system/df?type=volume (its own 2 minute deadline) plus margin.
	{Name: OpDockerVolumeSizes, EnrolledOK: true, MaxResult: 512 << 10, Timeout: 150 * time.Second},
	// The stopped containers with sizes, the build cache records, or the per-item user reads.
	{Name: OpDockerPrunePreview, EnrolledOK: true, MaxResult: 4 << 20, Timeout: 150 * time.Second},
	// One object per call: its inspect and filtered list, and a volume removal of up to 5 min.
	{Name: OpDockerRemove, EnrolledOK: true, Timeout: 6 * time.Minute},
	// Plan 0044, D. At most AdoptMaxRead containers: a few reads each, and one list of all.
	{Name: OpAdoptRead, MaxResult: 2 << 20, Timeout: 2 * time.Minute},
	// Plan 0056: at most AdoptMaxRead apps, each read like adopt_read.
	{Name: OpOldValues, MaxResult: 2 << 20, Timeout: 2 * time.Minute},
	{Name: OpOldLook, MaxResult: 2 << 20, Timeout: 2 * time.Minute},
	{Name: OpOldRecords, MaxResult: 4 << 20, Timeout: time.Minute},
	// Each names one container by id and creation time. A stop is waited for, up to its grace
	// time and 30 s more; a copy is bounded like a volume copy. A file is at most 32 KiB.
	{Name: OpAdoptPolicy, Timeout: shortOpTimeout},
	{Name: OpAdoptStop, Timeout: stopOpTimeout},
	{Name: OpAdoptStart, Timeout: shortOpTimeout},
	{Name: OpAdoptCopy, Timeout: volumeStreamOpTimeout},
	{Name: OpAdoptFile, MaxResult: 64 << 10, Timeout: shortOpTimeout},
	// Plan 0042. A Stop copy runs at most 6 hours and a running one 6 hours; the dump and load
	// of an upgrade are bounded like a backup.
	{Name: OpVolumeOut, EnrolledOK: true, Timeout: volumeStreamOpTimeout, Data: true},
	{Name: OpVolumeIn, EnrolledOK: true, Timeout: volumeStreamOpTimeout, Input: true},
	{Name: OpDBReady, Timeout: shortOpTimeout},
	{Name: OpDBSetPassword, Timeout: helperOpTimeout},
	{Name: OpDBScramSecret, Timeout: shortOpTimeout},
	{Name: OpConvertStart, Timeout: helperOpTimeout},
	{Name: OpConvertDump, Timeout: BackupOpTimeout},
	{Name: OpConvertLoad, Timeout: BackupOpTimeout},
	// A slow helper's stop grace is 5 minutes, and its removal comes after it.
	{Name: OpConvertEnd, Timeout: 8 * time.Minute},
	{Name: OpDBCheck, Timeout: shortOpTimeout},
	{Name: OpVolumeVersion, Timeout: shortOpTimeout},
	// Plan 0043. site_put reads up to 1 GiB out of an image; ports_apply runs under the
	// route lock, like proxy_apply.
	{Name: OpSitePut, Timeout: helperOpTimeout},
	{Name: OpSiteRemove, Timeout: 2 * time.Minute},
	{Name: OpSiteList, MaxResult: 256 << 10, Timeout: shortOpTimeout},
	{Name: OpPortsApply, MaxResult: 64 << 10, Timeout: ProxyApplyTimeout},
	{Name: OpPortsRead, MaxResult: 512 << 10, Timeout: shortOpTimeout},
	{Name: OpDBCaRead, MaxResult: 16 << 10, Timeout: shortOpTimeout},
	// Plan 0045. build_run streams the image's archive to the hub and image_in takes it; a
	// build runs at most four hours and a load one hour of sending and one of unpacking.
	{Name: OpBuildRun, EnrolledOK: true, Timeout: buildRunOpTimeout, Data: true},
	{Name: OpImageIn, EnrolledOK: true, Timeout: imageInOpTimeout, Input: true},
	{Name: OpBuiltImagesRemove, EnrolledOK: true, Timeout: helperOpTimeout},
	// Plan 0047. A terminal is at most one hour; the minute beyond it is for its ending.
	{Name: OpExecTTY, Timeout: execTTYOpTimeout, Duplex: true},
	{Name: OpExecEnd, Timeout: shortOpTimeout},
	// One answer of the explorer is at most 512 KiB of text, which JSON may make longer.
	{Name: OpExplorerRead, MaxResult: 1 << 20, Timeout: shortOpTimeout},
	{Name: OpExplorerAccount, Timeout: 5 * time.Minute},
}

const (
	// BackupOpTimeout bounds one backup, verify or restore op (plan 0008): a large
	// database over a slow link, with a margin. The job's own timeout is longer.
	BackupOpTimeout      = 6 * time.Hour
	restoreTestOpTimeout = 35 * time.Minute
	buildRunOpTimeout    = 4 * time.Hour
	imageInOpTimeout     = 2*time.Hour + 10*time.Minute
	execTTYOpTimeout     = 61 * time.Minute
	// volumeStreamOpTimeout is above the longest copy (6 h) with the app's stop and start.
	volumeStreamOpTimeout = 7 * time.Hour
	// helperOpTimeout covers starting a database helper and waiting for it (plan 0042).
	helperOpTimeout = 20 * time.Minute
	// MaxTaskWait is the longest one task_wait blocks.
	MaxTaskWait = 10 * time.Minute
	// ProxyApplyTimeout bounds proxy_apply.
	ProxyApplyTimeout = 20 * time.Second
	// MaxPullProgressLines bounds the progress lines of one image_pull (the
	// agent sends at most two a second, so this is far above a real pull).
	MaxPullProgressLines = 20000
	// MaxAgentUpgradeResult bounds the agent_upgrade result {accepted, from, to}.
	MaxAgentUpgradeResult = 1 << 10
	// AgentUpgradeTimeout bounds agent_upgrade.
	AgentUpgradeTimeout = 10 * time.Minute
	// serverInfoTimeout bounds server_info: a version read, an info read and a statfs.
	serverInfoTimeout = 10 * time.Second
	// certOpTimeout bounds the certificate ops (parsing at most 48 KiB of PEM).
	certOpTimeout = 10 * time.Second
	// diskUsageOpTimeout covers one /system/df (dockerapi.DiskUsageTimeout).
	diskUsageOpTimeout = 60 * time.Second
	// shortOpTimeout covers an op that makes a few short Docker calls (each is
	// bounded at 30 s by the Docker client).
	shortOpTimeout = 45 * time.Second
	// volumeRemoveOpTimeout covers the inspect (30 s) and a volume removal of up
	// to 5 minutes, with a margin. A timeout means the outcome is unknown.
	volumeRemoveOpTimeout = 6 * time.Minute
	// stopOpTimeout covers a stop or restart: the longest grace (300 s), the
	// Docker client's margin (15 s) and the inspect before it.
	stopOpTimeout = 390 * time.Second
	// MaxDNS01Wait is how long one dns01_next stays open with nothing to do.
	MaxDNS01Wait   = 10 * time.Minute
	MaxDNS01Result = 1 << 10
	// MaxSiteCertRequestResult bounds a signing request, MaxSiteCertInstallResult the answer
	// to a chain (plan 0046 D).
	MaxSiteCertRequestResult = 8 << 10
	MaxSiteCertInstallResult = 1 << 10
	// MaxTunnelResult bounds the tunnel ops' answers; applying may pull an image and waits for
	// the new container to report ready.
	MaxTunnelResult    = 1 << 10
	tunnelApplyTimeout = 10 * time.Minute
	// The answers of the guard's ops (plan 0040): a state or a page of the log, or a
	// short acknowledgement.
	MaxGuardRead    = 256 << 10
	MaxRequestsRead = 256 << 10
	MaxGuardAck     = 1 << 10
)

// Specs returns a copy of the op table.
func Specs() []OpSpec { return append([]OpSpec(nil), opSpecs...) }

// SpecFor returns the spec of a known op.
func SpecFor(name string) (OpSpec, bool) {
	for _, s := range opSpecs {
		if s.Name == name {
			return s, true
		}
	}
	return OpSpec{}, false
}

var containerIDRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
})

// ValidContainerID reports whether id is a safe Docker container ID or name.
func ValidContainerID(id string) bool { return containerIDRe().MatchString(id) }

// Op is the first line of a stream.
type Op struct {
	Op        string `json:"op"`
	Container string `json:"container"`
	Tail      int    `json:"tail"`
	// Follow is optional: absent means true. The hub never sends it to a v0
	// session (an M1/M2 agent refuses the unknown field).
	Follow *bool `json:"follow,omitempty"`
	// Plan 0047 (capability logs/1): a past time, in unix seconds. Never with follow, and
	// never sent to an agent without the capability (it would refuse the unknown field).
	Since      int64 `json:"since,omitempty"`
	Until      int64 `json:"until,omitempty"`
	Timestamps bool  `json:"timestamps,omitempty"`
}

// LogWindow are the options of a one-shot log read about a past time (plan 0047). Zero
// values are absent.
type LogWindow struct {
	Since, Until int64
	Timestamps   bool
}

// Window are the op's past-time options.
func (o Op) Window() LogWindow {
	return LogWindow{Since: o.Since, Until: o.Until, Timestamps: o.Timestamps}
}

// Bounds of a read with Until: the agent keeps the last lines before that time, reads from
// LogWindowSpan before it when no Since is given, and gives nothing when LogWindowWait ends
// before Until was reached.
const (
	LogWindowLines = 1000
	LogWindowBytes = 1 << 20
	LogWindowSpan  = 15 * time.Minute
	LogWindowWait  = 5 * time.Second
)

// ErrLogWindowFull: there was too much output before Until, so the last lines were not reached.
var ErrLogWindowFull = errors.New("too much output before that time")

// LogWindowFullLine is all that the stream of such a read holds.
const LogWindowFullLine = "serverdock-agent: log_window_full: Too much output before that time. Choose a later start"

// LogWindowOpenLine ends the stream of a read with Until whose last line the app had not
// finished: that line is not in it.
const LogWindowOpenLine = "serverdock-agent: the last line is not finished"

// Following reports whether the log stream follows new output.
func (o Op) Following() bool { return o.Follow == nil || *o.Follow }

// Validate checks the op fields.
func (o Op) Validate() error {
	// Only `logs` speaks v0; every other op is a v1 request.
	if o.Op != OpLogs {
		return fmt.Errorf("unknown op %q", o.Op)
	}
	if !ValidContainerID(o.Container) {
		return errors.New("invalid container id")
	}
	if o.Tail < MinTail || o.Tail > MaxTail {
		return fmt.Errorf("tail must be %d..%d", MinTail, MaxTail)
	}
	if o.Since < 0 || o.Until < 0 || (o.Until != 0 && o.Since > o.Until) {
		return errors.New("since and until must be unix seconds, in this order")
	}
	if o.Window() != (LogWindow{}) && o.Following() {
		return errors.New("since, until and timestamps need follow=false")
	}
	return nil
}

// ParseOp decodes and validates an op line. Unknown fields are rejected.
func ParseOp(line []byte) (Op, error) {
	if len(line) > MaxOpLine {
		return Op{}, errors.New("op line too long")
	}
	var o Op
	if err := decodeStrict(bytes.TrimSuffix(line, []byte("\n")), &o); err != nil {
		return Op{}, fmt.Errorf("bad op: %w", err)
	}
	return o, o.Validate()
}

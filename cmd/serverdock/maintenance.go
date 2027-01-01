package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	appdeps "github.com/Docker-Hunterpedia/serverdock/internal/deps"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/restore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/security"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// M7b wiring (plan 0010): the daily housekeeping job's tasks, the boot-time update
// steps that need the database, and the actions behind the Backups and Updates pages.

const (
	metaBackupKey = "state_backup_key"
	// metaBackupMAC is the archive MAC key (statebackup.NewKey), sealed with the master
	// key, base64 (M1: it proves an archive was made by this server).
	metaBackupMAC      = "state_backup_mac"
	backupMACAAD       = "meta/state_backup_mac"
	metaUpdateAvail    = "update_available"
	metaUpdateDeferred = "update_deferred"
	metaRollbackAudit  = "update_rollback_audit_" // + started_at stamp
	// staleArchiveAge is when the newest archive counts as too old (the daily task
	// failed or was turned off): about 48 h (plan 0002 M7b).
	staleArchiveAge = 48 * time.Hour
	releasesPage    = "https://github.com/Docker-Hunterpedia/serverdock/releases"
	actRecordRollbk = "system.record_update_rollback"
)

// maintenance holds what the M7b actions and the boot steps share.
type maintenance struct {
	// appIPv6 is the last state the local agent told (agentops.Deps.OnIPv6).
	appIPv6 atomic.Pointer[agent.IPv6Status]
	// backupRoots are the --backup-root folders left out at this start.
	backupRoots []targets.UnusableRoot
	// portProblems are the public ports that need a person (plan 0043).
	portProblems func() []deploy.PortProblem
	// missed counts what the look for missed pushes found after this start (plan 0066).
	missed    func(context.Context) (newer, failed int, err error)
	started   time.Time
	bindRoots []policy.UnusableRoot // the same for --bind-root
	data      string
	version   string
	st        *store.Store
	jobs      *jobs.Store
	sched     *jobs.Scheduler
	upd       *updater
	log       *slog.Logger
	now       func() time.Time
	// boot is what update.Boot decided at this start (stale files are shown).
	boot update.Decision
	// markDone replaces update.MarkDone (tests).
	markDone func(string, *update.State) error
	// daily is M8's housekeeping (plan 0011): its daily tasks join this job's list.
	daily *deploy.Housekeeping
	// hostFS is where a waiting change of the server's protection is read (nil: the server).
	hostFS checks.FS
	// endOverdue ends a change that is past its time, so that it does not block for ever.
	endOverdue func(context.Context)
	// shieldDigest is ShieldDock's daily task (plan 0018 N-2): sweep an expired trial and
	// quiet episodes, then send the digest of handled alerts. Nil: no task.
	shieldDigest func(ctx context.Context) (string, error)
	// vulnerabilities is plan 0059's daily task: it queues the job. Nil: no task.
	vulnerabilities func(ctx context.Context) (string, error)
	// dependencies is plan 0061's daily task: it queues jobs. Nil: no task.
	dependencies func(ctx context.Context) (string, error)
	// announce sends the loud alert that goes before a change to how alerts are
	// delivered (the digest switch). Nil in tests.
	announce housekeeping.Announcer
	// box seals the state archives' MAC key.
	box *secretbox.Box
	// offsite is the S3 target for copies of the state archives (plan 0020 D9); nil: none.
	offsite offsiteSource
	// firstService names the first service and its state word (overview.setup); nil in
	// tests that have no registry. panelDomain is the panel's domain ("" none).
	firstService func(ctx context.Context) (service, state string, ok bool)
	panelDomain  func() string
}

// noteIPv6 keeps what the local agent tells about the app network's IPv6, and records its /64
// for the trusted-proxy check.
func (m *maintenance) noteIPv6(st *agent.IPv6Status) {
	m.appIPv6.Store(st)
	if st == nil || st.Subnet == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.setMeta(ctx, deploy.MetaAppSubnet6, st.Subnet); err != nil {
		m.log.Warn("the app network's IPv6 range was not recorded", "err", err)
	}
}

func (m *maintenance) getMeta(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := m.st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (m *maintenance) setMeta(ctx context.Context, key, val string) error {
	_, err := m.st.W.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, val)
	return err
}

func (m *maintenance) delMeta(ctx context.Context, key string) error {
	_, err := m.st.W.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key)
	return err
}

// backupKey is the kept public key, if a passphrase was set.
func (m *maintenance) backupKey(ctx context.Context) (statebackup.PublicKey, bool, error) {
	v, ok, err := m.getMeta(ctx, metaBackupKey)
	if err != nil || !ok {
		return statebackup.PublicKey{}, false, err
	}
	var k statebackup.PublicKey
	if err := json.Unmarshal([]byte(v), &k); err != nil {
		return statebackup.PublicKey{}, false, fmt.Errorf("the stored backup key is not readable: %w", err)
	}
	if err := k.Check(); err != nil {
		return statebackup.PublicKey{}, false, err
	}
	return k, true, nil
}

// backupMAC opens the sealed archive MAC key.
func (m *maintenance) backupMAC(ctx context.Context) ([]byte, error) {
	v, ok, err := m.getMeta(ctx, metaBackupMAC)
	if err != nil {
		return nil, err
	}
	ct, derr := base64.StdEncoding.DecodeString(v)
	if !ok || derr != nil || m.box == nil {
		return nil, errors.New("the state archives' authentication key is missing; set the backup passphrase again")
	}
	mac, err := m.box.Open(backupMACAAD, ct)
	if err != nil {
		return nil, errors.New("the state archives' authentication key cannot be opened (the master key changed?); set the backup passphrase again")
	}
	return mac, nil
}

// ---- housekeeping tasks ----

func (m *maintenance) tasks() []housekeeping.Task {
	t := []housekeeping.Task{
		{Name: housekeeping.TaskUpdateCheck, Run: m.taskUpdateCheck},
		{Name: housekeeping.TaskStateBackup, Run: m.taskStateBackup},
	}
	// M8 (plan 0011): the certificate check, the disk cleanup and the image update
	// check, each with its own switch (housekeeping.set); the cleanup and the check
	// report "skipped" when theirs is off.
	if m.daily != nil {
		t = append(t,
			housekeeping.Task{Name: housekeeping.TaskCertificates, Run: m.daily.CertificatesTask},
			housekeeping.Task{Name: housekeeping.TaskDiskCleanup, Run: m.daily.CleanupTask},
			housekeeping.Task{Name: housekeeping.TaskImageUpdates, Run: m.daily.UpdatesTask},
			housekeeping.Task{Name: housekeeping.TaskAutoUpdate, Run: m.daily.AutoUpdateTask},
			// Plan 0041: each is skipped while nothing uses it.
			housekeeping.Task{Name: housekeeping.TaskDNSRecords, Run: m.daily.DNSRecordsTask},
			housekeeping.Task{Name: housekeeping.TaskSiteCerts, Run: m.daily.SiteCertsTask},
			housekeeping.Task{Name: housekeeping.TaskTunnels, Run: m.daily.TunnelsTask},
			// Plan 0040: skipped while no app is logged.
			housekeeping.Task{Name: housekeeping.TaskRequestLogs, Run: m.daily.RequestLogsTask})
	}
	if m.vulnerabilities != nil {
		t = append(t, housekeeping.Task{Name: security.TaskName, Run: m.vulnerabilities})
	}
	if m.dependencies != nil {
		t = append(t, housekeeping.Task{Name: appdeps.TaskName, Run: m.dependencies})
	}
	if m.shieldDigest != nil {
		t = append(t, housekeeping.Task{Name: housekeeping.TaskShieldDigest, Run: m.shieldDigest})
	}
	return t
}

// runHousekeeping is the housekeeping job: the tasks, then the next run 24 h later.
func (m *maintenance) runHousekeeping(ctx context.Context) error {
	// The webhook replay table's expired ids (plan 0007): pruned lazily per source on
	// insert, and here for all sources, so a quiet source leaves no rows behind.
	if n, perr := (webhook.DBReplay{DB: m.st}).PruneExpired(ctx, m.now()); perr != nil {
		m.log.Warn("expired webhook delivery ids could not be pruned", "err", perr.Error())
	} else if n > 0 {
		m.log.Info("expired webhook delivery ids pruned", "rows", n)
	}
	m.pruneAccess(ctx) // plan 0047
	m.finishLeftover(ctx)
	// Plan 0054: the states that a restore replaced go after 7 days, whatever tasks are on.
	if err := restore.Expire(ctx, m.data, m.now()); err != nil {
		m.log.Warn("an old state from before a restore could not be deleted", "err", err.Error())
	}
	err := housekeeping.Run(ctx, housekeeping.DB{R: m.st.R, W: m.st.W}, m.tasks(), m.now, m.log)
	if _, qerr := m.jobs.EnsureRecurring(context.WithoutCancel(ctx), jobs.KindHousekeeping, m.now().Add(housekeeping.Interval)); qerr != nil {
		m.log.Warn("the next housekeeping run could not be queued; it is queued again at the next start", "err", qerr.Error())
	}
	if m.sched != nil {
		m.sched.Notify()
	}
	return err
}

// finishLeftover records an update that passed and could not be recorded then (a full disk),
// so that it does not stay "under way" until the next restart.
func (m *maintenance) finishLeftover(ctx context.Context) {
	if m.data == "" {
		return
	}
	s, err := update.Read(m.data)
	if err != nil || s == nil || s.To != m.version {
		return
	}
	if s.Phase == update.PhaseDone || (s.Phase == update.PhaseTrial && update.SnapshotGone(m.data, s)) {
		if err := m.finish(ctx, s); err != nil {
			m.log.Warn("update: could not record a passed update", "err", err.Error())
		}
	}
}

// availableUpdate is meta update_available.
type availableUpdate struct {
	Version   string    `json:"version"`
	Newer     bool      `json:"newer"`
	CheckedAt time.Time `json:"checked_at"`
	// News is what is new in Version, from its signed news file (plan 0054 D10).
	News []string `json:"news,omitempty"`
}

func (m *maintenance) taskUpdateCheck(ctx context.Context) (string, error) {
	a, err := m.checkUpdate(ctx)
	if err != nil {
		return "", err
	}
	if a.Newer {
		return "ServerDock " + a.Version + " is available.", nil
	}
	return "ServerDock is up to date (" + m.version + ").", nil
}

// checkUpdate fetches the latest release's signed manifest, verifies its signature
// and records what it found. It changes nothing else.
func (m *maintenance) checkUpdate(ctx context.Context) (availableUpdate, error) {
	u := m.upd
	base, err := validateBaseURL(u.BaseURL)
	if err != nil {
		return availableUpdate{}, err
	}
	mb, err := fetchCapped(ctx, u.HTTP, downloadURL(base, "", manifestFileName), release.MaxManifestSize)
	if err != nil {
		return availableUpdate{}, fmt.Errorf("the release manifest could not be downloaded: %v", err)
	}
	sb, err := fetchCapped(ctx, u.HTTP, downloadURL(base, "", sigFileName), release.MaxSignatureSize)
	if err != nil {
		return availableUpdate{}, fmt.Errorf("the release signature could not be downloaded: %v", err)
	}
	keys, err := u.Keys()
	if err != nil {
		return availableUpdate{}, err
	}
	man, _, err := release.Check(mb, sb, keys)
	if err != nil {
		return availableUpdate{}, fmt.Errorf("the latest release could not be verified: %v", err)
	}
	a := availableUpdate{Version: man.Version, CheckedAt: m.now().UTC()}
	if c, err := release.CompareVersions(man.Version, m.version); err == nil && c > 0 {
		a.Newer = true
		// One short limit for both news files: a host that stalls them holds up nothing for long.
		nctx, cancel := context.WithTimeout(ctx, newsLimit)
		a.News = m.fetchNews(nctx, base, man.Version, keys)
		cancel()
	}
	b, _ := json.Marshal(a)
	// What was found is kept even when the request that asked has ended meanwhile.
	if err := m.setMeta(context.WithoutCancel(ctx), metaUpdateAvail, string(b)); err != nil {
		return a, err
	}
	return a, nil
}

// newsLimit bounds the download of the news file and its signature together.
const newsLimit = 10 * time.Second

// fetchNews reads the release's news file (plan 0054 D10). The update does not depend on it: a
// release without one, or with one that is too large, badly signed, signed by a key that is retired
// or unknown on this host, of another version or not plain text, shows no list.
func (m *maintenance) fetchNews(ctx context.Context, base, ver string, keys *release.KeySet) []string {
	nb, err := fetchCapped(ctx, m.upd.HTTP, downloadURL(base, ver, release.NewsName), release.MaxNewsSize)
	if err != nil {
		m.log.Debug("update: no news for this release", "err", err.Error())
		return nil
	}
	sb, err := fetchCapped(ctx, m.upd.HTTP, downloadURL(base, ver, release.NewsSigName), release.MaxSignatureSize)
	if err != nil {
		m.log.Debug("update: no signature for this release's news", "err", err.Error())
		return nil
	}
	got, lines, keyID, err := release.CheckNews(nb, sb, keys)
	if err == nil {
		// As for the program itself: a key retired on this host signs nothing that is shown.
		err = rootTrusts(m.upd.RootKeys, keyID)
	}
	if err != nil || got != ver {
		m.log.Warn("update: the release's news file was not used: it could not be verified or is for another version", "version", ver)
		return nil
	}
	return lines
}

func (m *maintenance) taskStateBackup(ctx context.Context) (string, error) {
	k, ok, err := m.backupKey(ctx)
	if err != nil {
		return "", err
	}
	if !ok {
		return "No backup passphrase is set, so no state archive was made.", housekeeping.ErrSkipped
	}
	mac, err := m.backupMAC(ctx)
	if err != nil {
		return "", err
	}
	c, err := statebackup.Create(ctx, statebackup.CreateConfig{Data: m.data, Pub: k, MACKey: mac, Version: m.version, Snapshot: m.st.Snapshot, Now: m.now})
	if err != nil {
		return "", err
	}
	msg := fmt.Sprintf("Archive %s written and verified on this server.", c.Name)
	if len(c.Pruned) > 0 {
		msg += fmt.Sprintf(" %d older %s removed (the newest %d are kept).", len(c.Pruned), plural(len(c.Pruned), "archive", "archives"), statebackup.Keep)
	}
	kj, _, _ := m.getMeta(ctx, metaBackupKey)
	more, uerr := m.uploadState(ctx, c.Name, kj)
	if uerr != nil {
		// The honest result: the local archive is fine, the copy is not. The error makes
		// the task "failed"; the message says both.
		// The reason (it can name the S3 host) stays in metaRemoteErr, which only admin or session readers see.
		return msg + " Off-site upload failed; see Settings › Backups.", uerr
	}
	return msg + " " + more, nil
}

// ---- boot-time update steps (after the database is open) ----

// afterOpen runs the update steps that need the database, before the scheduler
// runs: the old binary records a rollback, any binary finishes a "done" file, and
// update jobs left running by older boots are settled from update.json (settle
// before archiving; plan 0002 M7b).
func (m *maintenance) afterOpen(ctx context.Context, inv *actions.SystemInvoker) {
	switch m.boot.Mode {
	case update.RecordRollback:
		m.recordRollback(ctx, inv, m.boot.State)
	case update.Finish:
		if err := m.finish(ctx, m.boot.State); err != nil {
			m.log.Error("update: could not finish; the next start tries again", "err", err.Error())
		}
	}
	m.settleOrphanUpdates(ctx)
}

// finish is the end of a good update: done (idempotent), the job succeeded, the old
// manifest pair removed, the deferral cleared, the file archived. It returns an error
// only when "done" is not on disk: a trial must then not open (plan 0054, systems review).
func (m *maintenance) finish(ctx context.Context, s *update.State) error {
	mark := update.MarkDone
	if m.markDone != nil {
		mark = m.markDone
	}
	was, ended := s.Phase, s.EndedAt
	if err := mark(m.data, s); err != nil {
		on, rerr := update.Read(m.data)
		if (rerr != nil || on == nil || on.Phase != update.PhaseDone) && !update.SnapshotGone(m.data, s) {
			s.Phase, s.EndedAt = was, ended
			return fmt.Errorf("the update could not be recorded as done (if the disk is full, free space, then run: sudo systemctl reset-failed serverdock && sudo systemctl restart serverdock): %w", err)
		}
		// Done is on disk, or the snapshot is gone, which the next start reads as done.
		m.log.Warn("update: the update passed, but it could not be completely recorded; free disk space, then run: sudo systemctl reset-failed serverdock && sudo systemctl restart serverdock", "err", err.Error())
	}
	if s.JobID > 0 {
		if _, err := m.jobs.SettleRunning(ctx, s.JobID, jobs.StateSucceeded, ""); err != nil {
			m.log.Error("update: could not settle the update job; update.json is kept until it is", "err", err.Error())
			return nil
		}
	}
	_ = m.delMeta(ctx, metaUpdateDeferred)
	if s.From != s.To {
		removeManifestPair(filepath.Join(m.data, update.BinDir), s.From)
	}
	if err := update.Archive(m.data, s); err != nil {
		m.log.Warn("update: could not archive update.json", "err", err.Error())
	}
	m.log.Info("update: finished", "from", s.From, "to", s.To)
	return nil
}

// recordRollback is plan 0002 M7b step 7: one system audit row for the discarded
// window, once (keyed by started_at), the job failed ("rolled back"), the candidate's
// manifest pair removed, the file archived.
func (m *maintenance) recordRollback(ctx context.Context, inv *actions.SystemInvoker, s *update.State) {
	key := metaRollbackAudit + s.StartedAt.UTC().Format("20060102T150405.000Z")
	if v, ok, _ := m.getMeta(ctx, key); ok {
		_, _ = fmt.Sscan(v, &s.AuditID)
	} else {
		raw, _ := json.Marshal(rollbackIn{From: s.From, To: s.To, StartedAt: s.StartedAt, EndedAt: s.EndedAt, TrialHead: s.TrialHead, TrialRows: s.TrialRows, Attempts: s.Attempts})
		res, err := inv.Invoke(ctx, actRecordRollbk, raw, actions.Options{})
		if err != nil {
			m.log.Error("update: the rollback audit row could not be written; it is tried again at the next start", "err", err.Error())
			return
		}
		s.AuditID = res.AuditIntentID
		if err := m.setMeta(ctx, key, fmt.Sprint(res.AuditIntentID)); err != nil {
			m.log.Warn("update: could not note that the rollback was recorded", "err", err.Error())
		}
	}
	if s.JobID > 0 {
		_, msg, _ := update.Outcome(s)
		if _, err := m.jobs.SettleRunning(ctx, s.JobID, jobs.StateFailed, msg); err != nil {
			m.log.Error("update: could not settle the update job; update.json is kept until it is", "err", err.Error())
			return
		}
	}
	removeManifestPair(filepath.Join(m.data, update.BinDir), s.To)
	if err := update.Archive(m.data, s); err != nil {
		m.log.Warn("update: could not archive update.json", "err", err.Error())
	}
	m.log.Warn("update: the update was rolled back; this version is serving again and writes made during the trial were discarded", "from", s.From, "to", s.To)
}

// settleOrphanUpdates settles update jobs left running by an older boot. A job whose
// update is still in its trial is left alone (this process is that trial).
func (m *maintenance) settleOrphanUpdates(ctx context.Context) {
	rows, err := m.st.R.QueryContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND state = 'running' AND (boot_id IS NULL OR boot_id <> ?)`, jobs.KindUpdate, m.sched.BootID())
	if err != nil {
		m.log.Warn("update: could not list interrupted update jobs", "err", err.Error())
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		s := m.boot.State
		if s != nil && s.JobID == id && !s.Terminal() {
			continue
		}
		state, msg := jobs.StateFailed, "interrupted by restart"
		// What this start read knows the result even when it could not be recorded and archived.
		if s == nil || s.JobID != id {
			var err error
			if s, err = update.FindArchived(m.data, id); err != nil {
				s = nil
			}
		}
		if s != nil {
			if st, mm, ok := update.Outcome(s); ok {
				state, msg = st, mm
			}
		}
		if _, err := m.jobs.SettleRunning(ctx, id, state, msg); err != nil {
			m.log.Warn("update: could not settle an interrupted update job", "job", id, "err", err.Error())
		}
	}
}

// rollbackIn is the input of system.record_update_rollback.
type rollbackIn struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	TrialHead string    `json:"trial_head"`
	TrialRows int64     `json:"trial_rows"`
	Attempts  int       `json:"attempts"`
}

func (rollbackIn) Validate() error { return nil }

type recordedOut struct {
	Recorded bool `json:"recorded"`
}

// ---- actions ----

func resultOut(r housekeeping.Result, ok bool, err error) *housekeeping.TaskResultOut {
	if !ok || err != nil {
		return nil
	}
	return &housekeeping.TaskResultOut{At: r.At, Outcome: r.Outcome, Message: r.Message}
}

// status builds system.maintenance for who: dismissed notices are left out, and what only
// an admin or a session may see (the S3 location, the last error, the key fingerprints) is
// left out for everyone else.
func (m *maintenance) status(ctx context.Context, who actions.Actor) (housekeeping.MaintenanceOut, error) {
	out, err := m.statusRaw(ctx)
	if err != nil {
		return out, err
	}
	// Ports are for admins, as their actions are.
	if m.portProblems != nil && who.Role() == actions.RoleAdmin && who.Scope() == actions.ScopeAdmin {
		out.Attention = append(out.Attention, portAttention(m.portProblems())...)
	}
	// Plan 0066: what the look for missed pushes found is for admins too.
	if m.missed != nil && who.Role() == actions.RoleAdmin {
		newer, failed, err := m.missed(ctx)
		if err != nil {
			m.log.Warn("the newer commits could not be counted", "err", err.Error())
		}
		out.Attention = append(out.Attention, missedAttention(m.started, newer, failed)...)
	}
	if set := m.dismissedSet(ctx); len(set) > 0 {
		kept := out.Attention[:0:0]
		for _, a := range out.Attention {
			if a.DismissKey != "" && set[a.DismissKey] {
				continue // only a notice has a key, so a problem is never hidden
			}
			kept = append(kept, a)
		}
		out.Attention = kept
	}
	stripRemote(&out, who)
	return out, nil
}

// statusRaw is the whole status, nothing dismissed or left out.
func (m *maintenance) statusRaw(ctx context.Context) (housekeeping.MaintenanceOut, error) {
	var out housekeeping.MaintenanceOut
	now := m.now()
	// Backups.
	_, keySet, err := m.backupKey(ctx)
	if err != nil {
		return out, actions.Unavailable("the backup settings could not be read")
	}
	keyJSON, _, _ := m.getMeta(ctx, metaBackupKey)
	b := &out.Backup
	b.PassphraseSet, b.LocalOnly, b.Directory = keySet, true, filepath.Join(m.data, statebackup.StateDir)
	b.DailyOn, _ = housekeeping.Enabled(ctx, m.st.R, housekeeping.TaskStateBackup)
	list, err := statebackup.List(m.data)
	if err != nil {
		return out, actions.Unavailable("the state archives could not be listed")
	}
	b.Archives = []housekeeping.ArchiveOut{}
	for _, a := range list {
		b.Archives = append(b.Archives, housekeeping.ArchiveOut(a))
	}
	if len(list) > 0 {
		t := list[0].Created
		b.Newest = &t
		b.Stale = now.Sub(t) > staleArchiveAge
	}
	m.remoteStatus(ctx, b, keyJSON)
	b.Last = resultOut(housekeeping.Last(ctx, m.st.R, housekeeping.TaskStateBackup))
	if at, ok, err := m.jobs.QueuedSystem(ctx, jobs.KindHousekeeping); err == nil && ok {
		b.NextRun = &at
	}
	// Updates.
	u := &out.Update
	u.Current, u.ReleasesURL = m.version, releasesPage
	u.CheckOn, _ = housekeeping.Enabled(ctx, m.st.R, housekeeping.TaskUpdateCheck)
	u.LastCheck = resultOut(housekeeping.Last(ctx, m.st.R, housekeeping.TaskUpdateCheck))
	if v, ok, _ := m.getMeta(ctx, metaUpdateAvail); ok {
		var a availableUpdate
		if json.Unmarshal([]byte(v), &a) == nil {
			u.Latest = a.Version
			if c, err := release.CompareVersions(a.Version, m.version); err == nil && c > 0 {
				u.Newer, u.News = true, a.News
			}
			t := a.CheckedAt
			u.CheckedAt = &t
		}
	}
	if j, ok, err := m.jobs.LatestOfKind(ctx, jobs.KindUpdate); err == nil && ok {
		jo := &housekeeping.UpdateJobOut{ID: j.ID, State: j.State}
		var e sql.NullString
		var fin sql.NullString
		_ = m.st.R.QueryRowContext(ctx, `SELECT error, finished_at FROM jobs WHERE id = ?`, j.ID).Scan(&e, &fin)
		jo.Error = e.String
		if m.upd != nil {
			jo.Step = m.upd.stepOf(j.ID)
		}
		if s := m.boot.State; m.boot.Mode == update.Trial && s != nil && s.JobID == j.ID && j.State == jobs.StateRunning {
			jo.Step = stepChecking
		}
		if t, err := jobs.ParseTime(fin.String); err == nil && fin.Valid {
			jo.Finished = &t
		}
		u.Job = jo
	}
	if v, ok, _ := m.getMeta(ctx, metaUpdateDeferred); ok {
		var d deferredNote
		if json.Unmarshal([]byte(v), &d) == nil {
			t := d.Since
			u.DeferredSince, u.BlockedBy = &t, d.Blocking
		}
	}
	if s, err := update.LatestArchived(m.data); err == nil && s != nil {
		l := &housekeeping.UpdateLastOut{From: s.From, To: s.To, At: s.StartedAt, AuditID: s.AuditID, Outcome: "succeeded"}
		if !s.EndedAt.IsZero() {
			l.At = s.EndedAt // an update archived before MarkDone recorded it keeps its start
		}
		if s.Phase == update.PhaseRolledBack {
			l.Outcome = "rolled_back"
		}
		u.Last = l
	}
	u.StaleFile = m.boot.Stale
	_, statErr := os.Stat(filepath.Join(m.data, update.BinDir, update.Binary))
	u.Writable = statErr == nil
	out.Attention = attention(out, now)
	// This server's own app network has IPv6 and failed a check at this start (plan 0043, E);
	// an enrolled server's warning is on its own row.
	if st := m.appIPv6.Load(); st != nil && st.On && st.Reason != "" {
		out.Attention = append(out.Attention, housekeeping.AttentionOut{Code: "app_ipv6", Severity: "warning", Link: "/servers/local", Text: st.Reason})
	}
	out.Attention = append(out.Attention, bindRootAttention(m.bindRoots)...)
	out.Attention = append(out.Attention, backupRootAttention(m.backupRoots)...)
	return out, nil
}

// missedAttention is the notice after a start: numbers only. Its key names the start, so
// closing it does not hide the next one.
func missedAttention(started time.Time, newer, failed int) []housekeeping.AttentionOut {
	var parts []string
	switch {
	case newer == 1:
		parts = append(parts, "1 app has a newer commit that was not built here.")
	case newer > 1:
		parts = append(parts, fmt.Sprintf("%d apps have a newer commit that was not built here.", newer))
	}
	switch {
	case failed == 1:
		parts = append(parts, "1 app could not be checked for newer commits.")
	case failed > 1:
		parts = append(parts, fmt.Sprintf("%d apps could not be checked for newer commits.", failed))
	}
	if parts == nil {
		return nil
	}
	return []housekeeping.AttentionOut{{Code: "missed_pushes", Severity: "info", Link: "/services",
		DismissKey: "missed_pushes:" + started.UTC().Format(time.RFC3339), Text: strings.Join(parts, " ")}}
}

// deferredNote is meta update_deferred.
type deferredNote struct {
	Since    time.Time `json:"since"`
	Blocking string    `json:"blocking"`
}

// attention turns the status into the Overview's "needs attention" items. It never
// calls a local archive "backed up off-site".
func attention(o housekeeping.MaintenanceOut, now time.Time) []housekeeping.AttentionOut {
	items := []housekeeping.AttentionOut{}
	b := o.Backup
	switch {
	case !b.PassphraseSet:
		items = append(items, housekeeping.AttentionOut{Code: "state_backup_none", Severity: "warning", Link: "/settings/maintenance#backups",
			Text: "No state backup exists. Set a backup passphrase so ServerDock can back up its own data every day."})
	case len(b.Archives) == 0:
		items = append(items, housekeeping.AttentionOut{Code: "state_backup_none", Severity: "warning", Link: "/settings/maintenance#backups",
			Text: "No state backup exists yet. The first one is made by the daily task, or with Back up now."})
	case b.Stale:
		items = append(items, housekeeping.AttentionOut{Code: "state_backup_stale", Severity: "warning", Link: "/settings/maintenance#backups",
			Text: "The newest state backup is from " + b.Newest.UTC().Format("2006-01-02 15:04 UTC") + ", more than 48 hours ago. The daily task failed or is turned off."})
	}
	if len(b.Archives) > 0 {
		items = append(items, offsiteAttention(b, now)...)
	}
	u := o.Update
	if u.DeferredSince != nil {
		items = append(items, housekeeping.AttentionOut{Code: "update_deferred", Severity: "warning", Link: "/settings/maintenance#updates",
			Text: "Update deferred since " + u.DeferredSince.UTC().Format("2006-01-02 15:04 UTC") + ", blocked by " + u.BlockedBy + "."})
	}
	if u.Last != nil && u.Last.Outcome == "rolled_back" {
		// A notice: the previous version came back on its own, so nothing has to be fixed. The
		// key names this instance (the update's time to the second, UTC), so a new rollback shows again.
		items = append(items, housekeeping.AttentionOut{Code: "update_rolled_back", Severity: "info", Link: "/settings/maintenance#updates",
			DismissKey: "update_rolled_back:" + u.Last.To + ":" + u.Last.At.UTC().Format(time.RFC3339),
			Text:       "The update to " + u.Last.To + " was rolled back. " + u.Last.From + " is serving again; changes made during the trial were discarded."})
	}
	if u.StaleFile {
		items = append(items, housekeeping.AttentionOut{Code: "update_stale_file", Severity: "warning", Link: "/settings/maintenance#updates",
			Text: "An update file for another version was found and ignored. Run sudo serverdock status on the server."})
	}
	return items
}

// register adds the M7b actions to the server's registry.
func (m *maintenance) register(reg *actions.Registry) {
	housekeeping.RegisterActions(reg, housekeeping.ActionDeps{
		Status:        m.status,
		Dismiss:       m.dismiss,
		Setup:         m.setup,
		SetPassphrase: m.setPassphrase,
		SetTask: func(ctx context.Context, task string, on bool) error {
			return housekeeping.SetTask(ctx, m.st, task, on, m.announce)
		},
		RunNow: func(ctx context.Context) (int64, error) {
			id, _, err := m.sched.EnqueueSystem(ctx, jobs.KindHousekeeping, m.now())
			return id, err
		},
		CheckUpdate: func(ctx context.Context) (housekeeping.UpdateCheckOut, error) {
			a, err := m.checkUpdate(ctx)
			if err != nil {
				return housekeeping.UpdateCheckOut{}, actions.Unavailable("%s", err.Error())
			}
			return housekeeping.UpdateCheckOut{Current: m.version, Latest: a.Version, Newer: a.Newer, CheckedAt: a.CheckedAt}, nil
		},
		StartUpdate: m.startUpdate,
	})
	actions.Register(reg, actions.Def[rollbackIn, recordedOut]{
		Name: actRecordRollbk, Summary: "Record an update that was rolled back: the versions, the trial's window and its last audit head (the writes discarded with it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "the old binary records, once, the update window a rollback discarded (plan 0002 M7b step 7)",
		Target: func(in rollbackIn) string { return "update " + in.From + " -> " + in.To },
		Execute: func(context.Context, actions.Call, rollbackIn) (recordedOut, error) {
			return recordedOut{Recorded: true}, nil
		},
	})
}

func (m *maintenance) setPassphrase(ctx context.Context, in housekeeping.SetPassphraseIn) (housekeeping.SetPassphraseOut, error) {
	warn, err := statebackup.CheckPassphrase(in.Passphrase)
	if err != nil {
		return housekeeping.SetPassphraseOut{}, actions.InvalidInput("%s", err.Error())
	}
	if warn == nil {
		warn = []string{}
	}
	if len(warn) > 0 && !in.AcceptWeak {
		return housekeeping.SetPassphraseOut{Set: false, Warnings: warn}, nil
	}
	k, mac, err := statebackup.NewKey(in.Passphrase, nil)
	if err != nil {
		return housekeeping.SetPassphraseOut{}, err
	}
	defer clear(mac)
	if m.box == nil {
		return housekeeping.SetPassphraseOut{}, errors.New("the master key is not loaded")
	}
	sealed, err := m.box.Seal(backupMACAAD, mac)
	if err != nil {
		return housekeeping.SetPassphraseOut{}, err
	}
	b, _ := json.Marshal(k)
	// The public key, the sealed MAC key and the passphrase's strength are written together:
	// off-site copies are only made for a passphrase recorded as strong (plan 0020 QUX-1).
	strength := strengthStrong
	if len(warn) > 0 {
		strength = strengthWeak
	}
	err = m.st.WriteTx(ctx, func(tx *sql.Tx) error {
		for key, val := range map[string]string{metaBackupKey: string(b), metaBackupMAC: base64.StdEncoding.EncodeToString(sealed), metaKeyStrength: strength} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, val); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return housekeeping.SetPassphraseOut{}, err
	}
	return housekeeping.SetPassphraseOut{Set: true, Warnings: warn}, nil
}

// selfUpdating says ServerDock is updating itself: update.json is not in a terminal phase, or an
// update job is queued or running. A read that fails counts as "yes" (plan 0030 D7).
func (m *maintenance) selfUpdating(ctx context.Context) bool {
	if s, _ := update.Read(m.data); s != nil && !s.Terminal() {
		return true
	}
	j, ok, err := m.jobs.LatestOfKind(ctx, jobs.KindUpdate)
	return err != nil || ok && (j.State == jobs.StateQueued || j.State == jobs.StateRunning)
}

func (m *maintenance) startUpdate(ctx context.Context, ver string) (int64, error) {
	if s, _ := update.Read(m.data); s != nil && !s.Terminal() {
		return 0, actions.Conflict("an update is already under way (update.json says %s)", s.Phase)
	}
	// Plan 0054: not on top of the starts a restore or an update has just cost.
	if err := restore.TooSoon(m.data, time.Now()); err != nil {
		return 0, actions.Conflict("%s", err.Error())
	}
	if j, ok, err := m.jobs.LatestOfKind(ctx, jobs.KindUpdate); err == nil && ok && (j.State == jobs.StateQueued || j.State == jobs.StateRunning) {
		return 0, actions.Conflict("an update job is already %s (job %d)", j.State, j.ID)
	}
	fsys := m.hostFS
	if fsys == nil {
		fsys = checks.OSFS{}
	}
	if m.endOverdue != nil {
		m.endOverdue(ctx)
	}
	if checks.HostChangeArmed(fsys) {
		return 0, actions.Conflict("%s", hostpanel.DeadmanText(fsys))
	}
	if _, err := os.Stat(filepath.Join(m.data, update.BinDir, update.Binary)); err != nil {
		return 0, actions.Conflict("this install cannot update itself: its program is not in %s/%s (an install made with install.sh is)", m.data, update.BinDir)
	}
	payload, _ := json.Marshal(updatePayload{Version: ver})
	id, _, err := m.sched.EnqueueUpdate(ctx, payload)
	if busy := (*jobs.HostBusyError)(nil); errors.As(err, &busy) {
		return 0, actions.Conflict("a job on the server is queued or running (%s); update ServerDock when it has finished", busy.Kind)
	}
	return id, err
}

// noteDeferred records the deferral for the Overview (until an update succeeds).
func (m *maintenance) noteDeferred(since time.Time, blocking string) {
	b, _ := json.Marshal(deferredNote{Since: since.UTC(), Blocking: blocking})
	// Keep the first time it was deferred.
	if v, ok, _ := m.getMeta(context.Background(), metaUpdateDeferred); ok {
		var d deferredNote
		if json.Unmarshal([]byte(v), &d) == nil && !d.Since.IsZero() {
			d.Blocking = blocking
			b, _ = json.Marshal(d)
		}
	}
	_ = m.setMeta(context.Background(), metaUpdateDeferred, string(b))
}

// offsiteAttention is the part of Needs attention about where the state archives are. A
// local archive is never called off-site; with a target and the switch on, the notice is
// replaced by what is actually wrong (if anything).
func offsiteAttention(b housekeeping.BackupStatusOut, now time.Time) []housekeeping.AttentionOut {
	const link = "/settings/maintenance#backups"
	r := b.Remote
	switch {
	case r == nil || !r.TargetConfigured:
		return []housekeeping.AttentionOut{{Code: "state_backup_local_only", Severity: "info", Link: link, DismissKey: "state_backup_local_only",
			Text: "State backups are stored only on this server. Save a backup target elsewhere (S3 or SFTP) to keep copies off it."}}
	case !r.Enabled:
		return []housekeeping.AttentionOut{{Code: "state_backup_remote_off", Severity: "info", Link: link, DismissKey: "state_backup_remote_off",
			Text: "Off-site copies of state backups are switched off."}}
	case r.Strength != strengthStrong:
		return []housekeeping.AttentionOut{{Code: "state_backup_passphrase_unverified", Severity: "warning", Link: link,
			Text: "Off-site copies wait for a stronger backup passphrase. Set it again in Settings > Backups."}}
	case r.LastError != "":
		return []housekeeping.AttentionOut{{Code: "state_backup_upload_failed", Severity: "warning", Link: link,
			Text: "The newest state backup could not be copied to S3. The copy on this server is kept. See Settings > Backups."}}
	case r.Newest != nil && now.Sub(*r.Newest) > remoteStaleAge:
		return []housekeeping.AttentionOut{{Code: "state_backup_remote_stale", Severity: "warning", Link: link,
			Text: "The newest state backup in S3 is from " + r.Newest.UTC().Format("2006-01-02 15:04 UTC") + ", more than 48 hours ago."}}
	}
	return nil
}

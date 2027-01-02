// Package alerts turns facts ServerDock already sees into notifications (plan 0011
// step 2, M8): a failed deploy, a service that stopped or keeps restarting outside a
// deploy, high memory or CPU over a 10-minute average, low disk space and a
// certificate close to expiry.
//
// No timer and no idle goroutine: the facts arrive where they are already known (the
// runner's end of a deploy, the reconciler's container events, the metrics rollup
// every 10 minutes, the daily housekeeping run). Each one is queued and a single
// short-lived worker goroutine drains the queue and exits; it exists only while there
// is work.
//
// Dedupe: one notification per alert key per hour (the alerts table, so a restart does
// not send again); a failed deploy is not a repeat of another deploy, and has a limit of
// its own for each app (deployfailed.go). Rate limit: at most HourlyCap notifications an hour in all; the
// rest are counted as suppressed and shown in the panel.
package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Alert kinds.
const (
	KindDeployFailed    = "deploy_failed"
	KindUnhealthy       = "service_unhealthy"
	KindHighMemory      = "high_memory"
	KindHighCPU         = "high_cpu"
	KindDiskLow         = "disk_low"
	KindCertExpiring    = "cert_expiring"
	KindCleanupFailed   = "cleanup_failed"
	KindUpdateAvailable = "update_available"
	// Phase 1 integration: a failed database backup (M6) and a ShieldDock episode.
	KindBackupFailed = "backup_failed"
	// KindAdoption is an old app that could not be brought back (plan 0044).
	KindAdoption = "adoption_attention"
	// KindRestoreTestFailed is a backup that a restore test could not restore, or a test that
	// could not run (plan 0038 G).
	KindRestoreTestFailed = "restore_test_failed"
	KindShield            = "shield"
	// Plan 0037: a scheduled job, or the command after a deploy, that failed.
	KindTaskFailed = "task_failed"
	// Plan 0021: an auto-update's result (loud on a failure) and a change of a policy
	// (always quiet). The keys are built by internal/autoupdate.
	KindAutoUpdate       = "auto_update"
	KindAutoUpdatePolicy = "auto_update_policy"
	// Plan 0023: the check that every service came back after Docker or the server restarted.
	KindHostRestart = "host_restart"
	// Plan 0030: a server (Linux) update from the panel that failed (always loud).
	KindHostUpdate = "host_update"
	// Plan 0031: an enrolled server that stayed disconnected, and one whose Docker identity
	// changed under its name (a takeover-class alert: loud).
	KindServerOffline         = "server_offline"
	KindServerInstanceChanged = "server_instance_changed"
	// Plan 0033: a server's certificate close to its end without a renewal, two live connections
	// for one server at once, and a replaced certificate that still tries to connect (the last
	// two are takeover signals: loud).
	KindServerCertExpiring = "server_cert_expiring"
	KindServerTakeover     = "server_session_takeover"
	KindServerOldCert      = "server_old_cert_in_use"
	// Plan 0039: an invited person became a member (loud: it is new access to the server).
	KindPersonJoined = "person_joined"
	// Plan 0039: a member was made an administrator (loud).
	KindAdminAdded = "admin_added"
	// Plan 0041: a Cloudflare token that no longer works, records that still point at a revoked
	// server, a server whose DNS-01 requests are refused, a tunnel that is not connected, and a
	// server whose certificates could not be asked for a week.
	KindDNSTokenFailed     = "dns_token_failed"
	KindDNSRevokedServer   = "dns_revoked_server"
	KindDNS01Refused       = "dns01_refused"
	KindTunnelDown         = "tunnel_down"
	KindServerCertsUnknown = "server_certs_unchecked"
	// Plan 0041: the panel was restored from a backup and changes nothing at Cloudflare.
	KindDNSRestoreHold = "dns_restore_hold"
	// KindInternalCAEnding: the root of an internal CA ends within 90 days (plan 0046).
	KindInternalCAEnding = "internal_ca_ending"
	// KindInternalCAConfirm: the internal CA waits for an admin before it signs: for a server,
	// or for itself after a restore (plan 0046).
	KindInternalCAConfirm = "internal_ca_confirm"
	// KindPortRefusals: a public port refused many connections (plan 0043).
	KindPortRefusals = "port_refusals"
	// KindPortUnconfirmed: closing or limiting a public port is not confirmed (plan 0043).
	KindPortUnconfirmed = "port_unconfirmed"
	// KindPortOpenedByToken: an API token opened a port to everyone (plan 0043).
	KindPortOpenedByToken = "port_opened_by_token"
	// KindDatabaseAccessClosed: ServerDock removed the access to a database from outside.
	KindDatabaseAccessClosed = "database_access_closed"
	// KindCIDeploy: a CI job asked for a deploy (plan 0045).
	KindCIDeploy = "ci_deploy"
	// KindServerAccess: an SSH key, the terminal or a backup folder was added from the
	// dashboard (plan 0049; loud).
	KindServerAccess = "server_access"
	// KindLoginReset: a person's login was reset on the server, or made again (plan 0055; loud).
	KindLoginReset = "login_reset"
	// KindNetworks: a server's networks could not be repaired, or separate nothing (plan 0053).
	KindNetworks = "networks_not_applied"
)

// Thresholds (plan 0011 decisions D9, D10).
const (
	// DedupeWindow guards against flapping: nothing is sent within it of the last send,
	// across a resolve too.
	DedupeWindow = time.Hour
	// RemindAfter: a loud alert that stays open is sent once more after this long, as
	// "Still happening" (plan 0026 B). A quiet one is re-sent only when its detail changes.
	// A daily check that raises a little early still reminds (RemindAfter - DedupeWindow).
	RemindAfter = 24 * time.Hour
	HourlyCap   = 30
	// LoudReserve is how many of the HourlyCap slots only a loud alert may use: quiet
	// alerts, the digest and the other quiet messages stop at HourlyCap - LoudReserve,
	// so a flood of them can never suppress a loud one (plan 0018 E5).
	LoudReserve = 5
	// High usage: the 10-minute average at or above 90 % of the service's limit (or of
	// the host when it has none); cleared below 80 %.
	HighPct  = 90.0
	ClearPct = 80.0
	// Disk: low under 10 % free or under 2 GiB free; cleared at 15 % and 3 GiB.
	DiskLowPct     = 10.0
	DiskLowBytes   = 2 << 30
	DiskClearPct   = 15.0
	DiskClearBytes = 3 << 30
	// CertDays: an automatic certificate renews at 30 days left, so 14 days left means
	// renewal has been failing for two weeks; an uploaded one is the operator's to renew.
	CertDays = 14
	// maxQueue bounds the queued facts; beyond it a fact is dropped (and logged).
	maxQueue = 512
	// keepRows: an alert row untouched for 30 days is pruned by housekeeping.
	keepRows = 30 * 24 * time.Hour
)

// Alert is one occurrence. Title and Detail are text ServerDock writes: fixed words
// and names, never app output or a secret.
type Alert struct {
	Key        string
	Kind       string
	Service    int64  // 0: not about one service
	ServiceRef string // "<project>/<service>"
	// Also lists further services the alert is about (a certificate that several services
	// use), so it reaches the channels of their projects too.
	Also   []int64
	Title  string
	Detail string
	// Quiet marks an alert known not to need action at once: it is sent silently.
	// Handled marks one that healed itself: it is not sent on its own and goes into the
	// daily digest. Both zero is loud, so a code path that forgets to say never
	// silences an alert (plan 0018 E5).
	Quiet   bool
	Handled bool
	// Event marks an alert that is a new event each time it happens (a failed deploy, a
	// failed backup), not one ongoing condition: every occurrence with a new detail is
	// sent, behind the flap guard only.
	Event bool
	// Fresh marks an event whose new detail names another happening (another deploy): the
	// flap guard does not hold it back.
	Fresh bool
	// Every marks a notice that is sent each time, the flap guard aside: what it reports
	// was done again, on purpose. It never takes the slots kept for failures.
	Every bool
}

// DNS01Refused says why ServerDock stopped making DNS records that a server asks for (plan
// 0041). key tells the reasons apart: "" for a server that keeps asking for what it may not.
func DNS01Refused(server, key, why string) Alert {
	return Alert{Key: KindDNS01Refused + ":" + strings.ToLower(server) + key, Kind: KindDNS01Refused,
		Title: "DNS checks for " + server + " are refused", Detail: why}
}

// InternalCAEnding says that devices need a new root soon (plan 0046 G).
func InternalCAEnding(id int64, name string, end time.Time) Alert {
	return Alert{Key: KindInternalCAEnding + ":" + strconv.FormatInt(id, 10), Kind: KindInternalCAEnding,
		Title:  "The internal CA " + name + " ends soon",
		Detail: "Its root is valid until " + end.UTC().Format("2 January 2006") + ". Replace the authority, install the new root on your devices, then switch the names."}
}

// ConfirmSentence is how a server that waits for the internal CA is named to a person, also
// after a restore, when nothing says that it was enrolled a second time.
func ConfirmSentence(server, enrolledAt, enrolledFrom string) string {
	if at, err := time.Parse(time.RFC3339, enrolledAt); err == nil {
		enrolledAt = at.UTC().Format("2 January 2006 at 15:04 UTC")
	}
	return "Confirm " + server + ". It was enrolled on " + enrolledAt + " from " + cmp.Or(enrolledFrom, "an unknown address") + "."
}

// InternalCAConfirm says that a server gets no certificate of the internal CA until an admin
// confirms it (plan 0046 G).
func InternalCAConfirm(server, enrolledAt, enrolledFrom string) Alert {
	return Alert{Key: KindInternalCAConfirm + ":" + strings.ToLower(server), Kind: KindInternalCAConfirm,
		Title:  "Confirm " + server + " for the internal CA",
		Detail: ConfirmSentence(server, enrolledAt, enrolledFrom) + " The internal CA signs nothing for it until an administrator does. Confirm only if this is your server."}
}

// InternalCARestored says that after a restore the internal CA signs nothing until an admin
// confirms it (plan 0046 G).
func InternalCARestored(name, fingerprint string) Alert {
	return Alert{Key: KindInternalCAConfirm + ":ca/restored", Kind: KindInternalCAConfirm,
		Title:  "Confirm the internal CA " + name + " after the restore",
		Detail: "ServerDock was restored from a backup. Is this still the authority your devices trust? The SHA-256 of its root is " + fingerprint + ". Nothing is signed until an administrator confirms it under Settings > Certificates, or replaces it."}
}

// InternalCAServedDiffers says that a name was not signed again, because its server serves a
// certificate the panel does not know of.
func InternalCAServedDiffers(domain string) Alert {
	return Alert{Key: KindInternalCAConfirm + ":served/" + domain, Kind: KindInternalCAConfirm,
		Title:  "Not signed again: " + domain,
		Detail: "The server of " + domain + " serves another certificate than the one ServerDock has on record, and it is still valid. ServerDock may have been restored to an older state, or have stopped between installing a certificate and recording it. To replace it, use the internal CA on the domain's Certificate page."}
}

// ServerCertsUnchecked is the line for a server whose certificates nobody could ask about
// for days: a renewal that fails there would otherwise go unnoticed (plan 0041).
func ServerCertsUnchecked(server string, days int) Alert {
	return Alert{Key: KindServerCertsUnknown + ":" + strings.ToLower(server), Kind: KindServerCertsUnknown,
		Title:  "Certificates on " + server + " are not being checked",
		Detail: server + " could not be asked about its certificates for " + strconv.Itoa(days) + " days. Connect it, or a renewal that fails there will go unnoticed."}
}

// TunnelDownKey is the alert of one server's tunnel ("": this server).
func TunnelDownKey(server string) string { return KindTunnelDown + ":" + strings.ToLower(server) }

// TunnelDown says that the daily run found a tunnel without a connection (plan 0041).
func TunnelDown(server, reason string) Alert {
	on := "this server"
	if server != "" {
		on = server
	}
	return Alert{Key: TunnelDownKey(server), Kind: KindTunnelDown,
		Title:  "The Cloudflare tunnel of " + on + " is not connected",
		Detail: "Sites that go through it may not answer. " + reason + ". This is checked once a day; an outside uptime check notices sooner."}
}

// TunnelRevokedKey is the alert of a revoked server whose tunnel nobody has ended.
func TunnelRevokedKey(server string) string {
	return KindTunnelDown + ":revoked:" + strings.ToLower(server)
}

// TunnelRevoked says that a revoked server's tunnel is still there: revoking ends the server's
// link to the panel, not its cloudflared.
func TunnelRevoked(server, detail string) Alert {
	return Alert{Key: TunnelRevokedKey(server), Kind: KindTunnelDown,
		Title:  "The revoked server " + server + " may still run its Cloudflare tunnel",
		Detail: detail}
}

// DNSRestoreHoldKey is the alert of the hold after a restore.
const DNSRestoreHoldKey = KindDNSRestoreHold

// DNSRestoreHold says that the hold is on (plan 0041).
func DNSRestoreHold() Alert {
	return Alert{Key: DNSRestoreHoldKey, Kind: KindDNSRestoreHold,
		Title:  "DNS changes are on hold after a restore",
		Detail: "This panel was restored from a backup. If the old machine still runs, both would change the same DNS records. Confirm in Settings > DNS that this machine replaces the old one."}
}

// DNSTokenFailedKey and DNSTokenExpiringKey are the alerts of one zone's token.
func DNSTokenFailedKey(zone string) string { return KindDNSTokenFailed + ":" + zone }

// DNSTokenExpiringKey is the alert of a token close to its end.
func DNSTokenExpiringKey(zone string) string { return KindDNSTokenFailed + ":expiring:" + zone }

// DNSTokenFailed says that Cloudflare refuses a zone's token, or that it was removed.
func DNSTokenFailed(zone string) Alert {
	return Alert{Key: DNSTokenFailedKey(zone), Kind: KindDNSTokenFailed,
		Title:  "Cloudflare token for " + zone + " does not work",
		Detail: "DNS records and DNS checks of " + zone + " cannot be done. Replace the token in Settings > DNS. Existing certificates work until they expire."}
}

// DNSTokenExpiring says that a zone's token ends soon.
func DNSTokenExpiring(zone string, ends, now time.Time) Alert {
	title := fmt.Sprintf("Cloudflare token for %s ends in %d days", zone, int(ends.Sub(now).Hours()/24))
	if !ends.After(now) {
		title = "Cloudflare token for " + zone + " has ended"
	}
	return Alert{Key: DNSTokenExpiringKey(zone), Kind: KindDNSTokenFailed, Title: title,
		Detail: "The token of " + zone + " ends on " + ends.UTC().Format("2006-01-02") + ". Make a new one at Cloudflare and replace it in Settings > DNS."}
}

// Sender is what delivers: *notify.Store.
type Sender interface {
	Enabled(ctx context.Context) ([]notify.Channel, error)
	SendTo(ctx context.Context, c notify.Channel, m notify.Message) error
}

// HostTotals gives the Docker host's memory and CPUs (deploy.Engine.Facts).
type HostTotals func(ctx context.Context) (memBytes int64, ncpu int, ok bool)

// Engine raises and resolves alerts.
type Engine struct {
	DB     *store.Store
	Sender Sender
	Log    *slog.Logger
	Now    func() time.Time
	// Host, if set, is the fallback limit for a service with no memory or CPU limit.
	Host HostTotals
	// Install is this install's id: the thread id of a notification hashes it with the
	// alert key, so two servers never share a thread or a Message-ID.
	Install string

	mu      sync.Mutex
	queue   []func(context.Context)
	running bool
	closed  bool
	cancel  context.CancelFunc // the running item's context (Close cancels it)
	idle    *sync.Cond
	sent    []time.Time // send times in the last hour (the hourly cap)
	open    map[string]bool
	loaded  bool
	// progress holds the places taken by "started" and their ends in the last hour
	// (progress.go).
	progress []placed
	// settled: SettleDeploys has run, so the alerts of the interrupted deploys are out
	// (progress.go; only the worker touches it).
	settled bool
	// itemTimeout bounds one piece of queued work; 0 is a minute (tests set it).
	itemTimeout time.Duration
	// failures counts each app's failed-deploy messages of the last hour (deployfailed.go;
	// only the worker touches it).
	failures map[int64]failCount

	afterSendForTest func() // tests: runs between the digest's send and its mark

	// Plan 0047 E3 (phone.go): the phones, the pushes that wait for the queue to empty and
	// the send times of the last hour.
	phones  Phones
	waiting map[string]phoneJob
	order   []string
	pushed  []time.Time

	stop chan struct{} // closed by Close: a caller waiting on queued work stops waiting
}

// stopCh is closed when the engine closes. It is made on first use.
func (e *Engine) stopCh() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stop == nil {
		e.stop = make(chan struct{})
		if e.closed {
			close(e.stop)
		}
	}
	return e.stop
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) log() *slog.Logger {
	if e.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return e.Log
}

// enqueue adds work and starts the worker if it is not running. It never blocks. It
// reports whether the work was accepted (not after Close, not when the queue is full).
func (e *Engine) enqueue(fn func(context.Context)) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return false
	}
	if len(e.queue) >= maxQueue {
		e.log().Warn("alerts: queue full, an alert fact was dropped")
		return false
	}
	e.queue = append(e.queue, fn)
	if !e.running {
		e.running = true
		go e.work()
	}
	return true
}

func (e *Engine) work() {
	for {
		e.mu.Lock()
		var fn func(context.Context)
		switch {
		case len(e.queue) > 0:
			fn = e.queue[0]
			e.queue[0] = nil
			e.queue = e.queue[1:]
			if len(e.queue) == 0 {
				e.queue = nil
			}
		case len(e.order) > 0: // a phone is taken only when no alert waits: mail never waits for a phone
			fn = e.nextPhone()
		default:
			e.running = false
			if e.idle != nil {
				e.idle.Broadcast()
			}
			e.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(e.itemTimeout, time.Minute))
		e.cancel = cancel
		e.mu.Unlock()
		func() {
			defer func() {
				if p := recover(); p != nil {
					e.log().Error("alerts: a panic while handling an alert", "panic", p)
				}
			}()
			fn(ctx)
		}()
		cancel()
	}
}

// CloseWait bounds Close: a send that hangs (a slow mail server) does not hold the
// shutdown.
var CloseWait = 5 * time.Second

// Close stops accepting facts, drops what is still queued (an alert fact at shutdown
// is raised again by the next start's checks if it still holds), cancels the item
// being handled and waits for the worker at most CloseWait.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	if !e.closed && e.stop != nil {
		close(e.stop)
	}
	e.closed = true
	if n := len(e.queue); n > 0 {
		e.log().Warn("alerts: stopping; queued alert facts were dropped", "dropped", n)
	}
	e.queue, e.waiting, e.order = nil, nil, nil
	if e.cancel != nil {
		e.cancel()
	}
	if e.idle == nil {
		e.idle = sync.NewCond(&e.mu)
	}
	e.mu.Unlock()
	done := make(chan struct{})
	go func() {
		e.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(CloseWait):
		e.log().Warn("alerts: the alert worker did not stop in time")
	}
}

// Wait blocks until the queue is empty (tests).
func (e *Engine) Wait() {
	e.mu.Lock()
	if e.idle == nil {
		e.idle = sync.NewCond(&e.mu)
	}
	for e.running {
		e.idle.Wait()
	}
	e.mu.Unlock()
}

// preview reports whether the service is a preview's app: it raises no alert and its
// deploys are not announced (plan 0045).
func (e *Engine) preview(ctx context.Context, service int64) bool {
	var preview bool
	err := e.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services s JOIN previews v ON v.project_id = s.project_id WHERE s.id = ?)`, service).Scan(&preview)
	return err == nil && preview
}

// Raise queues an occurrence.
func (e *Engine) Raise(a Alert) { e.enqueue(func(ctx context.Context) { e.raise(ctx, a) }) }

// Record writes an alert in the caller's transaction, so that what it reports and the
// report are one change. Raise sends it; SendRecorded sends one that a stop left unsent.
func Record(ctx context.Context, tx *sql.Tx, a Alert, now time.Time) error {
	var svc any
	if a.Service > 0 {
		svc = a.Service
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO alerts(key, kind, service_id, title, detail, first_at, last_at, count, quiet) VALUES (?, ?, ?, ?, ?, ?, ?, 1, 0)
		ON CONFLICT(key) DO UPDATE SET title = excluded.title, detail = excluded.detail, service_id = excluded.service_id, last_at = excluded.last_at,
		resolved_at = NULL, last_sent_at = NULL, push_sent_at = NULL, send_state = NULL, digested_at = NULL`,
		a.Key, a.Kind, svc, a.Title, a.Detail, now.Unix(), now.Unix())
	return err
}

// SendRecorded raises the alerts of a kind that were recorded and never sent.
func (e *Engine) SendRecorded(ctx context.Context, kind string) error {
	if e == nil {
		return nil
	}
	rows, err := e.DB.R.QueryContext(ctx, `SELECT key, ifnull(service_id, 0), title, detail FROM alerts WHERE kind = ? AND send_state IS NULL AND resolved_at IS NULL`, kind)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a := Alert{Kind: kind}
		if err := rows.Scan(&a.Key, &a.Service, &a.Title, &a.Detail); err != nil {
			return err
		}
		e.Raise(a)
	}
	return rows.Err()
}

// Resolve queues the end of a condition (nothing is sent).
func (e *Engine) Resolve(key string) { e.enqueue(func(ctx context.Context) { e.resolve(ctx, key) }) }

func (e *Engine) loadOpen(ctx context.Context) {
	if e.loaded {
		return
	}
	e.open = map[string]bool{}
	rows, err := e.DB.R.QueryContext(ctx, `SELECT key FROM alerts WHERE resolved_at IS NULL`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			e.open[k] = true
		}
	}
	e.loaded = rows.Err() == nil
}

// resolve runs on the worker. A key that is not open costs nothing (no write).
func (e *Engine) resolve(ctx context.Context, key string) {
	e.loadOpen(ctx)
	if !e.open[key] {
		return
	}
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE alerts SET resolved_at = ? WHERE key = ? AND resolved_at IS NULL`, e.now().Unix(), key)
		return err
	})
	if err == nil {
		delete(e.open, key)
	}
}

// takeSlot applies the hourly cap. A message that is not loud (quiet, handled, the
// digest) may use at most HourlyCap - LoudReserve of the slots; a loud one may use all.
func (e *Engine) takeSlot(now time.Time, loud bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	cut := now.Add(-time.Hour)
	i := 0
	for i < len(e.sent) && !e.sent[i].After(cut) {
		i++
	}
	e.sent = e.sent[i:]
	limit := HourlyCap
	if !loud {
		limit -= LoudReserve
	}
	if len(e.sent) >= limit {
		return false
	}
	e.sent = append(e.sent, now)
	return true
}

// raise runs on the worker: record, dedupe, cap, send.
func (e *Engine) raise(ctx context.Context, a Alert) {
	// A preview's app raises no alert (plan 0045); only a removal that fails does, and that
	// one names no service.
	if a.Service > 0 && e.preview(ctx, a.Service) {
		return
	}
	now := e.now()
	e.loadOpen(ctx)
	var lastSent, lastPushed sql.NullInt64
	var wasOpen bool // the row existed and was not resolved
	var sendState sql.NullString
	var oldDetail string
	var svc any
	if a.Service > 0 {
		svc = a.Service
	}
	quiet := 0
	if a.Quiet {
		quiet = 1
	}
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var resolvedAt sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT last_sent_at, resolved_at, detail, send_state, push_sent_at FROM alerts WHERE key = ?`, a.Key).Scan(&lastSent, &resolvedAt, &oldDetail, &sendState, &lastPushed)
		wasOpen = err == nil && !resolvedAt.Valid
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `INSERT INTO alerts(key, kind, service_id, title, detail, first_at, last_at, count, quiet) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?)`,
				a.Key, a.Kind, svc, a.Title, a.Detail, now.Unix(), now.Unix(), quiet)
			return err
		case err != nil:
			return err
		}
		// Another happening: what became of the one before says nothing about this one, also
		// when ServerDock stops while it is being sent.
		if a.Fresh && a.Detail != oldDetail {
			if _, err := tx.ExecContext(ctx, `UPDATE alerts SET send_state = NULL, sent_to = NULL, send_error = NULL WHERE key = ?`, a.Key); err != nil {
				return err
			}
		}
		// A repeat clears digested_at: a handled alert that happens again is in the next
		// digest.
		_, err = tx.ExecContext(ctx, `UPDATE alerts SET kind = ?, service_id = ?, title = ?, detail = ?, last_at = ?, count = count + 1, resolved_at = NULL, quiet = ?, digested_at = NULL WHERE key = ?`,
			a.Kind, svc, a.Title, a.Detail, now.Unix(), quiet, a.Key)
		return err
	})
	if err != nil {
		e.log().Warn("alerts: an alert was not recorded", "kind", a.Kind, "err", err.Error())
		return
	}
	e.open[a.Key] = true
	if a.Handled {
		e.outcome(ctx, a.Key, SendDigest, nil, nil, 0) // never sent on its own: the daily digest carries it
		return
	}
	// Whether a delivery is due is decided once for the channels, on last_sent_at, and once
	// for the phones, on push_sent_at: a push never stops the retry of a failed mail, and a
	// failed mail never makes the phone buzz again.
	mail, repeat := due(a, now, lastSent, wasOpen && sendState.String == SendSent, oldDetail)
	loud := !a.Quiet && !a.Every
	phone := false
	var later bool // not the app's first failed deploy of the hour: it leaves the reserve alone
	var note string
	var phones Phones
	if loud {
		if phones = e.phoneSender(); phones != nil && phones.Gets(ctx, a.Kind) {
			phone, _ = due(a, now, lastPushed, wasOpen, oldDetail)
		} else {
			phones = nil
		}
	}
	if !mail && !phone {
		e.suppress(ctx, a.Key)
		return
	}
	chans, err := e.Sender.Enabled(ctx)
	if err != nil {
		e.log().Warn("alerts: the channels could not be read", "err", err.Error())
		return
	}
	chans = e.route(ctx, a, chans)
	if a.Fresh && a.Service > 0 && (phone || mail && len(chans) > 0) {
		var ok bool
		if ok, later, note = e.countFailure(a.Service, now); !ok {
			e.suppress(ctx, a.Key)
			e.outcome(ctx, a.Key, SendCapped, nil, nil, 0) // or the row would still say "sent" from before
			return
		}
	}
	job := phoneJob{alert: a, only: len(chans) == 0, later: later}
	if len(chans) == 0 {
		switch {
		case phone:
			e.queuePhone(job) // its outcome is the alert's
		case phones == nil:
			e.outcome(ctx, a.Key, SendNoChannels, nil, nil, 0) // shown in the panel; nothing to send to
		default:
			e.suppress(ctx, a.Key)
		}
		return
	}
	if phone {
		e.queuePhone(job)
	}
	if !mail {
		return // the phones are behind, the channels are not
	}
	if !e.takeSlot(now, loud && !later) {
		e.suppress(ctx, a.Key)
		e.outcome(ctx, a.Key, SendCapped, nil, nil, 0)
		e.log().Warn("alerts: hourly notification cap reached; the alert is shown in the panel only", "kind", a.Kind)
		return
	}
	title := a.Title
	if repeat {
		title = "Still happening: " + title
	}
	m := notify.Message{Kind: a.Kind, Title: title, Text: a.Detail + note, Service: a.ServiceRef, At: now, Quiet: a.Quiet, Thread: e.thread(a.Key), Repeat: repeat}
	var sentTo, failures []string
	for _, c := range chans {
		if err := e.Sender.SendTo(ctx, c, m); err == nil {
			sentTo = append(sentTo, c.Name)
		} else {
			failures = append(failures, c.Name+": "+err.Error())                                                            // names and a fixed text
			e.log().Warn("alerts: a notification was not delivered", "channel", c.Name, "kind", a.Kind, "err", err.Error()) // a fixed text
		}
	}
	if len(sentTo) == 0 {
		e.outcome(ctx, a.Key, SendFailed, nil, failures, 0) // the next occurrence tries again
		return
	}
	e.outcome(ctx, a.Key, SendSent, sentTo, failures, now.Unix())
}

// due decides whether an occurrence is delivered, given when the last one was (sent) and
// whether the alert stayed open since a delivery (delivered). repeat: it is a reminder.
// One notification per ongoing problem: an open alert that was delivered is not sent
// again, except an event with a new detail (a fresh one at once, without the flap guard), a loud one as a reminder (a little under
// RemindAfter, so a daily check still reminds), or a quiet one whose detail changed.
// An alert whose last send failed, was capped or had no channel is tried again.
func due(a Alert, now time.Time, sent sql.NullInt64, delivered bool, oldDetail string) (send, repeat bool) {
	if !sent.Valid {
		return true, false
	}
	age := now.Sub(time.Unix(sent.Int64, 0))
	fresh := a.Fresh && !(delivered && a.Detail == oldDetail)
	if !a.Every && !fresh && age < DedupeWindow {
		return false, false
	}
	if !delivered {
		return true, false
	}
	switch {
	case a.Every || a.Event && a.Detail != oldDetail:
		return true, false
	case !a.Quiet && age >= RemindAfter-DedupeWindow:
		return true, true
	case a.Quiet && !a.Event && a.Detail != oldDetail:
		return true, false
	}
	return false, false
}

// route keeps the channels an alert goes to: those for every alert, and those that name an
// app it is about or that app's project. An alert about no app goes to every channel. One
// about an app that was just deleted, or whose project cannot be read (a database error),
// goes to the channels for every alert only: never to a channel that is limited to others.
// So does the list of image updates, which names apps of every project.
// None left: the alert is shown as not sent.
func (e *Engine) route(ctx context.Context, a Alert, chans []notify.Channel) []notify.Channel {
	var projects, services []int64
	unknown := false
	for _, service := range append([]int64{a.Service}, a.Also...) {
		if service < 1 {
			continue
		}
		var p int64
		if err := e.DB.R.QueryRowContext(ctx, `SELECT project_id FROM services WHERE id = ?`, service).Scan(&p); err != nil {
			unknown = true
			continue
		}
		projects, services = append(projects, p), append(services, service)
	}
	var out []notify.Channel
	for _, c := range chans {
		// With nothing known of the apps of an alert that has some, it is not one "about no app".
		if c.Everything() || a.Kind != KindUpdateAvailable && (!unknown || len(services) > 0) && c.Gets(projects, services) {
			out = append(out, c)
		}
	}
	return out
}

// Send states (alerts.send_state): what became of the alert's last delivery.
const (
	SendSent       = "sent"
	SendNoChannels = "no_channels"
	SendFailed     = "failed"
	SendCapped     = "capped"
	SendDigest     = "digest" // handled: held for the daily digest
)

// outcome records the last delivery decision on the alert row (sentAt > 0: the time it
// was sent; 0 keeps last_sent_at). It is one write per raised alert, never on a timer.
func (e *Engine) outcome(ctx context.Context, key, state string, sentTo, failures []string, sentAt int64) {
	var to, errText any
	if len(sentTo) > 0 {
		to = strings.Join(sentTo, ",")
	}
	if len(failures) > 0 {
		errText = clipText(strings.Join(failures, "; "), 500)
	}
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE alerts SET send_state = ?, sent_to = ?, send_error = ?, last_sent_at = CASE WHEN ? > 0 THEN ? ELSE last_sent_at END WHERE key = ?`,
			state, to, errText, sentAt, sentAt, key)
		return err
	})
	if err != nil {
		e.log().Warn("alerts: the outcome of a send was not recorded", "err", err.Error())
	}
}

// clipText cuts s to at most n bytes on a character boundary.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (e *Engine) suppress(ctx context.Context, key string) {
	_ = e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE alerts SET suppressed = suppressed + 1 WHERE key = ?`, key)
		return err
	})
}

// Prune queues the deletion of alert rows untouched for 30 days (the daily
// housekeeping run).
func (e *Engine) Prune() {
	e.enqueue(func(ctx context.Context) {
		err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM alerts WHERE last_at < ?`, e.now().Add(-keepRows).Unix())
			return err
		})
		if err != nil {
			e.log().Warn("alerts: old alerts were not pruned", "err", err.Error())
		}
		e.loaded = false // the open set is read again on next use (only the worker touches it)
	})
}

// ---- the facts ----

// serviceRef reads "<project>/<service>" and the active deploy of a service.
func (e *Engine) serviceRef(ctx context.Context, service int64) (ref string, active int64, ok bool) {
	var p, n string
	var act sql.NullInt64
	err := e.DB.R.QueryRowContext(ctx, `SELECT p.name, s.name, s.active_deploy_id FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&p, &n, &act)
	if err != nil {
		return "", 0, false
	}
	return p + "/" + n, act.Int64, true
}

// DeployFinished is the runner's hook: a deploy ended. Only a final failure alerts
// (not one the scheduler will retry); a success clears the service's failure alert.
// code is the failure's fixed reason code (never the reason text, which can quote app
// output).
func (e *Engine) DeployFinished(service int64, number int, status, stage, code string, final bool) {
	if e == nil || service < 1 {
		return
	}
	key := fmt.Sprintf("%s:%d", KindDeployFailed, service)
	// The ends that told channels await come after the alert, in the same queue.
	at := e.now()
	defer e.enqueue(func(ctx context.Context) { e.settleDeploys(ctx, service, at) })
	switch {
	case status == "succeeded":
		e.Resolve(key)
	case status == "failed" && final:
		e.enqueue(func(ctx context.Context) {
			ref, _, ok := e.serviceRef(ctx, service)
			if !ok {
				return
			}
			d := deployFailed(number, ref)
			// A stop of ServerDock is told again by the next start, which may not have heard it.
			if code == codeShutdown && e.toldAlready(ctx, key, d) {
				return
			}
			if stage != "" {
				d += " at the " + stage + " stage"
			}
			if code != "" {
				d += " (" + code + ")"
			}
			d += ". The previous version, if any, was kept. Open the deploy in the panel for its log."
			// Fixed words of our own at the start of the reason, never the rest of it.
			var reason string
			_ = e.DB.R.QueryRowContext(ctx, `SELECT COALESCE(reason, '') FROM deploys WHERE service_id = ? AND number = ?`, service, number).Scan(&reason)
			for _, note := range []string{store.NewDataNote, store.OtherDataNote} {
				if strings.HasPrefix(reason, note) {
					d += " Note: " + note + "."
				}
			}
			e.raise(ctx, Alert{Key: key, Kind: KindDeployFailed, Service: service, ServiceRef: ref, Title: "Deploy failed: " + ref, Detail: d, Event: true, Fresh: true})
		})
	}
}

// BackupFinished is the backup runner's hook (M6, plan 0008; Phase 1 integration). A
// failed backup raises one alert per database (fixed words: never the dump's output);
// a backup that succeeds clears it without a notification. backup is the id of the run's own
// row, 0 when it wrote none; the one reason that is told is a locked table (plan 0067), in
// ServerDock's words with the table's name. A push keeps its fixed words.
func (e *Engine) BackupFinished(service int64, scheduled, failed bool, backup int64) {
	if e == nil || service < 1 {
		return
	}
	key := fmt.Sprintf("%s:%d", KindBackupFailed, service)
	if !failed {
		e.Resolve(key)
		return
	}
	e.enqueue(func(ctx context.Context) {
		ref, _, ok := e.serviceRef(ctx, service)
		if !ok {
			return
		}
		what := "A backup"
		if scheduled {
			what = "The scheduled backup"
		}
		d := what + " of " + ref + " failed at " + e.now().UTC().Format("2006-01-02 15:04 UTC") + ". The earlier backups are kept. Open the database in the panel for the reason."
		var reason string
		_ = e.DB.R.QueryRowContext(ctx, `SELECT COALESCE(error, '') FROM backups WHERE id = ? AND service_id = ? AND state = 'failed'`, backup, service).Scan(&reason)
		if rest, ok := strings.CutPrefix(reason, "the backup failed: "); ok && strings.HasPrefix(rest, store.LockWaitNote) {
			d += " Reason: " + rest
		}
		e.raise(ctx, Alert{Key: key, Kind: KindBackupFailed, Service: service, ServiceRef: ref, Title: "Backup failed: " + ref, Detail: d, Event: true})
	})
}

// VolumeCopyFinished is the volume copies' hook (plan 0042): one alert per service and volume,
// which the next good copy clears. problem is ServerDock's own words, "" when it went well.
func (e *Engine) VolumeCopyFinished(service int64, volume, problem string) {
	if e == nil || service < 1 {
		return
	}
	key := fmt.Sprintf("%s:%d:volume:%s", KindBackupFailed, service, volume)
	if problem == "" {
		e.Resolve(key)
		return
	}
	e.enqueue(func(ctx context.Context) {
		ref, _, ok := e.serviceRef(ctx, service)
		if !ok {
			return
		}
		e.raise(ctx, Alert{Key: key, Kind: KindBackupFailed, Service: service, ServiceRef: ref, Title: "Volume backup: " + volume + " of " + ref,
			Detail: agent.CleanText("At "+e.now().UTC().Format("2006-01-02 15:04 UTC")+": "+problem+".", 480), Event: true})
	})
}

// RestoreTestFinished is the backup runner's hook for restore tests. A test that fails opens
// one alert per database, which a test that passes clears; reason is ServerDock's own words,
// never what the database printed. A test that did not run (state not_run) says so in an alert
// of its own: it must not read like a backup that cannot be restored.
func (e *Engine) RestoreTestFinished(service int64, state, reason string) {
	if e == nil || service < 1 {
		return
	}
	key := fmt.Sprintf("%s:%d", KindRestoreTestFailed, service)
	skipped := key + ":not_run"
	a := Alert{Key: key, Kind: KindRestoreTestFailed, Service: service, Event: true}
	title, first, last := "Restore test failed: ", "A test restore of a backup of %s failed: ", "The live database was not touched. Open the database in the panel to test again."
	switch state {
	case "passed":
		e.Resolve(key)
		e.Resolve(skipped)
		return
	case "failed":
		e.Resolve(skipped)
	default:
		// Every backup may meet it again, so it is told once and quietly, and without the numbers
		// after the colon, which differ each time.
		a.Key, a.Event, a.Quiet = skipped, false, true
		reason, _, _ = strings.Cut(reason, ":")
		title, first, last = "Restore test did not run: ", "A backup of %s was not tested: ", "This says nothing about the backup. The database's page has the details."
	}
	e.enqueue(func(ctx context.Context) {
		ref, _, ok := e.serviceRef(ctx, service)
		if !ok {
			return
		}
		a.ServiceRef, a.Title = ref, title+ref
		a.Detail = fmt.Sprintf(first, ref) + strings.TrimSuffix(reason, ".") + ". " + last
		e.raise(ctx, a)
	})
}

// TaskFinished is the hook of a scheduled job (name is the job's) or of the command after a
// deploy (name is empty). A failure opens one alert per job, which stays open until a run
// ends well; reason is ServerDock's fixed words, never what the command printed.
func (e *Engine) TaskFinished(key string, service int64, name, reason string, failed bool) {
	if e == nil || service < 1 || key == "" {
		return
	}
	if !failed {
		e.Resolve(key)
		return
	}
	e.enqueue(func(ctx context.Context) {
		ref, _, ok := e.serviceRef(ctx, service)
		if !ok {
			return
		}
		a := Alert{Key: key, Kind: KindTaskFailed, Service: service, ServiceRef: ref}
		if name != "" {
			a.Title = "Scheduled job failed: " + ref
			a.Detail = "The scheduled job \"" + name + "\" of " + ref + " failed: " + reason + ". It runs again at its next time. Open the app's scheduled jobs in the panel for the output."
		} else {
			a.Title = "Command after the deploy failed: " + ref
			a.Detail = "The new version of " + ref + " is live, but the command after its deploy failed: " + reason + ". Open the deploy in the panel for the output."
		}
		e.raise(ctx, a)
	})
}

// ShieldEpisode delivers a ShieldDock alert episode (plan 0015 D11; Phase 1
// integration): episode is the episode's own key (it names the check and when the
// episode opened), so each episode is recorded and sent once; title and detail are
// ShieldDock's cleaned, capped text.
func (e *Engine) ShieldEpisode(episode, title, detail string) {
	e.ShieldEpisodeWith(episode, title, detail, false, false)
}

// ShieldEpisodeWith is ShieldEpisode with the episode's urgency: quiet is sent
// silently, handled goes into the daily digest (plan 0018 E5).
func (e *Engine) ShieldEpisodeWith(episode, title, detail string, quiet, handled bool) {
	if e == nil || episode == "" {
		return
	}
	key := KindShield + ":" + episode
	e.enqueue(func(ctx context.Context) {
		var n int
		// One send per episode: a key already recorded is not raised again, whatever the
		// dedupe window says.
		if err := e.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE key = ?`, key).Scan(&n); err == nil && n > 0 {
			return
		}
		e.raise(ctx, Alert{Key: key, Kind: KindShield, Title: title, Detail: detail, Quiet: quiet, Handled: handled})
	})
}

// ContainerChanged is the reconciler's hook, called after it updated its state map for
// a container event (it must not block: it only queues). state is Docker's word
// (running, restarting, exited, created, dead, ...). live is given for a version that has
// several containers.
func (e *Engine) ContainerChanged(service, deploy int64, state string, live ...Live) {
	if e == nil || service < 1 || deploy < 1 {
		return
	}
	e.enqueue(func(ctx context.Context) { e.containerChanged(ctx, service, deploy, state, live...) })
}

func (e *Engine) containerChanged(ctx context.Context, service, deploy int64, state string, live ...Live) {
	key := fmt.Sprintf("%s:%d", KindUnhealthy, service)
	ref, active, ok := e.serviceRef(ctx, service)
	if !ok || active != deploy {
		return // not the live version (a candidate, an old version being stopped)
	}
	if e.wantedStopped(ctx, service) {
		e.resolveDown(ctx, service)
		return
	}
	// A Start brought it up: a Stop that had failed says nothing any more.
	if state == "running" {
		e.resolve(ctx, stopFailedKey(service))
	}
	if len(live) == 1 && live[0].Wanted > 1 {
		e.severalChanged(ctx, service, ref, state, live[0])
		return
	}
	if state == "running" {
		e.resolve(ctx, key)
		e.resolve(ctx, partKey(service)) // left by a version that had several containers
		return
	}
	if e.busy(ctx, service) {
		return
	}
	var title, d string
	switch state {
	case "restarting":
		title = "Service restarting: " + ref
		d = "The live version of " + ref + " exited and Docker is restarting it. If this repeats, the app is crashing; its logs are in the panel."
	default:
		title = "Service stopped: " + ref
		d = "The live version of " + ref + " is " + state + " and was not stopped by ServerDock. Its logs are in the panel."
	}
	e.raise(ctx, Alert{Key: key, Kind: KindUnhealthy, Service: service, ServiceRef: ref, Title: title, Detail: d})
}

// busy reports whether a job of the service is queued or runs: a deploy, restart or delete
// stops containers on purpose. A count that cannot be read counts as busy.
func (e *Engine) busy(ctx context.Context, service int64) bool {
	var n int
	err := e.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE lock_key = ? AND state IN ('running', 'queued')`, fmt.Sprintf("service:%d", service)).Scan(&n)
	return err != nil || n > 0
}

// Usage is one service's 10-minute average. CPU is % of one core (NaN: unknown); Mem
// is bytes (-1: unknown).
type Usage struct {
	Service int64
	CPU     float64
	Mem     int64
}

// Rollup is the metrics collector's hook, every 10 minutes: high memory and CPU.
func (e *Engine) Rollup(us []Usage) {
	if e == nil {
		return
	}
	at := e.now()
	e.enqueue(func(ctx context.Context) { e.settleDeploys(ctx, 0, at) }) // also with no app running
	if len(us) == 0 {
		return
	}
	cp := append([]Usage(nil), us...)
	e.enqueue(func(ctx context.Context) { e.rollup(ctx, cp) })
}

func (e *Engine) rollup(ctx context.Context, us []Usage) {
	var hostMem int64
	var ncpu int
	hostOK := false
	if e.Host != nil {
		hostMem, ncpu, hostOK = e.Host(ctx)
	}
	for _, u := range us {
		var memMB, cpusMilli sql.NullInt64
		var p, n string
		var snapshot sql.NullString
		if err := e.DB.R.QueryRowContext(ctx, `SELECT p.name, s.name, s.memory_mb, s.cpus_milli, d.snapshot_json FROM services s JOIN projects p ON p.id = s.project_id
			LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, u.Service).
			Scan(&p, &n, &memMB, &cpusMilli, &snapshot); err != nil {
			continue
		}
		ref := p + "/" + n
		memOf, noMem := "its memory limit", "the host's memory (it has no limit)"
		cpuOf, noCPU := "its CPU limit", "the host's CPUs (it has no limit)"
		// The usage is the sum over the containers, so it is compared with the sum of their limits.
		if mem, cpus, containers := VersionLimits(snapshot.String); containers > 1 {
			memMB = sql.NullInt64{Int64: mem, Valid: mem > 0}
			cpusMilli = sql.NullInt64{Int64: cpus, Valid: cpus > 0}
			memOf, noMem = "the memory limits of its containers together", "the host's memory (not every container has a limit)"
			cpuOf, noCPU = "the CPU limits of its containers together", "the host's CPUs (not every container has a limit)"
		}
		if u.Mem >= 0 {
			limit, of := int64(0), ""
			switch {
			case memMB.Valid:
				limit, of = memMB.Int64<<20, memOf
			case hostOK && hostMem > 0:
				limit, of = hostMem, noMem
			}
			if limit > 0 {
				pct := float64(u.Mem) * 100 / float64(limit)
				key := fmt.Sprintf("%s:%d", KindHighMemory, u.Service)
				switch {
				case pct >= HighPct:
					e.raise(ctx, Alert{Key: key, Kind: KindHighMemory, Service: u.Service, ServiceRef: ref, Title: "High memory: " + ref,
						Detail: fmt.Sprintf("%s used %.0f %% of %s on average over the last 10 minutes (%d MiB of %d MiB).", ref, pct, of, u.Mem>>20, limit>>20)})
				case pct < ClearPct:
					e.resolve(ctx, key)
				}
			}
		}
		if !math.IsNaN(u.CPU) {
			cores, of := 0.0, ""
			switch {
			case cpusMilli.Valid:
				cores, of = float64(cpusMilli.Int64)/1000, cpuOf
			case hostOK && ncpu > 0:
				cores, of = float64(ncpu), noCPU
			}
			if cores > 0 {
				pct := u.CPU / cores
				key := fmt.Sprintf("%s:%d", KindHighCPU, u.Service)
				switch {
				case pct >= HighPct:
					e.raise(ctx, Alert{Key: key, Kind: KindHighCPU, Service: u.Service, ServiceRef: ref, Title: "High CPU: " + ref,
						Detail: fmt.Sprintf("%s used %.0f %% of %s (%.2g cores) on average over the last 10 minutes.", ref, pct, of, cores)})
				case pct < ClearPct:
					e.resolve(ctx, key)
				}
			}
		}
	}
}

// Disk is one file system's space. Total 0 means it could not be read (no alert, and
// never "0 free").
type Disk struct {
	Name  string // "data" or "docker"
	Label string // "ServerDock's data directory", "Docker's data directory"
	Free  uint64
	Total uint64
}

// Disks is the rollup's disk check.
func (e *Engine) Disks(ds []Disk) {
	if e == nil {
		return
	}
	cp := append([]Disk(nil), ds...)
	e.enqueue(func(ctx context.Context) {
		for _, d := range cp {
			if d.Total == 0 {
				continue
			}
			key := KindDiskLow + ":" + d.Name
			pct := float64(d.Free) * 100 / float64(d.Total)
			switch {
			case pct < DiskLowPct || d.Free < DiskLowBytes:
				e.raise(ctx, Alert{Key: key, Kind: KindDiskLow, Title: "Disk space low: " + d.Label,
					Detail: fmt.Sprintf("%s has %s free of %s (%.0f %%). Disk cleanup in Settings › Housekeeping shows what can be removed.", d.Label, bytesText(d.Free), bytesText(d.Total), pct)})
			case pct >= DiskClearPct && d.Free >= DiskClearBytes:
				e.resolve(ctx, key)
			}
		}
	})
}

func bytesText(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", b)
}

// Cert is one domain's certificate as housekeeping sees it.
type Cert struct {
	Domain   string
	Service  int64
	Upload   bool
	NotAfter time.Time // zero: unknown (no alert)
	// StoredID and StoredName are set when the domain uses a stored certificate (plan 0027):
	// the alert is then one per certificate, not one per domain.
	StoredID   int64
	StoredName string
	// Differs: the server serves another certificate than the recorded one; NotAfter is that of
	// the served one (plan 0046 D).
	Differs bool
	// Site: its key was made on its server, so no upload replaces it; Internal: the internal
	// CA signed it, under the name Replaced if that authority signs no more.
	Site, Internal bool
	Replaced       string
}

const otherCert = "serves another certificate than the one ServerDock recorded, as after restoring the server or ServerDock: install the current one again."

// CertKeyPrefix is the alert key prefix of a stored certificate: "cert_expiring:cert:<id>".
const CertKeyPrefix = KindCertExpiring + ":cert:"

// maxCertAlertDomains is how many using domains an alert's detail names.
const maxCertAlertDomains = 5

// Certs is the daily certificate check (plan 0027, D12).
//
//   - A domain on Let's Encrypt, or an upload that has no stored certificate: one alert per
//     domain, key "cert_expiring:<domain>", as before.
//   - A stored certificate in use: one alert per certificate, key "cert_expiring:cert:<id>",
//     naming up to five of the domains that use it. An unused certificate raises none.
//   - The resolve rule runs on EVERY run: "cert_expiring:<domain>" is resolved for each
//     domain that now uses a stored certificate, and "cert_expiring:cert:<id>" for each open
//     alert whose certificate is unused or gone.
func (e *Engine) Certs(cs []Cert) {
	if e == nil {
		return
	}
	cp := append([]Cert(nil), cs...)
	e.enqueue(func(ctx context.Context) {
		now := e.now()
		type group struct {
			name     string
			notAfter time.Time
			service  int64
			also     []int64
			domains  []string
		}
		stored := map[int64]*group{}
		var order []int64
		for _, c := range cp {
			if c.StoredID == 0 {
				continue
			}
			e.resolve(ctx, KindCertExpiring+":"+c.Domain) // the per-domain alert of an older run
			g := stored[c.StoredID]
			if g == nil {
				g = &group{name: c.StoredName, notAfter: c.NotAfter, service: c.Service}
				stored[c.StoredID] = g
				order = append(order, c.StoredID)
			}
			g.domains = append(g.domains, c.Domain)
			g.also = append(g.also, c.Service)
		}
		for _, c := range cp {
			if c.StoredID != 0 {
				continue
			}
			if c.NotAfter.IsZero() {
				if c.Upload {
					// An upload domain with no stored certificate (its key was lost at the move,
					// or it waits for one) has nothing that expires: an older per-domain alert goes.
					e.resolve(ctx, KindCertExpiring+":"+c.Domain)
				}
				continue
			}
			key := KindCertExpiring + ":" + c.Domain
			left := c.NotAfter.Sub(now)
			if left >= CertDays*24*time.Hour && !c.Differs {
				e.resolve(ctx, key)
				continue
			}
			days := int(left.Hours() / 24)
			var title, d string
			if c.Differs && left >= CertDays*24*time.Hour {
				e.raise(ctx, Alert{Key: key, Kind: KindCertExpiring, Service: c.Service, Title: "Another certificate is served: " + c.Domain,
					Detail: "The server of " + c.Domain + " " + otherCert + " It expires on " + c.NotAfter.UTC().Format("2006-01-02") + "."})
				continue
			}
			if left <= 0 {
				title = "Certificate expired: " + c.Domain
				d = "The certificate of " + c.Domain + " expired on " + c.NotAfter.UTC().Format("2006-01-02") + ". Browsers refuse the site."
			} else {
				title = fmt.Sprintf("Certificate expires in %d days: %s", days, c.Domain)
				d = "The certificate of " + c.Domain + " expires on " + c.NotAfter.UTC().Format("2006-01-02") + "."
			}
			if c.Differs {
				d += " The server " + otherCert
			} else if c.Internal && c.Replaced != "" {
				d += " It was signed by the replaced authority " + c.Replaced + ": switch it to the internal CA again, on the domain's page."
			} else if c.Internal {
				d += " The daily run could not sign it again: the domain's page in the panel says why."
			} else if c.Site {
				d += " It was signed by your own authority: make a new signing request on the domain's page."
			} else if c.Upload {
				d += " It is an uploaded certificate: upload a new one in the panel."
			} else {
				d += " Automatic renewal has not succeeded: the domain's page in the panel says why."
			}
			e.raise(ctx, Alert{Key: key, Kind: KindCertExpiring, Service: c.Service, Title: title, Detail: d})
		}
		for _, id := range order {
			g := stored[id]
			key := CertKeyPrefix + strconv.FormatInt(id, 10)
			if g.notAfter.IsZero() {
				continue
			}
			left := g.notAfter.Sub(now)
			if left >= CertDays*24*time.Hour {
				e.resolve(ctx, key)
				continue
			}
			sort.Strings(g.domains)
			list := g.domains
			more := ""
			if len(list) > maxCertAlertDomains {
				more = fmt.Sprintf(" and %d more", len(list)-maxCertAlertDomains)
				list = list[:maxCertAlertDomains]
			}
			var title, d string
			if left <= 0 {
				title = "Certificate expired: " + g.name
				d = "The certificate " + g.name + " expired on " + g.notAfter.UTC().Format("2006-01-02") + ". Browsers refuse " + strings.Join(list, ", ") + more + "."
			} else {
				title = fmt.Sprintf("Certificate expires in %d days: %s", int(left.Hours()/24), g.name)
				d = "The certificate " + g.name + " expires on " + g.notAfter.UTC().Format("2006-01-02") + ". It is used by " + strings.Join(list, ", ") + more + "."
			}
			d += " It is a stored certificate: replace it in Settings > Certificates."
			e.raise(ctx, Alert{Key: key, Kind: KindCertExpiring, Service: g.service, Also: g.also, Title: title, Detail: d})
		}
		// The resolve rule: an open stored-certificate alert whose certificate is unused or gone.
		e.loadOpen(ctx)
		var stale []string
		for k := range e.open {
			if !strings.HasPrefix(k, CertKeyPrefix) {
				continue
			}
			id, err := strconv.ParseInt(strings.TrimPrefix(k, CertKeyPrefix), 10, 64)
			if err != nil || stored[id] == nil {
				stale = append(stale, k)
			}
		}
		for _, k := range stale {
			e.resolve(ctx, k)
		}
	})
}

// Notice raises a one-off alert from housekeeping (a failed cleanup, updates found).
func (e *Engine) Notice(a Alert) { e.Raise(a) }

// ---- the alerts.recent action ----

// AlertOut is one alert row.
type AlertOut struct {
	Kind        string   `json:"kind" doc:"deploy_failed, service_unhealthy, high_memory, high_cpu, disk_low, cert_expiring, cleanup_failed, update_available, backup_failed, restore_test_failed, task_failed, shield, host_restart, host_update, server_offline, server_instance_changed, server_cert_expiring, server_session_takeover, server_old_cert_in_use, person_joined, admin_added, auto_update, auto_update_policy, dns_token_failed, dns_revoked_server, dns01_refused, tunnel_down, server_certs_unchecked, internal_ca_ending, internal_ca_confirm, dns_restore_hold, server_access, networks_not_applied, ssh_guessed or ssh_failed (host_restart: the check after a Docker or server restart; host_update: a server update from the panel failed)"`
	Service     string   `json:"service,omitempty" doc:"<project>/<service>, when the alert is about one service"`
	Title       string   `json:"title"`
	Detail      string   `json:"detail,omitempty"`
	FirstAt     string   `json:"first_at"`
	LastAt      string   `json:"last_at"`
	Count       int      `json:"count" doc:"how many times it happened"`
	LastSentAt  string   `json:"last_sent_at,omitempty" doc:"when it was last sent on a channel; absent: never sent (no channel, or all failed)"`
	SendState   string   `json:"send_state,omitempty" doc:"what became of its last delivery: sent, no_channels (no enabled channel for it), failed (every channel refused it; send_error says why), capped (the hourly cap held it back) or digest (held for the daily digest); absent: not known (an alert from before this was recorded)"`
	SentTo      []string `json:"sent_to,omitempty" doc:"the channels that accepted the last send"`
	SendError   string   `json:"send_error,omitempty" doc:"why channels refused the last send: <channel>: <fixed text>, separated by ; (never a URL, token or server reply)"`
	Suppressed  int      `json:"suppressed" doc:"occurrences not sent: at most one notification per alert an hour, and at most 30 an hour in all"`
	ResolvedAt  string   `json:"resolved_at,omitempty" doc:"when the condition cleared; absent: still open (or it has no clear condition)"`
	NeedsAction bool     `json:"needs_action" doc:"true unless the alert is known not to need action at once (quiet) or healed itself (handled)"`
	Handled     bool     `json:"handled" doc:"the alert healed itself: it is not sent on its own and goes into the daily digest"`
}

// RecentOut is the output of alerts.recent.
type RecentOut struct {
	Alerts []AlertOut `json:"alerts"`
}

func unixText(v sql.NullInt64) string {
	if !v.Valid {
		return ""
	}
	return time.Unix(v.Int64, 0).UTC().Format(time.RFC3339)
}

// Register adds alerts.recent.
func Register(r *actions.Registry, db *store.Store) {
	actions.Register(r, actions.Def[actions.None, RecentOut]{
		Name: "alerts.recent", Summary: "The 50 most recent alerts (failed deploys, stopped services, high usage, low disk, expiring certificates) with how often each happened and whether it was sent. One notification per problem; a reminder after 24 hours if it is still open.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (RecentOut, error) {
			// An adoption's alert names what ran beside ServerDock and why: only for those who
			// may list the containers. A read token or an AI client gets the bare fact.
			full := c.Actor.Kind() == actions.KindSystem || c.Actor.Admin()
			rows, err := db.R.QueryContext(ctx, `SELECT a.kind, COALESCE(p.name || '/' || s.name, ''), a.title, a.detail, a.first_at, a.last_at, a.count, a.last_sent_at, a.suppressed, a.resolved_at,
				COALESCE(a.send_state, ''), COALESCE(a.sent_to, ''), COALESCE(a.send_error, ''), a.quiet
				FROM alerts a LEFT JOIN services s ON s.id = a.service_id LEFT JOIN projects p ON p.id = s.project_id ORDER BY a.last_at DESC LIMIT 50`)
			if err != nil {
				return RecentOut{}, err
			}
			defer rows.Close()
			out := RecentOut{Alerts: []AlertOut{}}
			for rows.Next() {
				var a AlertOut
				var first, last int64
				var sent, resolved sql.NullInt64
				var sentTo string
				var quiet int
				if err := rows.Scan(&a.Kind, &a.Service, &a.Title, &a.Detail, &first, &last, &a.Count, &sent, &a.Suppressed, &resolved, &a.SendState, &sentTo, &a.SendError, &quiet); err != nil {
					return RecentOut{}, err
				}
				if a.Kind == KindAdoption && !full {
					a.Detail = "Open Docker, then Adopt running containers, in the panel."
				}
				// Who signed in from where with a guessed password is the administrator's (plan 0060).
				// No token gets it, whatever its scope: an AI client may hold it.
				if a.Kind == KindSSHGuessed && (!full || c.Actor.Kind() == actions.KindToken) {
					a.Detail = "Open ShieldDock, then SSH protection, in the panel."
				}
				a.Handled = a.SendState == SendDigest
				a.NeedsAction = quiet == 0 && !a.Handled
				if sentTo != "" {
					a.SentTo = strings.Split(sentTo, ",")
				}
				a.FirstAt, a.LastAt = time.Unix(first, 0).UTC().Format(time.RFC3339), time.Unix(last, 0).UTC().Format(time.RFC3339)
				a.LastSentAt, a.ResolvedAt = unixText(sent), unixText(resolved)
				out.Alerts = append(out.Alerts, a)
			}
			return out, rows.Err()
		},
	})
}

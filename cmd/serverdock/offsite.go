package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// Off-site copies of state archives, and the dismissal store (plan 0020 D7, D9). The
// upload runs inside the state backup task of the daily housekeeping job: no goroutine,
// timer or wakeup of its own.

const (
	// metaKeyStrength is "strong" or "weak", written with the key and the MAC key in one
	// transaction. No row means the strength is unknown (a passphrase set before plan 0020).
	metaKeyStrength = "state_backup_key_strength"
	// metaRemote is the JSON list of recorded copies in the S3 target, newest first.
	metaRemote = "state_backup_remote"
	// metaRemoteErr is why the newest upload failed (admin or session readers only).
	metaRemoteErr = "state_backup_remote_error"
	// metaDismissed is the JSON list of dismissed notices.
	metaDismissed = "attention_dismissed"

	strengthStrong  = "strong"
	strengthWeak    = "weak"
	strengthUnknown = "unknown"

	// remoteMaxEntries bounds the recorded list; the oldest leave the list (never the bucket).
	remoteMaxEntries = 32
	// remoteFolder is where the copies go, below the target's prefix.
	remoteFolder = "serverdock-state/"
	// maxDismissed bounds the dismissed list; getting_started is never counted.
	maxDismissed      = 64
	keyGettingStarted = "getting_started"
	// remoteStaleAge is when the newest copy counts as too old.
	remoteStaleAge = 48 * time.Hour
)

// offsiteS3 is what the upload uses of a target.
type offsiteS3 = stream.Target

// offsiteSource gives the saved S3 target: its identity, and a client for it.
type offsiteSource interface {
	Info(ctx context.Context) (backup.TargetInfo, bool, error)
	Open(ctx context.Context) (offsiteS3, backup.TargetInfo, func(error) string, error)
}

// backupOffsite is the production offsiteSource: the database backup target.
type backupOffsite struct{ d *backup.Deps }

func (b backupOffsite) Info(ctx context.Context) (backup.TargetInfo, bool, error) {
	return b.d.TargetInfo(ctx)
}

func (b backupOffsite) Open(ctx context.Context) (offsiteS3, backup.TargetInfo, func(error) string, error) {
	o, ok, err := b.d.OpenOffsite(ctx)
	if err != nil {
		return nil, backup.TargetInfo{}, nil, err
	}
	if !ok {
		return nil, backup.TargetInfo{}, nil, errors.New("no backup target is chosen for state archives")
	}
	return o.Target, o.Info, o.Scrub, nil
}

// remoteEntry is one recorded copy.
type remoteEntry struct {
	Name         string    `json:"name"`
	Key          string    `json:"key"`
	Endpoint     string    `json:"endpoint"`
	Bucket       string    `json:"bucket"`
	Prefix       string    `json:"prefix"`
	Size         int64     `json:"size"`
	SHA256       string    `json:"sha256"`
	KeyFP        string    `json:"key_fp"`
	UploadedAt   time.Time `json:"uploaded_at"`
	KeptByBucket bool      `json:"kept_by_bucket,omitempty"`
}

func (e remoteEntry) at(t backup.TargetInfo) bool {
	return e.Endpoint == t.Endpoint && e.Bucket == t.Bucket && e.Prefix == t.Prefix
}

// remoteFailure is meta state_backup_remote_error.
type remoteFailure struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

// keyFingerprint is the first 16 hex characters of the SHA-256 of the stored public key JSON.
func keyFingerprint(stored string) string {
	h := sha256.Sum256([]byte(stored))
	return hex.EncodeToString(h[:])[:16]
}

func (m *maintenance) loadRemote(ctx context.Context) ([]remoteEntry, error) {
	v, ok, err := m.getMeta(ctx, metaRemote)
	if err != nil || !ok {
		return nil, err
	}
	var l []remoteEntry
	if err := json.Unmarshal([]byte(v), &l); err != nil {
		return nil, fmt.Errorf("the list of off-site copies is not readable: %w", err)
	}
	return l, nil
}

func (m *maintenance) saveRemote(ctx context.Context, l []remoteEntry) error {
	b, _ := json.Marshal(l)
	return m.setMeta(ctx, metaRemote, string(b))
}

// keyStrength is the recorded strength of the backup passphrase.
func (m *maintenance) keyStrength(ctx context.Context) string {
	v, ok, err := m.getMeta(ctx, metaKeyStrength)
	if err != nil || !ok || (v != strengthStrong && v != strengthWeak) {
		return strengthUnknown
	}
	return v
}

func (m *maintenance) remoteFailure(ctx context.Context) (remoteFailure, bool) {
	v, ok, _ := m.getMeta(ctx, metaRemoteErr)
	var f remoteFailure
	if !ok || json.Unmarshal([]byte(v), &f) != nil {
		return remoteFailure{}, false
	}
	return f, true
}

// uploadState is the second half of the state backup task: copy the archive just written
// to the S3 target, read it back and compare, record it, and prune the recorded copies.
// It returns the sentence to add to the task message. On a failed upload the sentence
// tells the whole story and the error is set (the task then ends "failed"); the local
// archive stays either way.
func (m *maintenance) uploadState(ctx context.Context, name, keyJSON string) (string, error) {
	if m.offsite == nil {
		return "It is stored on this server only.", nil
	}
	info, ok, err := m.offsite.Info(ctx)
	if err != nil {
		return m.uploadFailed(ctx, "the backup target could not be read")
	}
	if !ok {
		return "It is stored on this server only.", nil
	}
	if on, _ := housekeeping.Enabled(ctx, m.st.R, housekeeping.TaskStateBackupUpload); !on {
		return "Off-site copies are switched off, so it is stored on this server only.", nil
	}
	if m.keyStrength(ctx) != strengthStrong {
		return "Off-site copies wait for a stronger backup passphrase, so it is stored on this server only.", nil
	}
	s3c, info, scrub, err := m.offsite.Open(ctx)
	if err != nil {
		return m.uploadFailed(ctx, "the backup target could not be opened")
	}
	defer s3c.Close()
	if scrub == nil {
		scrub = func(e error) string { return e.Error() }
	}
	entry, err := m.copyAndVerify(ctx, s3c, info, name, keyJSON)
	if err != nil {
		reason := scrub(err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "timed out"
		}
		return m.uploadFailed(ctx, reason)
	}
	msg, err := m.recordAndPrune(ctx, s3c, info, entry, scrub)
	if err != nil {
		// The object is in the bucket and verified; only the list could not be written.
		return m.uploadFailed(ctx, "the copy was made but could not be recorded")
	}
	_ = m.delMeta(context.WithoutCancel(ctx), metaRemoteErr)
	return msg, nil
}

// uploadFailed records the failure for the panel and builds the honest task result.
func (m *maintenance) uploadFailed(ctx context.Context, reason string) (string, error) {
	f, _ := json.Marshal(remoteFailure{At: m.now().UTC(), Message: reason})
	_ = m.setMeta(context.WithoutCancel(ctx), metaRemoteErr, string(f))
	return "", &uploadError{reason: reason}
}

// uploadError is a failed copy; its text is the task's message.
type uploadError struct{ reason string }

func (e *uploadError) Error() string { return "Off-site upload failed: " + e.reason }

// copyAndVerify uploads the local archive unchanged and compares what the bucket now
// serves with what was sent.
func (m *maintenance) copyAndVerify(ctx context.Context, s3c offsiteS3, info backup.TargetInfo, name, keyJSON string) (remoteEntry, error) {
	f, err := os.Open(filepath.Join(m.data, statebackup.StateDir, name))
	if err != nil {
		return remoteEntry{}, errors.New("the local archive could not be read")
	}
	defer f.Close()
	key := info.Prefix + remoteFolder + name
	up, err := s3c.NewUpload(ctx, key)
	if err != nil {
		return remoteEntry{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(up, h), f)
	if err == nil {
		err = up.Close()
	}
	if err != nil {
		up.Abort()
		return remoteEntry{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	// Verify: read it back and compare size and SHA-256.
	body, _, err := s3c.GetObject(ctx, key)
	if err != nil {
		m.removeBad(ctx, s3c, key)
		return remoteEntry{}, err
	}
	rh := sha256.New()
	// At most one byte more than was sent is read: a larger object is a mismatch, never an unbounded download.
	rn, err := io.Copy(rh, io.LimitReader(body, n+1))
	body.Close()
	if err != nil {
		m.removeBad(ctx, s3c, key)
		return remoteEntry{}, err
	}
	if rn != n || hex.EncodeToString(rh.Sum(nil)) != sum {
		m.removeBad(ctx, s3c, key)
		return remoteEntry{}, errors.New("the copy read back from S3 did not match the archive, so it was removed")
	}
	return remoteEntry{Name: name, Key: key, Endpoint: info.Endpoint, Bucket: info.Bucket, Prefix: info.Prefix,
		Size: n, SHA256: sum, KeyFP: keyFingerprint(keyJSON), UploadedAt: m.now().UTC()}, nil
}

func (m *maintenance) removeBad(ctx context.Context, s3c offsiteS3, key string) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = s3c.DeleteObject(dctx, key)
}

// recordAndPrune adds the new copy to the list, forgets copies at another target
// (deleting nothing), and deletes the recorded copies beyond the newest statebackup.Keep.
func (m *maintenance) recordAndPrune(ctx context.Context, s3c offsiteS3, info backup.TargetInfo, e remoteEntry, scrub func(error) string) (string, error) {
	list, err := m.loadRemote(ctx)
	if err != nil {
		list = nil // an unreadable list is started again; the object is verified
	}
	var cur []remoteEntry
	for _, o := range list {
		if o.at(info) && o.Key != e.Key {
			cur = append(cur, o)
		}
	}
	forgotten := len(list) - len(cur)
	for _, o := range list {
		if o.Key == e.Key && o.at(info) {
			forgotten-- // the same object uploaded again replaces its entry
		}
	}
	cur = append([]remoteEntry{e}, cur...)
	var gone int
	cur, gone = m.dropMissing(ctx, s3c, cur, scrub)

	var kept, locked int
	out := cur[:0:0]
	for _, o := range cur {
		if o.KeptByBucket {
			out = append(out, o)
			continue
		}
		kept++
		if kept <= statebackup.Keep {
			out = append(out, o)
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		derr := s3c.DeleteObject(dctx, o.Key)
		cancel()
		var se *stream.StatusError
		switch {
		case derr == nil:
		case errors.As(derr, &se) && se.Refused():
			o.KeptByBucket = true
			out = append(out, o)
		default:
			out = append(out, o) // tried again at the next run
		}
	}
	if len(out) > remoteMaxEntries {
		out = out[:remoteMaxEntries]
	}
	for _, o := range out {
		if o.KeptByBucket {
			locked++
		}
	}
	if err := m.saveRemote(context.WithoutCancel(ctx), out); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("Uploaded off-site and verified; %d %s kept there.", len(out), plural(len(out), "copy", "copies"))
	if locked > 0 {
		msg += fmt.Sprintf(" %d older %s kept by the bucket's lock or lifecycle rule.", locked, plural(locked, "copy is", "copies are"))
	}
	if gone > 0 {
		msg += fmt.Sprintf(" %d older %s no longer in the bucket (removed outside ServerDock) and no longer listed.", gone, plural(gone, "copy was", "copies were"))
	}
	if forgotten > 0 {
		msg += fmt.Sprintf(" The target changed: %d %s at the old target %s left there and no longer tracked.", forgotten, plural(forgotten, "copy", "copies"), plural(forgotten, "was", "were"))
	}
	return msg, nil
}

// Bounds of the check for copies that left the bucket (plan 0026 C).
const (
	offsiteMaxHeads  = 10
	offsiteHeadLimit = 10 * time.Second
)

// dropMissing HEADs the recorded copies (the first entry is the one just uploaded and
// verified) before it is decided which to keep, newest first, at most offsiteMaxHeads. A
// copy that answers 404 is dropped from the list, so the newest kept are copies that
// exist. It stops at the first answer that is not a 404: on an error the list stays as it
// is. It reports how many were dropped.
func (m *maintenance) dropMissing(ctx context.Context, s3c offsiteS3, cur []remoteEntry, scrub func(error) string) ([]remoteEntry, int) {
	gone := map[string]bool{}
	for i, o := range cur {
		if i >= offsiteMaxHeads {
			break
		}
		hctx, cancel := context.WithTimeout(ctx, offsiteHeadLimit)
		found, err := s3c.HeadObject(hctx, o.Key)
		cancel()
		if err != nil {
			m.log.Warn("an off-site state copy could not be checked in the bucket; the check stops here", "err", scrub(err))
			break
		}
		if i == 0 {
			// The copy just uploaded and verified must answer 200, or nothing is dropped: a
			// bucket that answers 404 to everything proves nothing about the older copies.
			if !found {
				m.log.Warn("the state copy just uploaded was not found by a HEAD; no older copy is dropped")
				return cur, 0
			}
			continue
		}
		if !found {
			gone[o.Key] = true
		}
	}
	if len(gone) == 0 {
		return cur, 0
	}
	out := cur[:0:0]
	for _, o := range cur {
		if !gone[o.Key] {
			out = append(out, o)
		}
	}
	return out, len(gone)
}

// remoteStatus fills Backup.Remote and LocalOnly. Everything is included here; the
// caller removes what the reader may not see (stripRemote).
func (m *maintenance) remoteStatus(ctx context.Context, b *housekeeping.BackupStatusOut, keyJSON string) {
	r := &housekeeping.RemoteOut{Strength: m.keyStrength(ctx)}
	r.Enabled, _ = housekeeping.Enabled(ctx, m.st.R, housekeeping.TaskStateBackupUpload)
	b.Remote = r
	if keyJSON != "" {
		b.KeyFP = keyFingerprint(keyJSON)
	}
	if m.offsite == nil {
		return
	}
	info, ok, err := m.offsite.Info(ctx)
	if err != nil || !ok {
		return
	}
	r.TargetConfigured = true
	if info.Bucket == "" { // sftp: the endpoint is the place
		r.Location = strings.TrimSuffix(info.Endpoint, "/.") + "/" + remoteFolder
	} else {
		r.Location = "s3://" + info.Bucket + "/" + info.Prefix + remoteFolder
	}
	list, _ := m.loadRemote(ctx)
	r.Items = []housekeeping.RemoteCopyOut{}
	for _, o := range list {
		if !o.at(info) {
			continue
		}
		r.Copies++
		if o.KeptByBucket {
			r.KeptByBucket++
		}
		if r.Newest == nil || o.UploadedAt.After(*r.Newest) {
			t := o.UploadedAt
			r.Newest = &t
		}
		r.Items = append(r.Items, housekeeping.RemoteCopyOut{Name: o.Name, UploadedAt: o.UploadedAt, Size: o.Size, KeptByBucket: o.KeptByBucket, SHA256: o.SHA256, KeyFP: o.KeyFP})
	}
	if f, ok := m.remoteFailure(ctx); ok {
		r.LastError = f.Message
	}
	b.LocalOnly = r.Copies == 0 || info.ThisServer
}

// privileged is true for the readers who may see where the copies are, why one failed
// and which key opens which: an administrator's session or admin-scope token.
func privileged(who actions.Actor) bool {
	return who.Kind() == actions.KindSystem || who.Admin()
}

// stripRemote removes from o what a read token or an MCP client must not get.
func stripRemote(o *housekeeping.MaintenanceOut, who actions.Actor) {
	if privileged(who) {
		return
	}
	o.Backup.KeyFP = ""
	for i := range o.Attention {
		switch o.Attention[i].Code { // these texts name folders of the server
		case "bind_root":
			o.Attention[i].Text = "Some apps may be down and cannot be deployed, because a folder of the server could not be used when ServerDock started."
		case "backup_root":
			o.Attention[i].Text = "Backups to some folders do not work, because they could not be used when ServerDock started. See Settings › Backups."
		}
	}
	// A second guard: whatever a task message says, a read token or an MCP client gets only the generic upload line.
	// Records of an earlier version name S3.
	if l := o.Backup.Last; l != nil && (strings.Contains(l.Message, "Off-site upload failed") || strings.Contains(l.Message, "Upload to S3 failed")) {
		l.Message = "Archive written and verified on this server. Off-site upload failed; see Settings › Backups."
	}
	if r := o.Backup.Remote; r != nil {
		r.Location, r.LastError, r.Items = "", "", nil
	}
}

// ---- dismissed notices ----

type dismissal struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

func parseDismissed(v string) []dismissal {
	var l []dismissal
	_ = json.Unmarshal([]byte(v), &l)
	return l
}

// dismissedSet is the keys of the dismissed list.
func (m *maintenance) dismissedSet(ctx context.Context) map[string]bool {
	set := map[string]bool{}
	if v, ok, _ := m.getMeta(ctx, metaDismissed); ok {
		for _, d := range parseDismissed(v) {
			set[d.Key] = true
		}
	}
	return set
}

// addDismissed records a key in one transaction (read, change, write), so two dismissals
// at once cannot lose one. A key already there is left as it is.
func (m *maintenance) addDismissed(ctx context.Context, key string) (int, error) {
	n := 0
	err := m.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var v string
		switch err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaDismissed).Scan(&v); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		}
		l := parseDismissed(v)
		for _, d := range l {
			if d.Key == key {
				n = len(l)
				return nil
			}
		}
		l = append(l, dismissal{Key: key, At: m.now().UTC()})
		// At most maxDismissed entries besides getting_started: the oldest of the others leave.
		for count := 0; ; {
			count = 0
			for _, d := range l {
				if d.Key != keyGettingStarted {
					count++
				}
			}
			if count <= maxDismissed {
				break
			}
			for i, d := range l {
				if d.Key != keyGettingStarted {
					l = append(l[:i:i], l[i+1:]...)
					break
				}
			}
		}
		b, _ := json.Marshal(l)
		n = len(l)
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaDismissed, string(b))
		return err
	})
	return n, err
}

// dismiss is attention.dismiss: it accepts getting_started, or the dismiss_key of a notice
// that is shown now; a problem has none and cannot be hidden.
func (m *maintenance) dismiss(ctx context.Context, in housekeeping.DismissIn) (housekeeping.DismissOut, error) {
	if in.Clear {
		if err := m.delMeta(ctx, metaDismissed); err != nil {
			return housekeeping.DismissOut{}, err
		}
		return housekeeping.DismissOut{}, nil
	}
	if in.Key != keyGettingStarted {
		raw, err := m.statusRaw(ctx)
		if err != nil {
			return housekeeping.DismissOut{}, err
		}
		found := false
		for _, a := range raw.Attention {
			if a.DismissKey != "" && a.DismissKey == in.Key {
				found = true
			}
		}
		if !found {
			return housekeeping.DismissOut{}, actions.InvalidInput("that notice is not shown now, or it cannot be dismissed")
		}
	}
	n, err := m.addDismissed(ctx, in.Key)
	return housekeeping.DismissOut{Dismissed: n}, err
}

// ---- Getting started ----

// setup is overview.setup: five steps, the few facts the card shows, and whether the card
// was hidden. It never returns a target's address, bucket, region or key.
func (m *maintenance) setup(ctx context.Context) (housekeeping.SetupOut, error) {
	exists := func(q string) bool {
		var one int
		return m.st.R.QueryRowContext(ctx, q).Scan(&one) == nil
	}
	out := housekeeping.SetupOut{Steps: []housekeeping.SetupStepOut{}}
	out.Hidden = m.dismissedSet(ctx)[keyGettingStarted]
	var facts housekeeping.SetupFactsOut
	first := false
	if m.firstService != nil {
		if svc, state, ok := m.firstService(ctx); ok {
			first, facts.Service, facts.ServiceState = true, svc, state
		}
	} else {
		first = exists(`SELECT 1 FROM services LIMIT 1`)
	}
	domain := ""
	if m.panelDomain != nil {
		domain = m.panelDomain()
	}
	facts.Domain = domain
	_, keySet, _ := m.backupKey(ctx)
	out.Steps = append(out.Steps, housekeeping.SetupStepOut{ID: "first_service", Done: first})
	if !m.guest { // a guest's panel cannot have a domain until it holds ports 80 and 443
		out.Steps = append(out.Steps, housekeeping.SetupStepOut{ID: "panel_domain", Done: domain != ""})
	}
	out.Steps = append(out.Steps,
		housekeeping.SetupStepOut{ID: "s3_target", Done: exists(`SELECT 1 FROM backup_target UNION ALL SELECT 1 FROM backup_targets WHERE removed_at IS NULL AND kind <> 'local' LIMIT 1`)},
		housekeeping.SetupStepOut{ID: "notification_channel", Done: exists(`SELECT 1 FROM notify_channels LIMIT 1`)},
		housekeeping.SetupStepOut{ID: "backup_passphrase", Done: keySet})
	if facts != (housekeeping.SetupFactsOut{}) {
		out.Facts = &facts
	}
	return out, nil
}

// memAvailable is the memory a restore test may count on, and memTotal all there is (/proc/meminfo).
func memAvailable() (uint64, bool) {
	m := meminfo()
	return m.MemAvailable, m.HasMemAvailable
}

func memTotal() (uint64, bool) {
	m := meminfo()
	return m.MemTotal, m.HasMemTotal
}

func meminfo() checks.Meminfo {
	b, err := checks.OSFS{}.ReadFile("/proc/meminfo", 64<<10)
	if err != nil {
		return checks.Meminfo{}
	}
	return checks.ParseMeminfo(b)
}

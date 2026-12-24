package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// Backup targets (plan 0042, "Several targets"): up to MaxTargets named places, each S3, a
// folder on this server or SFTP. One is the default for backups; state archives have their
// own choice. A target's secret is sealed with the master key and never returned.

// MaxTargets bounds the targets that are not removed.
const MaxTargets = 8

// The warnings of a copy that stays on this server's hardware.
const (
	WarnThisServer = "This copy is on this server. If the server or its disk is lost, the copy is lost too."
	WarnOtherDisk  = "On another disk of this server. It survives a failed system disk, not a lost server."
	// WaitingForKey is shown while the S3 target of an earlier version cannot be moved.
	WaitingForKey = "Backups wait for the master key."
)

const legacyAAD = "backup_target/secret"

func targetSecretAAD(id int64) string {
	return "backup_targets/" + strconv.FormatInt(id, 10) + "/secret"
}

var (
	regionRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`) })
	bucketRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`) })
	prefixRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]{0,62}/){0,4}$`) })
	akRe     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9+/=._-]{3,128}$`) })
	hostRe   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`) })
	userRe   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._@-]{0,127}$`) })
)

// settings is backup_targets.settings_json: the place and the user, never a secret.
type settings struct {
	Endpoint     string `json:"endpoint,omitempty"`
	Region       string `json:"region,omitempty"`
	Bucket       string `json:"bucket,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
	AccessKey    string `json:"access_key,omitempty"`
	PathStyle    bool   `json:"path_style,omitempty"`
	AllowHTTP    bool   `json:"allow_http,omitempty"`
	AllowPrivate bool   `json:"allow_private,omitempty"`
	Dir          string `json:"dir,omitempty"`
	Host         string `json:"host,omitempty"`
	Port         int    `json:"port,omitempty"`
	User         string `json:"user,omitempty"`
	Folder       string `json:"folder,omitempty"`
	Auth         string `json:"auth,omitempty"`       // key | password
	PublicKey    string `json:"public_key,omitempty"` // the authorized_keys line
	ThisServer   bool   `json:"this_server,omitempty"`
	// Marked: the SFTP folder has been set up and its marker is in the row.
	Marked bool `json:"marked,omitempty"`
}

// row is one row of backup_targets.
type row struct {
	ID                              int64
	Name, Kind, HostKey, Marker     string
	Default, StateArchives, Removed bool
	Set                             settings
	SetJSON                         string // as stored
	Secret                          []byte
	PlaceSince, UpdatedAt           string
}

const rowColumns = `id, name, kind, is_default, state_archives, settings_json, secret, COALESCE(host_key, ''), marker, place_since, removed_at IS NOT NULL, updated_at`

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// rows reads targets; where is one of this file's own conditions.
func rows(ctx context.Context, q querier, where string, args ...any) ([]row, error) {
	rs, err := q.QueryContext(ctx, `SELECT `+rowColumns+` FROM backup_targets WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		var js string
		if err := rs.Scan(&r.ID, &r.Name, &r.Kind, &r.Default, &r.StateArchives, &js, &r.Secret, &r.HostKey, &r.Marker, &r.PlaceSince, &r.Removed, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.SetJSON = js
		if err := json.Unmarshal([]byte(js), &r.Set); err != nil {
			return nil, fmt.Errorf("backup target %d cannot be read", r.ID)
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func (d *Deps) row(ctx context.Context, where string, args ...any) (row, bool, error) {
	l, err := rows(ctx, d.DB.R, where, args...)
	if err != nil || len(l) == 0 {
		return row{}, false, err
	}
	return l[0], true, nil
}

// target is a target ready to be used: its secret opened.
type target struct {
	ID         int64
	Name       string
	Args       agentops.TargetArgs
	Prefix     string // S3: the folder in the bucket
	PlaceSince string
	// The row as read, so that a write after slow work changes only that.
	setJSON, hostKey string
}

// secret is what must not appear in an error.
func (t target) secret() string {
	switch {
	case t.Args.SFTP != nil:
		return t.Args.SFTP.PrivateKey.Get() + t.Args.SFTP.Password.Get()
	case !t.Args.S3.IsZero():
		return t.Args.S3.Get().SecretKey
	}
	return ""
}

// open opens the secret of a row and makes the op's form of the target.
func (d *Deps) open(r row) (target, error) {
	t := target{ID: r.ID, Name: r.Name, PlaceSince: r.PlaceSince, setJSON: r.SetJSON, hostKey: r.HostKey, Args: agentops.TargetArgs{Kind: r.Kind}}
	if r.Removed {
		return t, actions.Conflict("the backup target %q was removed", r.Name)
	}
	if r.Kind == agentops.TargetLocal {
		t.Args.Local = &agentops.LocalTarget{Dir: r.Set.Dir, Marker: r.Marker}
		return t, nil
	}
	if r.Secret == nil {
		return t, actions.Unavailable("the backup target %q has no credentials: enter them again", r.Name)
	}
	if d.Box == nil {
		return t, actions.Unavailable("the secret key cannot be read: the master key is not loaded")
	}
	pt, err := d.Box.Open(targetSecretAAD(r.ID), r.Secret)
	var sec agentops.TargetSecret
	if err != nil || json.Unmarshal(pt, &sec) != nil || sec.Kind != r.Kind {
		return t, actions.Unavailable("the secret key cannot be read with this master key; save the target again")
	}
	s := r.Set
	switch r.Kind {
	case agentops.TargetS3:
		t.Prefix = s.Prefix
		t.Args.S3 = agentops.Hide(agentops.S3Target{Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Bucket, AccessKey: s.AccessKey,
			SecretKey: sec.SecretKey.Get(), PathStyle: s.PathStyle, AllowHTTP: s.AllowHTTP, AllowPrivate: s.AllowPrivate})
	case agentops.TargetSFTP:
		t.Args.SFTP = &agentops.SFTPTarget{Host: s.Host, Port: s.Port, User: s.User, Folder: s.Folder, HostKey: r.HostKey,
			PrivateKey: sec.PrivateKey, Password: sec.Password, AllowPrivate: s.AllowPrivate}
		if s.Marked {
			t.Args.SFTP.Marker = r.Marker
		}
	default:
		return t, actions.Unavailable("the backup target %q is of a kind this version does not know", r.Name)
	}
	return t, nil
}

func (d *Deps) targetWhere(ctx context.Context, none, where string, args ...any) (target, error) {
	r, ok, err := d.row(ctx, where, args...)
	if err != nil {
		return target{}, err
	}
	if !ok {
		if w := d.waiting(ctx); w != "" {
			return target{}, actions.Unavailable("%s", w)
		}
		return target{}, actions.Conflict("%s", none)
	}
	return d.open(r)
}

const noTarget = "no backup target is saved: set one in Settings › Backups first"

// targetByID is the target a copy records.
func (d *Deps) targetByID(ctx context.Context, id int64) (target, error) {
	return d.targetWhere(ctx, "the target of this copy is not known", `id = ?`, id)
}

// targetFor is where a new copy of a database goes: the target it names, else the default.
func (d *Deps) targetFor(ctx context.Context, service int64) (target, error) {
	return d.targetWhere(ctx, noTarget, `removed_at IS NULL AND id = COALESCE((SELECT target_id FROM databases WHERE service_id = ?), (SELECT id FROM backup_targets WHERE is_default = 1))`, service)
}

// targetOf is where a backup was put. A row without one is from before targets had ids and
// outlived its target (`serverdock admin reset`): the S3 target is the only place it can be.
func (d *Deps) targetOf(ctx context.Context, backup int64) (target, error) {
	return d.targetWhere(ctx, "the target of this backup is not known", `id = (SELECT COALESCE(target_id, (SELECT id FROM backup_targets WHERE kind = 's3' AND removed_at IS NULL ORDER BY is_default DESC, id LIMIT 1))
		FROM backups WHERE id = ?)`, backup)
}

// waiting says why the target of an earlier version is not there yet, or "".
func (d *Deps) waiting(ctx context.Context) string {
	var n int
	if d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM backup_target`).Scan(&n) == nil && n > 0 {
		return WaitingForKey
	}
	return ""
}

// firstStart moves the S3 target of an earlier version to target 1 (plan 0042): its secret
// has to be sealed again, which SQL cannot do. Without the master key, or with another one,
// nothing changes and the next start tries again.
func (d *Deps) firstStart(ctx context.Context) error {
	if d.Box == nil {
		return nil
	}
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var s settings
		var ct []byte
		var updated string
		err := tx.QueryRowContext(ctx, `SELECT endpoint, region, bucket, prefix, access_key, secret, path_style, allow_http, allow_private, updated_at FROM backup_target WHERE id = 1`).
			Scan(&s.Endpoint, &s.Region, &s.Bucket, &s.Prefix, &s.AccessKey, &ct, &s.PathStyle, &s.AllowHTTP, &s.AllowPrivate, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var secret []byte
		if ct != nil {
			if secret, err = d.Box.Open(legacyAAD, ct); err != nil {
				return errors.New("the S3 secret key of the earlier version cannot be opened with this master key")
			}
		}
		js, _ := json.Marshal(s)
		res, err := tx.ExecContext(ctx, `INSERT INTO backup_targets(name, kind, is_default, state_archives, settings_json, marker, place_since, created_at, updated_at)
			VALUES ('S3', 's3', NOT EXISTS (SELECT 1 FROM backup_targets WHERE is_default = 1), NOT EXISTS (SELECT 1 FROM backup_targets WHERE state_archives = 1), ?, '', ?, ?, ?)`,
			string(js), updated, updated, updated)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if secret != nil {
			if err := d.seal(ctx, tx, id, agentops.TargetSecret{Kind: agentops.TargetS3, SecretKey: agentops.Hide(string(secret))}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE backups SET target_id = ? WHERE target_id IS NULL`, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM backup_target`)
		return err
	})
}

func (d *Deps) seal(ctx context.Context, tx *sql.Tx, id int64, sec agentops.TargetSecret) error {
	pt, err := sec.Plaintext()
	if err != nil {
		return err
	}
	ct, err := d.Box.Seal(targetSecretAAD(id), pt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE backup_targets SET secret = ? WHERE id = ?`, ct, id)
	return err
}

// ---- what is shown ----

// TargetOut is a backup target as it is shown: never a secret.
type TargetOut struct {
	Configured    bool   `json:"configured"`
	ID            int64  `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	Kind          string `json:"kind,omitempty" doc:"s3, local or sftp"`
	Default       bool   `json:"default,omitempty" doc:"where backups go unless a database names another target"`
	StateArchives bool   `json:"state_archives,omitempty" doc:"whether ServerDock's own state archives are copied here"`
	Endpoint      string `json:"endpoint,omitempty"`
	Region        string `json:"region,omitempty"`
	Bucket        string `json:"bucket,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	AccessKey     string `json:"access_key,omitempty"`
	HasSecret     bool   `json:"has_secret" doc:"whether a secret key, password or SSH key is stored (it is never returned)"`
	PathStyle     bool   `json:"path_style"`
	AllowHTTP     bool   `json:"allow_http"`
	AllowPrivate  bool   `json:"allow_private"`
	Dir           string `json:"dir,omitempty" doc:"local: the folder"`
	Host          string `json:"host,omitempty"`
	Port          int    `json:"port,omitempty"`
	User          string `json:"user,omitempty"`
	Folder        string `json:"folder,omitempty" doc:"sftp: the folder on the server"`
	Auth          string `json:"auth,omitempty" doc:"sftp: key or password"`
	PublicKey     string `json:"public_key,omitempty" doc:"sftp with a key: the line to add to the storage's authorized_keys (file transfer only)"`
	Fingerprint   string `json:"fingerprint,omitempty" doc:"sftp: SHA-256 fingerprint of the pinned host key"`
	Warning       string `json:"warning,omitempty" doc:"why a copy here does not protect against losing this server; it cannot be dismissed"`
	Problem       string `json:"problem,omitempty" doc:"why the target cannot be used now"`
	Copies        int    `json:"copies,omitempty" doc:"copies kept there; while there are any, the place cannot be changed"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// TargetsOut is the output of backups.targets.
type TargetsOut struct {
	Targets     []TargetOut `json:"targets"`
	Waiting     string      `json:"waiting,omitempty" doc:"why the target of an earlier version is not usable yet"`
	DefaultDir  string      `json:"default_dir,omitempty" doc:"the local folder that needs no setup"`
	BackupRoots []string    `json:"backup_roots,omitempty" doc:"the directories given with --backup-root: other local folders must be below one"`
}

const copiesQuery = `SELECT (SELECT count(*) FROM backups WHERE target_id = ? AND state IN ('running', 'verified')) +
	(SELECT count(*) FROM volume_backups WHERE target_id = ? AND state IN ('running', 'verified'))`

func (d *Deps) view(ctx context.Context, r row) TargetOut {
	s := r.Set
	o := TargetOut{Configured: true, ID: r.ID, Name: r.Name, Kind: r.Kind, Default: r.Default, StateArchives: r.StateArchives,
		Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Bucket, Prefix: s.Prefix, AccessKey: s.AccessKey, HasSecret: r.Secret != nil,
		PathStyle: s.PathStyle, AllowHTTP: s.AllowHTTP, AllowPrivate: s.AllowPrivate, Dir: s.Dir, Host: s.Host, Port: s.Port, User: s.User,
		Folder: s.Folder, Auth: s.Auth, PublicKey: s.PublicKey, UpdatedAt: r.UpdatedAt}
	_ = d.DB.R.QueryRowContext(ctx, copiesQuery, r.ID, r.ID).Scan(&o.Copies)
	if k, err := targets.ParseHostKey(r.HostKey); err == nil {
		o.Fingerprint = ssh.FingerprintSHA256(k)
	}
	switch {
	case r.Kind == agentops.TargetLocal:
		o.Warning = WarnThisServer
		other, err := targets.Look(ctx, s.Dir, d.Dirs.Data, d.Dirs.Check)
		if other {
			o.Warning = WarnOtherDisk
		}
		if err != nil {
			o.Problem = err.Error()
		}
	case s.ThisServer:
		o.Warning = WarnThisServer
	}
	if r.Kind != agentops.TargetLocal && r.Secret == nil {
		o.Problem = "Enter the credentials again."
	}
	return o
}

func (d *Deps) targetList(ctx context.Context) (TargetsOut, error) {
	out := TargetsOut{Targets: []TargetOut{}, Waiting: d.waiting(ctx), BackupRoots: d.Dirs.Roots()}
	if d.Dirs.Data != "" {
		out.DefaultDir = d.Dirs.Default()
	}
	l, err := rows(ctx, d.DB.R, `removed_at IS NULL`)
	if err != nil {
		return out, err
	}
	for _, r := range l {
		out.Targets = append(out.Targets, d.view(ctx, r))
	}
	return out, nil
}

// legacyRow is the target backups.target_get and target_set without an id mean: the default
// one if it is S3, else the first S3 target.
func (d *Deps) legacyRow(ctx context.Context) (row, bool, error) {
	l, err := rows(ctx, d.DB.R, `removed_at IS NULL AND kind = 's3'`)
	if err != nil || len(l) == 0 {
		return row{}, false, err
	}
	i := max(0, slices.IndexFunc(l, func(r row) bool { return r.Default }))
	return l[i], true, nil
}

func (d *Deps) targetGet(ctx context.Context) (TargetOut, error) {
	r, ok, err := d.legacyRow(ctx)
	if err != nil || !ok {
		return TargetOut{}, err
	}
	return d.view(ctx, r), nil
}

// ---- saving ----

// TargetSetIn is the input of backups.target_set.
type TargetSetIn struct {
	ID           int64  `json:"id,omitempty" doc:"the target to change; left out with a name: a new one; left out with neither: the S3 target"`
	Name         string `json:"name,omitempty" doc:"up to 64 characters, one target each"`
	Kind         string `json:"kind,omitempty" doc:"s3 (default), local or sftp; it cannot be changed"`
	Endpoint     string `json:"endpoint,omitempty" doc:"s3: https://host[:port] of the service (for example https://s3.eu-central-1.amazonaws.com or a MinIO address)"`
	Region       string `json:"region,omitempty" doc:"s3: the bucket's region (MinIO: us-east-1)"`
	Bucket       string `json:"bucket,omitempty"`
	Prefix       string `json:"prefix,omitempty" doc:"s3: a folder in the bucket, ending in / (for example servers/web1/)"`
	AccessKey    string `json:"access_key,omitempty"`
	SecretKey    string `json:"secret_key,omitempty" sd:"secret" doc:"s3: sealed with the master key and never returned; omit with keep_secret to keep the stored one"`
	KeepSecret   bool   `json:"keep_secret,omitempty" doc:"keep the stored key or password; only while the server and the user stay the same"`
	PathStyle    bool   `json:"path_style,omitempty" doc:"https://host/bucket/key addressing (MinIO and most non-AWS services need it)"`
	AllowHTTP    bool   `json:"allow_http,omitempty" doc:"allow a plain-http endpoint (only for a local or LAN test service: the keys and backups would cross the network unencrypted at the transport level)"`
	AllowPrivate bool   `json:"allow_private,omitempty" doc:"allow the server to resolve to a private address (a MinIO or storage on your LAN, or on this host through its Docker bridge or LAN address); loopback (127.0.0.1, localhost, ::1) and link-local addresses are refused even then; audited"`
	Dir          string `json:"dir,omitempty" doc:"local: empty for the default folder, else a folder inside a --backup-root"`
	Host         string `json:"host,omitempty" doc:"sftp: the server's name or address"`
	Port         int    `json:"port,omitempty" doc:"sftp: default 22"`
	User         string `json:"user,omitempty" doc:"sftp: the user to sign in as"`
	Folder       string `json:"folder,omitempty" doc:"sftp: an existing folder on the server (empty: where the user lands)"`
	Auth         string `json:"auth,omitempty" doc:"sftp: key (default; ServerDock makes one and shows the public half) or password"`
	Password     string `json:"password,omitempty" sd:"secret" doc:"sftp with auth=password"`
	HostKey      string `json:"host_key,omitempty" doc:"sftp: the host key backups.target_probe_host showed, to pin"`
}

// Validate implements actions.Validator.
func (in TargetSetIn) Validate() error {
	if in.ID < 0 || len(in.Name) > 64 || !utf8.ValidString(in.Name) || strings.ContainsFunc(in.Name, func(r rune) bool { return !unicode.IsPrint(r) }) || in.Name != strings.TrimSpace(in.Name) {
		return errors.New("name: up to 64 printable characters")
	}
	switch in.Kind {
	case "", agentops.TargetS3:
		return in.validateS3()
	case agentops.TargetLocal:
		if in.Dir != "" && (len(in.Dir) > 1024 || !path.IsAbs(in.Dir) || path.Clean(in.Dir) != in.Dir) {
			return errors.New("dir: an absolute path, without . or .. parts")
		}
		return nil
	case agentops.TargetSFTP:
		return in.validateSFTP()
	}
	return errors.New("kind: s3, local or sftp")
}

func (in TargetSetIn) validateSFTP() error {
	if err := checkHost(in.Host, in.Port); err != nil {
		return err
	}
	if !userRe().MatchString(in.User) {
		return errors.New("user: letters, digits, . _ @ and -")
	}
	if f := in.Folder; f != "" && (len(f) > 512 || !utf8.ValidString(f) || path.Clean(f) != f || f == ".." || strings.HasPrefix(f, "../") ||
		strings.ContainsFunc(f, func(r rune) bool { return !unicode.IsPrint(r) })) {
		return errors.New("folder: a path without . or .. parts")
	}
	if _, err := targets.ParseHostKey(in.HostKey); err != nil {
		return errors.New("host_key: read it with backups.target_probe_host first")
	}
	switch {
	case in.Auth != "" && in.Auth != "key" && in.Auth != "password":
		return errors.New("auth: key or password")
	case in.Auth != "password" && in.Password != "":
		return errors.New("password: only with auth=password")
	case in.KeepSecret && in.Password != "":
		return errors.New("password: give a new one or keep_secret, not both")
	case in.Auth == "password" && !in.KeepSecret && (in.Password == "" || len(in.Password) > 1024):
		return errors.New("password: 1 to 1024 characters")
	}
	return nil
}

func checkHost(host string, port int) error {
	if _, err := netip.ParseAddr(host); err != nil && !hostRe().MatchString(host) {
		return errors.New("host: a name or an IP address, without brackets or a port")
	}
	if port < 0 || port > 65535 {
		return errors.New("port: 1 to 65535")
	}
	return notLoopback(host)
}

func (in TargetSetIn) validateS3() error {
	if _, err := stream.NewS3(stream.S3Config{Endpoint: in.Endpoint, Region: "x", Bucket: "x", AccessKey: "x", SecretKey: "x", AllowHTTP: in.AllowHTTP}, nil); err != nil {
		return fmt.Errorf("endpoint: %w", err)
	}
	if err := endpointNotLoopback(in.Endpoint); err != nil {
		return err
	}
	switch {
	case !regionRe().MatchString(in.Region):
		return errors.New("region: lowercase letters, digits and -")
	case !bucketRe().MatchString(in.Bucket) || strings.Contains(in.Bucket, ".."):
		return errors.New("bucket: 3 to 63 lowercase letters, digits, . and -")
	case in.Prefix != "" && !prefixRe().MatchString(in.Prefix):
		return errors.New("prefix: up to 4 folder names, each ending in /")
	case !akRe().MatchString(in.AccessKey):
		return errors.New("access_key: 3 to 128 characters")
	case in.KeepSecret && in.SecretKey != "":
		return errors.New("secret_key: give a new one or keep_secret, not both")
	case !in.KeepSecret && (len(in.SecretKey) < 8 || len(in.SecretKey) > 256):
		return errors.New("secret_key: 8 to 256 characters")
	}
	return nil
}

func notLoopback(host string) error {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	bad := h == "localhost" || strings.HasSuffix(h, ".localhost")
	if a, err := netip.ParseAddr(h); err == nil {
		a = a.WithZone("").Unmap()
		bad = a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified()
	}
	if bad {
		return errors.New("ServerDock never connects to a loopback or link-local address (127.0.0.1, localhost, ::1, 169.254.x.x)")
	}
	return nil
}

// endpointNotLoopback refuses an endpoint whose host is a loopback, link-local or
// unspecified address, or localhost: the dialer never connects to those (allow_private
// or not), so saving one would only fail later at the test or the first backup. A name
// that resolves to loopback is still refused at dial time.
func endpointNotLoopback(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil // NewS3 judged the shape already
	}
	if err := notLoopback(u.Hostname()); err != nil {
		return fmt.Errorf("endpoint: %w. For a MinIO on this server, use its Docker bridge address (for example http://172.17.0.1:9000) or this server's LAN address, with allow_private", err)
	}
	return nil
}

// thisServer says whether host is one of this server's own addresses, a Docker bridge
// included: a copy there is a copy on this server.
func thisServer(ctx context.Context, host string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var got []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		got = []netip.Addr{a}
	} else if got, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
		return false
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, o := range own {
		if n, ok := o.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && slices.ContainsFunc(got, func(a netip.Addr) bool { return a.Unmap() == ip.Unmap() }) {
				return true
			}
		}
	}
	return false
}

// place is where a target's copies are; nested says whether two places overlap.
func place(kind string, s settings) (where, folder string) {
	switch kind {
	case agentops.TargetLocal:
		return "local", s.Dir
	case agentops.TargetSFTP:
		return "sftp " + strings.ToLower(s.Host) + " " + strconv.Itoa(s.Port) + " " + s.User, path.Join(s.Folder, ".")
	}
	return "s3 " + strings.ToLower(s.Endpoint) + " " + s.Bucket, s.Prefix
}

func nested(a, b string) bool {
	in := func(a, b string) bool {
		a, b = strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/")
		return b == "" || b == "." && !strings.HasPrefix(a, "/") || a == b || strings.HasPrefix(a, b+"/")
	}
	return in(a, b) || in(b, a)
}

func (in TargetSetIn) settings(dirs targets.Dirs) settings {
	switch in.Kind {
	case agentops.TargetLocal:
		s := settings{Dir: in.Dir}
		if s.Dir == "" {
			s.Dir = dirs.Default()
		}
		return s
	case agentops.TargetSFTP:
		s := settings{Host: in.Host, Port: in.Port, User: in.User, Folder: in.Folder, Auth: in.Auth, AllowPrivate: in.AllowPrivate}
		if s.Port == 0 {
			s.Port = 22
		}
		if s.Auth == "" {
			s.Auth = "key"
		}
		return s
	}
	return settings{Endpoint: strings.TrimRight(in.Endpoint, "/"), Region: in.Region, Bucket: in.Bucket, Prefix: in.Prefix, AccessKey: in.AccessKey,
		PathStyle: in.PathStyle, AllowHTTP: in.AllowHTTP, AllowPrivate: in.AllowPrivate}
}

func (d *Deps) targetSet(ctx context.Context, in TargetSetIn) (TargetOut, error) {
	if d.Box == nil {
		return TargetOut{}, actions.Unavailable("the master key is not loaded, so the secret key cannot be sealed")
	}
	if w := d.waiting(ctx); w != "" {
		return TargetOut{}, actions.Unavailable("%s", w)
	}
	if in.Kind == "" {
		in.Kind = agentops.TargetS3
	}
	var old row
	var have bool
	var err error
	switch {
	case in.ID > 0:
		old, have, err = d.row(ctx, `id = ? AND removed_at IS NULL`, in.ID)
		if err == nil && !have {
			err = actions.NotFound("there is no backup target %d", in.ID)
		}
	case in.Name == "" && in.Kind == agentops.TargetS3:
		old, have, err = d.legacyRow(ctx)
	}
	if err != nil {
		return TargetOut{}, err
	}
	if have && old.Kind != in.Kind {
		return TargetOut{}, actions.Conflict("a target's kind cannot be changed: add a new target")
	}
	set := in.settings(d.Dirs)
	name := in.Name
	if name == "" {
		name = old.Name
	}
	others, err := rows(ctx, d.DB.R, `removed_at IS NULL AND id <> ?`, old.ID)
	if err != nil {
		return TargetOut{}, err
	}
	if !have && len(others) >= MaxTargets {
		return TargetOut{}, actions.Conflict("there are %d backup targets already: remove one first", MaxTargets)
	}
	if name == "" {
		name = map[string]string{agentops.TargetS3: "S3", agentops.TargetLocal: "This server", agentops.TargetSFTP: "SFTP"}[in.Kind]
	}
	where, folder := place(in.Kind, set)
	for _, o := range others {
		if strings.EqualFold(o.Name, name) {
			return TargetOut{}, actions.Conflict("there is a backup target named %q already", o.Name)
		}
		if w, f := place(o.Kind, o.Set); w == where && nested(f, folder) {
			return TargetOut{}, actions.Conflict("the target %q keeps its copies in the same place, or in one inside the other", o.Name)
		}
	}
	moved := false
	if have {
		w, f := place(old.Kind, old.Set)
		moved = w != where || f != folder
	}
	hostKey := ""
	if in.Kind == agentops.TargetSFTP {
		hostKey = in.HostKey
	}
	keep := in.KeepSecret && in.Kind != agentops.TargetLocal
	if keep {
		// A stored secret goes to the same server as the same user, or not at all.
		o := old.Set
		if !have || old.Secret == nil {
			return TargetOut{}, actions.InvalidInput("keep_secret: no secret key is stored yet")
		}
		if o.Endpoint != set.Endpoint || o.AccessKey != set.AccessKey || o.Host != set.Host || o.Port != set.Port || o.User != set.User ||
			o.Auth != set.Auth || old.HostKey != hostKey {
			return TargetOut{}, actions.InvalidInput("keep_secret: the server, the user or the host key changed, so enter the credentials again")
		}
		set.PublicKey = o.PublicKey
	}
	sec := agentops.TargetSecret{Kind: in.Kind}
	marker := ""
	switch in.Kind {
	case agentops.TargetS3:
		sec.SecretKey = agentops.Hide(in.SecretKey)
		set.ThisServer = thisServer(ctx, hostOf(set.Endpoint))
	case agentops.TargetSFTP:
		set.ThisServer = thisServer(ctx, set.Host)
		if have && !moved { // the folder stays set up, and is not asked again
			set.Marked, marker = old.Set.Marked, old.Marker
		}
		if keep {
			break
		}
		if set.Auth == "password" {
			sec.Password = agentops.Hide(in.Password)
		} else {
			private, public, err := targets.NewKey()
			if err != nil {
				return TargetOut{}, err
			}
			sec.PrivateKey, set.PublicKey = agentops.Hide(private), public
		}
	case agentops.TargetLocal:
		// The same place keeps its marker and no disk is touched: a disk that is not
		// mounted now would get a new marker on the disk underneath.
		if have && !moved {
			marker = old.Marker
			break
		}
		if err := d.Dirs.Prepare(ctx, set.Dir); err != nil {
			return TargetOut{}, actions.Conflict("%v", err)
		}
		if marker, err = targets.Mark(ctx, set.Dir); err != nil {
			return TargetOut{}, actions.Conflict("%v", err)
		}
	}
	js, err := json.Marshal(set)
	if err != nil {
		return TargetOut{}, err
	}
	now := d.Now().UTC().Format(timeLayout)
	since := now
	if have && !moved {
		since = old.PlaceSince
	}
	var hk any
	if hostKey != "" {
		hk = hostKey
	}
	id := old.ID
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if moved {
			// Counted here: a backup that starts now has its row before it opens a target.
			var copies int
			if err := tx.QueryRowContext(ctx, copiesQuery, old.ID, old.ID).Scan(&copies); err != nil {
				return err
			}
			if copies > 0 {
				return actions.Conflict("%d copies are kept in %q, so its place cannot be changed: add a new target (only credentials can change here)", copies, old.Name)
			}
		}
		if have {
			_, err := tx.ExecContext(ctx, `UPDATE backup_targets SET name = ?, settings_json = ?, host_key = ?, marker = ?, place_since = ?, updated_at = ?,
				secret = CASE WHEN ? THEN secret ELSE NULL END WHERE id = ?`, name, string(js), hk, marker, since, now, keep, id)
			if err != nil {
				return err
			}
		} else {
			// The first target is the default, and the first away from this disk takes the
			// state archives.
			res, err := tx.ExecContext(ctx, `INSERT INTO backup_targets(name, kind, is_default, state_archives, settings_json, host_key, marker, place_since, created_at, updated_at)
				VALUES (?, ?, NOT EXISTS (SELECT 1 FROM backup_targets WHERE is_default = 1),
				? AND NOT EXISTS (SELECT 1 FROM backup_targets WHERE state_archives = 1), ?, ?, ?, ?, ?, ?)`,
				name, in.Kind, in.Kind != agentops.TargetLocal, string(js), hk, marker, since, now, now)
			if err != nil {
				return err
			}
			id, _ = res.LastInsertId()
		}
		if in.Kind == agentops.TargetLocal || keep {
			return nil
		}
		return d.seal(ctx, tx, id, sec)
	})
	if err != nil {
		return TargetOut{}, err
	}
	r, ok, err := d.row(ctx, `id = ?`, id)
	if err != nil || !ok {
		return TargetOut{}, err
	}
	return d.view(ctx, r), nil
}

func hostOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ---- which target ----

// TargetDefaultIn is the input of backups.target_default.
type TargetDefaultIn struct {
	ID            int64 `json:"id" doc:"the target; 0 with state_archives: copy them nowhere"`
	StateArchives bool  `json:"state_archives,omitempty" doc:"choose where ServerDock's own state archives go, instead of the default for backups"`
}

// Validate implements actions.Validator.
func (in TargetDefaultIn) Validate() error {
	if in.ID < 0 || in.ID == 0 && !in.StateArchives {
		return errors.New("id: a backup target")
	}
	return nil
}

func (d *Deps) targetDefault(ctx context.Context, in TargetDefaultIn) (TargetsOut, error) {
	column := "is_default"
	if in.StateArchives {
		column = "state_archives"
	}
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if in.ID > 0 {
			var kind string
			err := tx.QueryRowContext(ctx, `SELECT kind FROM backup_targets WHERE id = ? AND removed_at IS NULL`, in.ID).Scan(&kind)
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("there is no backup target %d", in.ID)
			}
			if err != nil {
				return err
			}
			if in.StateArchives && kind == agentops.TargetLocal {
				return actions.Conflict("state archives are on this server's disk already: choose a target elsewhere")
			}
		}
		// column is one of the two names above.
		if _, err := tx.ExecContext(ctx, `UPDATE backup_targets SET `+column+` = 0 WHERE `+column+` = 1`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE backup_targets SET `+column+` = 1 WHERE id = ?`, in.ID)
		return err
	})
	if err != nil {
		return TargetsOut{}, err
	}
	return d.targetList(ctx)
}

// TargetUseIn is the input of backups.target_use.
type TargetUseIn struct {
	Service string `json:"service" doc:"<project>/<service> of a database"`
	ID      int64  `json:"id" doc:"the target its new backups go to; 0: follow the default"`
}

// Validate implements actions.Validator.
func (in TargetUseIn) Validate() error {
	if !strings.Contains(in.Service, "/") || in.ID < 0 {
		return errors.New("service must look like <project>/<service>, and id must be a target or 0")
	}
	return nil
}

// LeftCopies is a target that keeps copies of a database whose new backups go elsewhere.
type LeftCopies struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Place  string `json:"place"`
	Copies int    `json:"copies"`
}

// TargetUseOut is the output of backups.target_use.
type TargetUseOut struct {
	Service string       `json:"service"`
	ID      int64        `json:"id"`
	Left    []LeftCopies `json:"left" doc:"copies that stay at other targets: they can be restored, and nothing removes them by itself"`
}

// leftCopies are the database's verified copies at targets other than the one its new
// backups go to. Retention counts per target and runs only after a backup.
func (d *Deps) leftCopies(ctx context.Context, service int64) ([]LeftCopies, error) {
	l, err := rows(ctx, d.DB.R, `removed_at IS NULL AND id <> COALESCE((SELECT target_id FROM databases WHERE service_id = ?), (SELECT id FROM backup_targets WHERE is_default = 1), 0)`, service)
	if err != nil {
		return nil, err
	}
	out := []LeftCopies{}
	for _, r := range l {
		c := LeftCopies{ID: r.ID, Name: r.Name}
		if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM backups WHERE service_id = ? AND target_id = ? AND state = 'verified'`, service, r.ID).Scan(&c.Copies); err != nil {
			return nil, err
		}
		if c.Copies == 0 {
			continue
		}
		switch r.Kind {
		case agentops.TargetLocal:
			c.Place = "the folder " + r.Set.Dir + " on this server"
		case agentops.TargetSFTP:
			c.Place = r.info().Endpoint
		default:
			c.Place = "the bucket " + r.Set.Bucket + " at " + r.Set.Endpoint
		}
		out = append(out, c)
	}
	return out, nil
}

func (d *Deps) targetUse(ctx context.Context, in TargetUseIn) (TargetUseOut, error) {
	out := TargetUseOut{Service: in.Service, ID: in.ID, Left: []LeftCopies{}}
	info, err := databases.LookupRef(ctx, d.DB.R, in.Service)
	if err != nil {
		return out, err
	}
	var id any
	if in.ID > 0 {
		if _, ok, err := d.row(ctx, `id = ? AND removed_at IS NULL`, in.ID); err != nil || !ok {
			return out, cmpErr(err, actions.NotFound("there is no backup target %d", in.ID))
		}
		id = in.ID
	}
	if _, err = d.DB.W.ExecContext(ctx, `UPDATE databases SET target_id = ? WHERE service_id = ?`, id, info.ServiceID); err != nil {
		return out, err
	}
	out.Left, err = d.leftCopies(ctx, info.ServiceID)
	return out, err
}

func cmpErr(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// ---- removing ----

// TargetRemoveIn is the input of backups.target_remove.
type TargetRemoveIn struct {
	ID   int64  `json:"id"`
	Name string `json:"name" doc:"the target's name (also what Confirm must say)"`
}

// Validate implements actions.Validator.
func (in TargetRemoveIn) Validate() error {
	if in.ID < 1 || in.Name == "" || len(in.Name) > 64 {
		return errors.New("id and name of a backup target are required")
	}
	return nil
}

// TargetRemoveOut says what removing left behind.
type TargetRemoveOut struct {
	ID          int64 `json:"id"`
	Unreachable int   `json:"unreachable" doc:"copies ServerDock can no longer read; none of them was deleted"`
}

// targetRemove forgets a target's secret. The row stays, so that old copies still say where
// they are, and no copy is deleted.
func (d *Deps) targetRemove(ctx context.Context, in TargetRemoveIn) (TargetRemoveOut, error) {
	out := TargetRemoveOut{ID: in.ID}
	now := d.Now().UTC().Format(timeLayout)
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		l, err := rows(ctx, tx, `removed_at IS NULL`)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(l, func(r row) bool { return r.ID == in.ID && r.Name == in.Name })
		if i < 0 {
			return actions.NotFound("there is no backup target %d named %q", in.ID, in.Name)
		}
		var named, running int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM databases WHERE target_id = ?) + (SELECT count(*) FROM volume_schedules WHERE target_id = ?),
			(SELECT count(*) FROM backups WHERE target_id = ? AND state = 'running') + (SELECT count(*) FROM volume_backups WHERE target_id = ? AND state = 'running')
			+ (SELECT count(*) FROM restores r JOIN backups b ON b.id = r.backup_id WHERE b.target_id = ? AND r.state = 'running')`,
			in.ID, in.ID, in.ID, in.ID, in.ID).Scan(&named, &running); err != nil {
			return err
		}
		switch {
		case named > 0:
			return actions.Conflict("%d databases or volumes use %q: give them another target first", named, in.Name)
		case running > 0:
			return actions.Conflict("a backup or restore is using %q now", in.Name)
		case l[i].Default && len(l) > 1:
			return actions.Conflict("%q is the default target: choose another one first", in.Name)
		case l[i].StateArchives:
			return actions.Conflict("state archives go to %q: choose another target for them, or none, first", in.Name)
		}
		if err := tx.QueryRowContext(ctx, copiesQuery, in.ID, in.ID).Scan(&out.Unreachable); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE backup_targets SET removed_at = ?, updated_at = ?, secret = NULL, is_default = 0, state_archives = 0 WHERE id = ?`, now, now, in.ID)
		return err
	})
	return out, err
}

// ---- probing and testing ----

// ProbeIn is the input of backups.target_probe_host.
type ProbeIn struct {
	Host         string `json:"host"`
	Port         int    `json:"port,omitempty" doc:"default 22"`
	AllowPrivate bool   `json:"allow_private,omitempty"`
}

// Validate implements actions.Validator.
func (in ProbeIn) Validate() error { return checkHost(in.Host, in.Port) }

// ProbeOut is the server's host key, to compare with the one the provider publishes.
type ProbeOut struct {
	KeyType     string `json:"key_type"`
	Fingerprint string `json:"fingerprint" doc:"SHA-256, as ssh-keygen -l shows it"`
	HostKey     string `json:"host_key" doc:"give this to backups.target_set to pin it"`
}

// probesPerMinute limits the probe, which can reach any address the dialer allows.
const probesPerMinute = 6

type probeGate struct {
	mu   sync.Mutex
	last []time.Time // pruned on use: no timer
}

func (g *probeGate) take(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.last = slices.DeleteFunc(g.last, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(g.last) >= probesPerMinute {
		return false
	}
	g.last = append(g.last, now)
	return true
}

func (d *Deps) probeHost(ctx context.Context, in ProbeIn) (ProbeOut, error) {
	if !d.probes.take(d.Now()) {
		return ProbeOut{}, actions.RateLimited("host key checks are limited to %d a minute; try again in a moment", probesPerMinute)
	}
	if d.S3Dial == nil {
		return ProbeOut{}, actions.Unavailable("SFTP targets are not available on this server")
	}
	port := in.Port
	if port == 0 {
		port = 22
	}
	k, err := targets.Probe(ctx, d.S3Dial(in.AllowPrivate), in.Host, port)
	if err != nil {
		return ProbeOut{}, actions.Conflict("%v", err)
	}
	return ProbeOut{KeyType: k.Type(), Fingerprint: ssh.FingerprintSHA256(k), HostKey: targets.HostKeyText(k)}, nil
}

// TargetTestIn is the input of backups.target_test.
type TargetTestIn struct {
	ID int64 `json:"id,omitempty" doc:"a saved target; left out: the S3 target"`
}

// Validate implements actions.Validator.
func (in TargetTestIn) Validate() error {
	if in.ID < 0 {
		return errors.New("id: a backup target")
	}
	return nil
}

// TestOut is the output of backups.target_test.
type TestOut struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

const testBody = "ServerDock connection test; safe to delete.\n"

// targetTest writes, reads back and deletes a small object.
func (d *Deps) targetTest(ctx context.Context, in TargetTestIn) (TestOut, error) {
	var t target
	var err error
	if in.ID > 0 {
		t, err = d.targetWhere(ctx, fmt.Sprintf("there is no backup target %d", in.ID), `id = ? AND removed_at IS NULL`, in.ID)
	} else {
		r, ok, rerr := d.legacyRow(ctx)
		if rerr != nil || !ok {
			return TestOut{}, cmpErr(rerr, actions.Conflict("no S3 target is saved yet"))
		}
		t, err = d.open(r)
	}
	if err != nil {
		return TestOut{}, err
	}
	if err := d.ensurePlaced(ctx, &t); err != nil {
		return TestOut{OK: false, Message: d.clean(err, t.secret())}, nil
	}
	s, err := d.openTarget(t)
	if err != nil {
		return TestOut{OK: false, Message: err.Error()}, nil
	}
	defer s.Close()
	var b [8]byte
	_, _ = rand.Read(b[:])
	key := t.Prefix + "serverdock-test-" + hex.EncodeToString(b[:])
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	failed := func(what string, err error) (TestOut, error) {
		return TestOut{OK: false, Message: what + ": " + d.clean(err, t.secret())}, nil
	}
	if err := putObject(tctx, s, key, []byte(testBody)); err != nil {
		return failed("Writing a test object failed", err)
	}
	if r, _, err := s.GetObject(tctx, key); err != nil {
		_ = s.DeleteObject(tctx, key)
		return failed("Reading the test object back failed", err)
	} else {
		r.Close()
	}
	if err := s.DeleteObject(tctx, key); err != nil {
		return failed("Deleting the test object failed (retention needs delete)", err)
	}
	return TestOut{OK: true, Message: "Connected: a test object was written, read back and deleted."}, nil
}

// putObject writes a small object: S3 in one request, the others as any upload.
func putObject(ctx context.Context, s stream.Target, key string, body []byte) error {
	if one, ok := s.(interface {
		PutObject(context.Context, string, []byte) error
	}); ok {
		return one.PutObject(ctx, key, body)
	}
	up, err := s.NewUpload(ctx, key)
	if err != nil {
		return err
	}
	if _, err = up.Write(body); err == nil {
		err = up.Close()
	}
	if err != nil {
		up.Abort()
	}
	return err
}

// registerTargets registers the target actions and moves the target of an earlier version.
func registerTargets(r *actions.Registry, d *Deps) {
	if err := d.firstStart(context.Background()); err != nil {
		d.Log.Warn("the saved S3 target could not be moved; backups wait and the next start tries again", "err", err.Error())
	}
	one := func(id int64) string {
		if id == 0 {
			return "backup_target"
		}
		return "backup_target:" + strconv.FormatInt(id, 10)
	}
	actions.Register(r, actions.Def[actions.None, TargetOut]{
		Name: "backups.target_get", Summary: "The S3 target backups go to: endpoint, region, bucket, folder, access key and whether a secret key is stored (never the key).",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (TargetOut, error) { return d.targetGet(ctx) },
	})
	actions.Register(r, actions.Def[actions.None, TargetsOut]{
		Name: "backups.targets", Summary: "The backup targets (S3, a folder on this server, SFTP): place, which is the default, which takes the state archives, how many copies each holds and why one cannot be used. Never a secret.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (TargetsOut, error) {
			return d.targetList(ctx)
		},
	})
	actions.Register(r, actions.Def[TargetSetIn, TargetOut]{
		Name: "backups.target_set", Summary: "Add or change a backup target: S3, a folder on this server, or SFTP with its pinned host key. Secrets are sealed with the master key and never returned. A server must have a public address unless allow_private says otherwise (audited), never loopback or link-local. Once copies are kept there, only the credentials can change. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in TargetSetIn) string { return one(in.ID) },
		AuditExtra: func(in TargetSetIn) map[string]any {
			return map[string]any{"kind": in.Kind, "host": in.Host, "port": in.Port, "allow_private": in.AllowPrivate, "allow_http": in.AllowHTTP}
		},
		Execute: func(ctx context.Context, _ actions.Call, in TargetSetIn) (TargetOut, error) {
			return d.targetSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[TargetDefaultIn, TargetsOut]{
		Name: "backups.target_default", Summary: "Choose the default backup target, or where ServerDock's own state archives go. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in TargetDefaultIn) string { return one(in.ID) },
		Execute: func(ctx context.Context, _ actions.Call, in TargetDefaultIn) (TargetsOut, error) {
			return d.targetDefault(ctx, in)
		},
	})
	actions.Register(r, actions.Def[TargetUseIn, TargetUseOut]{
		Name: "backups.target_use", Summary: "Choose the target a database's new backups go to, or 0 to follow the default. Copies already made stay where they are. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in TargetUseIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in TargetUseIn) (TargetUseOut, error) {
			return d.targetUse(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ProbeIn, ProbeOut]{
		Name: "backups.target_probe_host", Summary: "Read the host key of an SFTP server and hang up before any sign-in, so it can be compared with the one the provider publishes before it is pinned. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in ProbeIn) string { return "sftp:" + in.Host },
		AuditExtra: func(in ProbeIn) map[string]any {
			return map[string]any{"host": in.Host, "port": in.Port, "allow_private": in.AllowPrivate}
		},
		Execute: func(ctx context.Context, _ actions.Call, in ProbeIn) (ProbeOut, error) { return d.probeHost(ctx, in) },
	})
	actions.Register(r, actions.Def[TargetRemoveIn, TargetRemoveOut]{
		Name: "backups.target_remove", Summary: "Remove a backup target and forget its credentials. No copy is deleted; the ones there can no longer be restored from ServerDock. Destructive: needs fresh two-factor confirmation and the target's name as Confirm; API tokens and MCP are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in TargetRemoveIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in TargetRemoveIn) (TargetRemoveOut, error) {
			return d.targetRemove(ctx, in)
		},
	})
	actions.Register(r, actions.Def[TargetTestIn, TestOut]{
		Name: "backups.target_test", Summary: "Test a saved backup target: write a small object, read it back and delete it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in TargetTestIn) string { return one(in.ID) },
		Execute: func(ctx context.Context, _ actions.Call, in TargetTestIn) (TestOut, error) {
			return d.targetTest(ctx, in)
		},
	})
}

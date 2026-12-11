package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
)

// The S3 target (plan 0008 D19): one per install. The secret key is sealed with the
// master key (AAD targetAAD) and never returned.

const targetAAD = "backup_target/secret"

var (
	regionRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`) })
	bucketRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`) })
	prefixRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]{0,62}/){0,4}$`) })
	akRe     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9+/=._-]{3,128}$`) })
)

// TargetOut is the target as backups.target_get shows it.
type TargetOut struct {
	Configured   bool   `json:"configured"`
	Endpoint     string `json:"endpoint,omitempty"`
	Region       string `json:"region,omitempty"`
	Bucket       string `json:"bucket,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
	AccessKey    string `json:"access_key,omitempty"`
	HasSecret    bool   `json:"has_secret" doc:"whether a secret key is stored (it is never returned)"`
	PathStyle    bool   `json:"path_style"`
	AllowHTTP    bool   `json:"allow_http"`
	AllowPrivate bool   `json:"allow_private"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

// TargetSetIn is the input of backups.target_set.
type TargetSetIn struct {
	Endpoint     string `json:"endpoint" doc:"https://host[:port] of the S3 service (for example https://s3.eu-central-1.amazonaws.com or a MinIO address)"`
	Region       string `json:"region" doc:"the bucket's region (MinIO: us-east-1)"`
	Bucket       string `json:"bucket"`
	Prefix       string `json:"prefix,omitempty" doc:"a folder in the bucket, ending in / (for example servers/web1/)"`
	AccessKey    string `json:"access_key"`
	SecretKey    string `json:"secret_key,omitempty" sd:"secret" doc:"sealed with the master key and never returned; omit with keep_secret to keep the stored one"`
	KeepSecret   bool   `json:"keep_secret,omitempty"`
	PathStyle    bool   `json:"path_style,omitempty" doc:"https://host/bucket/key addressing (MinIO and most non-AWS services need it)"`
	AllowHTTP    bool   `json:"allow_http,omitempty" doc:"allow a plain-http endpoint (only for a local or LAN test service: the keys and backups would cross the network unencrypted at the transport level)"`
	AllowPrivate bool   `json:"allow_private,omitempty" doc:"allow the endpoint to resolve to a private address (a MinIO on your LAN, or on this host through its Docker bridge or LAN address); loopback (127.0.0.1, localhost, ::1) and link-local addresses are refused even then; audited"`
}

// Validate implements actions.Validator.
func (in TargetSetIn) Validate() error {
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

// endpointNotLoopback refuses an endpoint whose host is a loopback, link-local or
// unspecified address, or localhost: the S3 dialer never connects to those (allow_private
// or not), so saving one would only fail later at the test or the first backup. A name
// that resolves to loopback is still refused at dial time.
func endpointNotLoopback(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil // NewS3 judged the shape already
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	bad := h == "localhost" || strings.HasSuffix(h, ".localhost")
	if a, err := netip.ParseAddr(h); err == nil {
		a = a.WithZone("").Unmap()
		bad = a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified()
	}
	if bad {
		return errors.New("endpoint: ServerDock never connects to a loopback or link-local address (127.0.0.1, localhost, ::1, 169.254.x.x). For a MinIO on this server, use its Docker bridge address (for example http://172.17.0.1:9000) or this server's LAN address, with allow_private")
	}
	return nil
}

// target is the stored target with its secret opened.
type target struct {
	agentops.S3Target
	Prefix string
}

func (d *Deps) loadTarget(ctx context.Context) (target, bool, error) {
	var t target
	var ct []byte
	var ps, ah, ap int
	err := d.DB.R.QueryRowContext(ctx, `SELECT endpoint, region, bucket, prefix, access_key, secret, path_style, allow_http, allow_private FROM backup_target WHERE id = 1`).
		Scan(&t.Endpoint, &t.Region, &t.Bucket, &t.Prefix, &t.AccessKey, &ct, &ps, &ah, &ap)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	if err != nil {
		return t, false, err
	}
	if d.Box == nil {
		return t, true, actions.Unavailable("the S3 secret key cannot be read: the master key is not loaded")
	}
	pt, err := d.Box.Open(targetAAD, ct)
	if err != nil {
		return t, true, actions.Unavailable("the S3 secret key cannot be read with this master key; save the target again")
	}
	t.SecretKey, t.PathStyle, t.AllowHTTP, t.AllowPrivate = string(pt), ps == 1, ah == 1, ap == 1
	return t, true, nil
}

func (d *Deps) targetGet(ctx context.Context) (TargetOut, error) {
	var o TargetOut
	var ps, ah, ap int
	var has bool
	err := d.DB.R.QueryRowContext(ctx, `SELECT endpoint, region, bucket, prefix, access_key, secret IS NOT NULL, path_style, allow_http, allow_private, updated_at FROM backup_target WHERE id = 1`).
		Scan(&o.Endpoint, &o.Region, &o.Bucket, &o.Prefix, &o.AccessKey, &has, &ps, &ah, &ap, &o.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TargetOut{}, nil
	}
	if err != nil {
		return o, err
	}
	o.Configured, o.HasSecret, o.PathStyle, o.AllowHTTP, o.AllowPrivate = true, has, ps == 1, ah == 1, ap == 1
	return o, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (d *Deps) targetSet(ctx context.Context, in TargetSetIn) (TargetOut, error) {
	if d.Box == nil {
		return TargetOut{}, actions.Unavailable("the master key is not loaded, so the secret key cannot be sealed")
	}
	var sealed []byte
	if !in.KeepSecret {
		ct, err := d.Box.Seal(targetAAD, []byte(in.SecretKey))
		if err != nil {
			return TargetOut{}, err
		}
		sealed = ct
	}
	now := d.Now().UTC().Format(timeLayout)
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if in.KeepSecret {
			if err := tx.QueryRowContext(ctx, `SELECT secret FROM backup_target WHERE id = 1`).Scan(&sealed); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return actions.InvalidInput("keep_secret: no secret key is stored yet")
				}
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO backup_target(id, endpoint, region, bucket, prefix, access_key, secret, path_style, allow_http, allow_private, updated_at)
			VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET endpoint = excluded.endpoint, region = excluded.region, bucket = excluded.bucket,
			prefix = excluded.prefix, access_key = excluded.access_key, secret = excluded.secret, path_style = excluded.path_style, allow_http = excluded.allow_http,
			allow_private = excluded.allow_private, updated_at = excluded.updated_at`,
			strings.TrimRight(in.Endpoint, "/"), in.Region, in.Bucket, in.Prefix, in.AccessKey, sealed, b2i(in.PathStyle), b2i(in.AllowHTTP), b2i(in.AllowPrivate), now)
		return err
	})
	if err != nil {
		return TargetOut{}, err
	}
	return d.targetGet(ctx)
}

// TestOut is the output of backups.target_test.
type TestOut struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// targetTest writes, reads back and deletes a small object.
func (d *Deps) targetTest(ctx context.Context) (TestOut, error) {
	t, ok, err := d.loadTarget(ctx)
	if err != nil {
		return TestOut{}, err
	}
	if !ok {
		return TestOut{}, actions.Conflict("no S3 target is saved yet")
	}
	if d.S3Dial == nil {
		return TestOut{}, actions.Unavailable("backups to S3 are not available on this server")
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, d.S3Dial(t.AllowPrivate))
	if err != nil {
		return TestOut{OK: false, Message: err.Error()}, nil
	}
	defer s.Close()
	var b [8]byte
	_, _ = rand.Read(b[:])
	key := t.Prefix + "serverdock-test-" + hex.EncodeToString(b[:])
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.PutObject(tctx, key, []byte("ServerDock connection test; safe to delete.\n")); err != nil {
		return TestOut{OK: false, Message: "Writing a test object failed: " + d.clean(err, t.SecretKey)}, nil
	}
	if r, _, err := s.GetObject(tctx, key); err != nil {
		_ = s.DeleteObject(tctx, key)
		return TestOut{OK: false, Message: "Reading the test object back failed: " + d.clean(err, t.SecretKey)}, nil
	} else {
		r.Close()
	}
	if err := s.DeleteObject(tctx, key); err != nil {
		return TestOut{OK: false, Message: "Deleting the test object failed (retention needs delete): " + d.clean(err, t.SecretKey)}, nil
	}
	return TestOut{OK: true, Message: "Connected: a test object was written, read back and deleted."}, nil
}

package backup

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// TargetInfo names the saved S3 target without its secret: what ServerDock's own state
// backups record per copy, so a changed target is noticed (plan 0020 D9).
type TargetInfo struct {
	Endpoint string
	Bucket   string
	Prefix   string
}

// TargetInfo returns the target's identity, and false when none is saved. It never
// opens the secret.
func (d *Deps) TargetInfo(ctx context.Context) (TargetInfo, bool, error) {
	o, err := d.targetGet(ctx)
	if err != nil || !o.Configured {
		return TargetInfo{}, false, err
	}
	return TargetInfo{Endpoint: o.Endpoint, Bucket: o.Bucket, Prefix: o.Prefix}, true, nil
}

// Offsite is an S3 client for the saved target, for ServerDock's own state archives.
type Offsite struct {
	*stream.S3
	Info TargetInfo
	// Scrub removes the target's secret and access key from an error's text.
	Scrub func(error) string
}

// OpenOffsite opens the saved target with the outbound dialer of database backups (the
// secret is opened in memory only). ok is false when no target is saved.
func (d *Deps) OpenOffsite(ctx context.Context) (*Offsite, bool, error) {
	if d.S3Dial == nil {
		return nil, false, errors.New("S3 is not available on this server")
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return nil, false, err
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, d.S3Dial(t.AllowPrivate))
	if err != nil {
		return nil, true, err
	}
	rd := redact.New(t.SecretKey, t.AccessKey)
	return &Offsite{S3: s, Info: TargetInfo{Endpoint: t.Endpoint, Bucket: t.Bucket, Prefix: t.Prefix}, Scrub: rd.Err}, true, nil
}

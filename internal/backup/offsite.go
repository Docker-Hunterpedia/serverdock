package backup

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// TargetInfo names the target of ServerDock's own state archives without its secret: what
// is recorded per copy, so that a changed target is noticed (plan 0020 D9). Only an S3
// target has a bucket and a prefix; for SFTP the endpoint is the whole place.
type TargetInfo struct {
	Endpoint string
	Bucket   string
	Prefix   string
	// ThisServer: the address is one of this server's own, so a copy there is not off-site.
	ThisServer bool
}

func (r row) info() TargetInfo {
	if r.Kind == agentops.TargetSFTP {
		return TargetInfo{Endpoint: fmt.Sprintf("sftp://%s@%s:%d/%s", r.Set.User, r.Set.Host, r.Set.Port, path.Join(r.Set.Folder, ".")), ThisServer: r.Set.ThisServer}
	}
	return TargetInfo{Endpoint: r.Set.Endpoint, Bucket: r.Set.Bucket, Prefix: r.Set.Prefix, ThisServer: r.Set.ThisServer}
}

// TargetInfo returns the identity of the state archives' target, and false when none is
// chosen. It never opens the secret.
func (d *Deps) TargetInfo(ctx context.Context) (TargetInfo, bool, error) {
	r, ok, err := d.row(ctx, `state_archives = 1`)
	if err != nil || !ok {
		return TargetInfo{}, false, err
	}
	return r.info(), true, nil
}

// Offsite is the state archives' target, opened.
type Offsite struct {
	stream.Target
	Info TargetInfo
	// Scrub removes the target's secret and access key from an error's text.
	Scrub func(error) string
}

// OpenOffsite opens it (the secret in memory only). ok is false when no target is chosen.
func (d *Deps) OpenOffsite(ctx context.Context) (*Offsite, bool, error) {
	r, ok, err := d.row(ctx, `state_archives = 1`)
	if err != nil || !ok {
		if err == nil && d.waiting(ctx) != "" {
			err = errors.New(WaitingForKey) //nolint:staticcheck // the sentence a person reads
		}
		return nil, false, err
	}
	t, err := d.open(r)
	if err != nil {
		return nil, true, err
	}
	if err := d.ensurePlaced(ctx, &t); err != nil {
		return nil, true, err
	}
	s, err := d.openTarget(t)
	if err != nil {
		return nil, true, err
	}
	rd := redact.New(t.secret(), r.Set.AccessKey)
	return &Offsite{Target: s, Info: r.info(), Scrub: rd.Err}, true, nil
}

package backup

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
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

// OpenTarget opens a target by its id, or the default one for id 0, for a copy that does not
// belong to a database (volume copies, plan 0042). estimate is the size the next upload is
// expected to have, 0 when nothing is written: a local folder without room for it is refused,
// and an S3 target takes its part size from it. The refusal is written for the caller.
func (d *Deps) OpenTarget(ctx context.Context, id, estimate int64) (*Offsite, int64, error) {
	var t target
	var err error
	if id > 0 {
		t, err = d.targetByID(ctx, id)
	} else {
		t, err = d.targetWhere(ctx, noTarget, `removed_at IS NULL AND is_default = 1`)
	}
	if err != nil {
		return nil, 0, err
	}
	if err := d.ensurePlaced(ctx, &t); err != nil {
		return nil, 0, errors.New(d.clean(err, t.secret()))
	}
	if estimate > 0 && t.Args.Local != nil {
		free, ferr := targets.FreeBytes(ctx, t.Args.Local.Dir)
		if ferr == nil && free < uint64(estimate)+policy.MinFreeBytes {
			return nil, 0, actions.Conflict("the disk of %q has too little free space for one more copy", t.Name)
		}
	}
	s, err := d.openTarget(t)
	if err != nil {
		return nil, 0, errors.New(d.clean(err, t.secret()))
	}
	stream.Expect(s, estimate)
	rd := redact.New(t.secret())
	return &Offsite{Target: s, Info: TargetInfo{Prefix: t.Prefix}, Scrub: rd.Err}, t.ID, nil
}

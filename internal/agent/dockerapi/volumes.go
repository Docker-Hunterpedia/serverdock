package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// VolumeInfo is a volume as ServerDock sees it. Only the fields an ownership
// and settings check needs are kept; the mountpoint is never read.
type VolumeInfo struct {
	Name   string
	Driver string
	// Labels holds only the serverdock.* labels (see ourLabels); LabelsDropped says
	// when one was not kept, and an ownership check must then refuse the volume.
	Labels        map[string]string
	LabelsDropped bool
	// HasOptions is true when the volume was created with driver options.
	HasOptions bool
	// Mountpoint is the volume's folder on the host.
	Mountpoint string
}

// VolumeCreate creates a named volume with the local driver, no driver options
// and the given labels. Docker answers 201 for a volume that already exists with
// the same driver, so the call is idempotent; callers VolumeInspect the result to
// check the existing volume is theirs. A name that exists with another driver is
// ErrConflict. Labels are required: an unlabelled volume has no owner.
func (c *Client) VolumeCreate(ctx context.Context, name string, labels map[string]string) (VolumeInfo, error) {
	if !isName(name, 128) {
		return VolumeInfo{}, errors.New("dockerapi: invalid volume name")
	}
	if len(labels) == 0 {
		return VolumeInfo{}, errors.New("dockerapi: a volume needs ownership labels")
	}
	body, _ := json.Marshal(struct {
		Name   string            `json:"Name"`
		Driver string            `json:"Driver"`
		Labels map[string]string `json:"Labels"`
	}{name, "local", labels})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/volumes/create", body)
	if err != nil {
		return VolumeInfo{}, err
	}
	if err := statusErr("volume create", st, resp, http.StatusCreated); err != nil {
		return VolumeInfo{}, err
	}
	return decodeVolume("volume create", name, resp)
}

// VolumeInspect inspects a volume by exact name. A missing volume is ErrNotFound.
func (c *Client) VolumeInspect(ctx context.Context, name string) (VolumeInfo, error) {
	if !isName(name, 128) {
		return VolumeInfo{}, errors.New("dockerapi: invalid volume name")
	}
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/volumes/"+url.PathEscape(name), nil)
	if err != nil {
		return VolumeInfo{}, err
	}
	if err := statusErr("volume inspect", st, body, http.StatusOK); err != nil {
		return VolumeInfo{}, err
	}
	return decodeVolume("volume inspect", name, body)
}

func decodeVolume(op, name string, body []byte) (VolumeInfo, error) {
	var r struct {
		Name, Driver, Mountpoint string
		Labels, Options          map[string]string
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return VolumeInfo{}, fmt.Errorf("dockerapi: %s: %w", op, err)
	}
	if r.Name != name {
		return VolumeInfo{}, fmt.Errorf("dockerapi: %s: the daemon answered for another volume", op)
	}
	labels, dropped := ourLabels(r.Labels)
	return VolumeInfo{Name: r.Name, Driver: agent.CleanText(r.Driver, 32), Labels: labels, LabelsDropped: dropped, HasOptions: len(r.Options) > 0, Mountpoint: r.Mountpoint}, nil
}

// VolumeRemoveTimeout bounds VolumeRemove. A big volume can take minutes to
// delete (the local driver removes its files), so it does not use the 30 s
// short timeout. When it fires the outcome is UNKNOWN, not "kept": the caller
// inspects again and treats a missing volume as removed.
const VolumeRemoveTimeout = 5 * time.Minute

// VolumeRemove removes a volume and never forces. A volume in use is
// ErrConflict; a missing one is ErrNotFound. The caller has already inspected the
// volume and checked that it is ServerDock's own and belongs to the service.
func (c *Client) VolumeRemove(ctx context.Context, name string) error {
	if !isName(name, 128) {
		return errors.New("dockerapi: invalid volume name")
	}
	st, body, err := c.call(ctx, c.volRemove, http.MethodDelete, "/volumes/"+url.PathEscape(name)+"?force=0", nil)
	if err != nil {
		return err
	}
	return statusErr("volume remove", st, body, http.StatusNoContent)
}

package dockerapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Plan 0044, D: the reads behind adopting a container that ServerDock did not make. Every
// request is a fixed path with a checked id or name, and nothing here changes anything.
// The answers hold environment values: they never leave the agent.

const (
	// AdoptMaxContainers bounds the list of all containers that sharing is checked against:
	// with more, the check cannot be complete, so it fails.
	AdoptMaxContainers = 2000
	adoptMaxChanges    = 10000
)

// ErrTooMany is a list too long to be judged in full.
var ErrTooMany = errors.New("dockerapi: too many containers")

// AdoptInspect is a container's whole inspect answer, as Docker sent it.
func (c *Client) AdoptInspect(ctx context.Context, id string) ([]byte, error) {
	if !isHex64(id) {
		return nil, errors.New("dockerapi: invalid container id")
	}
	return c.inspectBody(ctx, "container inspect", "/containers/"+id+"/json")
}

// AdoptImage is the configuration of an image, by id.
func (c *Client) AdoptImage(ctx context.Context, id string) ([]byte, error) {
	if !isImageID(id) {
		return nil, errors.New("dockerapi: invalid image id")
	}
	return c.inspectBody(ctx, "image inspect", "/images/"+id+"/json")
}

// AdoptMount is one mount of a container of the list.
type AdoptMount struct {
	Type, Name, Source, Destination string
	RW                              bool
}

// AdoptPeer is one container of the list: what sharing and reachability are judged from.
type AdoptPeer struct {
	ID       string `json:"Id"`
	Names    []string
	Mounts   []AdoptMount
	Labels   map[string]string
	State    string
	Settings struct {
		Networks map[string]struct{}
	} `json:"NetworkSettings"`
}

// AdoptPeers lists every container, stopped ones too, with its mounts and networks.
func (c *Client) AdoptPeers(ctx context.Context) ([]AdoptPeer, error) {
	var out []AdoptPeer
	err := c.streamList(ctx, "/containers/json?all=1", func(dec *json.Decoder) error {
		return streamArray(dec, func() error {
			var p AdoptPeer
			if err := dec.Decode(&p); err != nil {
				return err
			}
			if len(out) >= AdoptMaxContainers {
				return ErrTooMany
			}
			out = append(out, p)
			return nil
		})
	})
	return out, err
}

// AdoptVolume is what a volume is made of.
type AdoptVolume struct {
	Driver  string
	Options map[string]string
	Labels  map[string]string
}

// AdoptVolume inspects a volume by exact name.
func (c *Client) AdoptVolume(ctx context.Context, name string) (AdoptVolume, error) {
	var v AdoptVolume
	if !isName(name, 255) {
		return v, errors.New("dockerapi: invalid volume name")
	}
	body, err := c.inspectBody(ctx, "volume inspect", "/volumes/"+url.PathEscape(name))
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return v, errors.New("dockerapi: volume inspect: bad answer")
	}
	return v, nil
}

// AdoptDefaults are the daemon's own defaults, which a container has without asking.
type AdoptDefaults struct {
	LoggingDriver, DefaultRuntime, CgroupVersion, DockerRootDir string
}

// AdoptDefaults reads them from /info.
func (c *Client) AdoptDefaults(ctx context.Context) (AdoptDefaults, error) {
	var d AdoptDefaults
	body, err := c.inspectBody(ctx, "info", "/info")
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(body, &d); err != nil {
		return d, errors.New("dockerapi: info: bad answer")
	}
	return d, nil
}

// AdoptChanges lists the paths a container changed in its own file system, mounts excluded by
// Docker but for their mount points. truncated: there are more than are listed.
func (c *Client) AdoptChanges(ctx context.Context, id string) (paths []string, truncated bool, err error) {
	if !isHex64(id) {
		return nil, false, errors.New("dockerapi: invalid container id")
	}
	cctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	resp, err := c.streamWith(cctx, http.MethodGet, "/containers/"+id+"/changes", nil, nil, nil)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	full := errors.New("full")
	dec := json.NewDecoder(io.LimitReader(resp.Body, invMaxBody))
	err = streamArray(dec, func() error {
		var e struct{ Path string }
		if err := dec.Decode(&e); err != nil {
			return err
		}
		if len(paths) >= adoptMaxChanges {
			return full
		}
		paths = append(paths, strings.TrimSuffix(e.Path, "/"))
		return nil
	})
	switch {
	case errors.Is(err, full):
		return paths, true, nil
	case err != nil:
		return nil, false, fmt.Errorf("dockerapi: container changes: %w", err)
	}
	return paths, false, nil
}

// The two changes an adoption makes to a foreign container besides stopping and starting it,
// and the stat that comes with a copy. Nothing here removes or renames anything.

// SetRestartPolicy changes a container's restart policy (POST /containers/{id}/update).
func (c *Client) SetRestartPolicy(ctx context.Context, id, name string, maxRetries int) error {
	switch name {
	case "no", "always", "unless-stopped", "on-failure":
	default:
		return errors.New("dockerapi: invalid restart policy")
	}
	if !isHex64(id) || maxRetries < 0 || (maxRetries > 0 && name != "on-failure") {
		return errors.New("dockerapi: invalid container id or retry count")
	}
	body, err := json.Marshal(map[string]any{"RestartPolicy": map[string]any{"Name": name, "MaximumRetryCount": maxRetries}})
	if err != nil {
		return err
	}
	st, answer, err := c.call(ctx, c.short, http.MethodPost, "/containers/"+id+"/update", body)
	if err != nil {
		return err
	}
	return statusErr("container update", st, answer, http.StatusOK)
}

// ArchiveStat is what Docker says about the path an archive was read from.
type ArchiveStat struct {
	Name  string      `json:"name"`
	Size  int64       `json:"size"`
	Mode  fs.FileMode `json:"mode"`
	Mtime time.Time   `json:"mtime"`
}

// ArchiveGetStat is ArchiveGet with Docker's stat of the path.
func (c *Client) ArchiveGetStat(ctx context.Context, id, path string) (io.ReadCloser, ArchiveStat, error) {
	var st ArchiveStat
	if !ValidFullID(id) || !strings.HasPrefix(path, "/") {
		return nil, st, errors.New("dockerapi: invalid container id or path")
	}
	resp, err := c.stream(ctx, http.MethodGet, "/containers/"+id+"/archive?"+url.Values{"path": {path}}.Encode(), nil)
	if err != nil {
		return nil, st, err
	}
	raw, err := base64.StdEncoding.DecodeString(resp.Header.Get("X-Docker-Container-Path-Stat"))
	if err != nil || json.Unmarshal(raw, &st) != nil {
		resp.Body.Close()
		return nil, st, errors.New("dockerapi: archive: no stat of the path")
	}
	return resp.Body, st, nil
}

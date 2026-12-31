package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// old_values (plan 0056 D10): the variables, commands and mounts of apps of another panel,
// read from the containers that run now. It is adopt_read with the judge's option for Swarm,
// and it refuses an app that is not the one the look showed: id, creation time and image
// are compared, and a service's version. The values are secrets: they go back to the control plane, which seals them
// at once, and are never logged.

// OldRef names one old app as the look showed it.
type OldRef struct {
	Kind    string `json:"kind"`    // service or container
	ID      string `json:"id"`      // the service's or the container's
	Created string `json:"created"` // dockerapi.NormTime
	Image   string `json:"image"`
	Version uint64 `json:"version,omitempty"` // a service's
}

// OldValuesArgs is the input of old_values.
type OldValuesArgs struct {
	Apps []OldRef `json:"apps"`
}

// The kinds of an old app.
const (
	oldService   = "service"
	oldContainer = "container"
)

const (
	changedSinceLook = "this app changed since it was looked at: look again"
	oldNotRunning    = "it runs no container, so its values cannot be read"
	oldNoValue       = "its value cannot be read: type it"
)

// OldHandlers is old_values, for this server's own agent only.
func OldHandlers(d AdoptDeps) map[string]agent.Handler {
	d.moving = true
	return map[string]agent.Handler{agent.OpOldValues: (&adopter{d}).oldValues, agent.OpOldLook: (&adopter{d}).oldLook, agent.OpOldRecords: (&adopter{d}).oldRecords}
}

// found is an old app resolved to the container to read, or the reason there is none.
type found struct {
	ref     AdoptRef
	refused string
	gone    bool
}

func (a *adopter) oldValues(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var in OldValuesArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if len(in.Apps) < 1 || len(in.Apps) > AdoptMaxRead {
		return nil, opErr(agent.CodeInvalid, "1 to %d apps", AdoptMaxRead)
	}
	seen := map[string]bool{}
	for _, r := range in.Apps {
		ok := r.Kind == oldService && dockerapi.ValidSwarmID(r.ID) || r.Kind == oldContainer && isHex(r.ID, 64)
		if !ok || seen[r.ID] || r.Created == "" || r.Image == "" || r.Kind == oldService && r.Version == 0 {
			return nil, opErr(agent.CodeInvalid, "each app needs its kind, full id, creation time, image and (a service) version, once")
		}
		seen[r.ID] = true
	}
	all := make([]found, len(in.Apps))
	chosen := map[string]bool{}
	for i, r := range in.Apps {
		f, err := a.resolveOld(ctx, r)
		if err != nil {
			return nil, a.fail(err)
		}
		all[i] = f
		if f.ref.ID != "" {
			chosen[f.ref.ID] = true
		}
	}
	def, err := a.Docker.AdoptDefaults(ctx)
	if err != nil {
		return nil, a.fail(err)
	}
	peers, err := a.Docker.AdoptPeers(ctx)
	if err != nil {
		return nil, a.fail(err)
	}
	sh, err := a.sources(ctx, peers)
	if err != nil {
		return nil, a.fail(err)
	}
	res := AdoptReadResult{Containers: []AdoptContainer{}, SocketBy: names(socketBy(peers, chosen))}
	for i, f := range all {
		var c AdoptContainer
		if f.refused != "" {
			c = gone(AdoptRef{ID: in.Apps[i].ID}, f.refused)
			c.Gone = f.gone
		} else if c, err = a.one(ctx, f.ref, def, sh, chosen, true); err != nil {
			return nil, a.fail(err)
		}
		unreadable(&c)
		res.Containers = append(res.Containers, c)
	}
	spec, _ := agent.SpecFor(agent.OpOldValues)
	if fits(res, spec) != nil {
		return nil, opErr(agent.CodeConflict, "these apps have too many settings to read at once: choose fewer")
	}
	return res, nil
}

// resolveOld finds the container of an old app and holds it against what the look showed.
func (a *adopter) resolveOld(ctx context.Context, r OldRef) (found, error) {
	changed := found{refused: changedSinceLook, gone: true}
	id := r.ID
	if r.Kind == oldService {
		s, err := a.Docker.ServiceInspect(ctx, r.ID)
		if errors.Is(err, dockerapi.ErrNotFound) {
			return changed, nil
		} else if err != nil {
			return found{}, err
		}
		if s.Created != r.Created || s.Version != r.Version || s.Updating || agent.CleanText(s.Image, 256) != r.Image {
			return changed, nil
		}
		list, err := a.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: []string{"com.docker.swarm.service.id=" + r.ID}})
		if err != nil {
			return found{}, err
		}
		var ids []string
		image := ""
		for _, c := range list {
			if c.State == "running" {
				// Old and new containers side by side: which one is the app cannot be told.
				if image != "" && c.ImageID != image {
					return changed, nil
				}
				image = c.ImageID
				ids = append(ids, c.ID)
			}
		}
		if len(ids) == 0 {
			return found{refused: oldNotRunning}, nil
		}
		slices.Sort(ids)
		id = ids[0]
	}
	body, err := a.Docker.AdoptInspect(ctx, id)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return changed, nil
	} else if err != nil {
		return found{}, err
	}
	in, err := parseInspect(body)
	if err != nil || in.ID != id {
		return found{}, errors.New("adopt: bad inspect answer")
	}
	// The list keeps no foreign label, so the filter's answer is checked on the inspect.
	if r.Kind == oldService && in.labels()["com.docker.swarm.service.id"] != r.ID {
		return changed, nil
	}
	made, err := time.Parse(time.RFC3339Nano, in.Created)
	if err != nil {
		return found{}, errors.New("adopt: bad inspect answer")
	}
	if r.Kind == oldContainer {
		t, _ := dockerapi.NormTime(in.Created)
		if t != r.Created || agent.CleanText(str(in.Config["Image"]), 256) != r.Image {
			return changed, nil
		}
	}
	return found{ref: AdoptRef{ID: id, Created: made.Unix()}}, nil
}

// unreadable takes out a value the old panel did not fill in: its sealed form, or the word
// it shows in place of one. Such a value is typed by the person.
func unreadable(c *AdoptContainer) {
	if c.Raw == nil {
		return
	}
	c.Raw.Env = slices.DeleteFunc(c.Raw.Env, func(v AdoptValue) bool {
		if !strings.HasPrefix(v.Value, "enc:v1:") && v.Value != "[redacted]" {
			return false
		}
		for i := range c.Env {
			if c.Env[i].Name == v.Name {
				c.Env[i].Problem = oldNoValue
			}
		}
		return true
	})
}

// OldValues reads the old apps. The answer is checked again, as adopt_read's is.
func (c *Client) OldValues(ctx context.Context, apps []OldRef) (AdoptReadResult, error) {
	var r AdoptReadResult
	if err := c.call(ctx, agent.OpOldValues, OldValuesArgs{Apps: apps}, &r, nil); err != nil {
		return AdoptReadResult{}, err
	}
	if len(r.Containers) != len(apps) {
		return AdoptReadResult{}, bad(agent.OpOldValues, "number of apps")
	}
	for i := range r.Containers {
		e := &r.Containers[i]
		// A service is answered with its container's id; one that is not read, with its own.
		if (e.ID != apps[i].ID && (apps[i].Kind != oldService || !okID(e.ID))) || (e.ImageID != "" && !okImageID(e.ImageID)) ||
			len(e.Mounts) > adoptMaxMounts || len(e.Env) > adoptMaxEnv || len(e.Hidden) > adoptMaxHidden ||
			len(e.Ports) > adoptMaxNames || len(e.Refused) > 2*adoptMaxNames {
			return AdoptReadResult{}, bad(agent.OpOldValues, "app entry")
		}
		e.Name = agent.CleanText(e.Name, adoptNameLen)
		e.Image = agent.CleanText(e.Image, 256)
	}
	return r, nil
}

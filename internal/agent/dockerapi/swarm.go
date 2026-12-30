package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
)

// Reading a Swarm that somebody else runs (plan 0056). Nothing here changes it.

// ServiceNames lists the names of the Swarm services. A daemon that is not a manager (no
// Swarm, or a worker) has none to list: that is an empty list, not an error.
func (c *Client) ServiceNames(ctx context.Context) ([]string, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/services", nil)
	if err != nil {
		return nil, err
	}
	if st == http.StatusServiceUnavailable {
		return nil, nil
	}
	if err := statusErr("service list", st, body, http.StatusOK); err != nil {
		return nil, err
	}
	var list []struct {
		Spec struct {
			Name string `json:"Name"`
		} `json:"Spec"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, s.Spec.Name)
	}
	sort.Strings(out)
	return out, nil
}

// ValidSwarmID says that id has the shape of a Swarm object's id.
func ValidSwarmID(id string) bool {
	if len(id) != 25 {
		return false
	}
	for i := range len(id) {
		if c := id[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// ServiceRef is what says which Swarm service one is looking at.
type ServiceRef struct {
	ID      string
	Created string // NormTime
	Image   string // as the service's spec names it
	// Version changes with every change of the service; its creation time does not.
	Version uint64
	// Updating says that Swarm has not finished (or has stopped half way through) an
	// update or a rollback: its containers may be old and new.
	Updating bool
}

// ServiceInspect reads one Swarm service. ErrNotFound when it is gone. Its variables are
// not decoded.
func (c *Client) ServiceInspect(ctx context.Context, id string) (ServiceRef, error) {
	if !ValidSwarmID(id) {
		return ServiceRef{}, errors.New("dockerapi: invalid service id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/services/"+id, nil)
	if err != nil {
		return ServiceRef{}, err
	}
	if st == http.StatusNotFound {
		return ServiceRef{}, ErrNotFound
	}
	if err := statusErr("service inspect", st, body, http.StatusOK); err != nil {
		return ServiceRef{}, err
	}
	var s struct {
		ID        string
		CreatedAt string
		Version   struct{ Index uint64 }
		// Absent for a service that was never updated.
		UpdateStatus struct{ State string }
		Spec         struct {
			TaskTemplate struct {
				ContainerSpec struct{ Image string }
			}
		}
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return ServiceRef{}, err
	}
	created, ok := NormTime(s.CreatedAt)
	if !ok || s.ID != id {
		return ServiceRef{}, errors.New("dockerapi: bad service answer")
	}
	state := s.UpdateStatus.State
	return ServiceRef{ID: s.ID, Created: created, Image: s.Spec.TaskTemplate.ContainerSpec.Image,
		Version: s.Version.Index, Updating: state != "" && state != "completed" && state != "rollback_completed"}, nil
}

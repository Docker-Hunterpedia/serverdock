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

// SwarmState is the Swarm state Docker reports ("inactive", "active", ...) and, on a
// manager, the number of nodes.
func (c *Client) SwarmState(ctx context.Context) (state string, nodes int, err error) {
	body, err := c.inspectBody(ctx, "info", "/info")
	if err != nil {
		return "", 0, err
	}
	var i struct {
		Swarm struct {
			LocalNodeState string
			Nodes          int
		}
	}
	if err := json.Unmarshal(body, &i); err != nil {
		return "", 0, errors.New("dockerapi: bad info answer")
	}
	return i.Swarm.LocalNodeState, i.Swarm.Nodes, nil
}

// SwarmService is one Swarm service as the look at another panel needs it. Env holds the
// values of its variables: it stays in the agent.
type SwarmService struct {
	ID      string
	Version struct{ Index uint64 }
	// CreatedAt as Docker sends it.
	CreatedAt string
	Spec      struct {
		Name   string
		Labels map[string]string
		Mode   struct {
			Replicated *struct{ Replicas *uint64 }
			Global     *struct{}
		}
		TaskTemplate struct {
			ContainerSpec struct {
				Image  string
				Labels map[string]string
				Env    []string
				Mounts []struct {
					Type, Source, Target string
					ReadOnly             bool
				}
				CapabilityAdd []string
			}
			Resources struct {
				Limits struct{ MemoryBytes int64 }
			}
			Placement struct{ Constraints []string }
			Networks  []struct{ Target string }
		}
		Networks []struct{ Target string }
	}
	Endpoint struct {
		Ports []struct {
			PublishedPort, TargetPort int
			Protocol                  string
		}
	}
	// ServiceStatus is filled from API 1.41 with status=true.
	ServiceStatus *struct{ RunningTasks, DesiredTasks uint64 }
}

// String keeps the variables' values out of logs and errors.
func (SwarmService) String() string { return "[swarm service]" }

// ServiceList lists the Swarm services with their settings. A daemon that is not a manager
// has none.
func (c *Client) ServiceList(ctx context.Context) ([]SwarmService, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/services?status=true", nil)
	if err != nil {
		return nil, err
	}
	if st == http.StatusServiceUnavailable {
		return nil, nil
	}
	if err := statusErr("service list", st, body, http.StatusOK); err != nil {
		return nil, err
	}
	var list []SwarmService
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, errors.New("dockerapi: bad service list")
	}
	return list, nil
}

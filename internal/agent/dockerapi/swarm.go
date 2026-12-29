package dockerapi

import (
	"context"
	"encoding/json"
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

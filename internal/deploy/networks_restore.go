package deploy

// Networks after a restore of ServerDock (plan 0053 with plan 0054). The restored settings are
// older than the server. While an app runs outside ServerDock, nothing is taken from any
// network by itself: that would cut it from an app or a database it works with. What should be
// applied is said as not applied, so that no page promises a separation that is not there.

import (
	"context"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

const outsideNetworks = "an app runs outside ServerDock since the restore, so no network here is changed by itself: deploy it again or remove it, then press Apply now"

// outsideUp says whether a container of one of the services runs outside ServerDock, and
// which containers of them are outside (stopped or not).
func (n *Nets) outsideUp(ctx context.Context, ops NetOps, services ...int64) (up bool, ids map[string]bool, err error) {
	marks, err := statebackup.ReadMarks(ctx, n.cfg.DB.R)
	if err != nil || marks.Deploy == 0 {
		return false, nil, err
	}
	ctx, cancel := bounded(ctx)
	defer cancel()
	if len(services) == 0 {
		list, err := ops.ContainerList(ctx)
		if err != nil {
			return false, nil, err
		}
		for _, c := range list.Containers {
			if id, err := strconv.ParseInt(c.Labels.Service, 10, 64); err == nil && id > 0 && !c.Unowned {
				services = append(services, id)
			}
		}
	}
	ids = map[string]bool{}
	seen := map[int64]bool{}
	for _, service := range services {
		if seen[service] {
			continue
		}
		seen[service] = true
		cs, err := serviceContainers(ctx, ops, n.cfg.DB.R, service)
		if err != nil {
			return false, nil, err
		}
		for _, c := range cs {
			if c.outside {
				ids[c.id], up = true, up || c.up
			}
		}
	}
	return up, ids, nil
}

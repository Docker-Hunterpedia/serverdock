package deploy

// Networks after a restore of ServerDock (plan 0053 with plan 0054). The restored settings are
// older than the server. While an app runs outside ServerDock, nothing is taken from any
// network by itself: that would cut it from an app or a database it works with. What should be
// applied is said as not applied, so that no page promises a separation that is not there.

import (
	"context"
	"slices"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

const outsideNetworks = "an app runs outside ServerDock since the restore, so no network here is changed by itself: once the last such app is deployed again or removed, also by a member, the networks of the backup apply to every project"

// repairIfRestored starts the repair again after something that can end the hold: an "Apply
// now", or an outside app that was removed or deployed again. The alert goes with it.
func (n *Nets) repairIfRestored(ctx context.Context, server string) {
	if m, err := statebackup.ReadMarks(context.WithoutCancel(ctx), n.cfg.DB.R); err == nil && m.Deploy > 0 {
		n.RepairSoon(server)
	}
}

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

// differing lists which of the services have a container that is not on what is saved, or that
// could not be read. It changes nothing.
func (n *Nets) differing(ctx context.Context, h NetHost, server string, ids []int64) ([]int64, error) {
	m, err := loadNetModel(ctx, n.cfg.DB.R, server)
	if err != nil {
		return nil, err
	}
	want := map[int64]*netService{}
	for _, id := range ids {
		if s := m.services[id]; s != nil && !s.Static {
			want[id] = s
		}
	}
	ctx, cancel := bounded(ctx)
	defer cancel()
	cs, err := containersOf(ctx, h.Ops, want)
	if err != nil {
		return nil, err
	}
	differ := map[int64]bool{}
	for _, c := range cs {
		res, err := apply(ctx, h.Ops, agentops.NetworkApplyArgs{Phase: agentops.PhaseRead, Container: c.id})
		if err != nil || !asSaved(h.Instance, c, res.On) {
			differ[c.service.ID] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id int64) bool { return !differ[id] }), nil
}

// asSaved says whether the networks of ServerDock that a container is on are the saved ones.
func asSaved(instance string, c *netContainer, on []agentops.NetworkOn) bool {
	var have, saved []string
	off := false
	for _, o := range on {
		switch {
		case o.Name == policy.OffNetworkName(instance):
			off = true
		case c.service.NoInternet && !o.Internal:
			return false
		case o.Ours && o.Name != policy.AppNetworkName(instance):
			have = append(have, o.Name)
		}
	}
	for _, j := range c.service.joins(instance, c.main) {
		saved = append(saved, j.Name)
	}
	slices.Sort(have)
	slices.Sort(saved)
	return (c.service.NoInternet || !off) && slices.Equal(have, saved)
}

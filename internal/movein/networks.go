package movein

import (
	"maps"
	"slices"
)

// The networks of old apps turned into ServerDock's (D14, plan 0053). It knows nothing of
// a panel: what a panel adds to every app is given as dropped.

// NetApp is an app with the networks it is on. Stack is its Compose project, or "".
type NetApp struct {
	Name     string
	Stack    string
	Networks []string
}

// Network is one network and the names of its members, sorted.
type Network struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

// NetPlan is what a set of apps needs. Nothing is ever merged: each old network stays one
// network or is not made.
type NetPlan struct {
	// Own are the networks of a stack that keeps some of its services apart.
	Own []Network `json:"own"`
	// Outside are networks with a member beyond one stack: the person makes a shared
	// network or goes on without it.
	Outside []Network `json:"outside"`
	// NoInternet are the apps that are on internal networks only.
	NoInternet []string `json:"no_internet"`
}

// PanelNetworks are what the old panels and Docker itself put an app on: ServerDock's
// proxy needs none of them.
var PanelNetworks = []string{"dokploy-network", "coolify", "bridge", "host", "none", "ingress", "docker_gwbridge"}

// Networks plans the networks of apps. internal names the networks without a way out.
func Networks(apps []NetApp, internal []string, dropped []string) NetPlan {
	p := NetPlan{Own: []Network{}, Outside: []Network{}, NoInternet: []string{}}
	members := map[string][]NetApp{}
	stacks := map[string]int{}
	for _, a := range apps {
		if a.Stack != "" {
			stacks[a.Stack]++
		}
		all := len(a.Networks) > 0
		for _, n := range slices.Compact(slices.Sorted(slices.Values(a.Networks))) {
			all = all && slices.Contains(internal, n)
			if !slices.Contains(dropped, n) {
				members[n] = append(members[n], a)
			}
		}
		if all {
			p.NoInternet = append(p.NoInternet, a.Name)
		}
	}
	// A stack keeps services apart when one of its own networks has not all of them.
	apart := map[string]bool{}
	of := map[string]string{} // a network that belongs to one stack
	for n, list := range members {
		stack := list[0].Stack
		if stack == "" || slices.ContainsFunc(list, func(a NetApp) bool { return a.Stack != stack }) {
			continue
		}
		of[n] = stack
		if len(list) < stacks[stack] {
			apart[stack] = true
		}
	}
	for _, n := range slices.Sorted(maps.Keys(members)) {
		var names []string
		for _, a := range members[n] {
			names = append(names, a.Name)
		}
		slices.Sort(names)
		net := Network{Name: n, Members: names}
		switch stack, own := of[n]; {
		case own && apart[stack]:
			p.Own = append(p.Own, net)
		case own:
			// The stack's services all see each other, as in a project.
		default:
			p.Outside = append(p.Outside, net)
		}
	}
	slices.Sort(p.NoInternet)
	return p
}

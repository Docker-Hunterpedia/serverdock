package deploy

import (
	"cmp"
	"context"
	"errors"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// slot is one container of a deploy (plan 0043, A). k counts from 1 over all of them:
// the main process's copies first, then each extra process's. replica counts from 1 within
// its process; process "" is the main one.
type slot struct {
	k       int
	process string
	replica int
}

// slotsOf is the containers a deploy with these copies and processes has, in order.
// replicas 0 means 1.
func slotsOf(replicas int, processes []Process) []slot {
	out := []slot{}
	add := func(process string, n int) {
		for i := 1; i <= n; i++ {
			out = append(out, slot{k: len(out) + 1, process: process, replica: i})
		}
	}
	add("", max(replicas, 1))
	for _, p := range processes {
		add(p.Name, p.Replicas)
	}
	return out
}

// label is how a container is named to a person: "web.2", "worker.1".
func (i slot) label() string {
	return cmp.Or(i.process, mainProcess) + "." + strconv.Itoa(i.replica)
}

// mainProcess is the name of the service's own process.
const mainProcess = "web"

// unservedShape refuses what a service may hold in the database but nothing here serves
// yet: a deploy of it would start one container, remove the old version and report
// success. It is asked when a deploy is queued and again before the pull. Track 43-A
// replaces the part about containers.
func unservedShape(replicas int, processes []Process, static *StaticSpec) error {
	if replicas > 1 || len(processes) > 0 {
		return errors.New("this version of ServerDock runs one container per service: set copies to 1 and remove the extra processes to deploy it")
	}
	return unservedStatic(static)
}

// checkContainers is where a queued deploy is refused for the limits of its project and
// server, and for a server whose agent cannot run several containers (plan 0043,
// "Limits"). Track 43-A builds it.
func checkContainers(_ context.Context, _ queryer, _ int64, f frozen) error {
	if err := unservedShape(f.replicas, f.processes, f.static); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

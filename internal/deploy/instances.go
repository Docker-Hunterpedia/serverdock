package deploy

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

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

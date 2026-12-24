package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// A service of several containers (plan 0043): an alert is decided from the state of the whole
// service, never from one event.

// Live is what the reconciler saw of a live version that has several containers.
type Live struct {
	Wanted int      // how many containers the version has
	Down   []string // the ones that do not run: web.2, worker.1
	// Restarting is how many of Down Docker is restarting.
	Restarting int
	// MainRunning is how many copies of the web process run.
	MainRunning int
}

// partKey is the alert of a service of which some containers run and some do not. Its own key,
// so that the whole app stopping afterwards is told at once and not held back as a repeat.
func partKey(service int64) string { return fmt.Sprintf("%s:%d:part", KindUnhealthy, service) }

// severalChanged handles a container event of a live version with several containers.
func (e *Engine) severalChanged(ctx context.Context, service int64, ref, state string, l Live) {
	key, part := fmt.Sprintf("%s:%d", KindUnhealthy, service), partKey(service)
	if len(l.Down) == 0 { // cleared only when all run
		e.resolve(ctx, key)
		e.resolve(ctx, part)
		return
	}
	// A container that started says nothing new about the ones that are still down.
	if state == "running" || e.busy(ctx, service) {
		return
	}
	word := "stopped"
	if l.Restarting == len(l.Down) {
		word = "restarting"
	}
	if l.MainRunning == 0 {
		e.resolve(ctx, part)
		e.raise(ctx, Alert{Key: key, Kind: KindUnhealthy, Service: service, ServiceRef: ref, Title: "Service " + word + ": " + ref,
			Detail: fmt.Sprintf("No copy of the web process of %s is running (not running: %s), and ServerDock did not stop it. Its logs are in the panel.", ref, strings.Join(l.Down, ", "))})
		return
	}
	verb := " is"
	if len(l.Down) > 1 {
		verb = " are"
	}
	e.raise(ctx, Alert{Key: part, Kind: KindUnhealthy, Service: service, ServiceRef: ref,
		Title:  fmt.Sprintf("%d of %d containers of %s %s", len(l.Down), l.Wanted, ref, word),
		Detail: fmt.Sprintf("Of the live version of %s, %s%s not running, and ServerDock did not stop it. The other containers keep running. Its logs are in the panel.", ref, strings.Join(l.Down, ", "), verb)})
}

// VersionLimits sums the limits of the containers of a version, from its snapshot. A sum is 0
// when one of the containers has no such limit: then only the host's size bounds the service.
// containers is 0 for a snapshot that cannot be read.
func VersionLimits(snapshot string) (memoryMB, cpusMilli int64, containers int) {
	var s struct {
		MemoryMB  int64 `json:"memory_mb"`
		CPUsMilli int64 `json:"cpus_milli"`
		Replicas  int   `json:"replicas"`
		Processes []struct {
			Replicas  int   `json:"replicas"`
			MemoryMB  int64 `json:"memory_mb"`
			CPUsMilli int64 `json:"cpus_milli"`
		} `json:"processes"`
	}
	if json.Unmarshal([]byte(snapshot), &s) != nil {
		return 0, 0, 0
	}
	containers = max(s.Replicas, 1)
	memoryMB, cpusMilli = int64(containers)*s.MemoryMB, int64(containers)*s.CPUsMilli
	allMemory, allCPUs := s.MemoryMB > 0, s.CPUsMilli > 0
	for _, p := range s.Processes {
		containers += p.Replicas
		memoryMB += int64(p.Replicas) * p.MemoryMB
		cpusMilli += int64(p.Replicas) * p.CPUsMilli
		allMemory, allCPUs = allMemory && p.MemoryMB > 0, allCPUs && p.CPUsMilli > 0
	}
	if !allMemory {
		memoryMB = 0
	}
	if !allCPUs {
		cpusMilli = 0
	}
	return memoryMB, cpusMilli, containers
}

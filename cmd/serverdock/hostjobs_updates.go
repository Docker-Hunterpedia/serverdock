package main

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// updates.set (plan 0049 D4, D13): server updates from the dashboard on or off, by the same
// steps as `serverdock host-updates`, under the lock the job holds. Both use one marker file
// and its first line says who turned it off: what the console turned off only the console
// turns on, and an older version of ServerDock respects the marker all the same.
func runUpdatesSet(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	e := h.Install
	if !e.hostSupported() {
		return hostjob.ReasonUnsupported
	}
	off := e.hostMarker()
	console := off && !e.hostMarkerByPanel()
	for abs := range hostUnitFiles() {
		if exists, ours := e.ourUnitFile(abs); exists && !ours {
			return hostjob.ReasonForeignFile
		}
	}
	step(hostjob.StepWorking)
	if v["state"] == hostjob.Off {
		// The marker first: from then on the panel refuses, whatever happens to the units. A
		// marker of the console stays the console's.
		if !console {
			if err := e.writeHostMarkerText(hostPanelOffText); err != nil {
				return hostjob.ReasonCommand
			}
		}
		if err := e.hostUnitsOff(ctx); err != nil {
			out.Add(err.Error())
			return failedReason(ctx)
		}
		return ""
	}
	if console {
		return hostjob.ReasonUpdatesConsole
	}
	svc, ok := h.caller()
	if !ok {
		return hostjob.ReasonCommand
	}
	if err := removeIfExists(e.p(checks.HostUpdatesOffMarker)); err != nil {
		return hostjob.ReasonCommand
	}
	if err := e.hostUpdatesSetUp(ctx, svc); err != nil {
		out.Add(err.Error())
		if off {
			// Back to off, as it was.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
			defer cancel()
			if err := e.writeHostMarkerText(hostPanelOffText); err != nil {
				e.say("host-job: the marker of server updates could not be written again: %v", err)
			} else if err := e.hostUnitsOff(cctx); err != nil {
				e.say("host-job: the units of server updates could not all be removed: %v", err)
			}
		}
		return failedReason(ctx)
	}
	return ""
}

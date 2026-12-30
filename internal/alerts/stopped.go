package alerts

import (
	"context"
	"fmt"
)

// A service that a person stopped (plan 0052) raises no "stopped" or "unhealthy" alert, so
// stopping one sends one notice. A Stop that failed is an alert of its own.

func stopFailedKey(service int64) string { return fmt.Sprintf("%s:%d:stop", KindUnhealthy, service) }
func stoppedNoteKey(service int64) string {
	return fmt.Sprintf("%s:%d:stopped", KindUnhealthy, service)
}

// StopEnded is the runner's hook: a Stop ended. kind and id are the actor that asked.
func (e *Engine) StopEnded(service int64, ok bool, kind, id string) {
	if e == nil || service < 1 {
		return
	}
	e.enqueue(func(ctx context.Context) {
		ref, _, found := e.serviceRef(ctx, service)
		if !found {
			return
		}
		if !ok {
			e.raise(ctx, Alert{Key: stopFailedKey(service), Kind: KindUnhealthy, Service: service, ServiceRef: ref, Title: "Failed to stop: " + ref,
				Detail: ref + " was asked to stop and still runs. Open it in the panel and press Retry."})
			return
		}
		e.resolve(ctx, stopFailedKey(service))
		e.resolveDown(ctx, service)
		who := "Somebody"
		switch kind {
		case "user":
			var name string
			if err := e.DB.R.QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, id).Scan(&name); err == nil {
				who = name
			}
		case "token":
			who = "An API token"
		}
		// A notice, not a condition: it is resolved as soon as it is raised.
		key := stoppedNoteKey(service)
		e.raise(ctx, Alert{Key: key, Kind: KindUnhealthy, Service: service, ServiceRef: ref, Title: "Service stopped on purpose: " + ref,
			Detail: who + " stopped " + ref + ". It sends no alerts that it is down until it is started again.", Event: true, Every: true})
		e.resolve(ctx, key)
	})
}

// Stopped is the reconciler's hook: nothing of a service that is wanted stopped runs, however
// it came to stop, so a Stop that had failed says nothing any more.
func (e *Engine) Stopped(service int64) {
	if e == nil || service < 1 {
		return
	}
	e.enqueue(func(ctx context.Context) { e.resolve(ctx, stopFailedKey(service)) })
}

// resolveDown ends the alerts that say a service is down or not healthy.
func (e *Engine) resolveDown(ctx context.Context, service int64) {
	e.resolve(ctx, fmt.Sprintf("%s:%d", KindUnhealthy, service))
	e.resolve(ctx, partKey(service))
}

// wantedStopped reports whether the service is stopped on purpose.
func (e *Engine) wantedStopped(ctx context.Context, service int64) bool {
	var stopped bool
	err := e.DB.R.QueryRowContext(ctx, `SELECT stopped_at IS NOT NULL FROM services WHERE id = ?`, service).Scan(&stopped)
	return err == nil && stopped
}

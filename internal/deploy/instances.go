package deploy

import "context"

// checkContainers is where a queued deploy is refused for the limits of its project and
// server, and for a server whose agent cannot run several containers (plan 0043,
// "Limits"). Track 43-A builds it; until then nothing can save a second container.
func checkContainers(_ context.Context, _ queryer, _ int64, _ frozen) error { return nil }

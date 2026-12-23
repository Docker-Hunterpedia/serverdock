package deploy

import "github.com/Docker-Hunterpedia/serverdock/internal/actions"

// Downloading network data and sending it to the servers (plan 0040, track 40-E). The job
// netdata_refresh runs netdata.run_refresh, which is not registered until then; nothing
// queues the job before it is.

// RegisterNetdataActions registers the netdata.* actions.
func RegisterNetdataActions(*actions.Registry, *GuardDeps) {}

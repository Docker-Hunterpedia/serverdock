package agentops

import "github.com/Docker-Hunterpedia/serverdock/internal/agent"

// Plan 0046 C: what an enrolled server shows of its Docker, and what it lets the panel remove,
// is decided by its root (serverdock agent --docker-page). The agent applies the mode in this
// one place.

// The values of --docker-page. DockerPageOwn is the default.
const (
	DockerPageOwn   = "own"
	DockerPageView  = "view"
	DockerPageClean = "clean"
)

// dockerCaps is server_ops/1 once all seven ops work on an enrolled server.
func (h *handlers) dockerCaps() []string { return nil }

// enrolledDockerOps puts the server's mode in front of the seven Docker ops of an enrolled
// agent. Until it does (track C), such an agent serves none of them, as before.
func (h *handlers) enrolledDockerOps(table map[string]agent.Handler) {
	if !h.Remote {
		return
	}
	for _, op := range []string{agent.OpImageList, agent.OpImageRemove, agent.OpDiskUsage, agent.OpDockerInventory,
		agent.OpDockerVolumeSizes, agent.OpDockerPrunePreview, agent.OpDockerRemove} {
		delete(table, op)
	}
}

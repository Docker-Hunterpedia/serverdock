package agentops

import (
	"maps"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// PanelOps adds the ops that only the panel's own agent serves to its table. cmd/serverdock
// alone passes it, as Deps.PanelOps: nothing else refers to it, so the linker leaves these
// ops' code out of the slim agent, which could never run them (the serving layer refuses
// every one of them on an enrolled server). cmd/serverdock-agent has the test that pins it.
//
// A new op that is neither RemoteOK nor EnrolledOK goes here, not into Handlers.
func PanelOps(h *handlers, table map[string]agent.Handler) {
	maps.Copy(table, map[string]agent.Handler{
		agent.OpBackupRun:        h.backupRun,
		agent.OpBackupVerify:     h.backupVerify,
		agent.OpBackupRestore:    h.backupRestore,
		agent.OpDatabaseLoad:     h.databaseLoad,
		agent.OpDatabaseLoadIn:   h.databaseLoadIn,
		agent.OpRestoreTestStart: h.restoreTestStart,
		agent.OpRestoreTestLoad:  h.restoreTestLoad,
		agent.OpRestoreTestCheck: h.restoreTestCheck,
		agent.OpRestoreTestEnd:   h.restoreTestEnd,

		agent.OpContainerPorts: h.ports,
		agent.OpEvents:         h.events,
		agent.OpAppPassword:    h.appPassword,

		agent.OpTLSCertPut:  h.certPut,
		agent.OpTLSCertDrop: h.certDrop,
		agent.OpTLSCertList: h.certList,

		agent.OpImageList:         h.imageList,
		agent.OpImageDistribution: h.imageDistribution,
	})
	maps.Copy(table, h.portOps()) // plan 0043
	if h.AdoptFolder != nil {     // plan 0044, D; the same handlers: one recovery of helpers
		maps.Copy(table, h.adoptOps())
	}
}

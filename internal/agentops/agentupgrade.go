package agentops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Upgrader is the agent's own upgrade, implemented by internal/agentcmd over internal/agentupgrade.
type Upgrader interface {
	// Upgrade checks, downloads, verifies and swaps. restart is true when a new program was put in
	// place (the idempotent answer for a trial already running is not a restart).
	Upgrade(ctx context.Context, version string) (res agent.UpgradeResult, restart bool, err error)
	// Restart ends the process so the supervisor starts the new program. The op calls it after the
	// result line has been written.
	Restart()
	// Last is the last upgrade (upgrade.json), or nil.
	Last() *agent.LastUpgrade
}

// Refusal is an error an Upgrader returns for an upgrade it did not start; its text is shown to
// the operator (it holds no secret).
type Refusal interface {
	error
	IsRefusal()
}

// agentUpgrade is the agent_upgrade op (plan 0032 D5). The request is a version and nothing else.
func (h *handlers) agentUpgrade(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agent.UpgradeArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Version == "" {
		return nil, opErr(agent.CodeInvalid, "version is required")
	}
	res, restart, err := h.Upgrade.Upgrade(ctx, a.Version)
	if err != nil {
		var ref Refusal
		if errors.As(err, &ref) {
			return nil, opErr(agent.CodeConflict, "%s", ref.Error())
		}
		h.Log.Warn("agent_upgrade failed", "err", err)
		return nil, opErr(agent.CodeDocker, "the upgrade failed: the old program is unchanged")
	}
	if !restart {
		return res, nil
	}
	return agent.WithAfter{Value: res, After: h.Upgrade.Restart}, nil
}

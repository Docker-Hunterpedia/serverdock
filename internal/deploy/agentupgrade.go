package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// AgentUpgrader is servers.upgrade_agent (plan 0032 D5). It sends the agent only this hub's own
// version; where the program comes from is the agent's recorded base URL.
type AgentUpgrader struct {
	Resolver   *Resolver
	HubVersion string
	// Disconnect closes a server's session (hub.Hub.Disconnect).
	Disconnect func(name string) bool
}

func refuse(format string, a ...any) error {
	return &servers.UpgradeRefusal{Msg: fmt.Sprintf(format, a...)}
}

// Upgrade runs the upgrade of name's agent. It takes the ops gate exclusively for the call, so a
// running deploy refuses it (409) and no job starts during it, marks the server upgrading and
// closes the session, so that open ForStream log streams end.
func (u *AgentUpgrader) Upgrade(ctx context.Context, name string) (servers.UpgradeOut, error) {
	r := u.Resolver
	if _, ok := r.Upgrading(name); ok {
		return servers.UpgradeOut{}, refuse("%s is already upgrading its agent", name)
	}
	row, s, err := r.session(ctx, RemoteServer(name))
	if err != nil {
		var se *ServerError
		if errors.As(err, &se) {
			return servers.UpgradeOut{}, refuse("%s %s, so its agent cannot be upgraded now", name, se.Err.Error())
		}
		return servers.UpgradeOut{}, err
	}
	select {
	case <-s.Synced():
	default:
		return servers.UpgradeOut{}, refuse("%s is still being checked; try again in a moment", row.Name)
	}
	f := s.Facts()
	if !f.HasInfo || !f.HasCap(agent.CapUpgrade) {
		return servers.UpgradeOut{}, refuse("the agent on %s cannot upgrade itself (it has no upgrade/1). Re-run `serverdock servers install` for it, or upgrade it by hand: see the guide", row.Name)
	}
	cur := s.AgentVersion()
	if c, err := release.CompareVersions(u.HubVersion, cur); err != nil {
		return servers.UpgradeOut{}, refuse("the versions %q (agent) and %q (hub) cannot be compared; upgrade the agent by hand", cur, u.HubVersion)
	} else if c <= 0 {
		return servers.UpgradeOut{}, refuse("the agent on %s runs %s, which is not older than this hub (%s). The hub is upgraded first, then the agents", row.Name, cur, u.HubVersion)
	}
	unlock, ok := r.TryExclusive(row.Name)
	if !ok {
		return servers.UpgradeOut{}, refuse("a deploy or another operation is running on %s; try again when it has finished", row.Name)
	}
	defer unlock()
	// Mark BEFORE the op, under the gate: the agent may swap, end its session and be away before it
	// answers, and a job that sees the session end must already see "upgrading". Only a definite
	// answer from the agent clears the mark again.
	until := r.MarkUpgrading(row.Name, s.Seq)
	untilText := until.UTC().Format("2006-01-02T15:04:05Z")
	// The call is not the browser's: a closed tab must not cancel a download half way. It is bounded
	// by the op's own timeout.
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agent.AgentUpgradeTimeout)
	defer cancel()
	ops := agentops.NewClient(&boundCaller{r: r, s: s, name: row.Name})
	res, err := ops.AgentUpgrade(callCtx, u.HubVersion)
	if err != nil {
		var oe *agent.OpError
		if errors.Is(err, ErrServerRevoked) {
			// Revoked before or while the request was going out (the frame may already have gone):
			// the mark made before the op is cleared, and nothing else is done for a server that
			// is no longer ours.
			r.clearUpgrading(row.Name, until)
			return servers.UpgradeOut{}, refuse("the server is revoked; ServerDock no longer manages it")
		}
		if errors.Is(err, ErrNotSent) {
			// The session ended before the request went out: the agent was never asked.
			r.clearUpgrading(row.Name, until)
			return servers.UpgradeOut{}, refuse("the server disconnected; nothing was sent. Try again when %s is back", row.Name)
		}
		if !errors.As(err, &oe) {
			// The request went out and no answer came back (the agent ended the session, or it hung):
			// it may have swapped and may still be restarting. Say so; the mark stays until a new
			// session has been checked, or the window ends.
			if u.Disconnect != nil {
				u.Disconnect(row.Name)
			}
			// The window runs from the swap, which may have happened now: mark again.
			until = r.MarkUpgrading(row.Name, s.Seq) // the gate is ours: no other upgrade has a mark
			untilText = until.UTC().Format("2006-01-02T15:04:05Z")
			return servers.UpgradeOut{Name: row.Name, From: cur, To: u.HubVersion, Accepted: false, UpgradingUntil: untilText,
				Note: "The request was sent, but the agent did not answer, so it is not known yet whether it upgraded. " +
					"The server stays marked as upgrading until it reconnects or " + UpgradeWindow.String() + " pass; Refresh shows what happened."}, nil
		}
		r.clearUpgrading(row.Name, until)
		if oe.Code == agent.CodeConflict {
			return servers.UpgradeOut{}, refuse("the agent on %s refused: %s", row.Name, oe.Msg)
		}
		return servers.UpgradeOut{}, refuse("the agent on %s could not upgrade: %s", row.Name, oe.Msg)
	}
	if !res.Accepted {
		r.clearUpgrading(row.Name, until)
		return servers.UpgradeOut{}, refuse("the agent on %s did not accept the upgrade", row.Name)
	}
	// The window runs from the swap, which the agent does after accepting; the first mark was made
	// before the op, which may have taken most of AgentUpgradeTimeout.
	until = r.MarkUpgrading(row.Name, s.Seq) // the gate is ours: no other upgrade has a mark
	untilText = until.UTC().Format("2006-01-02T15:04:05Z")
	if u.Disconnect != nil {
		u.Disconnect(row.Name)
	}
	return servers.UpgradeOut{Name: row.Name, From: res.From, To: res.To, Accepted: true, UpgradingUntil: untilText}, nil
}

// clearUpgrading ends the mark made for one upgrade, and only that one: a mark of a later upgrade
// stays.
func (r *Resolver) clearUpgrading(name string, until time.Time) {
	k := strings.ToLower(name)
	r.mu.Lock()
	if m, ok := r.upgrading[k]; ok && m.until.Equal(until) {
		delete(r.upgrading, k)
	}
	r.mu.Unlock()
}

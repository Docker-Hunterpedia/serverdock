package shield

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
)

// Deps are what the ShieldDock actions need.
type Deps struct {
	Checks   *HostChecks
	Access   *Access
	Episodes *Episodes
	Surge    *Surge
	Now      func() time.Time
	// AlertsDelivered says at least one notification channel is enabled (nil: unknown,
	// reported as not delivered).
	AlertsDelivered func(ctx context.Context) bool
}

// StatusAccess is the allowlist as the Overview card shows it: no address.
type StatusAccess struct {
	Enabled    bool   `json:"enabled"`
	Entries    int    `json:"entries"`
	Pending    bool   `json:"pending"`
	Deadline   string `json:"deadline,omitempty" doc:"RFC 3339, while a new list waits for confirmation"`
	Unreadable bool   `json:"unreadable" doc:"the stored list could not be read: only loopback reaches the panel until it is reset"`
}

// StatusAlert is an open alert episode.
type StatusAlert struct {
	Source   string `json:"source" doc:"host_check, sign_in_surge, allowlist_reverted, allowlist_reset or protection_weakened"`
	Key      string `json:"key"`
	Title    string `json:"title"`
	OpenedAt string `json:"opened_at" doc:"RFC 3339"`
	// NeedsAction is true unless the alert is quiet (known not to need action at once) or
	// handled (it healed itself). The Overview's Needs attention lists the open ones.
	NeedsAction bool `json:"needs_action"`
	Handled     bool `json:"handled" doc:"the alert healed itself and goes into the daily digest"`
}

// StatusOut is the output of shield.status.
type StatusOut struct {
	Checks []HostCheck   `json:"checks"`
	Access StatusAccess  `json:"access"`
	Alerts []StatusAlert `json:"alerts"`
	// AlertsDelivered is false when no notification channel is enabled: alerts show in
	// the panel only.
	AlertsDelivered bool `json:"alerts_delivered"`
	// AppProtection is "not_available" until ShieldDock filters app traffic (Phase 2).
	AppProtection string `json:"app_protection" doc:"not_available: ShieldDock does not filter app traffic yet"`
}

// AccessGetOut is the output of access.get.
type AccessGetOut struct {
	Active   []AccessEntry `json:"active"`
	Pending  []AccessEntry `json:"pending"`
	Deadline string        `json:"deadline,omitempty" doc:"RFC 3339, while a new list waits for confirmation"`
	// YourAddress is the address this request came from, as the proxy saw it.
	YourAddress string `json:"your_address" doc:"empty when it could not be told"`
	// AllowedNow and AllowedPending say whether that address is allowed by the active
	// list and by the pending one (true when the list is empty).
	AllowedNow     bool   `json:"allowed_now"`
	AllowedPending bool   `json:"allowed_pending"`
	Loopback       bool   `json:"loopback" doc:"this request came over loopback (an SSH tunnel), which the list never blocks"`
	BehindCDN      bool   `json:"behind_cdn" doc:"this request came through Cloudflare, so an allowlist cannot be set from here"`
	Unreadable     bool   `json:"unreadable"`
	ResetCommand   string `json:"reset_command"`
	MaxEntries     int    `json:"max_entries"`
	WindowSeconds  int    `json:"window_seconds"`
	// HooksStrict is "webhooks must also pass the allowlist"; off (the default), a
	// signed delivery to /api/v1/hooks/... passes on its signature.
	HooksStrict bool `json:"hooks_strict" doc:"webhooks must also pass the allowlist (off: a signed webhook delivery passes on its signature)"`
}

// AccessHooksIn is the input of access.set_hooks.
type AccessHooksIn struct {
	Strict bool `json:"strict" doc:"true: webhook deliveries must also come from an allowed address; false: a signed delivery passes on its signature"`
}

// Validate has nothing to check.
func (AccessHooksIn) Validate() error { return nil }

// AccessHooksOut is the output of access.set_hooks.
type AccessHooksOut struct {
	HooksStrict bool `json:"hooks_strict"`
}

// AccessSetIn is the input of access.set.
type AccessSetIn struct {
	Entries []AccessInEntry `json:"entries" doc:"the new list, 1 to 64 entries"`
}

// Validate checks the shape; ValidateEntries checks each entry when it runs.
func (in AccessSetIn) Validate() error {
	if len(in.Entries) == 0 {
		return errors.New("add at least one address; to turn the allowlist off, use access.disable")
	}
	if len(in.Entries) > MaxAccessEntries {
		return errors.New("at most 64 entries")
	}
	if _, err := ValidateEntries(in.Entries, time.Unix(0, 0), nil); err != nil {
		return err
	}
	return nil
}

// AccessSetOut is the output of access.set.
type AccessSetOut struct {
	Pending  []AccessEntry `json:"pending"`
	Deadline string        `json:"deadline" doc:"RFC 3339: confirm before this, from an address on the list, or the previous list comes back"`
}

// AccessConfirmOut is the output of access.confirm.
type AccessConfirmOut struct {
	Active []AccessEntry `json:"active"`
}

// AccessDisableOut is the output of access.disable.
type AccessDisableOut struct {
	Removed int `json:"removed"`
}

func peerOf(c actions.Call) netip.Addr { return c.Actor.Peer() }

// Register registers shield.status and the access actions (plan 0015, Actions). The
// access writes are Sensitive and SessionOnly: they need fresh two-factor, and API tokens
// and MCP clients can never run them. access.get is SessionOnly too: it carries the
// requester's address and the allowed ranges, which an AI client has no need to see.
func Register(r *actions.Registry, d Deps) {
	if d.Now == nil {
		d.Now = time.Now
	}
	actions.Register(r, actions.Def[actions.None, StatusOut]{
		Name: "shield.status", Summary: "ShieldDock on the Overview: the host security checks (kept for 60 seconds), whether the panel allowlist is on, and the open alerts.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (StatusOut, error) {
			return status(ctx, d), nil
		},
	})
	actions.Register(r, actions.Def[actions.None, AccessGetOut]{
		Name: "access.get", Summary: "The panel IP allowlist: the active list, a new list waiting for confirmation, and the address of this request.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (AccessGetOut, error) {
			return accessGet(d, peerOf(c)), nil
		},
	})
	actions.Register(r, actions.Def[AccessSetIn, AccessSetOut]{
		Name: "access.set", Summary: "Put a new panel IP allowlist on trial. It applies at once and reverts by itself after 5 minutes unless it is confirmed (access.confirm) from an address it allows. Your own address must be on it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(AccessSetIn) string { return "panel" },
		Execute: func(ctx context.Context, c actions.Call, in AccessSetIn) (AccessSetOut, error) {
			peer := peerOf(c)
			if peer.IsValid() && domaincheck.IsCloudflare(peer) {
				return AccessSetOut{}, actions.Conflict("%s", ErrBehindCDN.Error())
			}
			entries, err := ValidateEntries(in.Entries, d.Now(), domaincheck.CloudflareOverlaps)
			if err != nil {
				return AccessSetOut{}, actions.InvalidInput("%s", err.Error())
			}
			deadline, err := d.Access.Propose(ctx, entries, peer)
			if err != nil {
				return AccessSetOut{}, userErr(err)
			}
			return AccessSetOut{Pending: entries, Deadline: deadline.UTC().Format(time.RFC3339)}, nil
		},
	})
	actions.Register(r, actions.Def[actions.None, AccessConfirmOut]{
		Name: "access.confirm", Summary: "Keep the new panel IP allowlist. Run it from an address the new list allows, before its deadline.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(actions.None) string { return "panel" },
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (AccessConfirmOut, error) {
			active, err := d.Access.Confirm(ctx, peerOf(c))
			if err != nil {
				return AccessConfirmOut{}, userErr(err)
			}
			return AccessConfirmOut{Active: active}, nil
		},
	})
	actions.Register(r, actions.Def[AccessHooksIn, AccessHooksOut]{
		Name: "access.set_hooks", Summary: "Choose whether webhook deliveries must also pass the panel IP allowlist. Off (the default), a signed delivery to /api/v1/hooks/... passes on its signature; GitHub sends from addresses an allowlist cannot name.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(AccessHooksIn) string { return "panel" },
		Execute: func(ctx context.Context, _ actions.Call, in AccessHooksIn) (AccessHooksOut, error) {
			if err := d.Access.SetHooksStrict(ctx, in.Strict); err != nil {
				return AccessHooksOut{}, err
			}
			return AccessHooksOut{HooksStrict: in.Strict}, nil
		},
	})
	actions.Register(r, actions.Def[actions.None, AccessDisableOut]{
		Name: "access.disable", Summary: "Turn the panel IP allowlist off at once: every address can reach the sign-in page again.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(actions.None) string { return "panel" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (AccessDisableOut, error) {
			n, err := d.Access.Disable(ctx)
			if err != nil {
				return AccessDisableOut{}, err
			}
			return AccessDisableOut{Removed: n}, nil
		},
	})
}

func userErr(err error) error {
	switch {
	case errors.Is(err, ErrRequesterNotOnList), errors.Is(err, ErrConfirmNotAllowed), errors.Is(err, ErrNoPending), errors.Is(err, ErrStateUnreadable), errors.Is(err, ErrPeerUnknown):
		return actions.Conflict("%s", err.Error())
	}
	return err
}

func accessGet(d Deps, peer netip.Addr) AccessGetOut {
	st := d.Access.State()
	out := AccessGetOut{Active: st.Active, Pending: st.Pending, Unreadable: d.Access.Unreadable(), ResetCommand: ResetCommand,
		MaxEntries: MaxAccessEntries, WindowSeconds: int(AccessWindow / time.Second), HooksStrict: d.Access.HooksStrict()}
	if out.Active == nil {
		out.Active = []AccessEntry{}
	}
	if out.Pending == nil {
		out.Pending = []AccessEntry{}
	}
	if !st.Deadline.IsZero() {
		out.Deadline = st.Deadline.UTC().Format(time.RFC3339)
	}
	if peer.IsValid() {
		out.YourAddress = peer.String()
		out.Loopback = peer.IsLoopback()
		out.BehindCDN = domaincheck.IsCloudflare(peer)
	}
	out.AllowedNow, out.AllowedPending = d.Access.WouldAllow(peer)
	return out
}

// status builds shield.status. Looking is also when the time-based alert sources are
// re-checked (no timer): the host checks, the sign-in surge and the quiet hour of
// event episodes.
func status(ctx context.Context, d Deps) StatusOut {
	out := StatusOut{Checks: []HostCheck{}, Alerts: []StatusAlert{}, AppProtection: "not_available"}
	if d.AlertsDelivered != nil {
		out.AlertsDelivered = d.AlertsDelivered(ctx)
	}
	if d.Checks != nil {
		out.Checks = d.Checks.Get(ctx)
	}
	if d.Episodes != nil {
		for _, c := range out.Checks {
			if c.State == "unknown" {
				continue // unknown is not bad and not good: it neither opens nor closes
			}
			d.Episodes.Observe(ctx, SourceHostCheck, c.ID, c.Title+": "+c.State, c.State != "ok")
		}
		if d.Surge != nil {
			ObserveSurge(ctx, d.Episodes, d.Surge.Count(d.Now()))
		}
		d.Episodes.Sweep(ctx)
		for _, e := range d.Episodes.Open() {
			handled := e.Source == SourceAllowlistReverted
			out.Alerts = append(out.Alerts, StatusAlert{Source: e.Source, Key: e.Key, Title: e.Title, OpenedAt: e.OpenedAt.UTC().Format(time.RFC3339),
				NeedsAction: !e.Quiet && !handled, Handled: handled})
		}
	}
	if d.Access != nil {
		st := d.Access.State()
		out.Access = StatusAccess{Enabled: len(st.Active) > 0, Entries: len(st.Active), Pending: len(st.Pending) > 0, Unreadable: d.Access.Unreadable()}
		if !st.Deadline.IsZero() {
			out.Access.Deadline = st.Deadline.UTC().Format(time.RFC3339)
		}
	}
	return out
}

// ObserveSurge feeds the sign-in failure count into the episodes.
func ObserveSurge(ctx context.Context, e *Episodes, count int) {
	// Quiet: the sign-in limiters already throttle; you should know, but there is nothing
	// to do at once (plan 0018, QR2-2).
	e.ObserveQuiet(ctx, SourceSignInSurge, "", "Many failed sign-ins: 50 or more in 10 minutes.", count >= SurgeThreshold)
}

// SignInFailed is the hook the sign-in handlers call on every failed attempt.
func (d Deps) SignInFailed(ctx context.Context) {
	if d.Surge == nil || d.Episodes == nil {
		return
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	ObserveSurge(ctx, d.Episodes, d.Surge.Add(now()))
}

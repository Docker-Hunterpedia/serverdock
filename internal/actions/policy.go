package actions

import (
	"net/netip"
	"strings"
	"time"
)

// ActorKind says who is acting.
type ActorKind string

// Actor kinds.
const (
	KindUser    ActorKind = "user"
	KindToken   ActorKind = "token"
	KindMCP     ActorKind = "mcp"
	KindWebhook ActorKind = "webhook"
	KindSystem  ActorKind = "system"
)

// Role is what a person is (plan 0039). It is separate from the scope, which limits one
// token. The zero value is no role at all, so a forgotten role fails closed.
type Role int

// Roles.
const (
	RoleAdmin Role = iota + 1
	RoleMember
)

func (r Role) valid() bool { return r == RoleAdmin || r == RoleMember }

// Actor is who an action runs for. Its fields are unexported and there is no
// exported constructor for KindSystem: unattended work goes through the one-time
// SystemInvoker, so API and MCP code cannot mint a system actor.
type Actor struct {
	kind  ActorKind
	id    string
	role  Role // user, token and MCP actors; a job blob never carries it
	scope Scope
	// twoFactorUntil is how long the two-factor step of the sign-in counts: the session's
	// absolute end. codeUntil is how long a code given just now counts, which only a
	// RecentCode action asks for (ADR 0052).
	twoFactorUntil time.Time
	codeUntil      time.Time
	boundTarget    string
	session        string     // the signed-in session's public id (user actors from REST)
	hostKind       string     // how the panel was reached: ip, localhost or name ("" when unknown)
	host           string     // the normalised Host the request named ("" when unknown); never in a job blob
	peer           netip.Addr // the request's direct TCP peer as the proxy saw it (invalid when unknown); never in a job blob
	requestHost    string     // the Host header as sent, port included (passkey origins, plan 0013); never in a job blob
	// uploadOnly and uploadService hold a one-app upload token (plan 0044). Never in a job
	// blob: the job runner reads them from the token again.
	uploadOnly    bool
	uploadService int64
}

// UserActor is a signed-in user session; twoFactorUntil is when the session, and with it
// the two-factor step of its sign-in, ends at the latest. It holds no recent code (WithCode). With an unknown role it is the empty actor, which authorize refuses;
// the other constructors of people and their tokens do the same.
func UserActor(id string, role Role, scope Scope, twoFactorUntil time.Time) Actor {
	if !role.valid() {
		return Actor{}
	}
	return Actor{kind: KindUser, id: id, role: role, scope: scope, twoFactorUntil: twoFactorUntil}
}

// UserSessionActor is UserActor that also knows which session it is (its public
// id), so an action can tell "this session" from "the other sessions".
func UserSessionActor(id, sessionPublicID string, role Role, scope Scope, twoFactorUntil time.Time) Actor {
	a := UserActor(id, role, scope, twoFactorUntil)
	if a.kind == "" {
		return a
	}
	a.session = sessionPublicID
	return a
}

// WithCode returns a user actor that also gave a two-factor code, which counts until
// until (the session's mfa_fresh_until: set at sign-in and by auth.reauth).
func (a Actor) WithCode(until time.Time) Actor {
	if a.kind == KindUser {
		a.codeUntil = until
	}
	return a
}

// WithHostKind returns the actor with how the panel was reached ("ip", "localhost"
// or "name"), as the REST layer derives it from the request's Host. It is server
// state, never client input (no action input field carries it).
func (a Actor) WithHostKind(kind string) Actor { a.hostKind = kind; return a }

// WithHost returns the actor with the normalised Host of the request (server state,
// from the allowlisted Host header). It is what the re-secure checklist and the audit
// row of auth.totp_reenroll_confirm record (plan 0006 D14, X5). A job blob does not
// carry it: a queued job never knows the Host.
func (a Actor) WithHost(host string) Actor { a.host = host; return a }

// WithPeer returns the actor with the request's direct peer address (server state: the
// one X-Forwarded-For value the embedded proxy overwrites, never client input). The panel
// allowlist (plan 0015 D9) needs it to refuse a list that would lock the requester out.
func (a Actor) WithPeer(p netip.Addr) Actor { a.peer = p; return a }

// Peer is the request's direct peer (invalid when unknown).
func (a Actor) Peer() netip.Addr { return a.peer }

// WithRequestHost returns the actor with the request's Host header exactly as sent
// (already allowlisted), port included. The passkey actions build the expected
// WebAuthn origin from it (plan 0013 D4). Server state, never client input.
func (a Actor) WithRequestHost(h string) Actor { a.requestHost = h; return a }

// RequestHost is the request's Host header as sent ("" when unknown).
func (a Actor) RequestHost() string { return a.requestHost }

// Host is the normalised Host of the request ("" when unknown).
func (a Actor) Host() string { return a.host }

// HostKind is how the panel was reached ("" when unknown).
func (a Actor) HostKind() string { return a.hostKind }

// TokenActor is an API token with a scope; role is its owner's.
func TokenActor(id string, role Role, scope Scope) Actor {
	if !role.valid() {
		return Actor{}
	}
	return Actor{kind: KindToken, id: id, role: role, scope: scope}
}

// MCPActor is an MCP client; it only ever has read scope. role is its token owner's.
func MCPActor(tokenID string, role Role) Actor {
	if !role.valid() {
		return Actor{}
	}
	return Actor{kind: KindMCP, id: tokenID, role: role, scope: ScopeRead}
}

// WebhookActor is a webhook bound to one target.
func WebhookActor(hookID, boundTarget string) Actor {
	return Actor{kind: KindWebhook, id: hookID, boundTarget: boundTarget}
}

// Scope is the actor's scope (0 for kinds that have none).
// BoundTarget is a webhook actor's bound target ("" for every other kind).
func (a Actor) BoundTarget() string { return a.boundTarget }

func (a Actor) Scope() Scope { return a.scope }

// TwoFactorUntil is how long a user actor's two-factor sign-in counts (zero otherwise).
func (a Actor) TwoFactorUntil() time.Time { return a.twoFactorUntil }

// CodeUntil is how long a user actor's recent code counts (zero otherwise, and in a job).
func (a Actor) CodeUntil() time.Time { return a.codeUntil }

// Role is the person's role (0 for webhooks, the system and a job actor that was not
// refreshed yet).
func (a Actor) Role() Role { return a.role }

// Admin reports a signed-in administrator, or an administrator's token with admin scope.
func (a Actor) Admin() bool {
	return a.role == RoleAdmin && (a.kind == KindUser || (a.kind == KindToken && a.scope == ScopeAdmin))
}

// Kind and ID identify the actor.
func (a Actor) Kind() ActorKind { return a.kind }
func (a Actor) ID() string      { return a.id }

// SessionID is the public id of the session a user actor runs in ("" otherwise).
func (a Actor) SessionID() string { return a.session }

// WithUploadOnly returns a token actor that may only upload to the service with this id
// (plan 0044); 0, the app being gone, allows nothing. It only ever takes rights away.
func (a Actor) WithUploadOnly(service int64) Actor {
	if a.kind != "" {
		a.uploadOnly, a.uploadService = true, service
	}
	return a
}

// UploadOnly reports a one-app upload token and its service.
func (a Actor) UploadOnly() (service int64, ok bool) { return a.uploadService, a.uploadOnly }

// uploadActions bring new code to an app from somebody's computer.
var uploadActions = map[string]bool{"builds.upload_info": true, "builds.upload_begin": true, "builds.start_upload": true}

// authorize applies the risk policy:
//
//	actor    | read     | sensitive          | mutate                            | destructive
//	user     | scope    | scope + 2FA        | scope                             | scope + 2FA + Confirm == Target
//	token    | scope    | denied             | scope (not SessionOnly)           | denied
//	mcp      | read only| denied             | denied                            | denied
//	webhook  | denied   | denied             | WebhookAllowed and Target == bound| denied
//	system   | allowed  | allowed (audited)  | only when System != ""            | only when System != ""
//
// "2FA" is the two-factor step of the sign-in, which counts for the whole session. A
// RecentCode action also needs a code given in the last few minutes (ADR 0052).
//
// SessionOnly actions refuse every actor except a user. ConsoleOnly actions
// refuse every actor except the system (the console recovery command). JobOnly
// actions refuse every call except SystemInvoker.InvokeAs for a non-system actor
// (then the table above applies to that actor). WebhookOnly actions refuse every actor
// except a webhook.
//
// The role (plan 0039) is checked before the table: a user, token or MCP actor without
// one is refused everything, and a member may run only what member.go lists.
func (r *Registry) authorize(a Actor, executor string, act *action, target string, opts Options) error {
	if a.kind == "" {
		return denied("no actor")
	}
	if act.consoleOnly && a.kind != KindSystem {
		return denied("%s can only be run from the console", act.name)
	}
	if act.webhookOnly && a.kind != KindWebhook {
		return denied("%s can only be run by its webhook", act.name)
	}
	if act.jobOnly && (executor != "system" || a.kind == KindSystem) {
		// Only the job runner (SystemInvoker.InvokeAs, for the queuing actor) may run it.
		return denied("%s can only be run by the job runner", act.name)
	}
	if act.sessionOnly && a.kind != KindUser {
		return denied("%s is only available to a signed-in user session", act.name)
	}
	// The list of a one-app token; which app is checked with the input (upload.go).
	if a.uploadOnly && !uploadOnlyActions[act.name] {
		return denied("this token may only upload to one app")
	}
	// Sending a folder to be built (plan 0044, C): an administrator's session or admin token.
	// A write token deploys what is already configured; it brings no code of its own.
	if uploadActions[act.name] && (a.role != RoleAdmin || (a.kind == KindToken && a.scope < ScopeAdmin && !a.uploadOnly)) {
		return denied("needs an administrator: a signed-in session or an admin token")
	}
	scope := a.scope
	ownAccount := false
	if a.kind == KindUser || a.kind == KindToken || a.kind == KindMCP {
		switch a.role {
		case RoleAdmin:
		case RoleMember:
			switch {
			case memberApps[act.name]:
				// Never more than write, so an admin-scope name listed here by
				// mistake still gives nothing.
				scope = min(scope, ScopeWrite)
			case memberOwnAccount[act.name]:
				scope = min(scope, ScopeWrite)
				ownAccount = a.kind == KindUser
			default:
				return denied("needs an administrator")
			}
		default:
			return denied("no role")
		}
	}
	switch a.kind {
	case KindUser:
		// The list stands in for the scope of a member's own-account actions, which
		// carry admin scope. Two-factor, a recent code and confirmation still apply.
		if !ownAccount && scope < act.scope {
			return denied("needs a higher scope")
		}
		if act.sensitive || (act.risk == RiskDestructive && !act.ownCode) {
			if !a.twoFactorUntil.After(r.now()) {
				return &DeniedError{Reason: "a session signed in with two-factor is required", Code: "mfa_required"}
			}
		}
		if act.recentCode && !a.codeUntil.After(r.now()) {
			return &DeniedError{Reason: "fresh two-factor confirmation required", Code: "mfa_required"}
		}
		if act.risk == RiskDestructive && (target == "" || opts.Confirm != target) {
			return &DeniedError{Reason: "type the exact target to confirm", Code: "confirm"}
		}
	case KindToken:
		if act.sensitive {
			return denied("API tokens cannot run sensitive actions")
		}
		if act.risk == RiskDestructive {
			return denied("API tokens cannot run destructive actions")
		}
		if scope < act.scope {
			return denied("the token's scope is too low")
		}
	case KindMCP:
		if act.sensitive || act.risk != RiskRead || act.scope > ScopeRead {
			return denied("MCP clients are read-only")
		}
	case KindWebhook:
		if act.sensitive || act.risk != RiskMutate || !act.webhookOK {
			return denied("webhooks cannot run this action")
		}
		if target == "" || target != a.boundTarget {
			return denied("the webhook is not bound to this target")
		}
	case KindSystem:
		if act.risk != RiskRead && act.system == "" {
			return denied("not allowed to run unattended")
		}
	default:
		return denied("unknown actor")
	}
	return nil
}

// UnlistedUnattendedDestructive returns the destructive actions with a System
// reason whose name does not appear (in backticks) in the "Unattended destructive
// actions" section of docs/security-unattended.md (doc is the file's text). Every registry
// that can hold such an action is checked with it: the server's, and the one
// `admin reset` builds.
func UnlistedUnattendedDestructive(list []Info, doc string) []string {
	const heading = "## Unattended destructive actions"
	_, rest, ok := strings.Cut(doc, heading)
	section := ""
	if ok {
		section, _, _ = strings.Cut(rest, "\n## ")
	}
	var missing []string
	for _, a := range list {
		if a.Risk == RiskDestructive && a.System != "" && !strings.Contains(section, "`"+a.Name+"`") {
			missing = append(missing, a.Name)
		}
	}
	return missing
}

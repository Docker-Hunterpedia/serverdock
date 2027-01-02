package actions

import (
	"maps"
	"slices"
)

// What a member may run (plan 0039, "Who may do what"). This is the only such list:
// an action that is not named here is refused to members, so a new action starts
// refused. testdata/member.golden repeats it; changing the list means changing both.

// memberApps: the action's normal scope check must pass as well, with at most write scope.
var memberApps = map[string]bool{
	// See the apps.
	"projects.list":       true,
	"projects.links":      true,
	"projects.layout_set": true, // layout only (plan 0051 D1)
	"projects.variables":  true, // names only
	"projects.networks":   true,
	// The connection test opens one connection from an app of theirs (plan 0053).
	"networks.test":      true,
	"environments.get":   true,
	"environments.diff":  true,
	"services.list":      true,
	"services.get":       true,
	"services.versions":  true,
	"services.runtime":   true,
	"services.site":      true,
	"services.env_get":   true,
	"services.files_get": true,
	"deploys.list":       true,
	"deploys.recent":     true,
	"deploys.get":        true,
	"builds.list":        true,
	"builds.get":         true,
	"previews.list":      true,
	"cron.list":          true,
	"cron.runs":          true,
	"domains.list":       true,
	"databases.list":     true,
	"backups.list":       true,
	"updates.list":       true,
	// Plan 0061: what was found in an app's dependencies.
	"dependencies.status":   true,
	"dependencies.findings": true,
	"metrics.service":       true,
	"metrics.top":           true,
	"investigate.overview":  true,
	"investigate.deploy":    true,
	"investigate.changes":   true,
	"system.info":           true,
	"system.host":           true,
	// Read logs and output.
	"builds.log":  true,
	"deploys.log": true,
	"logs.live":   true,
	"logs.search": true,
	// Protection and request log of an app, to look at (plan 0040): no visitor address
	// unless an administrator switched that on.
	"guard.get":               true,
	"requests.search":         true,
	"requests.trace":          true,
	"services.command_output": true,
	// Run the apps.
	"services.deploy":   true,
	"services.redeploy": true,
	"services.rollback": true,
	"services.restart":  true,
	"services.stop":     true,
	// Plan 0074: an administrator's lock stays theirs (asked in the transaction).
	"services.lock_deploys":    true,
	"services.unlock_deploys":  true,
	"services.start":           true,
	"services.promote":         true,
	"services.set_maintenance": true,
	"builds.start":             true,
	"builds.cancel":            true,
	"previews.rebuild":         true,
	"previews.compose_diff":    true,
	"deploys.cancel":           true,
	"cron.run":                 true,
	"cron.stop":                true,
	"updates.check":            true,
	"dependencies.check":       true,
	// Their jobs.
	"jobs.run_deploy":  true,
	"jobs.run_restart": true,
	"jobs.run_stop":    true,
	"jobs.run_start":   true,
	"jobs.run_build":   true,
}

// memberOwnAccount acts on the person's own rows only. These actions carry admin scope, so
// for a member's signed-in session the list takes the place of the scope check.
var memberOwnAccount = map[string]bool{
	"auth.session_info":           true,
	"auth.sessions_list":          true,
	"auth.sessions_revoke":        true,
	"auth.password_change":        true,
	"auth.totp_reenroll_begin":    true,
	"auth.totp_reenroll_confirm":  true,
	"auth.recovery_regenerate":    true,
	"auth.passkeys_list":          true,
	"auth.passkey_register_begin": true,
	"auth.passkey_register":       true,
	"auth.passkey_remove":         true,
	"tokens.list":                 true,
	"tokens.create":               true,
	"tokens.revoke":               true,
	// Plan 0047: a person's own phones and browsers. Track 47-E registers these.
	"push.subscribe": true,
	"push.devices":   true,
	"push.confirm":   true,
	"push.update":    true,
	"push.remove":    true,
	"push.test":      true,
}

// MemberMay reports whether the action is in one of the member's lists. It says nothing
// about the other rules (scope, two-factor, confirmation).
func MemberMay(name string) bool { return memberApps[name] || memberOwnAccount[name] }

// MemberActions returns the two lists, sorted.
func MemberActions() (apps, ownAccount []string) {
	return slices.Sorted(maps.Keys(memberApps)), slices.Sorted(maps.Keys(memberOwnAccount))
}

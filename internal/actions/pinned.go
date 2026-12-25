package actions

// pinnedReads fixes what an action is before it is built (plan 0042): every read with read
// scope becomes a tool for AI clients by itself, so the scope is a decision, and Register
// refuses another one. Since plan 0047 it also pins who may call at all, and the actions that
// change something are pinned as well. None of them is in member.go, so members are refused all.
var pinnedReads = map[string]pinned{
	"backups.targets":         {scope: ScopeAdmin}, // shows addresses
	"databases.upgrade_check": {scope: ScopeAdmin}, // signs in to the live database and lists its users
	"volumes.list":            {scope: ScopeRead},  // no addresses, no raw error text
	"volumes.backups":         {scope: ScopeRead},
	// Plan 0047, all for a signed-in person only: who had a shell; a database's tables; and
	// its rows and keys, which are secrets and other people's data, so they need a fresh
	// second factor too. What is read of a database is in the audit log.
	"terminal.list":   {scope: ScopeAdmin, sessionOnly: true},
	"explorer.tables": {scope: ScopeAdmin, sessionOnly: true, auditRead: true},
	"explorer.rows":   {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	"explorer.keys":   {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	"explorer.key":    {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
}

// pinnedChanges is the same for the actions of plan 0047 that change something.
var pinnedChanges = map[string]pinned{
	"terminal.open": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	// Not Sensitive: it takes a code of its own as a secret input and uses it up (track B).
	"terminal.open_host": {risk: RiskDestructive, scope: ScopeAdmin, sessionOnly: true, ownCode: true},
	"terminal.end":       {risk: RiskMutate, scope: ScopeAdmin, sessionOnly: true},
	"explorer.enable":    {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"explorer.disable":   {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
}

type pinned struct {
	risk        Risk // changes only
	scope       Scope
	sensitive   bool
	sessionOnly bool
	auditRead   bool
	ownCode     bool
}

// pinnedOf is what name is pinned to; a read's risk is Read.
func pinnedOf(name string) (pinned, bool) {
	if p, ok := pinnedReads[name]; ok {
		p.risk = RiskRead
		return p, true
	}
	p, ok := pinnedChanges[name]
	return p, ok
}

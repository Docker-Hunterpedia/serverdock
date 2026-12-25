package actions

// pinnedReads fixes the scope of reads before they are built (plan 0042): every read with read
// scope becomes a tool for AI clients by itself, so the scope is a decision, and Register
// refuses another one. None of them is in member.go, so members are refused all four.
var pinnedReads = map[string]pinned{
	"backups.targets":         {scope: ScopeAdmin}, // shows addresses
	"databases.upgrade_check": {scope: ScopeAdmin}, // signs in to the live database and lists its users
	"volumes.list":            {scope: ScopeRead},  // no addresses, no raw error text
	"volumes.backups":         {scope: ScopeRead},
	// Plan 0047: who had a shell; a database's tables; and its rows and keys, which are
	// secrets and other people's data, so they need a fresh second factor too.
	"terminal.list":   {scope: ScopeAdmin},
	"explorer.tables": {scope: ScopeAdmin},
	"explorer.rows":   {scope: ScopeAdmin, sensitive: true},
	"explorer.keys":   {scope: ScopeAdmin, sensitive: true},
	"explorer.key":    {scope: ScopeAdmin, sensitive: true},
}

type pinned struct {
	scope     Scope
	sensitive bool
}

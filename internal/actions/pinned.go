package actions

// pinnedReads fixes the scope of reads before they are built (plan 0042): every read with read
// scope becomes a tool for AI clients by itself, so the scope is a decision, and Register
// refuses another one. None of them is in member.go, so members are refused all four.
var pinnedReads = map[string]Scope{
	"backups.targets":         ScopeAdmin, // shows addresses
	"databases.upgrade_check": ScopeAdmin, // signs in to the live database and lists its users
	"volumes.list":            ScopeRead,  // no addresses, no raw error text
	"volumes.backups":         ScopeRead,
}

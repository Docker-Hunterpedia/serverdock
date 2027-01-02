package actions

// pinnedReads fixes what an action is before it is built (plan 0042): every read with read
// scope becomes a tool for AI clients by itself, so the scope is a decision, and Register
// refuses another one. Since plan 0047 it also pins who may call at all, and the actions that
// change something are pinned as well. None of them is in member.go, so members are refused all.
var pinnedReads = map[string]pinned{
	"loads.get": {scope: ScopeAdmin, sessionOnly: true}, // plan 0057: names accounts and tables
	// Plan 0051: the values of shared variables, for a signed-in admin with a one-time code.
	"projects.variables_reveal": {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true, ownCode: true},
	"backups.targets":           {scope: ScopeAdmin}, // shows addresses
	"databases.upgrade_check":   {scope: ScopeAdmin}, // signs in to the live database and lists its users
	"volumes.list":              {scope: ScopeRead},  // no addresses, no raw error text
	"volumes.backups":           {scope: ScopeRead},
	// Plan 0047, all for a signed-in person only: who had a shell; a database's tables; and
	// its rows and keys, which are secrets and other people's data, so they are
	// Sensitive too. What is read of a database is in the audit log.
	"terminal.list":   {scope: ScopeAdmin, sessionOnly: true},
	"explorer.tables": {scope: ScopeAdmin, sessionOnly: true, auditRead: true},
	"explorer.rows":   {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	"explorer.keys":   {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	"explorer.key":    {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	// Plan 0064: the numbers of a database, and with them its query texts.
	"databases.health":       {scope: ScopeAdmin, sessionOnly: true},
	"databases.health_texts": {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	// Plan 0049: what the server buttons and pages show, for a signed-in person only. The
	// journal holds other programs' secrets: opening it is in the activity log; following
	// it needs the token of an opening.
	"host.jobs_status":     {scope: ScopeAdmin, sessionOnly: true},
	"host.services":        {scope: ScopeAdmin, sessionOnly: true},
	"host.logs":            {scope: ScopeAdmin, sensitive: true, sessionOnly: true, auditRead: true},
	"host.logs_follow":     {scope: ScopeAdmin, sessionOnly: true},
	"host.server_settings": {scope: ScopeAdmin, sessionOnly: true},
	"host.ssh_keys":        {scope: ScopeAdmin, sessionOnly: true},
	// Plan 0060: the change that waits, and the sign-ins with their addresses.
	"host.ssh_wait":         {scope: ScopeAdmin, sessionOnly: true},
	"host.ssh_signins":      {scope: ScopeAdmin, sessionOnly: true},
	"host.check":            {scope: ScopeAdmin, sessionOnly: true},
	"state.restore_sources": {scope: ScopeAdmin, sessionOnly: true},
	"state.restore_status":  {scope: ScopeAdmin, sessionOnly: true},
	// Plan 0050: the server's firewall.
	"host.firewall": {scope: ScopeAdmin, sessionOnly: true},
}

// pinnedChanges is the same for the actions of plan 0047 that change something.
var pinnedChanges = map[string]pinned{
	// Plan 0057: a signed-in administrator only. databases.load asks for a code itself unless
	// the database is empty.
	"loads.begin":    {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"loads.cancel":   {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"databases.load": {risk: RiskDestructive, scope: ScopeAdmin, sessionOnly: true},
	"volumes.load":   {risk: RiskMutate, scope: ScopeAdmin, sessionOnly: true},
	// Plan 0051: one write changes what many services run.
	"projects.variables_set": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	// Plan 0054: removes containers that nothing else describes. The name is typed.
	"state.outside_remove": {risk: RiskDestructive, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	// Plan 0054: the restore of ServerDock's own state. The restore and going back take a code
	// of their own each time: they outlive the session.
	"state.upload_begin": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"state.restore_try":  {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"state.restore":      {risk: RiskDestructive, scope: ScopeAdmin, sessionOnly: true, ownCode: true},
	"state.restore_back": {risk: RiskDestructive, scope: ScopeAdmin, sessionOnly: true, ownCode: true},
	"terminal.open":      {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	// Not Sensitive: it takes a code of its own as a secret input and uses it up (track B).
	"terminal.open_host":     {risk: RiskDestructive, scope: ScopeAdmin, sessionOnly: true, ownCode: true},
	"terminal.end":           {risk: RiskMutate, scope: ScopeAdmin, sessionOnly: true},
	"explorer.enable":        {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"explorer.disable":       {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"databases.health_reset": {risk: RiskMutate, scope: ScopeAdmin, sessionOnly: true},
	// Plan 0049: the server jobs that D4 marks with no code. Audited before they run.
	"host.service_control":     {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"host.timezone_set":        {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"host.disk_clean_packages": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	// Plan 0060: Keep and Go back follow the change by seconds, after its code.
	"host.ssh_keep": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"host.ssh_back": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	// An SSH key and the terminal outlive the session: a code of their own each time (D4).
	"host.ssh_key_add": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true, ownCode: true},
	"host.terminal_on": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true, ownCode: true},
	// Plan 0050: Keep and Go back take no code: they follow the change that asked for one.
	"host.firewall_keep": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
	"host.firewall_back": {risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true},
}

// pinnedMerged are the changes whose repeats share one audit row (MergeAudit). Members and
// tokens may make them: they change layout only (plan 0051 D12).
var pinnedMerged = map[string]pinned{
	"projects.layout_set": {risk: RiskMutate, scope: ScopeWrite, mergeAudit: true},
}

type pinned struct {
	risk        Risk // changes only
	scope       Scope
	sensitive   bool
	sessionOnly bool
	auditRead   bool
	ownCode     bool
	recentCode  bool
	mergeAudit  bool
}

// pinnedRecentCode are the actions that change how a person signs in, who administers, or who
// can read the server's keys (ADR 0052), and the server buttons that run as root (ADR 0054,
// plan 0049 D4):
// what would hand an open session the account or the server. They are the ones that still ask
// for a code after sign-in, and a test lists them. Members may run only the sign-in ones, on their own account, except
// totp_reenrol_dismiss.
var pinnedRecentCode = map[string]pinned{
	"auth.password_change":        handOver,
	"auth.passkey_register_begin": handOver,
	"auth.passkey_register":       handOver,
	"auth.passkey_remove":         handOver,
	"auth.recovery_regenerate":    handOver,
	"auth.totp_reenroll_begin":    handOver,
	"auth.totp_reenroll_confirm":  handOver,
	"auth.totp_reenrol_dismiss":   handOver,
	"members.set_role":            handOver,
	"panel.set_domain":            handOver,
	"state.set_passphrase":        handOver,
	"host.jobs_enable":            handOver,
	// It restarts a database and changes what its start loads (plan 0064 A6).
	"databases.slow_queries_set":     handOver,
	"host.service_control_important": handOver,
	"host.disk_clean_logs":           handOver,
	"host.swap_make":                 handOver,
	"host.swap_remove":               handOver,
	"host.autoupdates_set":           handOver,
	"host.updates_set":               handOver,
	"host.ssh_key_remove":            handOver,
	"host.ssh_set":                   handOver,
	"host.terminal_off":              handOver,
	"host.folder_allow":              handOver,
	"host.folder_remove":             handOver,
	"host.firewall_set":              handOver,
	"host.repair_serverdock":         handOver,
	"host.repair_packages":           handOver,
	// Restarting the server and installing updates (plan 0049 D4, amends ADR 0052).
	"host.reboot":          destroy,
	"host.updates_upgrade": destroy,
}

var (
	handOver = pinned{risk: RiskMutate, scope: ScopeAdmin, sensitive: true, sessionOnly: true, recentCode: true}
	destroy  = pinned{risk: RiskDestructive, scope: ScopeAdmin, sensitive: true, sessionOnly: true, recentCode: true}
)

// TakesOwnCode says the action is pinned to a one-time code in its input, which it checks
// and uses up: guessing it is slowed as at reauth.
func TakesOwnCode(name string) bool {
	p, ok := pinnedOf(name)
	return ok && p.ownCode
}

// pinnedOf is what name is pinned to; a read's risk is Read.
func pinnedOf(name string) (pinned, bool) {
	if p, ok := pinnedReads[name]; ok {
		p.risk = RiskRead
		return p, true
	}
	if p, ok := pinnedChanges[name]; ok {
		return p, true
	}
	if p, ok := pinnedMerged[name]; ok {
		return p, true
	}
	p, ok := pinnedRecentCode[name]
	return p, ok
}

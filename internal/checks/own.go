package checks

import "context"

// OwnIDs are the checks of `doctor` that read ServerDock's data. The dashboard's run by root
// leaves them and the database out, and the service makes them itself (plan 0049 D4).
func OwnIDs() []string { return []string{IDDataModes, IDDatabase, IDAgentToken} }

// OwnResults are the service's part of the dashboard's check: the permissions on its data and
// the old agent token. It reads files only. The database is not looked at: the server that
// answers runs on it.
func OwnResults(ctx context.Context, env Env) []Result {
	r := &runner{ctx: ctx, env: env}
	return append(r.checkDataModes(), r.checkLegacyAgentToken()...)
}

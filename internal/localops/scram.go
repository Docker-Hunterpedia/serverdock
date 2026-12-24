package localops

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// scramSecret is db_scram_secret: the stored SCRAM secret of one Postgres user. It reads over
// the container's socket, which the postgres image trusts; no password is involved.
func (h *handlers) scramSecret(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.DBScramSecretArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if _, err := h.container(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	// Check allows only [a-z0-9_] in the user, so it can stand in the statement.
	out, _, code, err := h.run(ctx, a.Container, []string{"psql", "-XqtA", "-w", "-U", a.User, "-d", "template1", "-c",
		"SELECT rolpassword FROM pg_authid WHERE rolname = '" + a.User + "'"},
		// Set at the connection: a time limit a person set for the role would cut even a SET.
		[]string{"PGOPTIONS=-c statement_timeout=0"})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, opErr(agent.CodeConflict, "the database did not answer for the stored password of %s", a.User)
	}
	secret := strings.TrimSpace(out)
	if !strings.HasPrefix(secret, "SCRAM-SHA-256$") {
		return nil, opErr(agent.CodeConflict, "the database does not store the password of %s as SCRAM-SHA-256", a.User)
	}
	return agentops.SCRAMSecret{Secret: agentops.Hide(secret)}.Reply(), nil
}

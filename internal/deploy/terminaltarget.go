package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// TerminalTarget is the container of the app's live version that a terminal opens in (plan
// 0047): the one instance names, as for the live logs. It has to run, and on this server.
func (l *LiveLogs) TerminalTarget(ctx context.Context, ref, instance string) (service int64, container string, err error) {
	if l == nil || l.Routes == nil {
		return 0, "", actions.Unavailable("terminals are not available on this server")
	}
	project, name, err := splitRef(ref)
	if err != nil {
		return 0, "", actions.InvalidInput("%v", err)
	}
	var server sql.NullString
	err = l.DB.R.QueryRowContext(ctx, `SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&server)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", actions.NotFound("no service %s/%s", project, name)
	}
	if err != nil {
		return 0, "", err
	}
	if server.Valid {
		return 0, "", actions.Conflict("Terminals work on this server only")
	}
	t, err := l.target(ctx, ref, instance)
	if errors.Is(err, ErrNoContainer) {
		return 0, "", actions.Conflict("%s", err.Error())
	}
	if err != nil {
		return 0, "", err
	}
	defer t.done()
	for _, c := range l.Routes.State().snapshot() {
		if c.ID == t.container && c.State == StateRunning {
			return t.service, t.container, nil
		}
	}
	return 0, "", actions.Conflict("the container is not running")
}

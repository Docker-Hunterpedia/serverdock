package main

import (
	"context"
	"database/sql"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// journalHider hides ServerDock's known secrets in lines of the server's journal (plan 0049
// D11): the key files of DATA and the secrets of every project's apps. It reads them when
// there are lines to show and keeps nothing. A secret that cannot be read means no lines.
func journalHider(db *sql.DB, secrets *deploy.Secrets, data string) func(context.Context, []string) ([]string, error) {
	return func(ctx context.Context, lines []string) ([]string, error) {
		own, err := knownSecrets(data)
		if err != nil {
			return nil, err
		}
		// A cleaned line holds no line break, and Lines keeps their number.
		text := redact.ForSecrets(own...).Lines(strings.Join(lines, "\n"))
		rows, err := db.QueryContext(ctx, `SELECT name FROM projects ORDER BY name`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var projects []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return nil, err
			}
			projects = append(projects, name)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, p := range projects {
			rd, err := secrets.ForProject(ctx, p)
			if err != nil {
				return nil, err
			}
			text = rd.Lines(text)
		}
		return strings.Split(text, "\n"), nil
	}
}

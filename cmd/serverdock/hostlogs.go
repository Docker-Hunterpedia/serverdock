package main

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// journalSecretsAge is how long a follow of the logs may go on with the secrets read before.
const journalSecretsAge = time.Minute

// journalSecrets hides ServerDock's secrets in lines of the server's journal (plan 0049 D11):
// the key files of DATA, everything the database keeps sealed (as the support bundle does),
// and each project's secrets with their parts. A secret that cannot be read means no lines.
//
// Opening a log reads them anew. A follow, every few seconds, uses what was read at most a
// minute ago. Nothing runs by itself: what is too old is let go at the next use, so after
// the last look at a log the values stay in memory until then. A secret saved since the last
// read is hidden at the next opening, or after a minute of following.
type journalSecrets struct {
	db      *sql.DB
	secrets *deploy.Secrets
	data    string
	now     func() time.Time

	mu   sync.Mutex
	held []*redact.Redactor
	at   time.Time
}

func journalHider(db *sql.DB, secrets *deploy.Secrets, data string) func(context.Context, []string, bool) ([]string, error) {
	return (&journalSecrets{db: db, secrets: secrets, data: data, now: time.Now}).hide
}

func (j *journalSecrets) hide(ctx context.Context, lines []string, follow bool) ([]string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if age := j.now().Sub(j.at); !follow || age < 0 || age >= journalSecretsAge {
		j.held = nil
	}
	if j.held == nil {
		held, err := j.read(ctx)
		if err != nil {
			return nil, err
		}
		j.held, j.at = held, j.now()
	}
	// A cleaned line holds no line break, and Lines keeps their number.
	text := strings.Join(lines, "\n")
	for _, r := range j.held {
		text = r.Lines(text)
	}
	return strings.Split(text, "\n"), nil
}

func (j *journalSecrets) read(ctx context.Context) ([]*redact.Redactor, error) {
	own, err := knownSecrets(j.data)
	if err != nil {
		return nil, err
	}
	sealed, err := sealedSecretValues(ctx, j.db, j.data)
	if err != nil {
		return nil, err
	}
	held := []*redact.Redactor{redact.ForSecrets(append(own, sealed...)...)}
	rows, err := j.db.QueryContext(ctx, `SELECT name FROM projects ORDER BY name`)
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
		r, err := j.secrets.ForProject(ctx, p)
		if err != nil {
			return nil, err
		}
		held = append(held, r)
	}
	return held, nil
}

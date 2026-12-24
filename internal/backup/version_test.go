package backup

import (
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A backup of a newer major version is never restored, and one of unknown version only where
// that is safe.
func TestRestoreVersions(t *testing.T) {
	g := newRig(t)
	g.database("redis")
	g.target()
	g.manualBackup()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := g.st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var copied string
	g.st.R.QueryRow(`SELECT engine_version FROM backups WHERE id = 1`).Scan(&copied)
	if copied != "7.4" {
		t.Fatal("the backup did not copy the version:", copied)
	}
	restore := func() (QueuedOut, error) {
		out, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": 1}, "shop/db")
		if err != nil {
			return QueuedOut{}, err
		}
		q := out.(QueuedOut)
		g.st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE id = ?`, q.Job)
		return q, nil
	}
	exec(`UPDATE backups SET engine_version = '8.8' WHERE id = 1`)
	if _, err := restore(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "of version 8.8") {
		t.Fatal(err)
	}
	// Older into newer is fine.
	exec(`UPDATE backups SET engine_version = '7.4'`)
	exec(`UPDATE databases SET engine_version = '8.8'`)
	if q, err := restore(); err != nil || q.Note != "" {
		t.Fatal(q, err)
	}
	// Unknown, and no upgrade on record.
	exec(`UPDATE backups SET engine_version = NULL`)
	if q, err := restore(); err != nil || q.Note != unknownVersionNote {
		t.Fatal(q, err)
	}
	// Unknown, older than the first upgrade: it is that upgrade's from_version.
	upgrade := func(at string) {
		exec(`DELETE FROM volume_switches`)
		exec(`INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, from_version, to_version, created_at)
			VALUES (1, 'data', 'upgrade', '', 'aaaaaaaa', '/data', '/data', 'a', 'b', '8.8', '8.8', ?)`, at)
	}
	exec(`UPDATE databases SET engine_version = '7.4'`)
	upgrade("9999-01-01T00:00:00.000Z")
	if _, err := restore(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "of version 8.8") {
		t.Fatal(err)
	}
	// Unknown, made after an upgrade.
	upgrade("2000-01-01T00:00:00.000Z")
	if _, err := restore(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "after an upgrade") {
		t.Fatal(err)
	}
}

package previews

// The memory of a preview (plan 0045): every container is capped by the settings, but a
// database never below what its engine needs to start and be filled.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// databaseMemoryMB is the limit of a preview's copy of the database service source.
func databaseMemoryMB(ctx context.Context, q querier, source int64, engine string, limit int) (int, error) {
	floor := backup.EngineMemoryMB(engine, 0)
	switch engine {
	case databases.MySQL, databases.MongoDB:
		floor = 1024 // MySQL 8.4 is killed under 512 MB while a dump loads
	case databases.Redis: // keeps its data in memory
		var raw int64
		err := q.QueryRowContext(ctx, `SELECT ifnull(raw_bytes, 0) FROM backups WHERE service_id = ? AND state = 'verified' AND missing_at IS NULL
			ORDER BY started_at DESC, id DESC LIMIT 1`, source).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		floor = backup.EngineMemoryMB(engine, raw)
	}
	return max(limit, floor), nil
}

// previewMemoryMB is what one preview of the project may use in all, and how many containers
// that is. compose: a Compose file may add services, so they are counted.
func previewMemoryMB(ctx context.Context, q querier, project int64, limit int, compose bool) (total, containers int, err error) {
	if compose {
		total, containers = extraServices*limit, extraServices
	}
	rows, err := q.QueryContext(ctx, `SELECT s.id, ifnull(db.engine, ''), ifnull(s.processes_json, '[]') FROM services s LEFT JOIN databases db ON db.service_id = s.id
		WHERE s.project_id = ?`, project)
	if err != nil {
		return 0, 0, err
	}
	type svc struct {
		id                int64
		engine, processes string
	}
	var list []svc
	for rows.Next() {
		var s svc
		if err := rows.Scan(&s.id, &s.engine, &s.processes); err != nil {
			rows.Close()
			return 0, 0, err
		}
		list = append(list, s)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, 0, err
	}
	for _, s := range list {
		if s.engine != "" {
			mb, err := databaseMemoryMB(ctx, q, s.id, s.engine, limit)
			if err != nil {
				return 0, 0, err
			}
			total, containers = total+mb, containers+1
			continue
		}
		var processes []json.RawMessage
		if json.Unmarshal([]byte(s.processes), &processes) != nil {
			return 0, 0, errors.New("previews: a service's processes cannot be read")
		}
		n := 1 + len(processes)
		total, containers = total+n*limit, containers+n
	}
	return total, containers, nil
}

// serverMemoryBytes is the memory of the server previews run on, 0 when unknown.
func serverMemoryBytes(ctx context.Context, q querier, server string, host func() int64) (int64, error) {
	if server == "" {
		if host == nil {
			return 0, nil
		}
		return host(), nil
	}
	var raw sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT info_json FROM servers WHERE name = ?`, server).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return serverInfo(raw).MemBytes, nil
}

// tooSmall says why a server cannot hold a preview with a copy of data; "" when it can, or
// its memory is not known.
func tooSmall(previewMB int, serverBytes int64) string {
	have := serverBytes >> 20
	if serverBytes == 0 || have >= int64(previewMB+databases.SumReserveMB) {
		return ""
	}
	return fmt.Sprintf("a preview with a copy of a database may use %d MB and %d MB stay free for the server, which has %d MB: no copy is made here", previewMB, databases.SumReserveMB, have)
}

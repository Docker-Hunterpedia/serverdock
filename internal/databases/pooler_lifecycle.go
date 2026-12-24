package databases

// What a database's pooler does when its database is deleted or copied (plan 0042 E2).

import (
	"context"
	"database/sql"
	"errors"
)

const poolerClonedNote = "the pooler's password file is not copied: deploy the database, then press Update pooler"

// DeleteFirst names a database's pooler: the database's delete job deletes it first
// (deploy.DataHooks).
func (p *Pooler) DeleteFirst(ctx context.Context, service int64) ([]int64, error) {
	var id int64
	err := p.d.DB.R.QueryRowContext(ctx, `SELECT service_id FROM db_poolers WHERE database_id = ?`, service).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("the database's pooler could not be read")
	}
	return []int64{id}, nil
}

// Cloned gives a copied pooler its row, pointing at the copy's database (deploy.DataHooks).
// Databases are copied first: services go by name, and <db> sorts before <db>-pool.
func (p *Pooler) Cloned(ctx context.Context, tx *sql.Tx, source, clone int64, note func(string, ...any)) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at)
		SELECT ?1, n.id, d.mode, d.max_clients, d.pool_size, ?3 FROM db_poolers d
		JOIN services old ON old.id = d.database_id
		JOIN services copy ON copy.id = ?1
		JOIN services n ON n.project_id = copy.project_id AND n.name = old.name
		WHERE d.service_id = ?2`, clone, source, p.d.Now().UTC().Format(timeLayout))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		note("%s", poolerClonedNote)
	}
	return nil
}

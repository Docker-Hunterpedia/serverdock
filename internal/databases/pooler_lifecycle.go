package databases

// What a database's pooler does when its database is deleted or copied (plan 0042 E2).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const poolerClonedNote = "the pooler's password file is not copied: deploy the database, then press Update pooler"

// BeforeDelete deletes a database's pooler before the database (deploy.DataHooks). The
// pooler's delete is a job of the same actor as the database's, so it outlives a kill; this
// waits for it. A service without a pooler is left alone.
func (p *Pooler) BeforeDelete(ctx context.Context, service int64) error {
	var id int64
	var ref string
	err := p.d.DB.R.QueryRowContext(ctx, `SELECT s.id, p.name || '/' || s.name FROM db_poolers d JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id WHERE d.database_id = ?`, service).Scan(&id, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("the database's pooler could not be read")
	}
	var job int64
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'running'`,
		jobs.KindServiceDelete, jobs.LockKey(service)).Scan(&job); err != nil || p.d.Jobs == nil {
		return fmt.Errorf("delete the pooler %s first", ref)
	}
	j, err := jobs.NewStore(p.d.DB, p.d.Now).Get(ctx, job)
	if err != nil {
		return fmt.Errorf("delete the pooler %s first", ref)
	}
	if _, err := p.d.Jobs.EnqueueDelete(ctx, jobs.NewDelete{ServiceID: id, Target: ref, Actor: j.Actor, StopGraceS: 10}); err != nil && !errors.Is(err, jobs.ErrServiceDeleting) {
		return fmt.Errorf("the delete of the pooler %s could not be queued", ref)
	}
	ctx, cancel := context.WithTimeout(ctx, p.deleteWait)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		var there int
		if err := p.d.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM services WHERE id = ?`, id).Scan(&there); err != nil {
			break
		}
		if there == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the pooler %s is still being deleted; delete the database again", ref)
		case <-tick.C:
		}
	}
	return fmt.Errorf("the pooler %s is still being deleted; delete the database again", ref)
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

package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// PreviewKit is what previews (plan 0045) use of the services' code: every method works in
// the caller's write transaction, so that a preview's project, its settings and its jobs
// appear in one step. RegisterServiceActions fills it.
type PreviewKit struct{ d *svcDeps }

func errNoKit() error { return actions.Unavailable("previews are not available on this server") }

// Ready reports whether the kit was filled.
func (k *PreviewKit) Ready() bool { return k != nil && k.d != nil && k.d.Box != nil }

// Copy makes project as a copy of base that is environment name of it, as
// environments.create with names only does: no secret, no data, nothing deployed. It is
// made on server ("" this one). It does not add the project to any alert channel. A project of that name is never taken over.
func (k *PreviewKit) Copy(ctx context.Context, tx *sql.Tx, actor actions.Actor, base, project, environment, server string) error {
	if !k.Ready() {
		return errNoKit()
	}
	if err := checkParent(ctx, tx, base, environment, project); err != nil {
		return err
	}
	if _, err := k.d.cloneProject(ctx, tx, actions.Call{Actor: actor}, CloneIn{From: base, To: project, Secrets: CloneSecretNames, server: &server}); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE projects SET environment = ?, environment_of = (SELECT name FROM projects WHERE name = ?) WHERE name = ?`, environment, base, project)
	return err
}

// PreviewVar is one variable of a preview's service.
type PreviewVar struct {
	Name, Value string
	Secret      bool
	// Ref is carried from the service it is copied from; a preview never resolves it, so
	// its deploy fails and says so (plan 0051 D7). A preview's own variables have none.
	Ref bool
}

// Env is the saved variables of a service.
func (k *PreviewKit) Env(ctx context.Context, tx *sql.Tx, service int64) ([]PreviewVar, error) {
	if !k.Ready() {
		return nil, errNoKit()
	}
	var version sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT env_version_id FROM services WHERE id = ?`, service).Scan(&version); err != nil || !version.Valid {
		return nil, err
	}
	_, doc, err := openEnvVersion(ctx, tx, k.d.Box, service, version.Int64)
	if err != nil {
		return nil, err
	}
	out := make([]PreviewVar, len(doc.Vars))
	for i, v := range doc.Vars {
		out[i] = PreviewVar{Name: v.Name, Value: v.Value, Secret: v.Secret, Ref: v.Ref}
	}
	return out, nil
}

// RailpackPort adds PORT, with the container port, to the variables of a preview's service
// that builds with Railpack and lists none: its app listens where PORT says, and a port is no
// secret.
func (k *PreviewKit) RailpackPort(ctx context.Context, tx *sql.Tx, service int64, vars []PreviewVar) ([]PreviewVar, error) {
	var port sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT s.container_port FROM services s JOIN git_sources g ON g.service_id = s.id
		WHERE s.id = ? AND g.method = 'railpack'`, service).Scan(&port)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return vars, nil
	case err != nil:
		return nil, err
	case port.Int64 == 0 || len(vars) >= policy.MaxEnvVars || slices.ContainsFunc(vars, func(v PreviewVar) bool { return v.Name == "PORT" }):
		return vars, nil
	}
	return append(vars, PreviewVar{Name: "PORT", Value: strconv.FormatInt(port.Int64, 10)}), nil
}

// SetEnv makes vars the whole of a service's variables. The same set again writes nothing.
func (k *PreviewKit) SetEnv(ctx context.Context, tx *sql.Tx, actor actions.Actor, service int64, vars []PreviewVar) error {
	had, err := k.Env(ctx, tx, service)
	if err != nil {
		return err
	}
	if len(had) == len(vars) {
		same := true
		for i := range had {
			same = same && had[i] == vars[i]
		}
		if same {
			return nil
		}
	}
	if len(vars) == 0 {
		_, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = NULL WHERE id = ?`, service)
		return err
	}
	doc := make([]envDocVar, len(vars))
	for i, v := range vars {
		doc[i] = envDocVar{Name: v.Name, Value: v.Value, Secret: v.Secret, Ref: v.Ref}
	}
	var version int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM service_env_versions WHERE service_id = ?`, service).Scan(&version); err != nil {
		return err
	}
	id, err := insertEnvVersion(ctx, tx, k.d.Box, service, version, doc, actor, k.d.stamp())
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE services SET env_version_id = ? WHERE id = ?`, id, service)
	return err
}

// Confine makes a copied service fit a preview (plan 0045, "What is in a preview"): no
// config files or cron jobs, one replica of every process, memory and processor capped, and
// the protection of the service it was copied from, without the request log.
func (k *PreviewKit) Confine(ctx context.Context, tx *sql.Tx, service, base int64, memoryMB, cpusMilli int) error {
	cpus := max(cpusMilli/50*50, 50)
	if _, err := tx.ExecContext(ctx, `UPDATE services SET file_version_id = NULL, replicas = 1,
		memory_mb = MIN(COALESCE(NULLIF(memory_mb, 0), ?2), ?2), cpus_milli = MIN(COALESCE(NULLIF(cpus_milli, 0), ?3), ?3) WHERE id = ?1`, service, max(memoryMB, 32), cpus); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cron_jobs WHERE service_id = ?`, service); err != nil {
		return err
	}
	var processes sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT processes_json FROM services WHERE id = ?`, service).Scan(&processes); err != nil {
		return err
	}
	if processes.Valid {
		var list []Process
		if err := json.Unmarshal([]byte(processes.String), &list); err != nil {
			return errors.New("the service's processes cannot be read")
		}
		for i := range list {
			list[i].Replicas = 1
			// 0 is "no limit", so it takes the preview's.
			list[i].MemoryMB = smallerLimit(max(memoryMB, 32), &list[i].MemoryMB)
			list[i].CPUsMilli = smallerLimit(cpus, &list[i].CPUsMilli)
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET processes_json = ? WHERE id = ?`, string(raw), service); err != nil {
			return err
		}
	}
	if base == 0 { // one the Compose file adds: it has the guard it was made with
		return nil
	}
	// Every column but the key, so that a setting added later is copied too.
	for _, table := range []struct{ name, key string }{{"app_guard", "service_id"}, {"guard_rules", "id"}} {
		rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) WHERE name NOT IN ('service_id', ?) ORDER BY cid`, table.name, table.key)
		if err != nil {
			return err
		}
		var columns []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				rows.Close()
				return err
			}
			columns = append(columns, c)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		list := strings.Join(columns, ", ")
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE service_id = ?`, table.name), service); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %[1]s(service_id, %[2]s) SELECT ?, %[2]s FROM %[1]s WHERE service_id = ?`, table.name, list), service, base); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE app_guard SET log_mode = 'off' WHERE service_id = ?`, service)
	return err
}

// Deploy is the deploy of a preview's service with its settings now. With from, the service
// runs the image that from runs now (by id and digest), and that becomes its image; with 0
// it runs its own.
func (k *PreviewKit) Deploy(ctx context.Context, tx *sql.Tx, service, from int64) (jobs.NewDeploy, error) {
	var none jobs.NewDeploy
	if !k.Ready() {
		return none, errNoKit()
	}
	r, err := scanService(tx.QueryRowContext(ctx, `SELECT `+serviceCols+serviceFrom+` WHERE s.id = ?`, service))
	if err != nil {
		return none, err
	}
	f, err := loadFrozen(ctx, tx, service)
	if err != nil {
		return none, err
	}
	if from == 0 { // an image the preview's Compose file names
		return k.newDeploy(service, r.name, k.d.snapshotOf(r, r.imageRef, f))
	}
	var raw string
	var imageID, digest sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT d.snapshot_json, d.image_id, d.repo_digest FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, from).Scan(&raw, &imageID, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return none, actions.Conflict("%s has no live version to copy: deploy it in the project first", r.name)
	}
	if err != nil {
		return none, err
	}
	live, err := pinned(raw, imageID, digest)
	if err != nil {
		return none, err
	}
	snap := k.d.snapshotOf(r, live.ImageRef, f)
	snap.ImageID, snap.RepoDigest = live.ImageID, live.RepoDigest
	if live.ConfigFileID != 0 {
		if err := k.fileOf(ctx, tx, from, service, live, &snap); err != nil {
			return none, err
		}
	}
	n, err := k.newDeploy(service, r.name, snap)
	if err != nil {
		return none, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ?`, live.ImageRef, k.d.stamp(), service); err != nil {
		return none, err
	}
	return n, nil
}

func (k *PreviewKit) newDeploy(service int64, name string, snap Snapshot) (jobs.NewDeploy, error) {
	if err := snap.Validate(); err != nil {
		return jobs.NewDeploy{}, actions.Conflict("%s: %v", name, err)
	}
	out, err := snap.Marshal()
	if err != nil {
		return jobs.NewDeploy{}, err
	}
	return jobs.NewDeploy{ServiceID: service, Kind: "deploy", Snapshot: out, Settings: snap.Settings(),
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			return k.d.queueCheck(ctx, tx, service, snap, actions.Actor{})
		}}, nil
}

// fileOf lays the serverdock.toml of the version copied from from over the preview's
// settings, as that version runs: its port and whatever else it says. The limits of the
// preview stay the ceiling (layFile takes the smaller). The preview gets a copy of the file,
// sealed for its own service. Everything is read in tx: the preview's rows may be new.
func (k *PreviewKit) fileOf(ctx context.Context, tx *sql.Tx, from, service int64, live Snapshot, snap *Snapshot) error {
	data, err := openConfig(ctx, tx, k.d.Box, from, live.ConfigFileID)
	if err != nil {
		return err
	}
	file, err := appconfig.Read(data, appconfig.Options{Stored: true})
	if err != nil {
		return actions.Conflict("%v", err)
	}
	folder := live.Static != nil && folderSite(*live.Static)
	if err := overlayFile(snap, file, false, folder); err != nil {
		return err
	}
	vars, err := panelVars(ctx, tx, k.d.Box, service, snap.EnvVersionID)
	if err != nil {
		return err
	}
	if err := requireEnv(file, vars); err != nil {
		return err
	}
	if err := checkRefs(file, *snap, vars); err != nil {
		return err
	}
	snap.ConfigFileID, err = storeConfig(ctx, tx, k.d.Box, service, data, k.d.stamp())
	return err
}

// SendRoutes gives the proxy of the service's server its routes again: a preview's login
// changed, and without a deploy the old password would go on working.
func (k *PreviewKit) SendRoutes(ctx context.Context, service int64) error {
	if !k.Addresses() {
		return nil
	}
	ctx, _, err := k.d.onServer(ctx, service, false)
	if err != nil {
		return err
	}
	applied, notice, err := k.d.applyDomainChange(ctx, func() error { return nil }, "")
	if err == nil && !applied {
		err = actions.Conflict("%s", notice)
	}
	return err
}

// Addresses reports whether this server can give a preview a name (the embedded proxy).
func (k *PreviewKit) Addresses() bool {
	return k.Ready() && k.d.DomainStore != nil && k.d.Routes != nil && k.d.Routes.dom != nil
}

// Address gives a preview's service its name. servedBy, when not 0, is the stored wildcard
// whose certificate serves it: the name never gets one of its own.
func (k *PreviewKit) Address(ctx context.Context, tx *sql.Tx, service int64, name string, servedBy int64) error {
	if !k.Addresses() {
		return errNoKit()
	}
	added, err := k.d.DomainStore.AddTx(ctx, tx, domainstore.AddIn{Raw: name, ServiceID: service, PanelHosts: k.d.Routes.dom.cfg.PanelHosts()})
	if err != nil {
		return actions.Conflict("the address %s cannot be added: %v", name, err)
	}
	if servedBy == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE domains SET served_by_id = ?, acme_started_at = NULL WHERE name = ?`, servedBy, added.Name)
	return err
}

// Forget removes the rows of a preview's service whose server is revoked, so that the preview
// can be removed: nothing is sent there. after is called once tx is committed.
func (k *PreviewKit) Forget(ctx context.Context, tx *sql.Tx, service int64) (after func(), err error) {
	var revoked bool
	var busy int
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services v JOIN projects p ON p.id = v.project_id JOIN previews w ON w.project_id = p.id
			JOIN servers s ON s.name = p.server_name COLLATE NOCASE WHERE v.id = ?1 AND s.state = 'revoked'),
		(SELECT count(*) FROM deploys WHERE service_id = ?1 AND status IN ('queued', 'running'))`, service).Scan(&revoked, &busy)
	switch {
	case err != nil:
		return nil, err
	case !revoked:
		return nil, actions.Conflict("forget is only for a preview's service on a revoked server")
	case busy > 0:
		return nil, actions.Conflict("work is still queued or running for it")
	}
	if err := forgetRows(ctx, tx, service); err != nil {
		return nil, err
	}
	return func() { k.d.forgotten(context.WithoutCancel(ctx), service) }, nil
}

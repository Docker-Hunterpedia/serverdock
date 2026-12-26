package deploy

// serverdock.toml over a service's settings (plan 0044, A, "What wins"). The file is laid over
// the snapshot when it is made; no column of services is ever written from it. Its text is kept
// sealed, one row per service and content, and a snapshot names the row (config_file_id). The
// variables of its [env] are read from that row when a container is made.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// ConfigLostMessage is why a version whose serverdock.toml was lost with the master key is not
// run.
const ConfigLostMessage = "the serverdock.toml of this version was lost with the master key; build again"

const configGoneMessage = "the serverdock.toml this version ran with no longer exists; build again"

// refuseFile is a refusal that comes from what the file says.
func refuseFile(format string, args ...any) error {
	return actions.Conflict(appconfig.FileName+": "+format, args...)
}

// configOn says whether the service takes settings from a config file: a Git service has a
// switch; one without a Git source takes it for versions built from an upload.
func (f frozen) configOn(fromUpload bool) bool {
	if f.git {
		return f.configPath != nil
	}
	return fromUpload
}

// overlayFile lays file over s, which holds the panel's settings. A rollback runs no command,
// and takes a process the file names and the panel no longer has as gone.
func overlayFile(s *Snapshot, file appconfig.File, rollback, staticFolder bool) error {
	a := file.App
	switch {
	case s.Static != nil:
		if file.Static == nil && (a.Port != nil || a.Command != nil || a.Replicas != nil || a.Strategy != nil || a.StopGraceS != nil || a.DrainS != nil ||
			a.MemoryMB != nil || a.CPUsMilli != nil || file.Health != (appconfig.Health{}) || len(file.Processes) != 0) {
			return refuseFile("this app is a static site: use [static] instead of [app], [health] and [processes]")
		}
	case file.Static != nil:
		return refuseFile("[static] is for a static site, and this app is not one (an app becomes a static site only when it is created)")
	}
	if file.Static != nil {
		st, err := overlayStatic(*s.Static, *file.Static, staticFolder)
		if err != nil {
			return refuseFile("static.dir: %v", err)
		}
		s.Static = &st
	}
	if a.Port != nil {
		s.ContainerPort = *a.Port
	}
	if a.Command != nil {
		s.Command = slices.Clone(a.Command)
	}
	// Copies and limits: the smaller of the two. The panel's number is the ceiling.
	if a.Replicas != nil {
		s.Replicas = min(max(s.Replicas, 1), *a.Replicas)
		if s.Replicas == 1 {
			s.Replicas = 0
		}
	}
	s.MemoryMB = smallerLimit(s.MemoryMB, a.MemoryMB)
	s.CPUsMilli = smallerLimit(s.CPUsMilli, a.CPUsMilli)
	setting := strategySetting(*s)
	if a.Strategy != nil {
		setting = *a.Strategy
	}
	s.Strategy, s.StrategyForced = effectiveStrategy(setting, s.Mounts)
	if a.StopGraceS != nil {
		s.StopGraceS = *a.StopGraceS
	}
	if a.DrainS != nil {
		s.DrainS = *a.DrainS
	}
	if h := file.Health; h.Path != nil {
		s.Health.Kind, s.Health.Path = "http", *h.Path
	}
	// Times hold a job worker, so the panel's are the ceiling, as for memory.
	s.Health.TimeoutS = smallerLimit(s.Health.TimeoutS, file.Health.TimeoutS)
	if p := file.Health.Passes; p != nil {
		s.Health.Passes = *p
	}
	if len(file.Processes) != 0 {
		procs := slices.Clone(s.Processes)
		names := make([]string, 0, len(file.Processes))
		for n := range file.Processes {
			names = append(names, n)
		}
		slices.Sort(names)
		for _, name := range names {
			i := slices.IndexFunc(procs, func(p Process) bool { return p.Name == name })
			if i < 0 {
				if rollback {
					continue
				}
				return refuseFile("add `%s` on the Processes card first", name)
			}
			if c := file.Processes[name].Command; c != nil {
				procs[i].Command = slices.Clone(c)
			}
			if n := file.Processes[name].Replicas; n != nil {
				procs[i].Replicas = min(procs[i].Replicas, *n)
			}
		}
		s.Processes = procs
	}
	if !rollback {
		s.Before = fileCommand(file.Before, s.Before)
		s.After = fileCommand(file.After, s.After)
	}
	return nil
}

// overlayStatic sets the folder and the SPA rule of a static site. Which folder dir names, the
// image's or the repository's, depends on how the site is built.
func overlayStatic(site StaticSpec, file appconfig.Static, staticFolder bool) (StaticSpec, error) {
	site.Dir = file.Dir
	if file.SPA != nil {
		site.SPA = *file.SPA
	}
	if staticFolder {
		return site, site.ValidateFolder()
	}
	return site, site.Validate()
}

func smallerLimit(panel int, file *int) int {
	if file != nil && *file != 0 && (panel == 0 || *file < panel) {
		return *file
	}
	return panel
}

// fileCommand is the file's command in the place of the panel's, which it keeps when the
// file has none. It runs at most as long as the panel's one, and without one at most the
// usual 600 seconds.
func fileCommand(c *appconfig.Command, panel *DeployCommand) *DeployCommand {
	if c == nil {
		return panel
	}
	ceiling := DefaultCommandTimeoutS
	if panel != nil && panel.TimeoutS != 0 {
		ceiling = panel.TimeoutS
	}
	out := &DeployCommand{Command: slices.Clone(c.Command), TimeoutS: c.TimeoutS}
	if out.TimeoutS == 0 {
		out.TimeoutS = DefaultCommandTimeoutS
	}
	out.TimeoutS = min(out.TimeoutS, ceiling)
	return out
}

// checkRefs refuses a command of the file that refers to a variable the version will not
// have. The argument is named by its number only: the text is the file's.
func checkRefs(file appconfig.File, s Snapshot, panel []envDocVar) error {
	have := map[string]bool{}
	for _, v := range panel {
		have[v.Name] = true
	}
	for name := range file.Env {
		have[name] = true
	}
	check := func(key string, cmd []string) error {
		for i, a := range cmd {
			refs, err := policy.CommandRefs([]string{a})
			if err != nil || slices.ContainsFunc(refs, func(n string) bool { return !have[n] }) {
				return refuseFile("%s: argument %d refers to a variable the app does not have", key, i+1)
			}
		}
		return nil
	}
	if err := check("app.command", file.App.Command); err != nil {
		return err
	}
	for _, p := range s.Processes { // a process the version does not run is not judged
		if err := check("processes."+p.Name+".command", file.Processes[p.Name].Command); err != nil {
			return err
		}
	}
	return nil
}

// requireEnv refuses a deploy while a variable the file asks for is missing, and one whose
// variables with the file's are more than a container takes.
func requireEnv(file appconfig.File, panel []envDocVar) error {
	have := map[string]bool{}
	for _, v := range panel {
		have[v.Name] = true
	}
	for name := range file.Env {
		have[name] = true
	}
	var missing []string
	for _, n := range file.Require {
		if !have[n] {
			missing = append(missing, n)
		}
	}
	if len(missing) != 0 {
		return refuseFile("set these variables in the panel first: %s", agentNames(missing))
	}
	if len(have) > policy.MaxEnvVars {
		return refuseFile("the variables of the panel and of [env] together are more than %d", policy.MaxEnvVars)
	}
	return nil
}

// agentNames lists at most ten names.
func agentNames(names []string) string {
	s := ""
	for i, n := range names {
		if i == 10 {
			return s + " and " + strconv.Itoa(len(names)-i) + " more"
		}
		if i > 0 {
			s += ", "
		}
		s += n
	}
	return s
}

// panelVars are the variables of one env version of a service (none for version 0).
func panelVars(ctx context.Context, q rowQuerier, box *secretbox.Box, service, version int64) ([]envDocVar, error) {
	if version == 0 {
		return nil, nil
	}
	_, doc, err := openEnvVersion(ctx, q, box, service, version)
	if err != nil {
		return nil, actions.Conflict("the variables cannot be read right now (the master key or the stored version)")
	}
	return doc.Vars, nil
}

func configAAD(service int64, sum string) string {
	return "service_config_files/" + strconv.FormatInt(service, 10) + "/" + sum + "/body"
}

// storeConfig keeps data for the service, sealed, and returns its row. The same content is
// one row; one that was emptied by a lost key is filled again.
func storeConfig(ctx context.Context, tx *sql.Tx, box *secretbox.Box, service int64, data []byte, now string) (int64, error) {
	if box == nil {
		return 0, errors.New("the config file cannot be sealed: there is no key")
	}
	h := sha256.Sum256(data)
	sum := hex.EncodeToString(h[:])
	sealed, err := box.Seal(configAAD(service, sum), data)
	if err != nil {
		return 0, errors.New("the config file could not be sealed")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO service_config_files(service_id, sha256, body, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(service_id, sha256) DO UPDATE SET body = excluded.body WHERE body IS NULL`, service, sum, sealed, now); err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM service_config_files WHERE service_id = ? AND sha256 = ?`, service, sum).Scan(&id)
	return id, err
}

// openConfig reads the text of a config row of the service.
func openConfig(ctx context.Context, q rowQuerier, box *secretbox.Box, service, id int64) ([]byte, error) {
	var sum string
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT sha256, body FROM service_config_files WHERE id = ? AND service_id = ?`, id, service).Scan(&sum, &ct)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, actions.Conflict("%s", configGoneMessage)
	case err != nil:
		return nil, err
	case ct == nil:
		return nil, actions.Conflict("%s", ConfigLostMessage)
	case box == nil:
		return nil, actions.Conflict("the config file cannot be read right now (the master key)")
	}
	data, err := box.Open(configAAD(service, sum), ct)
	if err != nil {
		return nil, actions.Conflict("the config file cannot be read right now (the master key or the stored file)")
	}
	return data, nil
}

// readStored is a config row, parsed. It was checked when it was built; a panel variable that
// became secret since wins over the file anyway, so no names are passed.
func readStored(ctx context.Context, q rowQuerier, box *secretbox.Box, service, id int64) (appconfig.File, error) {
	data, err := openConfig(ctx, q, box, service, id)
	if err != nil {
		return appconfig.File{}, err
	}
	// Only a new file is judged for what looks like a secret: a later ServerDock that knows
	// more shapes must still start the versions that run today.
	file, err := appconfig.Read(data, appconfig.Options{Stored: true})
	if err != nil {
		return file, actions.Conflict("%v", err)
	}
	return file, nil
}

// applyFile lays the config row id of the service over s and records it there.
func (d *svcDeps) applyFile(ctx context.Context, service, id int64, s *Snapshot, f frozen, rollback bool) error {
	file, err := readStored(ctx, d.DB.R, d.Box, service, id)
	if err != nil {
		return err
	}
	return d.layFile(ctx, service, file, id, s, f, rollback)
}

func (d *svcDeps) layFile(ctx context.Context, service int64, file appconfig.File, id int64, s *Snapshot, f frozen, rollback bool) error {
	// A rollback's site is built as its target was, which the folder says.
	folder := f.staticFolder
	if rollback && s.Static != nil {
		folder = folderSite(*s.Static)
	}
	if err := overlayFile(s, file, rollback, folder); err != nil {
		return err
	}
	vars, err := panelVars(ctx, d.DB.R, d.Box, service, s.EnvVersionID)
	if err != nil {
		return err
	}
	if err := requireEnv(file, vars); err != nil {
		return err
	}
	if err := checkRefs(file, *s, vars); err != nil {
		return err
	}
	s.ConfigFileID = id
	if err := s.Validate(); err != nil {
		return refuseFile("%v", err)
	}
	return nil
}

// fromUpload says whether a version was built from an upload. Only a build that says it was
// made from Git counts against it: old build rows are removed. So a service whose Git source
// went counts as an upload once the row of the version's build is gone.
func fromUpload(ctx context.Context, q rowQuerier, imageID string) (bool, error) {
	var source string
	err := q.QueryRowContext(ctx, `SELECT source FROM builds WHERE image_id = ? ORDER BY id DESC LIMIT 1`, imageID).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return source == "upload", err
}

// withRowSettings puts the service's own port, health check and timings back into a snapshot
// copied from a version that took them from a file the service no longer reads.
func withRowSettings(s *Snapshot, r svcRow) {
	s.ContainerPort = int(r.containerPort.Int64)
	s.Health = SnapHealth{Kind: r.healthKind, Path: r.healthPath.String, TimeoutS: r.timeoutS, Passes: r.passes}
	s.DrainS, s.StopGraceS = r.drainS, r.graceS
	s.Strategy, s.StrategyForced = effectiveStrategy(r.strategy, s.Mounts)
}

// again is a redeploy or rollback: the file of that version, laid over the settings snap has
// now, or nothing of it when the service does not read one.
func (d *svcDeps) again(ctx context.Context, r svcRow, snap *Snapshot, f frozen, rollback bool) error {
	id := snap.ConfigFileID
	if id == 0 {
		return nil
	}
	upload, err := fromUpload(ctx, d.DB.R, snap.ImageID)
	if err != nil {
		return err
	}
	if f.configOn(upload) {
		return d.applyFile(ctx, r.id, id, snap, f, rollback)
	}
	snap.ConfigFileID = 0
	withRowSettings(snap, r)
	return nil
}

// checkFileRow runs in an enqueue's transaction: the row the snapshot names is still there,
// and a port from the file passes the rules of a change of the web port.
func checkFileRow(ctx context.Context, tx *sql.Tx, service int64, snap Snapshot) error {
	if snap.ConfigFileID == 0 {
		return nil
	}
	var there, exposed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM service_config_files WHERE id = ?1 AND service_id = ?2 AND body IS NOT NULL),
		EXISTS(SELECT 1 FROM services WHERE id = ?2 AND public_port IS NOT NULL) OR EXISTS(SELECT 1 FROM domains WHERE service_id = ?2)`,
		snap.ConfigFileID, service).Scan(&there, &exposed); err != nil {
		return err
	}
	if !there {
		// A clean-up took the copy between its making and here.
		return actions.Conflict("the serverdock.toml of this deploy was removed while it was being queued; try again")
	}
	if exposed && snap.ContainerPort != 0 {
		return checkWebPort(ctx, tx, service, snap.ContainerPort)
	}
	return nil
}

const noPortMessage = "this app has a domain or a public port, but this version names no port: put `port` in serverdock.toml, or set one in the app's Settings"

// portNeeded refuses a version that names no port while a domain or a public port sends
// visitors to the app and it has no saved port, which the routes fall back to: they would
// have nowhere to send them.
func portNeeded(ctx context.Context, q rowReader, service int64, snap Snapshot) error {
	if snap.ContainerPort != 0 || snap.Static != nil {
		return nil
	}
	var exposed bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services WHERE id = ?1 AND container_port IS NULL AND (public_port IS NOT NULL OR EXISTS(SELECT 1 FROM domains WHERE service_id = ?1)))`, service).Scan(&exposed); err != nil {
		return err
	}
	if exposed {
		return actions.Conflict("%s", noPortMessage)
	}
	return nil
}

// pruneConfigFiles removes the rows of a service that no kept build or deploy names.
func pruneConfigFiles(ctx context.Context, tx *sql.Tx, service int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM service_config_files WHERE service_id = ?1
		AND id NOT IN (SELECT config_file_id FROM builds WHERE service_id = ?1 AND config_file_id IS NOT NULL)
		AND id NOT IN (SELECT json_extract(snapshot_json, '$.config_file_id') FROM deploys
			WHERE service_id = ?1 AND json_valid(snapshot_json) AND json_extract(snapshot_json, '$.config_file_id') IS NOT NULL)`, service)
	if err != nil {
		return fmt.Errorf("old config files: %w", err)
	}
	return nil
}

// asTheFileSays is the configuration as the live version's file leaves it, to compare with
// that version: a setting the file overrides is not a change that waits for a deploy.
func (d *svcDeps) asTheFileSays(ctx context.Context, service int64, f frozen, active sql.NullString) frozen {
	live, err := ParseSnapshot(active.String)
	if err != nil || live.ConfigFileID == 0 {
		return f
	}
	if f.git && f.configPath == nil {
		return f
	}
	file, err := readStored(ctx, d.DB.R, d.Box, service, live.ConfigFileID)
	if err != nil {
		return f
	}
	s := live
	f.apply(&s, live.Strategy, false)
	if err := overlayFile(&s, file, true, f.staticFolder); err != nil {
		return f
	}
	f.command, f.memoryMB, f.cpusMilli = s.Command, s.MemoryMB, s.CPUsMilli
	f.replicas, f.processes, f.static = max(s.Replicas, 1), s.Processes, s.Static
	return f
}

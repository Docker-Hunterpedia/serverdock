package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Config files of a service (plan 0038, track E): the store and the actions
// services.files_get, services.files_set and services.file_reveal, and what a deploy does
// with them.
//
// They are kept like the variables (env.go): one immutable, encrypted JSON document per
// save, plain files too. The secret flag in the DECRYPTED document decides; paths_json is
// for display only and nothing reads it to decide. A deploy's snapshot freezes the version,
// and the agent writes the files into the new container before its first start.

const (
	fileDocVersion = 1
	// KeepFileVersions is how many of a service's newest file versions survive pruning,
	// besides the current one and those a queued, running or active deploy references.
	KeepFileVersions = 20
)

// FileMount is one config file of a container (its content is hidden from every print).
type FileMount = agentops.FileMount

// FilesLostMessage is why a deploy of a service whose files were lost with the master key
// is refused (admin reset --forget-app-secrets).
const FilesLostMessage = "Its config files were lost with the master key; save them again before deploying (a managed database: save an empty list, and ServerDock writes its own)"

// fileAAD is the secretbox AAD of one file version.
func fileAAD(service int64, version int) string {
	return fmt.Sprintf("service_file_versions/%d/v%d", service, version)
}

type fileDocItem struct {
	Path    string `json:"path"`
	Mode    int    `json:"mode"`
	Content string `json:"content"`
	Secret  bool   `json:"secret"`
}

type fileDoc struct {
	V     int           `json:"v"`
	Files []fileDocItem `json:"files"`
}

// ---- inputs and outputs ----

// FileIn is one file of services.files_set. Content is tagged secret for plain files too:
// that keeps it out of audit rows.
type FileIn struct {
	Path    string `json:"path" doc:"where the file appears in the container: an absolute path, neither inside nor above a volume or bind mount"`
	Content string `json:"content,omitempty" sd:"secret" doc:"UTF-8 text, at most 32 KiB (48 KiB for all files together); omit it when keep is true"`
	Mode    string `json:"mode,omitempty" doc:"0400, 0440, 0444, 0600, 0640 or 0644 (default 0444)"`
	Secret  bool   `json:"secret" doc:"the content of a secret file is never returned by files_get"`
	Keep    bool   `json:"keep,omitempty" doc:"keep the current content of this secret file (needs secret: true and no content)"`
}

// FilesSetIn is the input of services.files_set.
type FilesSetIn struct {
	Service     string   `json:"service" doc:"<project>/<service>"`
	BaseVersion int      `json:"base_version" doc:"the version number files_get returned (0 when there is none); a different current version is refused with 409"`
	Files       []FileIn `json:"files" doc:"the complete list of files, at most 20: what is not listed is removed"`
}

// parseFileMode reads a mode as it is written: octal digits.
func parseFileMode(s string) (int, error) {
	if s == "" {
		return policy.DefaultFileMode, nil
	}
	n, err := strconv.ParseUint(s, 8, 16)
	if err != nil || len(s) != 4 {
		n = 0 // refused below, with the list of modes
	}
	return int(n), policy.ValidateFileMode(int(n))
}

func fileModeText(m int) string { return fmt.Sprintf("%04o", m) }

// Validate implements actions.Validator. It never echoes a content.
func (in FilesSetIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.BaseVersion < 0 {
		return errors.New("base_version must be 0 or more")
	}
	set := make([]policy.ConfigFile, len(in.Files))
	for i, f := range in.Files {
		mode, err := parseFileMode(f.Mode)
		if err != nil {
			return fmt.Errorf("file %q: %w", shownPath(f.Path), err)
		}
		switch {
		case f.Keep && !f.Secret:
			return fmt.Errorf("file %q: keep needs secret: true (a secret file cannot be kept as a readable one)", shownPath(f.Path))
		case f.Keep && f.Content != "":
			return fmt.Errorf("file %q: keep takes no content", shownPath(f.Path))
		}
		set[i] = policy.ConfigFile{Path: f.Path, Mode: mode, Content: f.Content}
	}
	return policy.ValidateFileSet(set) // once more with the kept contents, in the transaction
}

func shownPath(s string) string { return agent.CleanText(s, 80) }

// FilesSetOut is the output of services.files_set.
type FilesSetOut struct {
	Service string `json:"service"`
	// Version is the service's current version number after the call (0: none).
	Version int `json:"version"`
	// Applied: the current version is the one the live deploy runs.
	Applied bool   `json:"applied"`
	Notice  string `json:"notice,omitempty"`
}

// FileOut is one file of services.files_get. A secret file has no content field.
type FileOut struct {
	Path    string  `json:"path"`
	Mode    string  `json:"mode"`
	Size    int     `json:"size" doc:"bytes"`
	Secret  bool    `json:"secret"`
	Content *string `json:"content,omitempty" doc:"files that are not secret only"`
}

// FilesGetOut is the output of services.files_get.
type FilesGetOut struct {
	Service string    `json:"service"`
	Version int       `json:"version" doc:"the current version number (0: none)"`
	Applied bool      `json:"applied" doc:"the current version is the one the live deploy runs"`
	Lost    bool      `json:"lost" doc:"the files were lost with the master key; save them again before deploying"`
	Files   []FileOut `json:"files"`
}

// FileRevealIn is the input of services.file_reveal.
type FileRevealIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Path    string `json:"path"`
}

// Validate implements actions.Validator.
func (in FileRevealIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return policy.ValidateFilePath(in.Path)
}

// FileRevealOut is the output of services.file_reveal.
type FileRevealOut struct {
	Service string `json:"service"`
	Path    string `json:"path"`
	Version int    `json:"version"`
	Content string `json:"content"`
}

func registerFileActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ServiceRefIn, FilesGetOut]{
		Name: "services.files_get", Summary: "A service's config files: paths, sizes, modes, which are secret, and the content of the ones that are not. The content of a secret file is never returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (FilesGetOut, error) {
			return d.filesGet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[FilesSetIn, FilesSetOut]{
		Name: "services.files_set", Summary: "Replace a service's config files (the complete list). They are written into the container before it starts, from the next deploy on.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in FilesSetIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in FilesSetIn) (FilesSetOut, error) {
			return d.filesSet(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[FileRevealIn, FileRevealOut]{
		Name: "services.file_reveal", Summary: "Show one secret config file of the current version. Needs fresh two-factor confirmation; API tokens and MCP cannot run it; the intent is recorded before the file is read.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true,
		Target: func(in FileRevealIn) string { return in.Service + "#" + in.Path },
		Execute: func(ctx context.Context, _ actions.Call, in FileRevealIn) (FileRevealOut, error) {
			return d.fileReveal(ctx, in)
		},
	})
}

// ---- reading ----

// fileState is what the file actions need to know about a service.
type fileState struct {
	id        int64
	lost      bool
	curID     int64 // 0: no current version
	curNumber int
	hasActive bool  // the service has a live deploy
	liveID    int64 // the live deploy's file version id (0: it runs with no files)
}

func (s fileState) applied() bool { return s.hasActive && s.curID == s.liveID }

func loadFileState(ctx context.Context, q rowQuerier, ref string) (fileState, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return fileState{}, actions.InvalidInput("%v", err)
	}
	var s fileState
	var lost int
	var cur, number, active, live sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT s.id, s.files_lost, s.file_version_id, cv.version, s.active_deploy_id,
		CAST(json_extract(d.snapshot_json, '$.file_version_id') AS INTEGER)
		FROM services s JOIN projects p ON p.id = s.project_id
		LEFT JOIN service_file_versions cv ON cv.id = s.file_version_id
		LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE p.name = ? AND s.name = ?`, project, name).Scan(&s.id, &lost, &cur, &number, &active, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return fileState{}, actions.NotFound("no service %s/%s", project, name)
	}
	if err != nil {
		return fileState{}, err
	}
	s.lost, s.curID, s.curNumber = lost == 1, cur.Int64, int(number.Int64)
	s.hasActive, s.liveID = active.Valid, live.Int64
	return s, nil
}

// errFilesGone: the version row does not exist (pruned, or deleted with a lost key).
var errFilesGone = errors.New("deploy: the file version no longer exists")

// errFilesUnreadable carries no detail on purpose, like errEnvUnreadable.
func errFilesUnreadable() error {
	return actions.Unavailable("the config files cannot be read right now (the master key or the stored version)")
}

// openFileVersion decrypts one version of one service: the row is read by both ids, and the
// AAD binds the ciphertext to the service and the version number.
func openFileVersion(ctx context.Context, q rowQuerier, box *secretbox.Box, service, versionID int64) (int, []fileDocItem, error) {
	var version int
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT version, ciphertext FROM service_file_versions WHERE id = ? AND service_id = ?`, versionID, service).Scan(&version, &ct)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, errFilesGone
	}
	if err != nil {
		return 0, nil, err
	}
	files, err := decodeFileVersion(box, service, version, ct)
	return version, files, err
}

func decodeFileVersion(box *secretbox.Box, service int64, version int, ct []byte) ([]fileDocItem, error) {
	if box == nil {
		return nil, errFilesUnreadable()
	}
	pt, err := box.Open(fileAAD(service, version), ct)
	if err != nil {
		return nil, errFilesUnreadable()
	}
	var doc fileDoc
	dec := json.NewDecoder(bytes.NewReader(pt))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil || doc.V != fileDocVersion {
		return nil, errFilesUnreadable()
	}
	return doc.Files, nil
}

// filesFail turns an internal failure into what the caller may see.
func (d *svcDeps) filesFail(err error, op string) error {
	var ue *actions.UserError
	var de *actions.DeniedError
	if errors.As(err, &ue) || errors.As(err, &de) {
		return err
	}
	d.Log.Error("files: "+op+" failed", "err", fmt.Sprintf("%T", err)) // the type only: nothing here may carry a content
	return errFilesUnreadable()
}

func (d *svcDeps) filesGet(ctx context.Context, in ServiceRefIn) (FilesGetOut, error) {
	st, err := loadFileState(ctx, d.DB.R, in.Service)
	if err != nil {
		return FilesGetOut{}, err
	}
	out := FilesGetOut{Service: in.Service, Version: st.curNumber, Applied: st.applied(), Lost: st.lost, Files: []FileOut{}}
	if st.curID == 0 {
		return out, nil
	}
	_, files, err := openFileVersion(ctx, d.DB.R, d.Box, st.id, st.curID)
	if err != nil {
		return FilesGetOut{}, d.filesFail(err, "files_get")
	}
	for _, f := range files {
		o := FileOut{Path: f.Path, Mode: fileModeText(f.Mode), Size: len(f.Content), Secret: f.Secret}
		if !f.Secret {
			o.Content = &f.Content
		}
		out.Files = append(out.Files, o)
	}
	return out, nil
}

func (d *svcDeps) fileReveal(ctx context.Context, in FileRevealIn) (FileRevealOut, error) {
	st, err := loadFileState(ctx, d.DB.R, in.Service)
	if err != nil {
		return FileRevealOut{}, err
	}
	if st.curID == 0 {
		return FileRevealOut{}, actions.NotFound("%s has no config files", in.Service)
	}
	version, files, err := openFileVersion(ctx, d.DB.R, d.Box, st.id, st.curID)
	if err != nil {
		return FileRevealOut{}, d.filesFail(err, "file_reveal")
	}
	for _, f := range files {
		if f.Path != in.Path {
			continue
		}
		if !f.Secret {
			return FileRevealOut{}, actions.InvalidInput("%s is not a secret file: services.files_get shows it", shownPath(in.Path))
		}
		return FileRevealOut{Service: in.Service, Path: f.Path, Version: version, Content: f.Content}, nil
	}
	return FileRevealOut{}, actions.NotFound("%s has no file %s", in.Service, shownPath(in.Path))
}

// ---- writing ----

// filesGate refuses files on a server whose agent cannot write them.
func (d *svcDeps) filesGate(ctx context.Context, service int64) error {
	server, err := d.serverOfServiceID(ctx, service)
	if err != nil || server == "" {
		return err
	}
	if d.Gate == nil {
		return actions.Conflict("config files on %s are not available here", agent.CleanText(server, 64))
	}
	if err := d.Gate.Check(ctx, RemoteServer(server), agent.CapDeploy, agent.CapFiles); err != nil {
		if errors.Is(err, ErrAgentTooOld) {
			return actions.ConflictCode("server_agent_old", "the agent on %s is older than this feature: upgrade it on the Servers page, then try again", agent.CleanText(server, 64))
		}
		return gateConflict(err)
	}
	return nil
}

func (d *svcDeps) filesSet(ctx context.Context, c actions.Call, in FilesSetIn) (FilesSetOut, error) {
	if d.Box == nil {
		return FilesSetOut{}, errFilesUnreadable()
	}
	if len(in.Files) > 0 {
		st, err := loadFileState(ctx, d.DB.R, in.Service)
		if err != nil {
			return FilesSetOut{}, err
		}
		if err := d.filesGate(ctx, st.id); err != nil {
			return FilesSetOut{}, err
		}
	}
	var out FilesSetOut
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		st, err := loadFileState(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		if err := d.bindGate(ctx, tx, c, st.id); err != nil { // a file can change what the program does with the host's files
			return err
		}
		if len(in.Files) > 0 { // files are written into a container, and a static site has none
			if err := refuseStatic(ctx, tx, st.id); err != nil {
				return err
			}
		}
		// Plan 0042: a database's settings files hold who may sign in and what it sends out.
		files := in.Files
		if engine, err := databaseEngine(ctx, tx, st.id); err != nil {
			return err
		} else if engine != "" {
			own, ok := databaseFiles(engine, files, st.lost)
			if !ok {
				return actions.Conflict("the config files of a managed database cannot be changed")
			}
			files = own
		}
		if in.BaseVersion != st.curNumber {
			return actions.Conflict("the config files were changed since you opened them; reload")
		}
		var cur []fileDocItem
		if st.curID != 0 {
			if _, cur, err = openFileVersion(ctx, tx, d.Box, st.id, st.curID); err != nil {
				return err
			}
		}
		next, err := resolveKeptFiles(files, cur)
		if err != nil {
			return err
		}
		mounts, err := loadMounts(ctx, tx, st.id)
		if err != nil {
			return err
		}
		if err := CheckFiles(configFiles(next), mounts); err != nil {
			return actions.InvalidInput("%v", err)
		}
		point := func(id any) error {
			_, err := tx.ExecContext(ctx, `UPDATE services SET file_version_id = ?, files_lost = 0, updated_at = ? WHERE id = ?`, id, d.stamp(), st.id)
			return err
		}
		out = FilesSetOut{Service: in.Service}

		// Rule 1: the set equals the current version.
		if (st.curID != 0 && slices.Equal(cur, next)) || (st.curID == 0 && len(next) == 0 && !st.lost) {
			out.Version, out.Applied, out.Notice = st.curNumber, st.applied(), "No changes."
			return nil
		}
		if err := accessGate(ctx, tx, c, st.id, d.Now()); err != nil {
			return err
		}
		// Rule 2: it equals the live deploy's version (or that has no files and the set is
		// empty): point back at it, write no version.
		if st.hasActive && st.liveID != st.curID {
			const same = "The files are the ones the live version runs."
			if st.liveID == 0 && len(next) == 0 {
				out.Applied, out.Notice = true, same
				return point(nil)
			}
			if st.liveID != 0 {
				n, live, err := openFileVersion(ctx, tx, d.Box, st.id, st.liveID)
				switch {
				case errors.Is(err, errFilesGone):
				case err != nil:
					return err
				case slices.Equal(live, next):
					out.Version, out.Applied, out.Notice = n, true, same
					return point(st.liveID)
				}
			}
		}
		// Rule 3: a new version.
		var top sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(version) FROM service_file_versions WHERE service_id = ?`, st.id).Scan(&top); err != nil {
			return err
		}
		version := int(top.Int64) + 1
		id, err := insertFileVersion(ctx, tx, d.Box, st.id, version, next, c.Actor, d.stamp())
		if err != nil {
			return err
		}
		if err := point(id); err != nil {
			return err
		}
		out.Version, out.Notice = version, savedText(ctx, tx, st.id, "Saved. Deploy to apply.")
		return pruneFileVersions(ctx, tx, st.id, id)
	})
	if err != nil {
		return FilesSetOut{}, d.filesFail(err, "files_set")
	}
	return out, nil
}

func configFiles(files []fileDocItem) []policy.ConfigFile {
	out := make([]policy.ConfigFile, len(files))
	for i, f := range files {
		out[i] = policy.ConfigFile{Path: f.Path, Mode: f.Mode, Content: f.Content}
	}
	return out
}

// resolveKeptFiles builds the new list, sorted by path, taking each kept content from the
// current version. Only a file that is secret there can be kept, and it stays secret.
func resolveKeptFiles(files []FileIn, cur []fileDocItem) ([]fileDocItem, error) {
	out := make([]fileDocItem, 0, len(files))
	for _, f := range files {
		mode, err := parseFileMode(f.Mode)
		if err != nil {
			return nil, actions.InvalidInput("%v", err)
		}
		item := fileDocItem{Path: f.Path, Mode: mode, Content: f.Content, Secret: f.Secret}
		if f.Keep {
			i := slices.IndexFunc(cur, func(o fileDocItem) bool { return o.Path == f.Path && o.Secret })
			if i < 0 || !f.Secret {
				return nil, actions.InvalidInput("file %q has no secret content to keep in the current version: give its content", shownPath(f.Path))
			}
			item.Content = cur[i].Content
		}
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b fileDocItem) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// CheckFiles is every rule that a service's config files are held to beside each one's own
// input: files.set, a deploy, and an adoption's dry run and start run this one function, so a
// rule added here holds in all of them. mounts are the service's final ones.
func CheckFiles(files []policy.ConfigFile, mounts []SnapMount) error {
	if err := policy.ValidateFileSet(files); err != nil {
		return err
	}
	for _, f := range files {
		for _, m := range mounts {
			if err := policy.CheckFileMount(f.Path, m.Target); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkFileMounts refuses files that are inside or above one of the mounts.
func checkFileMounts(files []fileDocItem, mounts []SnapMount) error {
	for _, f := range files {
		for _, m := range mounts {
			if err := policy.CheckFileMount(f.Path, m.Target); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkMountsKeepFiles is the same rule for services.set_volumes, on the current files.
// Files that cannot be read now do not hold up a storage change: the deploy checks again.
func (d *svcDeps) checkMountsKeepFiles(ctx context.Context, tx *sql.Tx, service int64) error {
	var id sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT file_version_id FROM services WHERE id = ?`, service).Scan(&id); err != nil || !id.Valid {
		return err
	}
	_, files, err := openFileVersion(ctx, tx, d.Box, service, id.Int64)
	if err != nil {
		return nil
	}
	mounts, err := loadMounts(ctx, tx, service)
	if err != nil {
		return err
	}
	if err := checkFileMounts(files, mounts); err != nil {
		return actions.InvalidInput("%v", err)
	}
	return nil
}

// insertFileVersion seals files as version number `version` of the service and inserts it.
// The caller points the service at the row it returns.
func insertFileVersion(ctx context.Context, tx *sql.Tx, box *secretbox.Box, service int64, version int, files []fileDocItem, actor actions.Actor, stamp string) (int64, error) {
	pt, err := json.Marshal(fileDoc{V: fileDocVersion, Files: files})
	if err != nil {
		return 0, err
	}
	ct, err := box.Seal(fileAAD(service, version), pt)
	if err != nil {
		return 0, errFilesUnreadable()
	}
	type pathFlag struct {
		Path   string `json:"path"`
		Secret bool   `json:"secret"`
	}
	flags := make([]pathFlag, len(files))
	for i, f := range files {
		flags[i] = pathFlag{f.Path, f.Secret}
	}
	paths, err := json.Marshal(flags)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO service_file_versions (service_id, version, ciphertext, paths_json, actor_kind, actor_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, service, version, ct, string(paths), string(actor.Kind()), actor.ID(), stamp)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// pruneFileVersions deletes the service's old versions on a write, by pruneEnvVersions' rule.
func pruneFileVersions(ctx context.Context, tx *sql.Tx, service, current int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM service_file_versions
		WHERE service_id = ?1 AND id != ?2
		AND version <= (SELECT MAX(version) FROM service_file_versions WHERE service_id = ?1) - ?3
		AND id NOT IN (
			SELECT CAST(json_extract(d.snapshot_json, '$.file_version_id') AS INTEGER) FROM deploys d
			WHERE d.service_id = ?1 AND json_extract(d.snapshot_json, '$.file_version_id') IS NOT NULL
			AND (d.status IN ('queued', 'running') OR d.id = (SELECT active_deploy_id FROM services WHERE id = ?1) OR d.id = `+keptVersion("?1")+`))`,
		service, current, KeepFileVersions)
	return err
}

// ---- in a deploy ----

// Codes of a deploy that ends because of its config files.
const (
	CodeFilesLost       = "files_lost"       // the service's files were lost with the master key
	CodeFilesGone       = "files_gone"       // the file version the deploy runs with no longer exists
	CodeFilesUnreadable = "files_unreadable" // the files cannot be decrypted right now
	CodeFilesFailed     = "files_failed"     // a file could not be written into the new container
)

// canWriteFiles: this server always can; an enrolled one when its agent lists the capability.
func (r *Runner) canWriteFiles() bool {
	return !r.bundled || r.server.Local || r.lease == nil || r.lease.HasCap(agent.CapFiles)
}

// needFiles refuses, before anything is pulled, a deploy whose files cannot be read, are in
// the way of a mount, or cannot be written by the server's agent.
func (rn *run) needFiles(ctx context.Context) *failure {
	files, f := rn.loadFiles(ctx)
	if f != nil || len(files) == 0 || rn.r.canWriteFiles() {
		return f
	}
	return &failure{code: CodeAgentTooOld, msg: "this app has config files, and the agent on " + rn.r.server.String() + " is too old to write them: upgrade it on the Servers page"}
}

// loadFiles decrypts the file version the snapshot froze and checks it again: against the
// rules, and against the mounts of this deploy (a rollback has the mounts of now). It fails
// closed, like loadEnv, and no error carries a content or a cause.
func (rn *run) loadFiles(ctx context.Context) ([]FileMount, *failure) {
	var lost int
	var version sql.NullInt64
	var ct []byte
	err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.files_lost, v.version, v.ciphertext FROM services s
		LEFT JOIN service_file_versions v ON v.id = ? AND v.service_id = s.id WHERE s.id = ?`, rn.snap.FileVersionID, rn.svc.id).Scan(&lost, &version, &ct)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, rn.ctxFailure(ctx)
	case err != nil:
		return nil, rn.dbFailure(ctx, err)
	case lost == 1:
		return nil, &failure{code: CodeFilesLost, msg: FilesLostMessage}
	case rn.snap.FileVersionID == 0:
		return nil, nil
	case !version.Valid:
		return nil, &failure{code: CodeFilesGone, msg: "the config files this deploy was queued with no longer exist; save them again or deploy again"}
	}
	doc, err := decodeFileVersion(rn.r.cfg.Box, rn.svc.id, int(version.Int64), ct)
	if err != nil {
		return nil, &failure{code: CodeFilesUnreadable, msg: "the config files cannot be read right now (the master key or the stored version)"}
	}
	if err := CheckFiles(configFiles(doc), rn.snap.Mounts); err != nil {
		return nil, &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
	}
	files := make([]FileMount, len(doc))
	for i, f := range doc {
		files[i] = FileMount{Path: f.Path, Mode: f.Mode, Secret: f.Secret, Content: f.Content}
	}
	return files, nil
}

// putFiles writes the deploy's config files into the container that was just created. A
// failure ends the deploy, which removes the container: it never starts without its files.
func (rn *run) putFiles(ctx context.Context) *failure {
	if len(rn.input.Files) == 0 {
		return nil
	}
	err := rn.r.cfg.Ops.FilesPut(ctx, rn.cid, rn.input.Files)
	rn.op(ctx, err)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return rn.ctxFailure(ctx)
	}
	return &failure{code: CodeFilesFailed, msg: "a config file could not be written into the new version: " + rn.opText(err, "Docker did not answer")}
}

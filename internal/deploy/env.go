package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Environment variables and secrets (plan 0005 step 5): the env store and the
// actions services.env_get, services.env_set and services.env_reveal.
//
// BUILT, NOT REGISTERED. RegisterEnvActions exists and is tested, but nothing in
// cmd/serverdock calls it: the actions are registered on the server in step 7,
// once a deploy reads the env version (a variable saved before that would never
// reach a container).
//
// An env version is an immutable, encrypted JSON document, one per save:
// {"v":1,"vars":[{"name","value","secret"}]}. Plain values are encrypted too. The
// secret flag in the DECRYPTED document is authoritative; names_json is for
// display only and no decision reads it. The AAD is
// "service_env_versions/<service id>/v<version>", known before the insert, so a
// version is sealed and inserted in one step. Decryption happens only here, in
// the check stage and in secretsFor. Nothing is cached.

const (
	envDocVersion = 1
	// KeepEnvVersions is how many of a service's newest env versions survive
	// pruning, besides the current one and every version a queued, running or
	// active deploy references.
	KeepEnvVersions = 20
)

// envAAD is the secretbox AAD of one env version.
func envAAD(service int64, version int) string {
	return fmt.Sprintf("service_env_versions/%d/v%d", service, version)
}

type envDocVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
	// Ref: the value holds a reference to a shared variable, or an escaped one, and is
	// expanded at deploy (plan 0051 D6). Never set on what was saved before it existed.
	Ref bool `json:"ref,omitempty"`
}

type envDoc struct {
	V    int         `json:"v"`
	Vars []envDocVar `json:"vars"`
}

// EnvDeps are what the env actions need.
type EnvDeps struct {
	DB *store.Store
	// Box opens and seals the versions. Nil (a key that could not be loaded)
	// makes every env action answer 503.
	Box *secretbox.Box
	Now func() time.Time
	Log *slog.Logger
	// Codes uses up the one-time code of projects.variables_reveal.
	Codes interface {
		UseCode(ctx context.Context, sessionPublicID, code string) error
	}
}

type envActions struct{ EnvDeps }

// ---- inputs and outputs ----

// EnvVarIn is one variable of services.env_set. Every Value is tagged secret,
// plain ones too: that only keeps them out of audit rows.
type EnvVarIn struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty" sd:"secret" doc:"the value; omit it when keep is true"`
	Secret bool   `json:"secret" doc:"a secret is never returned by env_get; at least 8 bytes"`
	Keep   bool   `json:"keep,omitempty" doc:"keep the current secret of this name unchanged (needs secret: true and no value)"`
}

// EnvSetIn is the input of services.env_set.
type EnvSetIn struct {
	Service     string     `json:"service" doc:"<project>/<service>"`
	BaseVersion int        `json:"base_version" doc:"the version number env_get returned (0 when there is none); a different current version is refused with 409"`
	Vars        []EnvVarIn `json:"vars" doc:"the complete list of variables: what is not listed is removed"`
}

// keepPad stands in for a kept secret's value where only the size matters.
const keepPad = "xxxxxxxx"

// Validate implements actions.Validator. It never echoes a value.
func (in EnvSetIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.BaseVersion < 0 {
		return errors.New("base_version must be 0 or more")
	}
	vars := make([]policy.EnvVar, 0, len(in.Vars))
	for _, v := range in.Vars {
		if v.Keep {
			switch {
			case !v.Secret:
				return fmt.Errorf("variable %q: keep needs secret: true (a secret cannot be kept as a plain variable)", shownName(v.Name))
			case v.Value != "":
				return fmt.Errorf("variable %q: keep takes no value", shownName(v.Name))
			}
			vars = append(vars, policy.EnvVar{Name: v.Name, Value: keepPad, Secret: true})
			continue
		}
		vars = append(vars, policy.EnvVar{Name: v.Name, Value: v.Value, Secret: v.Secret})
	}
	return policy.ValidateEnvSet(vars)
}

func shownName(s string) string {
	if len(s) > 48 {
		s = s[:48]
	}
	return strings.ToValidUTF8(s, "?")
}

// EnvSetOut is the output of services.env_set.
type EnvSetOut struct {
	Service string `json:"service"`
	// Version is the service's current version number after the call (0: none).
	Version int `json:"version"`
	// Applied: the current version is the one the live deploy runs.
	Applied bool   `json:"applied"`
	Notice  string `json:"notice,omitempty"`
}

// EnvVarOut is one variable of services.env_get. A secret has no value field:
// not its text, not its length.
type EnvVarOut struct {
	Name   string  `json:"name"`
	Secret bool    `json:"secret"`
	Value  *string `json:"value,omitempty" doc:"plain variables only"`
	Ref    bool    `json:"ref,omitempty" doc:"the value refers to a shared variable and is filled in at deploy"`
}

// EnvGetOut is the output of services.env_get.
type EnvGetOut struct {
	Service     string      `json:"service"`
	Version     int         `json:"version" doc:"the current version number (0: none)"`
	LiveVersion int         `json:"live_version" doc:"the version the live deploy runs (0: none or not available)"`
	Applied     bool        `json:"applied" doc:"the current version is the live one"`
	Lost        bool        `json:"lost" doc:"the variables were lost with the master key; save them again before deploying"`
	Vars        []EnvVarOut `json:"vars"`
}

// EnvRevealIn is the input of services.env_reveal.
type EnvRevealIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Name    string `json:"name"`
}

// Validate implements actions.Validator.
func (in EnvRevealIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return policy.ValidateEnvName(in.Name)
}

// EnvRevealOut is the output of services.env_reveal.
type EnvRevealOut struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	Value   string `json:"value"`
}

// ---- registration ----

// RegisterEnvActions registers services.env_get, services.env_set,
// services.env_reveal and projects.links. It is NOT called by the server yet (step 7 does it). It
// panics on a missing database.
func RegisterEnvActions(r *actions.Registry, deps EnvDeps) {
	if deps.DB == nil {
		panic("deploy: RegisterEnvActions needs a database")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Log == nil {
		deps.Log = slog.New(slog.DiscardHandler)
	}
	e := &envActions{deps}
	actions.Register(r, actions.Def[ServiceRefIn, EnvGetOut]{
		Name: "services.env_get", Summary: "A service's environment variables: names, whether each is a secret, and the values of plain variables. Secret values and their lengths are never returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (EnvGetOut, error) { return e.get(ctx, in) },
	})
	// The same power as env_get: it says something about secret values.
	actions.Register(r, actions.Def[ProjectLinksIn, ProjectLinksOut]{
		Name: "projects.links", Summary: "Which services of a project use which others: the names of the variables whose value has another service of the project as a host. No value is returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in ProjectLinksIn) (ProjectLinksOut, error) {
			return e.links(ctx, in)
		},
	})
	actions.Register(r, actions.Def[LayoutSetIn, LayoutSetOut]{
		Name: "projects.layout_set", Summary: "Save where the cards stand on a project's canvas, or arrange them again. It changes layout only; one audit row stands for up to 5 minutes of moves by the same person in a project.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite,
		// Arrange forgets everyone's places: it has a row of its own, never one of the moves'.
		Target: func(in LayoutSetIn) string {
			if in.Arrange {
				return in.Project + "#arrange"
			}
			return in.Project
		},
		MergeAudit: true,
		Execute: func(ctx context.Context, _ actions.Call, in LayoutSetIn) (LayoutSetOut, error) {
			return e.layoutSet(ctx, in)
		},
	})
	registerSharedActions(r, e)
	registerAboutActions(r, e)
	actions.Register(r, actions.Def[EnvSetIn, EnvSetOut]{
		Name: "services.env_set", Summary: "Replace a service's environment variables (the complete list). The change applies at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in EnvSetIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in EnvSetIn) (EnvSetOut, error) {
			return e.set(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[EnvRevealIn, EnvRevealOut]{
		Name: "services.env_reveal", Summary: "Show one secret variable of the current version. Needs a signed-in session; API tokens and MCP cannot run it; the intent is recorded before the value is read.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true,
		Target: func(in EnvRevealIn) string { return in.Service + "#" + in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in EnvRevealIn) (EnvRevealOut, error) {
			return e.reveal(ctx, in)
		},
	})
}

// ---- reading ----

// envState is what the env actions need to know about a service.
type envState struct {
	id        int64
	lost      bool
	curID     int64 // 0: no current version
	curNumber int
	hasActive bool  // the service has a live deploy
	liveID    int64 // the live deploy's env version id (0: it runs with no variables)
}

// applied: the current version is the one the live deploy runs.
func (s envState) applied() bool { return s.hasActive && s.curID == s.liveID }

// loadEnvState reads the service by "<project>/<service>".
func loadEnvState(ctx context.Context, q rowQuerier, ref string) (envState, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return envState{}, actions.InvalidInput("%v", err)
	}
	var s envState
	var lost int
	var cur, active sql.NullInt64
	var number, live sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT s.id, s.env_lost, s.env_version_id, cv.version, s.active_deploy_id,
		CAST(json_extract(d.snapshot_json, '$.env_version_id') AS INTEGER)
		FROM services s JOIN projects p ON p.id = s.project_id
		LEFT JOIN service_env_versions cv ON cv.id = s.env_version_id
		LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE p.name = ? AND s.name = ?`, project, name).Scan(&s.id, &lost, &cur, &number, &active, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return envState{}, actions.NotFound("no service %s/%s", project, name)
	}
	if err != nil {
		return envState{}, err
	}
	s.lost, s.curID, s.curNumber = lost == 1, cur.Int64, int(number.Int64)
	s.hasActive, s.liveID = active.Valid, live.Int64
	return s, nil
}

// errEnvGone: the version row does not exist (pruned, or deleted with a lost key).
var errEnvGone = errors.New("deploy: the env version no longer exists")

// errEnvUnreadable carries no detail on purpose: what failed to open is the key
// or the row, and neither belongs in a message.
func errEnvUnreadable() error {
	return actions.Unavailable("the variables cannot be read right now (the master key or the stored version)")
}

// openEnvVersion decrypts one version of one service. The row is read WHERE
// id = ? AND service_id = ?, and the AAD binds the ciphertext to the service and
// version number, so a row moved to another service does not open.
func openEnvVersion(ctx context.Context, q rowQuerier, box *secretbox.Box, service, versionID int64) (int, envDoc, error) {
	if box == nil {
		return 0, envDoc{}, errEnvUnreadable()
	}
	var version int
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT version, ciphertext FROM service_env_versions WHERE id = ? AND service_id = ?`, versionID, service).Scan(&version, &ct)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, envDoc{}, errEnvGone
	}
	if err != nil {
		return 0, envDoc{}, err
	}
	doc, err := decodeEnvVersion(box, service, version, ct)
	return version, doc, err
}

// decodeEnvVersion opens one version's ciphertext (the AAD names the service and the
// version number) and decodes its document.
func decodeEnvVersion(box *secretbox.Box, service int64, version int, ct []byte) (envDoc, error) {
	if box == nil {
		return envDoc{}, errEnvUnreadable()
	}
	pt, err := box.Open(envAAD(service, version), ct)
	if err != nil {
		return envDoc{}, errEnvUnreadable()
	}
	var doc envDoc
	dec := json.NewDecoder(bytes.NewReader(pt))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil || doc.V != envDocVersion {
		return envDoc{}, errEnvUnreadable()
	}
	return doc, nil
}

func (e *envActions) get(ctx context.Context, in ServiceRefIn) (EnvGetOut, error) {
	st, err := loadEnvState(ctx, e.DB.R, in.Service)
	if err != nil {
		return EnvGetOut{}, err
	}
	out := EnvGetOut{Service: in.Service, Version: st.curNumber, Applied: st.applied(), Lost: st.lost, Vars: []EnvVarOut{}}
	if st.curID != 0 {
		_, doc, err := openEnvVersion(ctx, e.DB.R, e.Box, st.id, st.curID)
		if err != nil {
			return EnvGetOut{}, e.fail(err, "env_get")
		}
		for _, v := range doc.Vars {
			o := EnvVarOut{Name: v.Name, Secret: v.Secret, Ref: v.Ref} // the flag of the decrypted document, not names_json
			if !v.Secret {
				val := v.Value
				o.Value = &val
			}
			out.Vars = append(out.Vars, o)
		}
	}
	if st.liveID != 0 {
		if n, err := versionNumber(ctx, e.DB.R, st.id, st.liveID); err == nil {
			out.LiveVersion = n
		}
	}
	return out, nil
}

func versionNumber(ctx context.Context, q rowQuerier, service, id int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT version FROM service_env_versions WHERE id = ? AND service_id = ?`, id, service).Scan(&n)
	return n, err
}

// fail turns an internal failure into what the caller may see.
func (e *envActions) fail(err error, op string) error {
	var ue *actions.UserError
	var denied *actions.DeniedError
	if errors.As(err, &ue) || errors.As(err, &denied) {
		return err
	}
	e.Log.Error("env: "+op+" failed", "err", fmt.Sprintf("%T", err)) // the type only: nothing here may carry a value
	return errEnvUnreadable()
}

func (e *envActions) reveal(ctx context.Context, in EnvRevealIn) (EnvRevealOut, error) {
	st, err := loadEnvState(ctx, e.DB.R, in.Service)
	if err != nil {
		return EnvRevealOut{}, err
	}
	if st.curID == 0 {
		return EnvRevealOut{}, actions.NotFound("%s has no variables", in.Service)
	}
	version, doc, err := openEnvVersion(ctx, e.DB.R, e.Box, st.id, st.curID)
	if err != nil {
		return EnvRevealOut{}, e.fail(err, "env_reveal")
	}
	for _, v := range doc.Vars {
		if v.Name != in.Name {
			continue
		}
		if !v.Secret { // the document's flag decides, not the request and not names_json
			return EnvRevealOut{}, actions.InvalidInput("%s is not a secret: services.env_get shows it", in.Name)
		}
		return EnvRevealOut{Service: in.Service, Name: v.Name, Version: version, Value: v.Value}, nil
	}
	return EnvRevealOut{}, actions.NotFound("%s has no variable %s", in.Service, in.Name)
}

// ---- writing ----

type nameFlag struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	// Ref is here so that what a deploy freezes is known without opening the version.
	Ref bool `json:"ref,omitempty"`
}

func (e *envActions) set(ctx context.Context, c actions.Call, in EnvSetIn) (EnvSetOut, error) {
	if e.Box == nil {
		return EnvSetOut{}, errEnvUnreadable()
	}
	var out EnvSetOut
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		st, err := loadEnvState(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		if in.BaseVersion != st.curNumber {
			return actions.Conflict("the variables were changed since you opened them; reload")
		}
		var cur envDoc
		if st.curID != 0 {
			if _, cur, err = openEnvVersion(ctx, tx, e.Box, st.id, st.curID); err != nil {
				return e.fail(err, "env_set")
			}
		}
		next, err := resolveKeep(in.Vars, cur)
		if err != nil {
			return err
		}
		if markRefs(cur.Vars, next) && !signedInAdmin(c.Actor) {
			return actions.Conflict("a value that refers to a shared variable is set by a signed-in administrator; a token cannot add or change one")
		}
		pv := make([]policy.EnvVar, len(next))
		for i, v := range next {
			pv[i] = policy.EnvVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
		}
		if err := policy.ValidateEnvSet(pv); err != nil {
			return actions.InvalidInput("%v", err)
		}
		if err := checkDatabaseVars(ctx, tx, st.id, next); err != nil {
			return err
		}
		out = EnvSetOut{Service: in.Service}
		stamp := e.Now().UTC().Format(timeLayout)

		// Rule 1: the set equals the current version.
		if (st.curID != 0 && sameVars(cur.Vars, next)) || (st.curID == 0 && len(next) == 0 && !st.lost) {
			out.Version, out.Applied, out.Notice = st.curNumber, st.applied(), "No changes."
			return nil
		}
		// Beside a bind mount, a variable that can run code is a person's to set.
		person := func(c actions.Call) error { return bindPersonAt(c, e.Now()) }
		if err := envGate(ctx, tx, c, st.id, cur.Vars, next, person); err != nil {
			return err
		}
		if err := accessGate(ctx, tx, c, st.id, e.Now()); err != nil {
			return err
		}
		// Rule 2: it equals the live deploy's version (or the live deploy has no
		// variables and the set is empty): point back at it, write no version.
		if st.hasActive && st.liveID != st.curID {
			if st.liveID == 0 && len(next) == 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = NULL, env_lost = 0, updated_at = ? WHERE id = ?`, stamp, st.id); err != nil {
					return err
				}
				out.Version, out.Applied, out.Notice = 0, true, "The variables are the ones the live version runs."
				return nil
			}
			if st.liveID != 0 {
				n, live, err := openEnvVersion(ctx, tx, e.Box, st.id, st.liveID)
				switch {
				case errors.Is(err, errEnvGone):
				case err != nil:
					return e.fail(err, "env_set")
				case sameVars(live.Vars, next):
					if _, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = ?, env_lost = 0, updated_at = ? WHERE id = ?`, st.liveID, stamp, st.id); err != nil {
						return err
					}
					out.Version, out.Applied, out.Notice = n, true, "The variables are the ones the live version runs."
					return nil
				}
			}
		}
		// Rule 3: a new version.
		var top sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(version) FROM service_env_versions WHERE service_id = ?`, st.id).Scan(&top); err != nil {
			return err
		}
		version := int(top.Int64) + 1
		id, err := insertEnvVersion(ctx, tx, e.Box, st.id, version, next, c.Actor, stamp)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = ?, env_lost = 0, updated_at = ? WHERE id = ?`, id, stamp, st.id); err != nil {
			return err
		}
		if err := pruneEnvVersions(ctx, tx, st.id, id); err != nil {
			return err
		}
		out.Version, out.Applied, out.Notice = version, false, savedText(ctx, tx, st.id, "Saved. Deploy to apply.")
		return nil
	})
	if err != nil {
		var ue *actions.UserError
		if errors.As(err, &ue) {
			return EnvSetOut{}, err
		}
		return EnvSetOut{}, e.fail(err, "env_set")
	}
	return out, nil
}

// insertEnvVersion seals vars as version number `version` of the service (AAD
// "service_env_versions/<service>/v<version>", known before the insert, so the row
// is written once and never updated) and inserts it. It returns the row id; the
// caller points the service at it.
func insertEnvVersion(ctx context.Context, tx *sql.Tx, box *secretbox.Box, service int64, version int, vars []envDocVar, actor actions.Actor, stamp string) (int64, error) {
	pt, err := json.Marshal(envDoc{V: envDocVersion, Vars: vars})
	if err != nil {
		return 0, err
	}
	ct, err := box.Seal(envAAD(service, version), pt)
	if err != nil {
		return 0, errEnvUnreadable()
	}
	flags := make([]nameFlag, len(vars))
	for i, v := range vars {
		flags[i] = nameFlag{v.Name, v.Secret, v.Ref}
	}
	names, err := json.Marshal(flags)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO service_env_versions (service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, service, version, ct, string(names), string(actor.Kind()), actor.ID(), stamp)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// resolveKeep builds the new list from the request, taking each kept secret from
// the current document. A keep needs a secret of that name in the current
// version (by the decrypted document's flag), and a plain variable can never be
// kept as a secret.
func resolveKeep(vars []EnvVarIn, cur envDoc) ([]envDocVar, error) {
	byName := make(map[string]envDocVar, len(cur.Vars))
	for _, v := range cur.Vars {
		byName[v.Name] = v
	}
	out := make([]envDocVar, 0, len(vars))
	for _, v := range vars {
		if !v.Keep {
			out = append(out, envDocVar{Name: v.Name, Value: v.Value, Secret: v.Secret})
			continue
		}
		old, ok := byName[v.Name]
		if !v.Secret || !ok || !old.Secret {
			return nil, actions.InvalidInput("variable %q has no secret to keep in the current version: give its value", shownName(v.Name))
		}
		out = append(out, envDocVar{Name: v.Name, Value: old.Value, Secret: true})
	}
	return out, nil
}

// sameVars compares two lists as sets of (name, value, secret).
func sameVars(a, b []envDocVar) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]envDocVar(nil), a...)
	y := append([]envDocVar(nil), b...)
	byName := func(s []envDocVar) { sort.Slice(s, func(i, j int) bool { return s[i].Name < s[j].Name }) }
	byName(x)
	byName(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// pruneEnvVersions deletes the service's old versions, lazily, on a write. It
// keeps the newest KeepEnvVersions, the current version, and every version that a
// queued, running or active deploy of the service references.
func pruneEnvVersions(ctx context.Context, tx *sql.Tx, service, current int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM service_env_versions
		WHERE service_id = ?1 AND id != ?2
		AND version <= (SELECT MAX(version) FROM service_env_versions WHERE service_id = ?1) - ?3
		AND id NOT IN (
			SELECT CAST(json_extract(d.snapshot_json, '$.env_version_id') AS INTEGER) FROM deploys d
			WHERE d.service_id = ?1 AND json_extract(d.snapshot_json, '$.env_version_id') IS NOT NULL
			AND (d.status IN ('queued', 'running') OR d.id = (SELECT active_deploy_id FROM services WHERE id = ?1) OR d.id = `+keptVersion("?1")+`))`,
		service, current, KeepEnvVersions)
	return err
}

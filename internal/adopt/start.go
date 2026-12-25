package adopt

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D3-1: adopt.start. It computes the plan again, compares it with the one the
// person confirmed, takes their answers, and writes the project, the services, the sealed
// variables, the adoption's rows and its job in one transaction. Nothing is touched here.

// StartIn is the input of adopt.start. It holds names, ids and places only, never a value.
type StartIn struct {
	PlanIn
	Digest    string      `json:"digest" doc:"of the plan that was confirmed"`
	Confirm   []Tick      `json:"confirm,omitempty"`
	NoSecret  []NoSecret  `json:"no_secret,omitempty"`
	Move      []Move      `json:"move,omitempty"`
	Variables []VarChoice `json:"variables,omitempty"`
	Web       []WebPort   `json:"web,omitempty"`
}

// maxAnswers bounds each list of answers.
const maxAnswers = 1000

// Validate implements actions.Validator.
func (in StartIn) Validate() error {
	if err := in.PlanIn.Validate(); err != nil {
		return err
	}
	if in.Project == "" {
		return errors.New("project: the new project's name is needed")
	}
	if len(in.Digest) != 64 || strings.Trim(in.Digest, "0123456789abcdef") != "" {
		return errors.New("digest: the digest of the plan is needed")
	}
	if len(in.Confirm) > maxAnswers || len(in.NoSecret) > maxAnswers || len(in.Move) > maxAnswers ||
		len(in.Variables) > maxAnswers || len(in.Web) > maxAnswers {
		return errors.New("too many answers")
	}
	for _, m := range in.Move {
		if m.Arg < 0 || m.Part != nil && *m.Part < 0 {
			return errors.New("move: a place counts from 0")
		}
		if policy.ValidateEnvName(m.Variable) != nil {
			return errors.New("move: a valid variable name is needed")
		}
	}
	return nil
}

// StartOut is the output of adopt.start.
type StartOut struct {
	Adoption int64 `json:"adoption"`
	Job      int64 `json:"job"`
}

// choices is adoptions.choices_json: what the job needs to read the plan again, and who may
// use the old data besides. It never holds a value.
type choices struct {
	In PlanIn `json:"in"`
	// Allowed are the ids of the containers left alone and of those the person ticked as
	// readers of the data (M5).
	Allowed []string `json:"allowed,omitempty"`
}

// prepared is one service ready to be written.
type prepared struct {
	c        agentops.AdoptContainer
	pinned   string
	service  deploy.AdoptedService
	record   compose.Service
	position int
}

func queue(ctx context.Context, d Deps, actor actions.Actor, in StartIn) (StartOut, error) {
	var out StartOut
	if d.Box == nil || d.Jobs == nil {
		return out, actions.Unavailable("adopting is not available: the master key or the job queue is missing")
	}
	a, err := newAnswers(in)
	if err != nil {
		return out, err
	}
	p, err := plan(ctx, d, in.PlanIn)
	if err != nil {
		return out, err
	}
	changed := actions.Conflict("the containers or the plan changed since you read it: read the plan again")
	if p.Digest != in.Digest {
		return out, changed
	}
	if !p.Ready {
		return out, actions.InvalidInput("the plan refuses something or a name is missing: read the plan again")
	}
	limit := in.LimitMin
	if limit == 0 {
		limit = DefaultLimitMin
	}

	// The values, read once more together with what they belong to.
	inv, err := d.Ops.Inventory(ctx)
	if err != nil {
		return out, actions.Unavailable("Docker cannot be read")
	}
	sel, err := choose(inv, in.PlanIn)
	if err != nil {
		return out, err
	}
	read, err := d.Ops.AdoptReadValues(ctx, sel.refs)
	if err != nil {
		return out, actions.Unavailable("Docker cannot be read")
	}
	ms := members(read.Containers, in.PlanIn)
	planned := map[string]PlanService{}
	for _, s := range p.Services {
		planned[s.ContainerID] = s
	}
	for i := range ms {
		ms[i].image = planned[ms[i].c.ID].Pinned
	}
	if digest(p.Project, limit, sel.leftID, ms) != in.Digest {
		return out, changed
	}
	stack, problems, _, err := loadStack(p.Project, ms)
	if err != nil {
		return out, err
	}
	if stack == nil || len(problems) > 0 {
		return out, changed
	}
	list := make([]prepared, 0, len(ms))
	allowed := slices.Clone(sel.leftID)
	for position, svc := range stack.Services {
		i := slices.IndexFunc(ms, func(m member) bool { return m.name == svc.Name })
		if i < 0 {
			return out, errors.New("adopt: a service of the stack has no container")
		}
		c := ms[i].c
		if err := a.apply(planned[c.ID], c, &svc); err != nil {
			return out, err
		}
		for _, m := range c.Mounts {
			allowed = append(allowed, m.Others...)
		}
		one := prepared{c: c, pinned: ms[i].image, position: position}
		one.service = serviceOf(svc, ms[i].image)
		// Again, with the answers and what was just read, while the old app still runs.
		files, unread := rawFiles(c)
		if len(unread) > 0 {
			return out, actions.InvalidInput("%s: the file at %s cannot be read", svc.Name, unread[0])
		}
		if err := deploy.CheckAdopted(p.Project, d.Instance, hostTotals(ctx, d), one.service, files); err != nil {
			return out, actions.InvalidInput("%s: %s", svc.Name, agent.CleanText(err.Error(), 300))
		}
		svc.Image = c.Image // the file has the tag, the service the digest
		one.record = svc
		one.c.Raw = nil
		list = append(list, one)
	}
	if err := a.unused(); err != nil {
		return out, err
	}
	slices.Sort(allowed)
	chosen, err := json.Marshal(choices{In: in.PlanIn, Allowed: slices.Compact(allowed)})
	if err != nil {
		return out, err
	}
	// The job's own limit: the outage limit counts from the first stop.
	timeoutS := limit*60 + 900

	now := time.Now()
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out = StartOut{}
		if err := stillFree(ctx, tx, p.Project, list); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO projects(name, created_at) VALUES (?, ?)`, p.Project, jobs.FormatTime(now))
		if err != nil {
			return err
		}
		project, err := res.LastInsertId()
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, `INSERT INTO adoptions(project_id, project_name, source_name, digest, choices_json, limit_min, state, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, project, p.Project, p.Source, in.Digest, string(chosen), limit, jobs.AdoptionQueued, jobs.FormatTime(now))
		if err != nil {
			return err
		}
		if out.Adoption, err = res.LastInsertId(); err != nil {
			return err
		}
		records := make([]compose.Service, len(list))
		for i, one := range list {
			records[i] = one.record
			service, err := deploy.InsertAdoptedTx(ctx, tx, d.Box, project, one.service, actor, now)
			if err != nil {
				return err
			}
			if err := insertOld(ctx, tx, out.Adoption, service, one); err != nil {
				return err
			}
		}
		if err := compose.Record(ctx, tx, d.Box, project, records, compose.Origin{Source: compose.SourceAdopted}); err != nil {
			return err
		}
		out.Job, err = jobs.EnqueueAdoptTx(ctx, d.Jobs, tx, out.Adoption, jobs.ActorOf(actor), in.Project, timeoutS)
		return err
	})
	var busy *jobs.BusyError
	if errors.As(err, &busy) {
		return StartOut{}, actions.Conflict("%s", busy.Error())
	}
	if err != nil {
		return StartOut{}, err
	}
	if d.Notify != nil {
		d.Notify()
	}
	return out, nil
}

// stillFree is what the plan judged, asked again in the transaction that writes.
func stillFree(ctx context.Context, tx *sql.Tx, project string, list []prepared) error {
	var taken, services int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM projects WHERE name = ?1) +
		(SELECT count(*) FROM adoptions WHERE project_name = ?1 AND state NOT IN ('returned', 'closed')), (SELECT count(*) FROM services)`,
		project).Scan(&taken, &services); err != nil {
		return err
	}
	if taken > 0 {
		return actions.Conflict("there is a project of this name already")
	}
	if services+len(list) > policy.MaxServices {
		return actions.Conflict("an install has at most %d services", policy.MaxServices)
	}
	for _, one := range list {
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM adoption_containers c JOIN adoptions a ON a.id = c.adoption_id
			WHERE c.container_id = ? AND a.state NOT IN ('returned', 'closed')`, one.c.ID).Scan(&held); err != nil {
			return err
		}
		if held > 0 {
			return actions.Conflict("%s is in an adoption already", one.c.Name)
		}
	}
	return nil
}

// insertOld writes what "go back" needs of one old container, before anything touches it, and
// the mounts to copy.
func insertOld(ctx context.Context, tx *sql.Tx, adoption, service int64, one prepared) error {
	c := one.c
	if _, err := tx.ExecContext(ctx, `INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position,
		service_id, image_id, image_digest, was_running, restart_name, restart_max) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		adoption, c.ID, c.Name, c.Created, c.StartedAt, one.position, service, c.ImageID, one.pinned, c.Running, c.Restart, c.RestartMax); err != nil {
		return err
	}
	for _, m := range c.Mounts {
		var newName any
		if m.Kind != agentops.AdoptFile {
			i := slices.IndexFunc(one.service.Volumes, func(v deploy.AdoptedVolume) bool { return v.Target == m.Target })
			if i < 0 {
				return fmt.Errorf("adopt: no volume for %s of %s", m.Target, c.Name)
			}
			newName = one.service.Volumes[i].Name
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO adoption_mounts(adoption_id, container_id, target, kind, source, new_name) VALUES (?, ?, ?, ?, ?, ?)`,
			adoption, c.ID, m.Target, m.Kind, m.Source, newName); err != nil {
			return err
		}
	}
	return nil
}

// serviceOf is the stack reader's service as the row to write.
func serviceOf(s compose.Service, pinned string) deploy.AdoptedService {
	out := deploy.AdoptedService{Name: s.Name, Image: pinned, MemoryMB: s.MemoryMB, CPUsMilli: s.CPUsMilli, NoNewPrivileges: s.NoNewPrivileges,
		Command: s.Command, Run: deploy.RunOptions{Entrypoint: s.Entrypoint, User: s.User, WorkingDir: s.WorkingDir, Init: s.Init, ShmMB: s.ShmMB,
			Healthcheck: s.Healthcheck}}
	if s.ContainerPort != 0 {
		out.ContainerPort = &s.ContainerPort
	}
	if s.StopGraceS >= 0 {
		out.StopGraceS = &s.StopGraceS
	}
	for _, e := range s.Env {
		out.Env = append(out.Env, policy.EnvVar{Name: e.Name, Value: e.Value, Secret: e.Secret})
	}
	for _, v := range s.Volumes {
		out.Volumes = append(out.Volumes, deploy.AdoptedVolume{Name: v.Name, Target: v.Target, ReadOnly: v.ReadOnly})
	}
	return out
}

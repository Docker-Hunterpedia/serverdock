package compose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The Compose actions (plan 0008 D2): compose.check reads and judges a file;
// compose.deploy applies it by calling the existing service actions as the same
// actor, so every check, risk tier and audit row of M3a and M3b applies unchanged.

// VarIn is one variable sent with a stack.
type VarIn struct {
	Name   string `json:"name"`
	Value  string `json:"value" sd:"secret" doc:"never recorded; a secret variable's value is never returned"`
	Secret bool   `json:"secret,omitempty" doc:"environment entries that use it become secret variables of the service"`
}

// StackIn is the input of compose.check and compose.deploy.
type StackIn struct {
	Project string `json:"project" doc:"the stack's name: one ServerDock project with one service per Compose service"`
	// File is marked secret only to keep it out of the audit row (its SHA-256 is
	// recorded instead); it must not hold secrets, which go in secret variables.
	File      string  `json:"file" sd:"secret" doc:"the Compose file (YAML, at most 64 KiB). Put secret values in variables marked secret, never in the file"`
	Variables []VarIn `json:"variables,omitempty" doc:"the only values the file can interpolate (ServerDock never reads its own environment)"`
	// Deploy, for compose.deploy, queues a deploy of every service after the changes.
	Deploy bool `json:"deploy,omitempty" doc:"compose.deploy: queue a deploy of every service once its settings are saved"`
}

// Validate implements actions.Validator.
func (in StackIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if strings.TrimSpace(in.File) == "" {
		return errors.New("file: the Compose file is empty")
	}
	if len(in.File) > MaxFile {
		return fmt.Errorf("file: the Compose file is over %d KiB", MaxFile>>10)
	}
	if len(in.Variables) > 200 {
		return errors.New("variables: at most 200")
	}
	seen := map[string]bool{}
	for _, v := range in.Variables {
		if !validVarName(v.Name) {
			return fmt.Errorf("variables: %q is not a variable name", clip(v.Name, 40))
		}
		if seen[v.Name] {
			return fmt.Errorf("variables: %s is given twice", v.Name)
		}
		seen[v.Name] = true
	}
	return nil
}

func validVarName(s string) bool {
	if s == "" || len(s) > 128 || !isNameStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isNameChar(s[i]) {
			return false
		}
	}
	return true
}

func (in StackIn) vars() []Var {
	out := make([]Var, len(in.Variables))
	for i, v := range in.Variables {
		out[i] = Var(v)
	}
	return out
}

// PlannedService is one service of a checked stack, as it will be saved. Secret
// values are never part of it.
type PlannedService struct {
	Service       string   `json:"service" doc:"<project>/<service>"`
	Image         string   `json:"image"`
	Command       []string `json:"command,omitempty"`
	Env           []string `json:"env,omitempty" doc:"variable names; secret ones end in \" (secret)\""`
	ContainerPort int      `json:"container_port,omitempty"`
	PublicPort    int      `json:"public_port,omitempty"`
	Volumes       []string `json:"volumes,omitempty" doc:"name:target[:ro]"`
	MemoryMB      int      `json:"memory_mb,omitempty"`
	CPUsMilli     int      `json:"cpus_milli,omitempty"`
	DependsOn     []string `json:"depends_on,omitempty"`
	Exists        bool     `json:"exists" doc:"a service of this name already exists and will be updated"`
}

// CheckOut is the output of compose.check.
type CheckOut struct {
	OK       bool             `json:"ok"`
	Problems []Problem        `json:"problems" doc:"every refused key with its reason (empty when ok)"`
	Services []PlannedService `json:"services" doc:"in deploy order"`
	Kept     []string         `json:"kept,omitempty" doc:"services of the project that the file does not list: compose.deploy leaves them as they are"`
}

// DeployedService is what compose.deploy did to one service.
type DeployedService struct {
	Service string   `json:"service"`
	Created bool     `json:"created"`
	Changes []string `json:"changes" doc:"the actions that were run for it"`
	Job     int64    `json:"job,omitempty" doc:"the queued deploy's job (with deploy: true)"`
}

// DeployOut is the output of compose.deploy.
type DeployOut struct {
	Services []DeployedService `json:"services"`
	Kept     []string          `json:"kept,omitempty"`
	Notice   string            `json:"notice"`
}

// Deps is what the actions need. Registry is the registry they are registered in:
// compose.deploy calls the service actions through it.
type Deps struct {
	Registry *actions.Registry
}

// Register registers compose.check and compose.deploy.
func Register(r *actions.Registry, d Deps) {
	if d.Registry == nil {
		panic("compose: Register needs the registry")
	}
	audit := func(in StackIn) map[string]any {
		h := sha256.Sum256([]byte(in.File))
		names := make([]string, 0, len(in.Variables))
		for _, v := range in.Variables {
			names = append(names, v.Name)
		}
		return map[string]any{"file_sha256": hex.EncodeToString(h[:]), "file_bytes": len(in.File), "variable_names": names}
	}
	actions.Register(r, actions.Def[StackIn, CheckOut]{
		Name: "compose.check", Summary: "Read a Compose file and report every key ServerDock refuses, with the reason, and what each service would become. Nothing is changed. The file can interpolate only the variables sent with it.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Target: func(in StackIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in StackIn) (CheckOut, error) {
			return check(ctx, d.Registry, c, in)
		},
	})
	actions.Register(r, actions.Def[StackIn, DeployOut]{
		Name: "compose.deploy", Summary: "Apply a Compose file: create or update one service per Compose service in the project (image, command, variables, port, named volumes, limits), in depends_on order, and with deploy:true queue their deploys. Each change runs the service action it needs, with its own checks and audit row. Services the file does not list are left as they are. Needs fresh two-factor confirmation (it sets storage); API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in StackIn) string { return in.Project },
		AuditExtra: audit,
		Execute: func(ctx context.Context, c actions.Call, in StackIn) (DeployOut, error) {
			return apply(ctx, d.Registry, c, in)
		},
	})
}

func check(ctx context.Context, reg *actions.Registry, c actions.Call, in StackIn) (CheckOut, error) {
	out := CheckOut{Problems: []Problem{}, Services: []PlannedService{}}
	st, err := Load(Inline(in.File), in.Project, in.vars())
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			out.Problems = ce.Problems
			return out, nil
		}
		out.Problems = []Problem{{Path: "(file)", Reason: err.Error()}}
		return out, nil
	}
	existing, err := projectServices(ctx, reg, c, in.Project)
	if err != nil {
		return out, err
	}
	out.OK = true
	listed := map[string]bool{}
	for _, s := range st.Services {
		listed[s.Name] = true
		out.Services = append(out.Services, planned(in.Project, s, existing[s.Name]))
	}
	out.Kept = keptOf(in.Project, existing, listed)
	return out, nil
}

func planned(project string, s Service, exists bool) PlannedService {
	p := PlannedService{Service: project + "/" + s.Name, Image: s.Image, Command: s.Command, ContainerPort: s.ContainerPort, PublicPort: s.PublicPort,
		MemoryMB: s.MemoryMB, CPUsMilli: s.CPUsMilli, DependsOn: s.DependsOn, Exists: exists}
	for _, e := range s.Env {
		n := e.Name
		if e.Secret {
			n += " (secret)"
		}
		p.Env = append(p.Env, n)
	}
	for _, v := range s.Volumes {
		x := v.Name + ":" + v.Target
		if v.ReadOnly {
			x += ":ro"
		}
		p.Volumes = append(p.Volumes, x)
	}
	return p
}

func keptOf(project string, existing map[string]bool, listed map[string]bool) []string {
	var out []string
	for name := range existing {
		if !listed[name] {
			out = append(out, project+"/"+name)
		}
	}
	return out
}

// projectServices lists the services of one project (name -> true) through
// services.list, as the same actor.
func projectServices(ctx context.Context, reg *actions.Registry, c actions.Call, project string) (map[string]bool, error) {
	res, err := reg.Invoke(ctx, c.Actor, "services.list", json.RawMessage(`{}`), actions.Options{RequestID: c.RequestID})
	if err != nil {
		return nil, err
	}
	list, ok := res.Out.(deploy.ServicesOut)
	if !ok {
		return nil, errors.New("compose: unexpected services.list output")
	}
	out := map[string]bool{}
	for _, s := range list.Services {
		if s.Project == project {
			out[s.Name] = true
		}
	}
	return out, nil
}

// step runs one service action as the caller.
type stepper struct {
	ctx  context.Context
	reg  *actions.Registry
	call actions.Call
	done []string
}

func (s *stepper) run(name string, in any) (any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	res, err := s.reg.Invoke(s.ctx, s.call.Actor, name, raw, actions.Options{RequestID: s.call.RequestID})
	if err != nil {
		return nil, err
	}
	return res.Out, nil
}

func apply(ctx context.Context, reg *actions.Registry, c actions.Call, in StackIn) (DeployOut, error) {
	st, err := Load(Inline(in.File), in.Project, in.vars())
	if err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	existing, err := projectServices(ctx, reg, c, in.Project)
	if err != nil {
		return DeployOut{}, err
	}
	s := &stepper{ctx: ctx, reg: reg, call: c}
	out := DeployOut{Services: []DeployedService{}}
	listed := map[string]bool{}
	for _, svc := range st.Services {
		listed[svc.Name] = true
		ds, err := applyService(s, in.Project, svc, existing[svc.Name])
		if err != nil {
			return DeployOut{}, partial(err, out, in.Project+"/"+svc.Name, ds)
		}
		out.Services = append(out.Services, ds)
	}
	if in.Deploy {
		for i := range out.Services {
			res, err := s.run("services.deploy", map[string]any{"service": out.Services[i].Service})
			if err != nil {
				return DeployOut{}, partial(err, out, out.Services[i].Service, DeployedService{})
			}
			if d, ok := res.(deploy.DeployOut); ok {
				out.Services[i].Job = d.Job
			}
		}
	}
	out.Kept = keptOf(in.Project, existing, listed)
	out.Notice = "Saved."
	if in.Deploy {
		out.Notice = "Saved, and a deploy of every service is queued."
	} else {
		out.Notice = "Saved. Deploy the services to apply."
	}
	return out, nil
}

// partial turns a failure part-way through into a refusal that says what was done
// before it, keeping the kind of the failing action's error.
func partial(err error, out DeployOut, at string, cur DeployedService) error {
	var done []string
	for _, d := range out.Services {
		done = append(done, d.Service+" ("+strings.Join(d.Changes, ", ")+")")
	}
	if len(cur.Changes) > 0 {
		done = append(done, at+" ("+strings.Join(cur.Changes, ", ")+")")
	}
	msg := fmt.Sprintf("%s: %v", at, userText(err))
	if len(done) > 0 {
		msg += ". Already saved: " + strings.Join(done, "; ")
	} else {
		msg += ". Nothing was changed"
	}
	kind := actions.ErrConflict
	for _, k := range []error{actions.ErrInvalidInput, actions.ErrNotFound, actions.ErrConflict, actions.ErrUnavailable, actions.ErrDenied} {
		if errors.Is(err, k) {
			kind = k
			break
		}
	}
	if kind == actions.ErrDenied {
		var de *actions.DeniedError
		if errors.As(err, &de) && len(done) == 0 {
			return err // nothing done: the refusal as it is (mfa_required and the like)
		}
		kind = actions.ErrConflict
	}
	return &actions.UserError{Kind: kind, Msg: msg}
}

func userText(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	var de *actions.DeniedError
	if errors.As(err, &de) {
		return "refused: " + de.Reason
	}
	if errors.Is(err, actions.ErrInvalidInput) {
		return strings.TrimPrefix(err.Error(), "actions: invalid input: ")
	}
	return "the change could not be saved"
}

func applyService(s *stepper, project string, svc Service, exists bool) (DeployedService, error) {
	ref := project + "/" + svc.Name
	ds := DeployedService{Service: ref, Changes: []string{}}
	env := make([]map[string]any, 0, len(svc.Env))
	for _, e := range svc.Env {
		env = append(env, map[string]any{"name": e.Name, "value": e.Value, "secret": e.Secret})
	}
	if !exists {
		in := map[string]any{"project": project, "name": svc.Name, "image_ref": svc.Image}
		if svc.ContainerPort != 0 {
			in["container_port"] = svc.ContainerPort
		}
		if svc.PublicPort != 0 {
			in["public_port"] = svc.PublicPort
		}
		if svc.StopGraceS >= 0 {
			in["stop_grace_s"] = svc.StopGraceS
		}
		if len(env) > 0 {
			in["env"] = env
		}
		if _, err := s.run("services.create", in); err != nil {
			return ds, err
		}
		ds.Created = true
		ds.Changes = append(ds.Changes, "services.create")
	} else {
		cur, err := s.run("services.get", map[string]any{"service": ref})
		if err != nil {
			return ds, err
		}
		so, _ := cur.(deploy.ServiceOut)
		upd := map[string]any{"service": ref}
		if so.ImageRef != svc.Image {
			if policy.SameRepository(so.ImageRef, svc.Image) {
				upd["image_ref"] = svc.Image
			} else {
				if _, err := s.run("services.set_source", map[string]any{"service": ref, "image_ref": svc.Image}); err != nil {
					return ds, err
				}
				ds.Changes = append(ds.Changes, "services.set_source")
			}
		}
		if svc.ContainerPort != 0 && (so.ContainerPort == nil || *so.ContainerPort != svc.ContainerPort) {
			upd["container_port"] = svc.ContainerPort
		}
		if svc.StopGraceS >= 0 && so.StopGraceS != svc.StopGraceS {
			upd["stop_grace_s"] = svc.StopGraceS
		}
		if len(upd) > 1 {
			if _, err := s.run("services.update", upd); err != nil {
				return ds, err
			}
			ds.Changes = append(ds.Changes, "services.update")
		}
		if svc.PublicPort != 0 && (so.PublicPort == nil || *so.PublicPort != svc.PublicPort) {
			if _, err := s.run("services.set_public_port", map[string]any{"service": ref, "public_port": svc.PublicPort}); err != nil {
				return ds, err
			}
			ds.Changes = append(ds.Changes, "services.set_public_port")
		}
		eg, err := s.run("services.env_get", map[string]any{"service": ref})
		if err != nil {
			return ds, err
		}
		base := 0
		if g, ok := eg.(deploy.EnvGetOut); ok {
			base = g.Version
		}
		if _, err := s.run("services.env_set", map[string]any{"service": ref, "base_version": base, "vars": env}); err != nil {
			return ds, err
		}
		ds.Changes = append(ds.Changes, "services.env_set")
	}
	if len(svc.Command) > 0 || exists {
		cmd := svc.Command
		if cmd == nil {
			cmd = []string{}
		}
		if _, err := s.run("services.set_command", map[string]any{"service": ref, "command": cmd}); err != nil {
			return ds, err
		}
		ds.Changes = append(ds.Changes, "services.set_command")
	}
	if len(svc.Volumes) > 0 || exists {
		vols := make([]map[string]any, 0, len(svc.Volumes))
		for _, v := range svc.Volumes {
			vols = append(vols, map[string]any{"kind": "volume", "name": v.Name, "target": v.Target, "read_only": v.ReadOnly})
		}
		if _, err := s.run("services.set_volumes", map[string]any{"service": ref, "volumes": vols}); err != nil {
			return ds, err
		}
		ds.Changes = append(ds.Changes, "services.set_volumes")
	}
	if svc.MemoryMB != 0 || svc.CPUsMilli != 0 || svc.NoNewPrivileges || exists {
		in := map[string]any{"service": ref, "no_new_privileges": svc.NoNewPrivileges}
		if svc.MemoryMB != 0 {
			in["memory_mb"] = svc.MemoryMB
		}
		if svc.CPUsMilli != 0 {
			in["cpus_milli"] = svc.CPUsMilli
		}
		if _, err := s.run("services.set_resources", in); err != nil {
			return ds, err
		}
		ds.Changes = append(ds.Changes, "services.set_resources")
	}
	return ds, nil
}

package compose

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The Compose actions (plan 0008 D2): compose.check reads and judges a file;
// compose.deploy applies it by calling the existing service actions as the same
// actor, so every check, risk tier and audit row of M3a and M3b applies unchanged.

// maxChoices is above what a file of MaxFile bytes can raise.
const maxChoices = 2000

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
	// EnvFiles are the pasted lines of the env_files compose.check listed.
	EnvFiles []EnvFileIn `json:"env_files,omitempty" doc:"the lines of each env_file the file names, pasted: nothing is read from a disk"`
	// Deploy, for compose.deploy, queues a deploy of every service after the changes.
	Deploy bool `json:"deploy,omitempty" doc:"compose.deploy: queue a deploy of every service once its settings are saved"`
	// Digest and Choices carry what compose.check saw and what the person chose.
	Digest  string   `json:"digest,omitempty" doc:"compose.deploy: the digest compose.check returned; needed when an existing stack changes, and refused when the app or the file changed since"`
	Choices []Choice `json:"choices,omitempty" doc:"compose.deploy: one for each conflict compose.check listed, and one for a kept setting that offers the file when the file is wanted"`
	// WebPorts picks the web port of a service that publishes several.
	WebPorts []WebPort `json:"web_ports,omitempty" doc:"of a service with several published TCP ports, the one the web address serves (default: the first, or the one chosen last time)"`
}

// EnvFileIn is one pasted env_file.
type EnvFileIn struct {
	Path      string  `json:"path" doc:"as compose.check named it"`
	Variables []VarIn `json:"variables"`
}

// Limits of the pasted files together.
const (
	maxPastedVars  = 400
	maxPastedBytes = 64 << 10
)

func validPasted(files []EnvFileIn) error {
	if len(files) > maxEnvFiles {
		return fmt.Errorf("env_files: at most %d", maxEnvFiles)
	}
	total, size := 0, 0
	paths := map[string]bool{}
	for _, f := range files {
		p, ok := envPath(f.Path)
		if !ok || paths[p] {
			return errors.New("env_files: each needs the name of a file, once")
		}
		paths[p] = true
		names := map[string]bool{}
		for _, v := range f.Variables {
			// Checked here, before anything is recorded, and never echoed: a whole line sent
			// as a name would hold the value.
			if !validVarName(v.Name) {
				return fmt.Errorf("env_files: a variable of %s is not a variable name", clip(p, 80))
			}
			if names[v.Name] {
				return fmt.Errorf("env_files: %s is given twice in %s", clip(v.Name, 40), clip(p, 80))
			}
			names[v.Name] = true
			total, size = total+1, size+len(v.Name)+len(v.Value)
		}
	}
	if total > maxPastedVars || size > maxPastedBytes {
		return fmt.Errorf("env_files: at most %d variables and %d KiB together", maxPastedVars, maxPastedBytes>>10)
	}
	return nil
}

func (in StackIn) envFiles() []EnvFile {
	out := make([]EnvFile, len(in.EnvFiles))
	for i, f := range in.EnvFiles {
		out[i].Path = f.Path
		for _, v := range f.Variables {
			out[i].Vars = append(out[i].Vars, Var(v))
		}
	}
	return out
}

// WebPort picks one service's web port.
type WebPort struct {
	Service       string `json:"service"`
	ContainerPort int    `json:"container_port"`
}

// Choice answers one conflict of the second apply.
type Choice struct {
	Service string `json:"service" doc:"the service's name in the file"`
	Setting string `json:"setting" doc:"the setting compose.check named"`
	Use     string `json:"use" doc:"keep or file; empty, only for a mounted folder of the project: it holds only data"`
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
	if len(in.Choices) > maxChoices {
		return fmt.Errorf("choices: at most %d", maxChoices)
	}
	answered := map[Choice]bool{}
	for _, c := range in.Choices {
		key := Choice{Service: c.Service, Setting: c.Setting}
		if c.Use != UseKeep && c.Use != UseFile && c.Use != UseEmpty {
			return errors.New("choices: use is keep, file or empty")
		}
		if answered[key] {
			return errors.New("choices: a setting is answered twice")
		}
		answered[key] = true
	}
	if len(in.WebPorts) > MaxServices {
		return fmt.Errorf("web_ports: at most one for each service")
	}
	if len(in.Digest) > 64 {
		return errors.New("digest: not a digest of compose.check")
	}
	if err := validPasted(in.EnvFiles); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, v := range in.Variables {
		if !validVarName(v.Name) {
			return errors.New("variables: one of the names is not a variable name")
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
	Published     []int    `json:"published,omitempty" doc:"the container ports of the published TCP ports, any of which can be the web port"`
	Entrypoint    []string `json:"entrypoint,omitempty"`
	User          string   `json:"user,omitempty"`
	WorkingDir    string   `json:"working_dir,omitempty"`
	Init          bool     `json:"init,omitempty"`
	ShmMB         int      `json:"shm_mb,omitempty"`
	Healthcheck   string   `json:"healthcheck,omitempty" doc:"Docker's own check, which the deploy waits for"`
	Replicas      int      `json:"replicas,omitempty"`
	Volumes       []string `json:"volumes,omitempty" doc:"name:target[:ro]"`
	MemoryMB      int      `json:"memory_mb,omitempty"`
	CPUsMilli     int      `json:"cpus_milli,omitempty"`
	DependsOn     []string `json:"depends_on,omitempty"`
	Exists        bool     `json:"exists" doc:"a service of this name already exists and will be updated"`
	Changes       []Change `json:"changes" doc:"every setting where the app and the file differ, and what becomes of it"`
}

// CheckOut is the output of compose.check.
type CheckOut struct {
	OK       bool             `json:"ok"`
	Problems []Problem        `json:"problems" doc:"every refused key with its reason (empty when ok)"`
	Services []PlannedService `json:"services" doc:"in deploy order"`
	Digest   string           `json:"digest,omitempty" doc:"of what was seen: give it to compose.deploy"`
	Notes    []Note           `json:"notes" doc:"keys that are accepted and have no effect, or not quite the one they say"`
	Ports    []PortSuggestion `json:"ports" doc:"published ports that are not opened by themselves"`
	Kept     []string         `json:"kept,omitempty" doc:"services of the project that the file does not list: compose.deploy leaves them as they are"`
	EnvFiles []EnvFileRef     `json:"env_files" doc:"the files the stack names; paste their lines as env_files"`
	Diff     *DiffView        `json:"diff,omitempty" doc:"what the file changes in the applied state (absent when the file is refused); of a variable only its name"`
}

// DeployedService is what compose.deploy did to one service.
type DeployedService struct {
	Service string   `json:"service"`
	Created bool     `json:"created"`
	Changes []string `json:"changes" doc:"the actions that were run for it"`
	Job     int64    `json:"job,omitempty" doc:"the queued deploy's job (with deploy: true)"`
	Note    string   `json:"note,omitempty" doc:"why it was left alone, or not deployed"`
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
	// DB and Box hold what a file said and open the variables it is compared with. Without
	// either (a key that could not be loaded) a comparison answers 503.
	DB  *store.Store
	Box *secretbox.Box
	// ReservedPorts are ServerDock's own: no port is suggested among them.
	ReservedPorts []int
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
		pasted := map[string][]string{} // names only
		for _, f := range in.EnvFiles {
			list := []string{}
			for _, v := range f.Variables {
				list = append(list, v.Name)
			}
			pasted[f.Path] = list
		}
		return map[string]any{"file_sha256": hex.EncodeToString(h[:]), "file_bytes": len(in.File), "variable_names": names, "env_file_names": pasted}
	}
	actions.Register(r, actions.Def[StackIn, CheckOut]{
		Name: "compose.check", Summary: "Read a Compose file and report every key ServerDock refuses, with the reason, what each service would become, and every setting where an existing app differs. Nothing is changed. The file can interpolate only the variables sent with it.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Target: func(in StackIn) string { return in.Project },
		// The answer says whether a value sent with it differs from the app's secret one, so
		// guessing leaves a trace.
		AuditRead: true, AuditExtra: audit,
		Execute: func(ctx context.Context, c actions.Call, in StackIn) (CheckOut, error) {
			return Check(ctx, d, c, in)
		},
	})
	actions.Register(r, actions.Def[StackIn, DeployOut]{
		Name: "compose.deploy", Summary: "Apply a Compose file: create or update one service per Compose service in the project (image, command, variables, port, named volumes, limits), in depends_on order, and with deploy:true queue their deploys. Each change runs the service action it needs, with its own checks and audit row. Services the file does not list are left as they are. On an existing stack every setting is compared with what the file said last time and with the app now: a change made on the service page stays unless the file changed it too, and then you choose. Give the digest and the choices from compose.check. Needs fresh two-factor confirmation (it sets storage); API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in StackIn) string { return in.Project },
		AuditExtra: audit,
		Execute: func(ctx context.Context, c actions.Call, in StackIn) (DeployOut, error) {
			if err := unclaimed(ctx, d, in.Project); err != nil {
				return DeployOut{}, err
			}
			return apply(ctx, d, c, in, Origin{Source: SourceFile})
		},
	})
}

// Check reads a file and compares it with the project, without changing anything.
func Check(ctx context.Context, d Deps, c actions.Call, in StackIn) (CheckOut, error) {
	out := CheckOut{Problems: []Problem{}, Services: []PlannedService{}, Notes: []Note{}, Ports: []PortSuggestion{}, EnvFiles: []EnvFileRef{}}
	if err := in.Validate(); err != nil {
		return out, actions.InvalidInput("%v", err)
	}
	st, err := Load(Inline(in.File), in.Project, in.vars(), in.envFiles()...)
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			out.Problems = ce.Problems
			out.EnvFiles = append(out.EnvFiles, ce.Files...)
			return out, nil
		}
		out.Problems = []Problem{{Path: "(file)", Reason: err.Error()}}
		return out, nil
	}
	out.EnvFiles = append(out.EnvFiles, st.EnvFiles...)
	sp, err := comparePlan(ctx, d, c, in.Project, st, in.WebPorts)
	var refused *Error
	if errors.As(err, &refused) {
		out.Problems = refused.Problems
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.OK, out.Digest, out.Kept = true, sp.digest, sp.kept
	out.Notes, out.Ports = append(out.Notes, st.Notes...), append(out.Ports, st.Suggestions...)
	// A service the file does not touch whose variables cannot be read costs the view, not
	// the check: no old text is shown that was not held against every value.
	if values, err := projectValues(ctx, d, in.Project); err != nil {
		out.Notes = append(out.Notes, Note{Path: "(view)", Text: "what the file changes is not shown: " + err.Error()})
	} else if out.Diff, err = sp.view(ctx, values); err != nil {
		return out, err
	}
	for _, s := range sp.services {
		p := planned(in.Project, s.svc, s.exists)
		p.Changes = append([]Change{}, s.changes...)
		out.Services = append(out.Services, p)
	}
	return out, nil
}

// unclaimed refuses a file for a template whose first account is nobody's yet: an ordinary
// stack has no such mark, so applying one would open what the mark holds shut (plan 0044, E).
func unclaimed(ctx context.Context, d Deps, project string) error {
	if d.DB == nil {
		return errUnavailable()
	}
	var account sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT c.account FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE p.name = ?`, project).Scan(&account)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if account.String == "unclaimed" {
		return actions.Conflict("the first account of this template is not claimed yet: claim it before applying a file to it")
	}
	return nil
}

func planned(project string, s Service, exists bool) PlannedService {
	p := PlannedService{Service: project + "/" + s.Name, Image: s.Image, Command: s.Command, ContainerPort: s.ContainerPort, PublicPort: s.PublicPort,
		MemoryMB: s.MemoryMB, CPUsMilli: s.CPUsMilli, DependsOn: s.DependsOn, Exists: exists,
		Entrypoint: s.Entrypoint, User: s.User, WorkingDir: s.WorkingDir, Init: s.Init, ShmMB: s.ShmMB, Replicas: s.Replicas}
	if s.Healthcheck != nil {
		p.Healthcheck = shown(sCheck, checkValue(s.Healthcheck))
	}
	for _, port := range s.Ports {
		if port.Published != 0 && port.Protocol == "tcp" && port.HostIP == "" {
			p.Published = append(p.Published, port.Target)
		}
	}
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

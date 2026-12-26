package previews

// A preview made from the Compose file at its commit (plan 0045, B8). The file was read by
// preview_read and kept sealed; here it goes through the one reader, and its services are
// written into the preview's project. The project's databases stay ServerDock databases. A
// service the file does not list is the project's while it is new, and is left as it is
// once it ran.

import (
	"errors"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// extraServices is how many services a preview may have beyond the project's; a fork's
// none.
const extraServices = 2

// keptFile is the file kept for commit want, and the names it lists. Nothing is made from a
// file of another commit.
func (s *settling) keptFile(want string) ([]byte, []string, error) {
	var sealed []byte
	if err := s.tx.QueryRowContext(s.ctx, `SELECT compose_file FROM previews WHERE id = ? AND read_sha = ?`, s.id, want).Scan(&sealed); err != nil {
		return nil, nil, err
	}
	if s.p.Box == nil {
		return nil, nil, actions.Unavailable("the master key is not available")
	}
	file, err := s.p.Box.Open(composeAAD(s.id), sealed)
	if err != nil {
		return nil, nil, actions.Conflict("the stored copy of the Compose file cannot be read: press Rebuild")
	}
	names, err := compose.ServiceNames(file)
	if err != nil {
		return nil, nil, actions.Conflict("%v", err)
	}
	return file, names, nil
}

// fileValues are the only values the file is read with: the preview variables. A name that
// two services give two values has none.
func fileValues(listed map[string][]envVar, databases map[string][]deploy.PreviewVar, fork bool) []compose.Var {
	values := map[string]compose.Var{}
	twice := map[string]bool{}
	for _, service := range slices.Sorted(maps.Keys(listed)) {
		if databases[service] != nil {
			continue
		}
		for _, v := range serviceVars(listed[service], databases, fork) {
			if had, ok := values[v.Name]; ok && had.Value != v.Value {
				twice[v.Name] = true
			}
			values[v.Name] = compose.Var{Name: v.Name, Value: v.Value, Secret: v.Secret}
		}
	}
	for name := range twice {
		delete(values, name)
	}
	return slices.Collect(maps.Values(values))
}

// readApplied reads the applied file again, for what each step needs of it: who depends on whom,
// and what was left out of it, to be said (names only, never a value).
func (s *settling) readApplied(file []byte, services []service) (*compose.Stack, []string, error) {
	listed, err := (Deps{Box: s.p.Box}).openEnv(s.ctx, s.tx, s.baseID)
	if err != nil {
		return nil, nil, err
	}
	databases := map[string][]deploy.PreviewVar{}
	for _, x := range services {
		if x.engine == "" {
			continue
		}
		own, err := s.p.Kit.Env(s.ctx, s.tx, x.id)
		if err != nil {
			return nil, nil, err
		}
		databases[x.name] = databaseVars(own, x.engine, listed[x.name], s.fork)
	}
	stack, err := compose.LoadPreview(file, s.base, fileValues(listed, databases, s.fork))
	if err != nil {
		return nil, nil, actions.Conflict("%v", err)
	}
	var unset []string
	ports := false
	for _, n := range stack.Notes {
		if name, ok := strings.CutPrefix(n.Path, "variables."); ok {
			unset = append(unset, name)
		}
		ports = ports || strings.Contains(n.Path, ".ports[")
	}
	var notes []string
	if len(unset) > 0 {
		notes = append(notes, "no value for "+strings.Join(unset, ", "))
	}
	if ports {
		notes = append(notes, "no port of the server is published")
	}
	return stack, notes, nil
}

// fileServices writes the services of the file into the preview's project. base are the
// project's, listed the preview variables, databases the filled ones of each database.
func (s *settling) fileServices(file []byte, base []baseService, listed map[string][]envVar, databases map[string][]deploy.PreviewVar) error {
	stack, err := compose.LoadPreview(file, s.base, fileValues(listed, databases, s.fork))
	if err != nil {
		s.fileRefused = true
		return actions.Conflict("%v", err)
	}

	ids, err := s.services()
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for _, x := range ids {
		has[x.name] = true
	}
	for _, svc := range stack.Services {
		has[svc.Name] = true
	}
	most := len(base)
	if !s.fork {
		most += extraServices
	}
	if len(has) > most {
		if s.fork {
			return actions.Conflict("the Compose file adds services, which a fork's preview cannot have")
		}
		return actions.Conflict("the preview would have %d services, the ones no longer in the file among them: at most %d, %d more than the project: remove the preview, then press Rebuild", len(has), most, extraServices)
	}

	for _, svc := range stack.Services {
		i := slices.IndexFunc(base, func(b baseService) bool { return b.name == svc.Name })
		b := baseService{name: svc.Name}
		var baseID int64
		// By name, not only by number: the project can have got a service since.
		if i < 0 && s.fork {
			return actions.Conflict("the Compose file adds services, which a fork's preview cannot have")
		}
		if i >= 0 {
			b = base[i]
			if b.engine != "" {
				continue // it stays the project's kind of database
			}
			if err := s.tx.QueryRowContext(s.ctx, `SELECT id FROM services WHERE project_id = ? AND name = ?`, s.baseID, b.name).Scan(&baseID); err != nil {
				return err
			}
		}
		spec := deploy.PreviewService{Name: svc.Name, Image: svc.Image, Command: svc.Command, Port: svc.ContainerPort, StopGraceS: svc.StopGraceS,
			MemoryMB: svc.MemoryMB, CPUsMilli: svc.CPUsMilli, NoNewPrivileges: svc.NoNewPrivileges,
			Run: deploy.RunOptions{Entrypoint: svc.Entrypoint, User: svc.User, WorkingDir: svc.WorkingDir, Init: svc.Init, ShmMB: svc.ShmMB, Healthcheck: svc.Healthcheck}}
		if svc.Build != nil {
			if !s.sameRepo(b) {
				return actions.Conflict("%s: build is accepted only for a service the project builds from this repository", svc.Name)
			}
			if spec.ContextDir, spec.Dockerfile, err = buildPaths(s.compose, svc.Build); err != nil {
				return actions.Conflict("%s: %v", svc.Name, err)
			}
			spec.Image = ""
		}
		for _, v := range svc.Volumes {
			spec.Volumes = append(spec.Volumes, deploy.VolumeIn{Kind: policy.MountVolume, Name: v.Name, Target: v.Target, ReadOnly: v.ReadOnly})
		}
		id, err := s.p.Kit.Define(s.ctx, s.tx, s.project, baseID, spec)
		if err != nil {
			return err
		}
		if err := s.p.Kit.Confine(s.ctx, s.tx, id, baseID, s.memory, s.cpus); err != nil {
			return err
		}
		// The file's variables, and over them the preview's of this service.
		vars := serviceVars(listed[svc.Name], databases, s.fork)
		for _, v := range svc.Env {
			if !slices.ContainsFunc(vars, func(x deploy.PreviewVar) bool { return x.Name == v.Name }) {
				vars = append(vars, deploy.PreviewVar{Name: v.Name, Value: v.Value, Secret: v.Secret})
			}
		}
		if len(vars) > policy.MaxEnvVars {
			return actions.Conflict("%s: at most %d variables", svc.Name, policy.MaxEnvVars)
		}
		slices.SortFunc(vars, func(a, b deploy.PreviewVar) int { return strings.Compare(a.Name, b.Name) })
		if err := s.p.Kit.SetEnv(s.ctx, s.tx, s.p.actor(s.base), id, vars); err != nil {
			return err
		}
		if svc.Build != nil {
			if err := s.source(b, id); err != nil {
				return err
			}
		}
		if err := s.protect(b, id, baseID); err != nil {
			return err
		}
		if b.address {
			if err := s.address(b.name, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildPaths are the context, from the repository's root, and the Dockerfile in it. A
// Compose file's context is relative to the file's folder.
func buildPaths(composePath string, b *compose.Build) (context, dockerfile string, err error) {
	context = path.Join(path.Dir(composePath), b.Context)
	if context == "." {
		context = ""
	}
	dockerfile = path.Clean(b.Dockerfile)
	if strings.HasPrefix(b.Context, "/") || build.ValidPath(context, true) != nil || build.ValidPath(dockerfile, false) != nil {
		return "", "", errors.New("build: context and dockerfile must be folders and a file inside the repository")
	}
	return context, dockerfile, nil
}

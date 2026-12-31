package changes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Line is one thing a request is about: what it is now and, when it changes, what it becomes.
type Line struct {
	Label string `json:"label"`
	Now   string `json:"now,omitempty"`
	Then  string `json:"then,omitempty"`
	// Quoted: Then is the client's own text, which ServerDock did not check. It is shown as a
	// quote and never in the confirmation.
	Quoted bool `json:"quoted,omitempty"`
}

// Plan is what a person decides on, in ServerDock's words and from its own records.
type Plan struct {
	Title string `json:"title"`
	Lines []Line `json:"lines"`
	// State changes by itself (a container restarts, a deploy moves on), so an approval is not
	// bound to it.
	State string `json:"state,omitempty" doc:"how the service, or the deploy it is about, is right now"`
	// config is every setting that a deploy or a build of the service would use now. An approval is
	// bound to it too: the lines name a setting that changed, but not that it changed once more.
	config string
	// volumes is what a delete with its volumes showed; approve sends it as what was seen.
	volumes []string
}

const configSQL = `SELECT json_array(s.env_version_id, s.file_version_id, s.image_ref, s.container_port, s.health_kind, s.health_path, s.health_timeout_s, s.health_passes,
	s.strategy, s.drain_s, s.stop_grace_s, s.memory_mb, s.cpus_milli, s.no_new_privileges, s.command_json, s.run_json, s.before_deploy_json, s.after_deploy_json, p.server_name, s.stopped_at,
	(SELECT json_array(kind, repo_url, branch, dockerfile, context_dir, credential_id, github_repo, config_path, static_folder, method) FROM git_sources WHERE service_id = s.id),
	(SELECT json_group_array(json_array(id, kind, name, host_path, target, read_only, part)) FROM service_volumes WHERE service_id = s.id AND detached_at IS NULL),
	-- the shared variables a deploy would fill in (plan 0051): of this row, and of production
	(SELECT json_group_array(id) FROM (SELECT max(v.id) AS id FROM shared_env_versions v JOIN projects o ON o.id = v.project_id
		WHERE EXISTS (SELECT 1 FROM service_env_versions ev WHERE ev.id = s.env_version_id AND instr(ev.names_json, '"ref":true') > 0) AND ((v.scope = 'environment' AND o.id = p.id) OR (v.scope = 'project' AND o.name = COALESCE(p.environment_of, p.name))) GROUP BY v.scope ORDER BY v.scope)))
	FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`

// plan describes a request from what actor may read, and returns the id of its service.
func (s *Service) plan(ctx context.Context, actor actions.Actor, action string, raw json.RawMessage) (int64, Plan, error) {
	var in struct {
		Service         string  `json:"service"`
		ImageRef        *string `json:"image_ref"`
		Commit          string  `json:"commit"`
		Name            string  `json:"name"`
		To              int     `json:"to"`
		Number          int     `json:"number"`
		On              bool    `json:"on"`
		Message         *string `json:"message"`
		MemoryMB        *int    `json:"memory_mb"`
		CPUsMilli       *int    `json:"cpus_milli"`
		NoNewPrivileges *bool   `json:"no_new_privileges"`
		DeleteVolumes   bool    `json:"delete_volumes"`
		Forget          bool    `json:"forget"`
		Start           bool    `json:"start"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return 0, Plan{}, err
	}
	project, name, _ := strings.Cut(in.Service, "/")
	var id int64
	if err := s.DB.R.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id); err != nil {
		return 0, Plan{}, actions.NotFound("no service %s", in.Service)
	}
	ask := func(action string, in, out any) error {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		res, err := s.Reg.Invoke(ctx, actor, action, raw, actions.Options{})
		if err != nil {
			return err
		}
		b, err := json.Marshal(res.Out)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	var sv deploy.ServiceOut
	if err := ask("services.get", m{"service": in.Service}, &sv); err != nil {
		return 0, Plan{}, err
	}
	p := Plan{Title: title(action, in.Service), State: strings.ReplaceAll(sv.State, "_", " ")}
	if err := s.DB.R.QueryRowContext(ctx, configSQL, id).Scan(&p.config); err != nil {
		return 0, Plan{}, err
	}
	add := func(label, now, then string) { p.Lines = append(p.Lines, Line{Label: label, Now: now, Then: then}) }
	live := "none"
	if sv.ActiveDeploy != nil {
		live = fmt.Sprintf("#%d", *sv.ActiveDeploy)
		var d deploy.DeploysGetOut
		if err := ask("deploys.get", m{"service": in.Service, "number": *sv.ActiveDeploy}, &d); err == nil && d.Deploy.ImageRef != "" {
			live += ", " + d.Deploy.ImageRef
		} else if err != nil && !errors.Is(err, actions.ErrNotFound) {
			return 0, Plan{}, err
		}
	}
	add("Live version", live, "")
	// Plan 0052, D8: these also start a stopped service. The one who asks has to say so, and the
	// one who approves is told. The lines are in the digest.
	switch action {
	case "services.deploy", "services.redeploy", "services.rollback", "builds.start":
		if sv.Stop != nil && sv.Stop.At != "" {
			if !in.Start {
				return 0, Plan{}, actions.Conflict("%s", deploy.StoppedNeedsStart)
			}
			add("Also starts it", "stopped", "running")
		}
	}
	var folders []string
	for _, v := range sv.Volumes {
		if v.Kind == "bind" {
			folders = append(folders, v.Path+" as "+v.Target)
		}
	}
	if len(folders) > 0 {
		add("Uses a folder of the server", strings.Join(folders, ", "), "")
	}
	next := func() { // what else a deploy brings along
		if len(sv.PendingChanges) > 0 {
			add("Also applies", strings.ReplaceAll(strings.Join(sv.PendingChanges, ", "), "_", " "), "")
		}
	}
	switch action {
	case "services.deploy":
		image := sv.ImageRef
		if in.ImageRef != nil {
			image = *in.ImageRef
		}
		add("Image", sv.ImageRef, image)
		next()
	case "services.redeploy":
		next()
	case "services.rollback":
		var d deploy.DeploysGetOut
		if err := ask("deploys.get", m{"service": in.Service, "number": in.To}, &d); err != nil {
			return 0, Plan{}, err
		}
		add("Version to run", "", fmt.Sprintf("#%d, %s", in.To, d.Deploy.ImageRef))
		// What comes back with it. An older variable may be a password that was replaced since.
		var back []string
		for _, x := range d.Differs {
			switch x {
			case "environment":
				add("Variables", "the current ones", fmt.Sprintf("the ones #%d ran with, older passwords included", in.To))
			case "files":
				add("Config files", "the current ones", fmt.Sprintf("the ones #%d ran with", in.To))
			case "storage", "memory", "cpus", "no_new_privileges", "deploy_commands": // a rollback keeps today's, and runs no command
			default:
				back = append(back, strings.ReplaceAll(x, "_", " "))
			}
		}
		if len(back) > 0 {
			add("Also goes back", strings.Join(back, ", "), "")
		}
	case "services.set_resources":
		mem := func(n int) string {
			if n == 0 {
				return "no limit"
			}
			return fmt.Sprintf("%d MB", n)
		}
		cpu := func(n int) string {
			if n == 0 {
				return "no limit"
			}
			return fmt.Sprintf("%g CPUs", float64(n)/1000)
		}
		add("Memory", mem(sv.MemoryMB), mem(value(in.MemoryMB)))
		add("CPU", cpu(sv.CPUsMilli), cpu(value(in.CPUsMilli)))
		add("No new privileges", onOff(sv.NoNewPrivileges), onOff(value(in.NoNewPrivileges)))
		add("Applies", "at the next deploy", "")
	case "services.set_maintenance":
		add("Maintenance mode", onOff(sv.Maintenance), onOff(in.On))
		if in.Message != nil {
			if *in.Message == "" {
				add("Text that visitors see", "", "ServerDock's own text")
			} else {
				p.Lines = append(p.Lines, Line{Label: "Text that visitors see", Then: *in.Message, Quoted: true})
			}
		}
	case "services.delete":
		for _, d := range sv.Domains {
			add("Domain", d.Name, "removed")
		}
		then := "kept"
		if in.DeleteVolumes {
			then = "deleted with their data"
		}
		var vols []string
		for _, v := range sv.Volumes {
			if v.Kind == "volume" {
				vols = append(vols, v.Name)
			}
		}
		for _, v := range sv.DetachedVolumes {
			vols = append(vols, v.Name)
		}
		if in.DeleteVolumes {
			p.volumes = append([]string{}, vols...)
		}
		if len(vols) > 0 {
			add("Volumes", strings.Join(vols, ", "), then)
		}
		if in.Forget {
			add("Server", sv.Server, "not touched: only ServerDock's own records go")
		}
	case "builds.start":
		if sv.Git == nil {
			return 0, Plan{}, actions.Conflict("%s is not built from git", in.Service)
		}
		add("Repository", sv.Git.RepoURL, "")
		add("Branch", sv.Git.Branch, "")
		if sv.Git.Method == "railpack" {
			add("Build with", "Railpack", "")
			add("Context", path.Join("/", sv.Git.ContextDir), "")
		} else {
			add("Dockerfile", path.Join("/", sv.Git.ContextDir, sv.Git.Dockerfile), "")
		}
		if in.Commit != "" {
			add("Commit", "", in.Commit+" (not checked: it may not be on the branch)")
		} else {
			add("Commit", "", "the newest one of the branch")
		}
		next()
	case "builds.cancel":
		var b deploy.BuildGetOut
		if err := ask("builds.get", m{"service": in.Service, "number": in.Number}, &b); err != nil {
			return 0, Plan{}, err
		}
		add("Build", fmt.Sprintf("#%d", in.Number), "")
		p.State = b.Build.Status
	case "deploys.cancel":
		var d deploy.DeploysGetOut
		if err := ask("deploys.get", m{"service": in.Service, "number": in.Number}, &d); err != nil {
			return 0, Plan{}, err
		}
		add("Deploy", fmt.Sprintf("#%d, %s", in.Number, d.Deploy.ImageRef), "")
		p.State = d.Deploy.Status
	case "cron.run", "cron.stop":
		var l deploy.CronListOut
		if err := ask("cron.list", m{"service": in.Service}, &l); err != nil {
			return 0, Plan{}, err
		}
		found := false
		for _, j := range l.Jobs {
			if j.Name == in.Name {
				found = true
				cmd, _ := json.Marshal(j.Command) // argv, so that where one argument ends is seen
				add("Job", j.Name, "")
				add("Command", string(cmd), "")
			}
		}
		if !found {
			return 0, Plan{}, actions.NotFound("no job %s", in.Name)
		}
	case "services.restart", "services.stop", "services.start", "backups.run":
	default:
		return 0, Plan{}, actions.InvalidInput("this action can't be asked for")
	}
	return id, p, nil
}

type m = map[string]any

func value[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// said words what an action answered: what was queued is said to be queued, never done.
func said(out any) (string, int64) {
	switch o := out.(type) {
	case deploy.DeployOut:
		return fmt.Sprintf("queued as deploy #%d", o.Deploy), o.Job
	case deploy.BuildStartOut:
		if o.Status == "duplicate" {
			return fmt.Sprintf("that commit is build #%d already; nothing new was started", o.Build), o.Job
		}
		return fmt.Sprintf("queued as build #%d; it deploys when it succeeds", o.Build), o.Job
	case deploy.RestartOut:
		return "the restart is queued", o.Job
	case deploy.DeleteOut:
		return "the delete is queued", o.Job
	case backup.QueuedOut:
		return "the backup is queued", o.Job
	case deploy.CancelOut:
		return o.Status, 0
	case deploy.BuildCancelOut:
		return o.Status, 0
	case deploy.CronOut:
		if o.Notice != "" {
			return o.Notice, 0
		}
		return "started; its result is on the Jobs tab", 0
	case deploy.ServiceChangeOut:
		return "saved; it applies at the next deploy", 0
	case deploy.SiteChangeOut:
		if !o.Applied {
			return "saved, but the proxy does not serve it yet", 0
		}
		return "saved and applied", 0
	}
	return "done", 0
}

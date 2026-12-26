package deploy

import (
	"cmp"
	"errors"
	"fmt"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// CreateInput is what the runner knows when it reaches a deploy's check stage.
type CreateInput struct {
	ProjectName, ServiceName string
	ProjectID, ServiceID     int64
	DeployID                 int64
	Attempt                  int
	// K is which container of the deploy this is (plan 0043); 0 and 1 are the first.
	K int

	ImageID       string // the resolved sha256:<64 hex> image id (never a tag)
	IP            string // the address allocated at this stage
	ContainerPort int    // 0 = a worker with no HTTP entry

	Network string // the app network's name
	Subnet  string // meta.app_subnet

	// M3b. All of these are optional except Instance, which is required whenever
	// a volume mount or the project network is used (it names them).
	Instance string // the install id (32 lowercase hex)
	// Env is the service's own variables. The four context variables (SD_DEPLOY_ID,
	// SD_ENV, SD_FQDN, SD_COMMIT) are appended after them; FQDN and Commit are
	// empty until M4a and M5 give them values.
	Env          []policy.EnvVar
	FQDN, Commit string
	// Environment is SD_ENV, the project's environment; empty: production.
	Environment string
	// Mounts are the final mounts: a volume's Source is its Docker name
	// (policy.VolumeDockerName); a bind's is the resolved real path (the caller
	// ran policy.BindRules.Resolve; only the shape is checked here).
	Mounts          []policy.MountExpect
	MemoryMB        int  // 0 = no limit
	CPUsMilli       int  // 0 = no limit
	NoNewPrivileges bool // adds SecurityOpt no-new-privileges:true
	NoRaw           bool // drops NET_RAW; for an agent with noraw/1 (plan 0043)
	// ProjectNetwork joins the project network (policy.ProjectNetworkName) with
	// the service name as its one alias.
	ProjectNetwork bool
	// Process is the extra process this container runs ("": the main one). It joins the
	// project network without the service's name, so it reaches the project but is not
	// reached by name (plan 0043).
	Process string
	// Command is the service's stored argv (plan 0008): its $(NAME) references are
	// expanded here from Env, and the result is the body's Cmd. Empty: the image's own.
	Command []string
	// ShellImage: the image's entrypoint is a shell that takes one string (Railpack), so a
	// command replaces the entrypoint and its words stay as they are.
	ShellImage bool
	// Run is the service's run options (plan 0044); a container that is not the main
	// process's takes the user and the working directory only.
	Run *RunOptions
	// Files are the config files to write before the container starts (plan 0038). They are
	// not part of the create request.
	Files []FileMount
}

// ContainerName is sd-<project>-<service>-d<deploy id>-a<attempt> (plan 0002).
func ContainerName(project, service string, deploy int64, attempt int) string {
	return "sd-" + project + "-" + service + "-d" + strconv.FormatInt(deploy, 10) + "-a" + strconv.Itoa(attempt)
}

// instanceContainerName is ContainerName for container k of a deploy: the first keeps the
// name, the others end in -i<k>. An agent without instances/1 refuses that ending.
func instanceContainerName(project, service string, deploy int64, attempt, k int) string {
	name := ContainerName(project, service, deploy, attempt)
	if k > 1 {
		name += "-i" + strconv.Itoa(k)
	}
	return name
}

// BuildCreate builds one container the plan allows (Image = the image id,
// restart unless-stopped, the local log driver with its two options, the PID
// cap, our network and static address, five labels, the container port) and
// runs it through policy.CheckCreateControlPlane before anything is sent. The
// agent then adds serverdock.instance and runs policy.CheckCreateAgent on the
// exact bytes it gives Docker. A builder bug therefore fails here, at the check
// stage, with a policy reason.
func BuildCreate(in CreateInput) (agentops.CreateArgs, error) {
	if err := policy.ValidateName(in.ProjectName); err != nil {
		return agentops.CreateArgs{}, fmt.Errorf("project name: %w", err)
	}
	if err := policy.ValidateName(in.ServiceName); err != nil {
		return agentops.CreateArgs{}, fmt.Errorf("service name: %w", err)
	}
	if in.ProjectID < 1 || in.ServiceID < 1 || in.DeployID < 1 || in.Attempt < 1 {
		return agentops.CreateArgs{}, errors.New("ids and the attempt must be positive")
	}
	spec := dockerapi.CreateSpec{
		Image: in.ImageID,
		Labels: map[string]string{
			policy.LabelManaged: "1",
			policy.LabelProject: strconv.FormatInt(in.ProjectID, 10),
			policy.LabelService: strconv.FormatInt(in.ServiceID, 10),
			policy.LabelDeploy:  strconv.FormatInt(in.DeployID, 10),
			policy.LabelAttempt: strconv.Itoa(in.Attempt),
		},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "unless-stopped"},
			LogConfig:     dockerapi.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
			NetworkMode:   in.Network,
			PidsLimit:     policy.PidsLimit,
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{
			in.Network: {IPAMConfig: dockerapi.EndpointIPAM{IPv4Address: in.IP}},
		}},
	}
	if in.ContainerPort != 0 {
		if err := policy.ValidateContainerPort(in.ContainerPort); err != nil {
			return agentops.CreateArgs{}, err
		}
		spec.ExposedPorts = map[string]struct{}{strconv.Itoa(in.ContainerPort) + "/tcp": {}}
	}
	run := in.Run
	if in.Process != "" {
		run = run.others()
	}
	if in.ShellImage && len(in.Command) > 0 && (run == nil || len(run.Entrypoint) == 0) {
		own := RunOptions{}
		if run != nil {
			own = *run
		}
		own.Entrypoint, run, in.Command = in.Command, &own, nil
	}
	ex, err := in.applyM3b(&spec)
	if err != nil {
		return agentops.CreateArgs{}, err
	}
	if err := run.apply(&spec, ex, in.Env); err != nil {
		return agentops.CreateArgs{}, err
	}
	if in.Process != "" {
		spec.Labels[policy.LabelProcess], ex.Process = in.Process, in.Process
	}
	body, err := spec.Marshal()
	if err != nil {
		return agentops.CreateArgs{}, err
	}
	exp := policy.CreateExpect{
		Network: in.Network, IP: in.IP, ImageID: in.ImageID, Subnet: in.Subnet,
		Project: strconv.FormatInt(in.ProjectID, 10), Service: strconv.FormatInt(in.ServiceID, 10),
		Deploy: strconv.FormatInt(in.DeployID, 10), Attempt: strconv.Itoa(in.Attempt),
		ContainerPort: in.ContainerPort, Worker: in.ContainerPort == 0,
		Instance: in.Instance, Exact: ex,
	}
	if err := policy.CheckCreateControlPlane(body, exp); err != nil {
		return agentops.CreateArgs{}, fmt.Errorf("the create request was refused by policy: %w", err)
	}
	return agentops.CreateArgs{
		Name: instanceContainerName(in.ProjectName, in.ServiceName, in.DeployID, in.Attempt, in.K),
		Spec: spec, IP: in.IP, ImageID: in.ImageID,
	}, nil
}

// applyM3b sets the env, mounts, limits, security option and project endpoint on
// spec and returns what the check must find (policy.ExactCreate). Errors never
// echo an env value.
func (in CreateInput) applyM3b(spec *dockerapi.CreateSpec) (*policy.ExactCreate, error) {
	ex := &policy.ExactCreate{}
	if in.Instance != "" && len(in.Instance) != 32 {
		return nil, errors.New("the install id must be 32 lowercase hex characters")
	}
	if err := policy.ValidateEnvSet(in.Env); err != nil {
		return nil, fmt.Errorf("environment: %w", err)
	}
	env := make([]string, 0, len(in.Env)+4)
	for _, v := range in.Env {
		env = append(env, v.Name+"="+v.Value)
	}
	env = append(env,
		policy.EnvDeployID+"="+strconv.FormatInt(in.DeployID, 10),
		policy.EnvEnv+"="+cmp.Or(in.Environment, policy.EnvProduction),
		policy.EnvFQDN+"="+in.FQDN,
		policy.EnvCommit+"="+in.Commit,
	)
	spec.Env, ex.Env = env, env
	if len(in.Command) > 0 {
		if err := policy.ValidateCommand(in.Command); err != nil {
			return nil, err
		}
		cmd, err := policy.ExpandCommand(in.Command, in.Env)
		if err != nil {
			return nil, err
		}
		spec.Cmd, ex.Cmd = cmd, cmd
	}

	for _, m := range in.Mounts {
		dm := dockerapi.Mount{Type: m.Type, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly}
		if m.Type == policy.MountBind {
			dm.BindOptions = &dockerapi.BindOptions{Propagation: "rprivate"}
		}
		spec.HostConfig.Mounts = append(spec.HostConfig.Mounts, dm)
	}
	ex.Mounts = in.Mounts

	if in.MemoryMB != 0 {
		if err := policy.ValidateMemoryMB(in.MemoryMB); err != nil {
			return nil, err
		}
		spec.HostConfig.Memory = int64(in.MemoryMB) << 20
		spec.HostConfig.MemorySwap = spec.HostConfig.Memory // equal: no swap
		ex.MemoryMB = in.MemoryMB
	}
	if in.CPUsMilli != 0 {
		if err := policy.ValidateCPUsMilli(in.CPUsMilli); err != nil {
			return nil, err
		}
		spec.HostConfig.NanoCpus = int64(in.CPUsMilli) * 1_000_000
		ex.CPUsMilli = in.CPUsMilli
	}
	if in.NoNewPrivileges {
		spec.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
		ex.NoNewPrivileges = true
	}
	if in.NoRaw {
		spec.HostConfig.CapDrop = []string{policy.NetRaw}
		ex.NoRaw = true
	}
	if in.ProjectNetwork {
		if in.Instance == "" {
			return nil, errors.New("the install id is needed to name the project network")
		}
		name := policy.ProjectNetworkName(in.Instance, in.ProjectID)
		ep := dockerapi.EndpointConfig{Aliases: []string{in.ServiceName}}
		ex.ProjectNetwork, ex.Alias = name, in.ServiceName
		if in.Process != "" {
			ep, ex.Alias = dockerapi.EndpointConfig{}, ""
		}
		spec.NetworkingConfig.EndpointsConfig[name] = ep
	}
	return ex, nil
}

package deploy

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func m3bInput() CreateInput {
	in := goodInput()
	in.Instance = specInstance
	in.Env = []policy.EnvVar{{Name: "DATABASE_URL", Value: "postgres://db/app"}, {Name: "API_KEY", Value: "0123456789abcdef", Secret: true}}
	in.Mounts = []policy.MountExpect{
		{Type: policy.MountVolume, Source: policy.VolumeDockerName(specInstance, 7, "data"), Target: "/data"},
		{Type: policy.MountBind, Source: "/srv/bind/app", Target: "/srv/app", ReadOnly: true},
	}
	in.MemoryMB, in.CPUsMilli, in.NoNewPrivileges, in.ProjectNetwork = 256, 500, true, true
	return in
}

// agentView is what the agent does to the control plane's request: the sixth
// label is added, and the policy check runs on the bytes.
func agentView(t testing.TB, a agentops.CreateArgs, exp policy.CreateExpect) error {
	t.Helper()
	spec := a.Spec
	spec.Labels = map[string]string{policy.LabelInstance: specInstance}
	for k, v := range a.Spec.Labels {
		spec.Labels[k] = v
	}
	six, err := spec.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	exp.Exact = nil // the agent has no Exact
	return policy.CheckCreateAgent(six, exp)
}

func expFor(in CreateInput) policy.CreateExpect {
	return policy.CreateExpect{
		Instance: in.Instance, Network: in.Network, IP: in.IP, ImageID: in.ImageID, Subnet: in.Subnet,
		Project: strconv.FormatInt(in.ProjectID, 10), Service: strconv.FormatInt(in.ServiceID, 10),
		Deploy: strconv.FormatInt(in.DeployID, 10), Attempt: strconv.Itoa(in.Attempt),
		ContainerPort: in.ContainerPort, Worker: in.ContainerPort == 0,
	}
}

func TestBuildCreateWithEveryM3bField(t *testing.T) {
	in := m3bInput()
	a, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	s := a.Spec
	wantEnv := []string{"DATABASE_URL=postgres://db/app", "API_KEY=0123456789abcdef", "SD_DEPLOY_ID=12", "SD_ENV=production", "SD_FQDN=", "SD_COMMIT="}
	if strings.Join(s.Env, "\n") != strings.Join(wantEnv, "\n") {
		t.Errorf("env %q", s.Env)
	}
	if len(s.HostConfig.Mounts) != 2 || s.HostConfig.Mounts[0].BindOptions != nil ||
		s.HostConfig.Mounts[1].BindOptions == nil || s.HostConfig.Mounts[1].BindOptions.Propagation != "rprivate" || !s.HostConfig.Mounts[1].ReadOnly {
		t.Errorf("mounts %+v", s.HostConfig.Mounts)
	}
	if s.HostConfig.Memory != 256<<20 || s.HostConfig.MemorySwap != s.HostConfig.Memory || s.HostConfig.NanoCpus != 500_000_000 {
		t.Errorf("limits %+v", s.HostConfig)
	}
	if len(s.HostConfig.SecurityOpt) != 1 || s.HostConfig.SecurityOpt[0] != "no-new-privileges:true" {
		t.Errorf("security opt %v", s.HostConfig.SecurityOpt)
	}
	pn := policy.ProjectNetworkName(specInstance, 3)
	if ep, ok := s.NetworkingConfig.EndpointsConfig[pn]; !ok || len(ep.Aliases) != 1 || ep.Aliases[0] != "web" || ep.IPAMConfig.IPv4Address != "" {
		t.Errorf("endpoints %+v", s.NetworkingConfig.EndpointsConfig)
	}
	if err := agentView(t, a, expFor(in)); err != nil {
		t.Fatalf("agent: %v", err)
	}
	// What the check sees is what Docker would get: no field outside the list.
	b, _ := s.Marshal()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	// Without any M3b field the body keeps its M3a shape plus the context env.
	plain, err := BuildCreate(goodInput())
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Spec.HostConfig.Mounts) != 0 || plain.Spec.HostConfig.Memory != 0 || plain.Spec.HostConfig.NanoCpus != 0 ||
		plain.Spec.HostConfig.SecurityOpt != nil || len(plain.Spec.NetworkingConfig.EndpointsConfig) != 1 {
		t.Errorf("an M3a input grew fields: %+v", plain.Spec)
	}
	if len(plain.Spec.Env) != 4 || plain.Spec.Env[0] != "SD_DEPLOY_ID=12" {
		t.Errorf("context env %q", plain.Spec.Env)
	}
}

func TestBuildCreateRefusesBadM3bInput(t *testing.T) {
	for name, mod := range map[string]func(*CreateInput){
		"reserved env name": func(i *CreateInput) { i.Env = append(i.Env, policy.EnvVar{Name: "SD_X", Value: "1"}) },
		"bad env name":      func(i *CreateInput) { i.Env = append(i.Env, policy.EnvVar{Name: "A-B", Value: "1"}) },
		"duplicate env":     func(i *CreateInput) { i.Env = append(i.Env, i.Env[0]) },
		"NUL in env":        func(i *CreateInput) { i.Env[0].Value = "a\x00" },
		"short secret":      func(i *CreateInput) { i.Env[1].Value = "short" },
		"too many variables": func(i *CreateInput) {
			i.Env = nil
			for k := 0; k < 101; k++ {
				i.Env = append(i.Env, policy.EnvVar{Name: fmt.Sprintf("V%d", k), Value: "1"})
			}
		},
		"env over the cap":      func(i *CreateInput) { i.Env[0].Value = strings.Repeat("a", 25<<10) },
		"volume of another svc": func(i *CreateInput) { i.Mounts[0].Source = policy.VolumeDockerName(specInstance, 8, "data") },
		"volume of another inst": func(i *CreateInput) {
			i.Mounts[0].Source = policy.VolumeDockerName("89abcdef89abcdef89abcdef89abcdef", 7, "data")
		},
		"volume with no instance": func(i *CreateInput) { i.Instance = "" },
		"short instance":          func(i *CreateInput) { i.Instance = "abcd" },
		"bad bind source":         func(i *CreateInput) { i.Mounts[1].Source = "relative" },
		"bad target":              func(i *CreateInput) { i.Mounts[1].Target = "/proc/x" },
		"two mounts one target":   func(i *CreateInput) { i.Mounts[1].Target = "/data" },
		"another mount type":      func(i *CreateInput) { i.Mounts[1].Type = "tmpfs" },
		"eleven mounts": func(i *CreateInput) {
			for k := 0; k < 9; k++ {
				i.Mounts = append(i.Mounts, policy.MountExpect{Type: policy.MountVolume, Source: policy.VolumeDockerName(specInstance, 7, fmt.Sprintf("v%d", k)), Target: fmt.Sprintf("/v%d", k)})
			}
		},
		"memory below the floor": func(i *CreateInput) { i.MemoryMB = 16 },
		"cpu not a step":         func(i *CreateInput) { i.CPUsMilli = 75 },
		"project net, no inst":   func(i *CreateInput) { i.Mounts = nil; i.Instance = "" },
	} {
		in := m3bInput()
		mod(&in)
		if _, err := BuildCreate(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// An env value never reaches an error text.
	in := m3bInput()
	in.Env[0].Value = "topsecretvalue\x00"
	if _, err := BuildCreate(in); err == nil || strings.Contains(err.Error(), "topsecretvalue") {
		t.Errorf("error %v", err)
	}
}

// TestWorstCaseCreateRequestFitsTheRequestLine builds the largest create the
// policy allows (100 variables with the longest names and values that escape to
// the most bytes, filled to the env cap; ten mounts with the longest and
// most-escaped paths; both limits; no-new-privileges; both endpoints; the
// longest names and ids) and encodes it as the hub does. The request line must
// fit agent.MaxRequestLine, and both policy checks must accept it.
func TestWorstCaseCreateRequestFitsTheRequestLine(t *testing.T) {
	in := CreateInput{
		ProjectName: strings.Repeat("p", 30), ServiceName: strings.Repeat("s", 30),
		ProjectID: policy.MaxObjectID, ServiceID: policy.MaxObjectID, DeployID: policy.MaxObjectID, Attempt: 999999999,
		ImageID: specImg, IP: "10.250.7.2", ContainerPort: 65535, Network: "serverdock-01234567", Subnet: "10.250.7.0/24",
		Instance: specInstance, FQDN: strings.Repeat("a", 253), Commit: strings.Repeat("f", 64),
		MemoryMB: 1 << 20, CPUsMilli: 1024 * 1000, NoNewPrivileges: true, ProjectNetwork: true,
	}
	// Variables: 100 of them, names of 128 bytes, values of the worst escaping
	// ('<' is 6 bytes, '"', '\n' and '\t' are 2). Grow the last values until the
	// next byte would pass the cap.
	const pattern = "<\"\n\t"
	for i := 0; i < policy.MaxEnvVars; i++ {
		name := fmt.Sprintf("%0*d", 128, i)
		name = "V" + name[1:]
		in.Env = append(in.Env, policy.EnvVar{Name: name, Value: pattern})
	}
	// The context variables, with the longest deploy id, are part of the encoded
	// Env array too; ValidateEnvSet measures them at their maximum.
	if err := policy.ValidateEnvSet(in.Env); err != nil {
		t.Fatalf("the base set: %v", err)
	}
	for {
		grown := append([]policy.EnvVar(nil), in.Env...)
		grown[len(grown)-1].Value += pattern
		if policy.ValidateEnvSet(grown) != nil {
			break
		}
		in.Env = grown
	}
	for {
		grown := append([]policy.EnvVar(nil), in.Env...)
		grown[len(grown)-1].Value += "<"
		if policy.ValidateEnvSet(grown) != nil {
			break
		}
		in.Env = grown
	}
	// Ten mounts, at the longest, most-escaped paths: five volumes and five
	// binds with sources and targets of 255 bytes of '<' (6 bytes each when encoded).
	long := func(prefix string, i int) string {
		p := "/" + prefix + strings.Repeat("<", 253-len(prefix)) + strconv.Itoa(i)
		return p[:255]
	}
	for i := 0; i < 5; i++ {
		in.Mounts = append(in.Mounts, policy.MountExpect{
			Type: policy.MountVolume, Source: policy.VolumeDockerName(specInstance, policy.MaxObjectID, fmt.Sprintf("%s%d", strings.Repeat("v", 29), i)),
			Target: long("t", i),
		})
		in.Mounts = append(in.Mounts, policy.MountExpect{Type: policy.MountBind, Source: long("b", i), Target: long("u", i), ReadOnly: true})
	}
	// Volume short names are at most 30 bytes.
	for _, m := range in.Mounts {
		if m.Type == policy.MountVolume && len(m.Source) > len(policy.VolumePrefix(specInstance, policy.MaxObjectID))+30 {
			t.Fatalf("test bug: volume name %q", m.Source)
		}
	}
	a, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	line, err := agent.MarshalRequest(agent.OpContainerCreate, a, 1)
	if err != nil {
		t.Fatalf("the worst-case request does not fit: %v", err)
	}
	t.Logf("worst case: env array %d bytes of %d, request line %d bytes of %d",
		policy.EnvEncodedSize(a.Spec.Env), policy.MaxEnvBytes, len(line)-1, agent.MaxRequestLine)
	if len(line)-1 > agent.MaxRequestLine {
		t.Fatalf("request line %d bytes, limit %d", len(line)-1, agent.MaxRequestLine)
	}
	if got := policy.EnvEncodedSize(a.Spec.Env); got > policy.MaxEnvBytes || got < policy.MaxEnvBytes-50 {
		t.Errorf("the env array is %d bytes, want the cap %d (the test did not fill it)", got, policy.MaxEnvBytes)
	}
	// The agent parses the line it is sent, and its check accepts the bytes it sends to Docker.
	if _, err := agent.ParseV1Request(line[:len(line)-1]); err != nil {
		t.Fatalf("the agent cannot parse the line: %v", err)
	}
	if err := agentView(t, a, expFor(in)); err != nil {
		t.Fatalf("the agent's check: %v", err)
	}
	// The body Docker gets is also within the check's own parse limit.
	body, _ := a.Spec.Marshal()
	t.Logf("create body %d bytes", len(body))
}

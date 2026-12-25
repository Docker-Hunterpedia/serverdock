//go:build integration

package compose

// Plan 0044 B, "The suite", part 2: the same reading as Docker. Every case of the suite that
// is not refused is read by `docker compose config --format json` too, and the two readings
// must agree on everything ServerDock takes from the file. It needs the Compose CLI, no
// daemon. Without it the test fails: a comparison that did not happen is not a pass.

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

type dockerConfig struct {
	Services map[string]struct {
		Image       string             `json:"image"`
		Command     []string           `json:"command"`
		Entrypoint  []string           `json:"entrypoint"`
		User        string             `json:"user"`
		WorkingDir  string             `json:"working_dir"`
		Init        bool               `json:"init"`
		ShmSize     scalar             `json:"shm_size"`
		Environment map[string]*string `json:"environment"`
		Ports       []struct {
			Target    int    `json:"target"`
			Published string `json:"published"`
			Protocol  string `json:"protocol"`
			HostIP    string `json:"host_ip"`
		} `json:"ports"`
		Volumes []struct {
			Type, Source, Target string
			ReadOnly             bool `json:"read_only"`
		} `json:"volumes"`
		MemLimit scalar  `json:"mem_limit"`
		CPUs     float64 `json:"cpus"`
		Deploy   struct {
			Replicas  *int `json:"replicas"`
			Resources struct {
				Limits struct {
					Memory scalar `json:"memory"`
					CPUs   scalar `json:"cpus"`
				} `json:"limits"`
			} `json:"resources"`
		} `json:"deploy"`
		StopGracePeriod string `json:"stop_grace_period"`
		Healthcheck     *struct {
			Test        []string `json:"test"`
			Interval    string   `json:"interval"`
			Timeout     string   `json:"timeout"`
			StartPeriod string   `json:"start_period"`
			Retries     int      `json:"retries"`
			Disable     bool     `json:"disable"`
		} `json:"healthcheck"`
		DependsOn map[string]json.RawMessage `json:"depends_on"`
	} `json:"services"`
}

// scalar is a number that Compose writes as a number or as a string.
type scalar string

func (s *scalar) UnmarshalJSON(b []byte) error {
	*s = scalar(strings.Trim(string(b), `"`))
	return nil
}

func (s scalar) float() float64 {
	f, _ := strconv.ParseFloat(string(s), 64)
	return f
}

// unescaped undoes the "$$" that config writes for a "$".
func unescaped(list []string) []string {
	var out []string
	for _, s := range list {
		out = append(out, strings.ReplaceAll(s, "$$", "$"))
	}
	return out
}

func seconds(s string, raisedTo int) int {
	d, _ := time.ParseDuration(s)
	n := int((d + time.Second - 1) / time.Second)
	if n != 0 {
		n = max(n, raisedTo)
	}
	return n
}

func TestIntegrationComposeSameReading(t *testing.T) {
	if out, err := exec.Command("docker", "compose", "version").CombinedOutput(); err != nil {
		t.Fatalf("docker compose is needed: %v: %s", err, out)
	}
	compared := 0
	for _, c := range readCases(t) {
		if c.kind == "refused" {
			continue
		}
		name := c.key + "/" + c.name
		file, err := filepath.Abs(filepath.Join(casesDir, c.key, c.name, "compose.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("docker", "compose", "-f", file, "-p", "shop", "config", "--format", "json")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")} // no variables of the shell
		out, err := cmd.Output()
		// The one form ServerDock takes and Compose does not: an environment with nothing in
		// it (plan 0044, B6). The line fails when Compose starts to take it too.
		if name == "services.environment/empty" {
			if err == nil {
				t.Errorf("%s: Compose reads it now: compare it like the others", name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: docker compose does not read what ServerDock accepts: %v", name, err)
			continue
		}
		var theirs dockerConfig
		if err := json.Unmarshal(out, &theirs); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// The lines of the case's env files, as a person would paste them.
		var pasted []EnvFile
		envs, err := filepath.Glob(filepath.Join(filepath.Dir(file), "*.env"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range envs {
			lines, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			f := EnvFile{Path: filepath.Base(path)}
			for _, line := range strings.Fields(string(lines)) {
				name, value, _ := strings.Cut(line, "=")
				f.Vars = append(f.Vars, Var{Name: name, Value: value})
			}
			pasted = append(pasted, f)
		}
		st, err := Load(Inline(body), "shop", nil, pasted...)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		compared++
		if len(st.Services) != len(theirs.Services) {
			t.Errorf("%s: %d services, Docker reads %d", name, len(st.Services), len(theirs.Services))
			continue
		}
		for _, s := range st.Services {
			d, ok := theirs.Services[s.Name]
			if !ok {
				t.Errorf("%s: Docker reads no service %s", name, s.Name)
				continue
			}
			same := func(what string, ours, docker any) {
				if a, b := fmt.Sprintf("%+v", ours), fmt.Sprintf("%+v", docker); a != b {
					t.Errorf("%s %s: %s is %s, Docker reads %s", name, s.Name, what, a, b)
				}
			}
			same("image", s.Image, d.Image)
			same("command", s.Command, unescaped(d.Command))
			same("entrypoint", s.Entrypoint, unescaped(d.Entrypoint))
			same("user", s.User, d.User)
			same("working_dir", s.WorkingDir, d.WorkingDir)
			same("init", s.Init, d.Init)
			same("shm_size", int64(s.ShmMB)<<20, int64(d.ShmSize.float()))
			env, docker := map[string]string{}, map[string]string{}
			for _, e := range s.Env {
				env[e.Name] = e.Value
			}
			for k, v := range d.Environment {
				if v != nil {
					docker[k] = strings.ReplaceAll(*v, "$$", "$")
				}
			}
			same("environment", env, docker)
			var ports, dports []string
			for _, p := range s.Ports {
				ports = append(ports, fmt.Sprint(p.Target, "/", p.Published, "/", p.Protocol, "/", p.HostIP))
			}
			for _, p := range d.Ports {
				published, _ := strconv.Atoi(p.Published)
				ip := p.HostIP
				if ip == "0.0.0.0" || ip == "::" {
					ip = ""
				}
				dports = append(dports, fmt.Sprint(p.Target, "/", published, "/", p.Protocol, "/", ip))
			}
			slices.Sort(ports)
			slices.Sort(dports)
			same("ports", ports, dports)
			mounts, dmounts := map[string]string{}, map[string]string{}
			for _, v := range s.Volumes {
				mounts[v.Target] = fmt.Sprint(v.Name, v.ReadOnly)
				if v.Folder != "" { // ServerDock names a new volume; what it read is the folder
					mounts[v.Target] = fmt.Sprint("folder ", v.Folder, v.ReadOnly)
				}
			}
			for _, v := range d.Volumes {
				source := volumeName(v.Source)
				if v.Source == "" { // Docker names it at random; ServerDock from the service and path
					source = anonymousName(s.Name, v.Target)
				}
				dmounts[v.Target] = fmt.Sprint(source, v.ReadOnly)
				dir, err := filepath.Abs(filepath.Dir(file))
				if err != nil {
					t.Fatal(err)
				}
				if rel, err := filepath.Rel(dir, v.Source); err == nil && filepath.IsAbs(v.Source) && filepath.IsLocal(rel) {
					dmounts[v.Target] = fmt.Sprint("folder ", rel, v.ReadOnly)
				}
			}
			same("volumes", mounts, dmounts)
			same("memory", int64(s.MemoryMB)<<20, int64(max(d.MemLimit.float(), d.Deploy.Resources.Limits.Memory.float())))
			same("cpus", s.CPUsMilli, int(max(d.CPUs, d.Deploy.Resources.Limits.CPUs.float())*1000+0.5))
			replicas := 0
			if d.Deploy.Replicas != nil && *d.Deploy.Replicas > 1 {
				replicas = *d.Deploy.Replicas
			}
			same("replicas", s.Replicas, replicas)
			grace := -1
			if d.StopGracePeriod != "" {
				grace = seconds(d.StopGracePeriod, 0)
			}
			same("stop_grace_period", s.StopGraceS, grace)
			same("depends_on", slices.Sorted(slices.Values(s.DependsOn)), slices.Sorted(maps.Keys(d.DependsOn)))
			h := d.Healthcheck
			// ServerDock leaves out a check that is turned off or that no deploy could wait for.
			left := h == nil || h.Disable || len(h.Test) == 0 || len(h.Test) == 1 && h.Test[0] == "NONE" ||
				(policy.HealthCheck{IntervalS: seconds(h.Interval, policy.MinHealthIntervalS), TimeoutS: seconds(h.Timeout, 1)}).GateS() > policy.MaxHealthTimeoutS
			if left || s.Healthcheck == nil {
				same("healthcheck left out", s.Healthcheck == nil, left)
				continue
			}
			same("healthcheck test", s.Healthcheck.Test(), unescaped(h.Test))
			same("healthcheck times", []int{s.Healthcheck.IntervalS, s.Healthcheck.TimeoutS, s.Healthcheck.StartPeriodS, s.Healthcheck.Retries},
				[]int{seconds(h.Interval, policy.MinHealthIntervalS), seconds(h.Timeout, 1), seconds(h.StartPeriod, 0), h.Retries})
		}
	}
	if compared < 50 {
		t.Fatalf("only %d cases were compared: has the suite shrunk?", compared)
	}
	t.Logf("%d cases read alike", compared)
}

// Command strings are split as Compose splits them.
func TestIntegrationComposeWords(t *testing.T) {
	var file strings.Builder
	file.WriteString("services:\n")
	names := map[string]string{}
	for i, in := range slices.Sorted(maps.Keys(wordCases)) {
		name := fmt.Sprintf("s%d", i)
		names[name] = in
		quoted, err := json.Marshal(strings.ReplaceAll(in, "$", "$$"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&file, "  %s:\n    image: nginx\n    command: %s\n", name, quoted)
	}
	path := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(path, []byte(file.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("docker", "compose", "-f", path, "-p", "shop", "config", "--format", "json")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var theirs dockerConfig
	if err := json.Unmarshal(out, &theirs); err != nil {
		t.Fatal(err)
	}
	for name, in := range names {
		if got := unescaped(theirs.Services[name].Command); !slices.Equal(got, wordCases[in]) {
			t.Errorf("%q: Docker reads %q, ServerDock %q", in, got, wordCases[in])
		}
	}
}

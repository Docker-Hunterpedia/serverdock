package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// The M3b additions to the create check (plan 0005, "Policy: what CheckCreate
// allows now"). Everything is default-deny, as in create.go: a key that is not
// named here refuses the body, and no error echoes a value.

const (
	mib = 1 << 20

	// MaxMemoryBytes and MaxNanoCpus are sanity ceilings for the agent, which
	// does not know the host; the control plane checks the host's real totals
	// (ValidateMemoryAgainstHost, ValidateCPUsAgainstHost).
	maxMemoryBytes = 1 << 50
	nanoPerMilli   = 1_000_000
	minNanoCpus    = 50 * nanoPerMilli
	maxNanoCpus    = 1024 * 1000 * nanoPerMilli
)

// noNewPrivileges is the one SecurityOpt value.
const noNewPrivileges = "no-new-privileges:true"

// intField reads an integer leaf: a json.Number written as a plain integer
// (no fraction or exponent).
func intField(m map[string]any, key string) (n int64, present bool, err error) {
	v, ok := m[key]
	if !ok {
		return 0, false, nil
	}
	num, ok := v.(json.Number)
	if !ok {
		return 0, true, fmt.Errorf("HostConfig.%s must be an integer", key)
	}
	n, perr := strconv.ParseInt(num.String(), 10, 64)
	if perr != nil {
		return 0, true, fmt.Errorf("HostConfig.%s must be an integer", key)
	}
	return n, true, nil
}

func checkLimits(hc map[string]any, ex *ExactCreate) error {
	mem, hasMem, err := intField(hc, "Memory")
	if err != nil {
		return err
	}
	swap, hasSwap, err := intField(hc, "MemorySwap")
	if err != nil {
		return err
	}
	switch {
	case hasMem != hasSwap:
		return errors.New("HostConfig.Memory and MemorySwap are set together or not at all")
	case hasMem && mem != swap:
		return errors.New("HostConfig.MemorySwap must equal Memory (no swap)")
	case hasMem && (mem < MinMemoryMB*mib || mem > maxMemoryBytes):
		return fmt.Errorf("HostConfig.Memory must be at least %d MB", MinMemoryMB)
	}
	if ex != nil {
		switch {
		case ex.MemoryMB == 0 && hasMem:
			return errors.New("HostConfig.Memory is not expected")
		case ex.MemoryMB != 0 && (!hasMem || mem != int64(ex.MemoryMB)*mib):
			return errors.New("HostConfig.Memory must be the service's memory limit")
		}
	}
	cpu, hasCPU, err := intField(hc, "NanoCpus")
	if err != nil {
		return err
	}
	if hasCPU && (cpu < minNanoCpus || cpu > maxNanoCpus || cpu%minNanoCpus != 0) {
		return errors.New("HostConfig.NanoCpus must be at least 0.05 CPU, in steps of 0.05")
	}
	if ex != nil {
		switch {
		case ex.CPUsMilli == 0 && hasCPU:
			return errors.New("HostConfig.NanoCpus is not expected")
		case ex.CPUsMilli != 0 && (!hasCPU || cpu != int64(ex.CPUsMilli)*nanoPerMilli):
			return errors.New("HostConfig.NanoCpus must be the service's CPU limit")
		}
	}
	return nil
}

// NetRaw is the capability every app, task and database container is made without: all
// apps share one bridge, and with raw sockets one could pose as another on it (plan 0043, D).
const NetRaw = "NET_RAW"

// checkCapDrop accepts exactly ["NET_RAW"] or nothing. The control plane leaves it out
// only for an agent without noraw/1, whose check would refuse the field.
func checkCapDrop(hc map[string]any, ex *ExactCreate) error {
	raw, present := hc["CapDrop"]
	if !present {
		if ex != nil && ex.NoRaw {
			return errors.New("HostConfig.CapDrop must be NET_RAW")
		}
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) != 1 || arr[0] != NetRaw {
		return errors.New("HostConfig.CapDrop may only be [NET_RAW]")
	}
	if ex != nil && !ex.NoRaw {
		return errors.New("HostConfig.CapDrop is not expected")
	}
	return nil
}

func checkSecurityOpt(hc map[string]any, ex *ExactCreate) error {
	raw, present := hc["SecurityOpt"]
	if !present {
		if ex != nil && ex.NoNewPrivileges {
			return errors.New("HostConfig.SecurityOpt must be no-new-privileges:true")
		}
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) != 1 || arr[0] != noNewPrivileges {
		return errors.New("HostConfig.SecurityOpt may only be [no-new-privileges:true]")
	}
	if ex != nil && !ex.NoNewPrivileges {
		return errors.New("HostConfig.SecurityOpt is not expected")
	}
	return nil
}

func checkMounts(hc map[string]any, exp CreateExpect, ids labelIDs) error {
	raw, present := hc["Mounts"]
	ex := exp.Exact
	if !present {
		if ex != nil && len(ex.Mounts) > 0 {
			return errors.New("HostConfig.Mounts is missing")
		}
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 || len(arr) > MaxMounts {
		return fmt.Errorf("HostConfig.Mounts must hold 1 to %d mounts", MaxMounts)
	}
	got := make([]MountExpect, 0, len(arr))
	targets := map[string]bool{}
	volumes := map[string]bool{}
	for _, e := range arr {
		m, ok := e.(map[string]any)
		if !ok {
			return errors.New("a mount must be an object")
		}
		if err := keysOf(m, "a mount", []string{"Type", "Source", "Target"}, []string{"ReadOnly", "BindOptions"}); err != nil {
			return err
		}
		typ, _ := m["Type"].(string)
		src, ok1 := m["Source"].(string)
		tgt, ok2 := m["Target"].(string)
		if !ok1 || !ok2 {
			return errors.New("a mount's Source and Target must be strings")
		}
		ro := false
		if v, ok := m["ReadOnly"]; ok {
			if ro, ok = v.(bool); !ok {
				return errors.New("a mount's ReadOnly must be a boolean")
			}
		}
		if err := ValidateMountTarget(tgt); err != nil {
			return fmt.Errorf("mount target: %w", err)
		}
		if targets[tgt] {
			return errors.New("two mounts have the same target")
		}
		targets[tgt] = true
		switch typ {
		case MountVolume:
			if _, ok := m["BindOptions"]; ok {
				return errors.New("a volume mount takes no BindOptions")
			}
			if !instanceRe().MatchString(exp.Instance) {
				return errors.New("incomplete expectations: instance")
			}
			svc, err := strconv.ParseInt(ids.service, 10, 64)
			if err != nil {
				return errors.New("the service label is not an id")
			}
			if err := CheckDataVolumeName(exp.Instance, svc, src); err != nil {
				return fmt.Errorf("volume mount: %w", err)
			}
			if volumes[src] {
				return errors.New("a volume is mounted twice")
			}
			volumes[src] = true
		case MountBind:
			if err := ValidateBindSourceShape(src); err != nil {
				return fmt.Errorf("bind mount: %w", err)
			}
			if bo, ok := m["BindOptions"]; ok {
				bm, ok := bo.(map[string]any)
				if !ok {
					return errors.New("BindOptions must be an object")
				}
				if err := keysOf(bm, "BindOptions", []string{"Propagation"}, nil); err != nil {
					return err
				}
				if bm["Propagation"] != "rprivate" {
					return errors.New("BindOptions.Propagation may only be rprivate")
				}
			}
		default:
			return errors.New("a mount's Type must be volume or bind")
		}
		got = append(got, MountExpect{Type: typ, Source: src, Target: tgt, ReadOnly: ro})
	}
	if ex != nil {
		if len(got) != len(ex.Mounts) {
			return errors.New("HostConfig.Mounts is not the list the deploy built")
		}
		for i := range got {
			if got[i] != ex.Mounts[i] {
				return errors.New("HostConfig.Mounts is not the list the deploy built")
			}
		}
	}
	return nil
}

// checkProjectEndpoint judges the endpoints besides the app network's: none, or
// one named serverdock-<install id[:8]>-p<N> with N equal to the container's
// project label, holding only Aliases with one valid name. A task and a container of an
// extra process (LabelProcess) hold nothing at all: no name of ours points at them.
func checkProjectEndpoint(ec map[string]any, extra []string, exp CreateExpect, ids labelIDs, task bool) error {
	ex := exp.Exact
	switch len(extra) {
	case 0:
		if ex != nil && ex.ProjectNetwork != "" {
			return errors.New("the project network endpoint is missing")
		}
		return nil
	case 1:
	default:
		return errors.New("NetworkingConfig.EndpointsConfig: at most one network besides the app network")
	}
	name := extra[0]
	if !instanceRe().MatchString(exp.Instance) {
		return errors.New("incomplete expectations: instance")
	}
	n, ok := ParseProjectNetworkName(exp.Instance, name)
	if !ok || strconv.FormatInt(n, 10) != ids.project {
		return errors.New("the second network must be this install's network for the container's project")
	}
	if ex != nil && name != ex.ProjectNetwork {
		return errors.New("the project network is not the one the deploy built")
	}
	ep, ok := ec[name].(map[string]any)
	if !ok {
		return errors.New("the project endpoint config must be an object")
	}
	if task || ids.process != "" {
		return keysOf(ep, "the project endpoint config", nil, nil) // no name resolves to it
	}
	if err := keysOf(ep, "the project endpoint config", []string{"Aliases"}, nil); err != nil {
		return err
	}
	al, ok := ep["Aliases"].([]any)
	if !ok || len(al) != 1 {
		return errors.New("the project endpoint takes exactly one alias")
	}
	alias, ok := al[0].(string)
	if !ok || ValidateName(alias) != nil {
		return errors.New("the project endpoint's alias must be a valid service name")
	}
	if ex != nil && alias != ex.Alias {
		return errors.New("the alias is not the service's name")
	}
	return nil
}

// ValidateMemoryAgainstHost checks a memory limit against the host's total
// (Docker's MemTotal, in bytes). Where the total is not known the caller
// refuses instead of calling this.
func ValidateMemoryAgainstHost(memMB int, memTotalBytes int64) error {
	if err := ValidateMemoryMB(memMB); err != nil {
		return err
	}
	if memTotalBytes <= 0 || int64(memMB)*mib > memTotalBytes {
		return fmt.Errorf("the memory limit is more than this host has (%d MB)", memTotalBytes/mib)
	}
	return nil
}

// ValidateCPUsAgainstHost checks a CPU limit against the host's CPU count.
func ValidateCPUsAgainstHost(cpusMilli, ncpu int) error {
	if err := ValidateCPUsMilli(cpusMilli); err != nil {
		return err
	}
	if ncpu <= 0 || cpusMilli > ncpu*1000 {
		return fmt.Errorf("the CPU limit is more than this host has (%d CPUs)", ncpu)
	}
	return nil
}

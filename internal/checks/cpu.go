package checks

import (
	"bytes"
	"slices"
	"strings"
)

// What the database images of plan 0042 need of the processor. Without it the program ends
// with an illegal instruction, so it is asked before anything is pulled.
var cpuFeatures = map[string]map[string][]string{
	"mongodb": {
		"amd64": {"avx"},
		"arm64": {"atomics", "dcpop"}, // ARMv8.2-A
	},
	"clickhouse": {
		"amd64": {"avx2", "bmi1", "bmi2", "f16c", "fma", "abm", "movbe"}, // x86-64-v3
		"arm64": {"atomics", "dcpop", "lrcpc"},                           // ARMv8.2-A with RCpc
	},
}

const maxCPUInfo = 1 << 20

// MissingCPUFeatures lists what the engine needs and /proc/cpuinfo does not name, read from
// its first list of features (every core of a server lists the same). ok is false when it
// cannot be told: an unknown architecture, or no list. An engine with no needs misses nothing.
func MissingCPUFeatures(engine, goarch string, cpuinfo []byte) (missing []string, ok bool) {
	need, listed := cpuFeatures[engine]
	if !listed {
		return nil, true
	}
	want, key := need[goarch], map[string]string{"amd64": "flags", "arm64": "Features"}[goarch]
	if key == "" {
		return nil, false
	}
	if len(cpuinfo) > maxCPUInfo {
		cpuinfo = cpuinfo[:maxCPUInfo]
	}
	for _, line := range bytes.Split(cpuinfo, []byte("\n")) {
		name, value, found := strings.Cut(string(line), ":")
		if !found || strings.TrimSpace(name) != key {
			continue
		}
		have := strings.Fields(value)
		for _, f := range want {
			if !slices.Contains(have, f) {
				missing = append(missing, f)
			}
		}
		return missing, true
	}
	return nil, false
}

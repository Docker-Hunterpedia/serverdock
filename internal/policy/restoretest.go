package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// RestoreTestExpect is what the agent knows about the restore test container it is about to
// create. Every field is compared exactly.
type RestoreTestExpect struct {
	Instance    string   // the install id
	Test        string   // the test's id (decimal)
	ImageID     string   // the database's image id
	MemoryBytes int64    // the memory limit; MemorySwap must equal it
	Env         []string // the list the agent built; empty: Env absent
	Cmd         []string // the argv the agent built; empty: Cmd absent (the image's own)
}

// What puts a restore test behind the apps: an eighth of the CPU share a container has by
// default (it counts only while others want the CPU), and the first to go when the server runs
// out of memory.
const (
	RestoreTestCPUShares   = 128
	RestoreTestOomScoreAdj = 1000
)

// CheckRestoreTest judges the final create body of a restore test's container. It is a check
// of its own, not a variant of checkCreate, because it allows less: exactly three labels
// (managed, instance, restore_test), the network mode "none", no mounts (the image's own
// anonymous volumes need none), no ports, no logs, a memory limit and the restart policy
// "no". Any key that is not named here refuses the body, and no error echoes a value.
func CheckRestoreTest(body []byte, exp RestoreTestExpect) error {
	if !instanceRe().MatchString(exp.Instance) || !idLabelRe().MatchString(exp.Test) || !imageIDRe().MatchString(exp.ImageID) || exp.MemoryBytes < MinMemoryMB*mib {
		return errors.New("incomplete expectations")
	}
	root, err := parseStrict(body)
	if err != nil {
		return err
	}
	if err := keysOf(root, "body", []string{"Image", "Labels", "HostConfig", "NetworkingConfig"}, []string{"Env", "Cmd"}); err != nil {
		return err
	}
	if root["Image"] != exp.ImageID {
		return errors.New("Image must be the expected image id")
	}
	labels := map[string]string{LabelManaged: "1", LabelInstance: exp.Instance, LabelRestoreTest: exp.Test}
	m, ok := root["Labels"].(map[string]any)
	if !ok {
		return errors.New("Labels must be an object")
	}
	if err := keysOf(m, "Labels", []string{LabelManaged, LabelInstance, LabelRestoreTest}, nil); err != nil {
		return err
	}
	for k, want := range labels {
		if m[k] != want {
			return fmt.Errorf("label %s has an unexpected value", k)
		}
	}
	for _, l := range []struct {
		key  string
		want []string
	}{{"Env", exp.Env}, {"Cmd", exp.Cmd}} {
		if err := exactStrings(root, l.key, l.want); err != nil {
			return err
		}
	}
	if err := checkRestoreTestHost(root["HostConfig"], exp); err != nil {
		return err
	}
	nc, ok := root["NetworkingConfig"].(map[string]any)
	if !ok {
		return errors.New("NetworkingConfig must be an object")
	}
	if err := keysOf(nc, "NetworkingConfig", []string{"EndpointsConfig"}, nil); err != nil {
		return err
	}
	if ec, ok := nc["EndpointsConfig"].(map[string]any); !ok || len(ec) != 0 {
		return errors.New("NetworkingConfig.EndpointsConfig must be empty: a restore test joins no network")
	}
	return nil
}

func checkRestoreTestHost(v any, exp RestoreTestExpect) error {
	hc, ok := v.(map[string]any)
	if !ok {
		return errors.New("HostConfig must be an object")
	}
	if err := keysOf(hc, "HostConfig", []string{"RestartPolicy", "LogConfig", "NetworkMode", "PidsLimit", "Memory", "MemorySwap", "SecurityOpt", "CapDrop", "CpuShares", "OomScoreAdj"}, nil); err != nil {
		return err
	}
	if rp, ok := hc["RestartPolicy"].(map[string]any); !ok || len(rp) != 1 || rp["Name"] != "no" {
		return errors.New("HostConfig.RestartPolicy must be no")
	}
	lc, ok := hc["LogConfig"].(map[string]any)
	if !ok {
		return errors.New("HostConfig.LogConfig must be an object")
	}
	if err := keysOf(lc, "HostConfig.LogConfig", []string{"Type", "Config"}, nil); err != nil {
		return err
	}
	if c, ok := lc["Config"].(map[string]any); lc["Type"] != "none" || !ok || len(c) != 0 {
		return errors.New("HostConfig.LogConfig must be none: a database's log can quote its rows")
	}
	if hc["NetworkMode"] != "none" {
		return errors.New("HostConfig.NetworkMode must be none")
	}
	if hc["PidsLimit"] != json.Number(strconv.Itoa(PidsLimit)) {
		return fmt.Errorf("HostConfig.PidsLimit must be %d", PidsLimit)
	}
	if hc["CpuShares"] != json.Number(strconv.Itoa(RestoreTestCPUShares)) || hc["OomScoreAdj"] != json.Number(strconv.Itoa(RestoreTestOomScoreAdj)) {
		return errors.New("HostConfig.CpuShares and OomScoreAdj must put the test behind everything else")
	}
	mem := json.Number(strconv.FormatInt(exp.MemoryBytes, 10))
	if hc["Memory"] != mem || hc["MemorySwap"] != mem {
		return errors.New("HostConfig.Memory and MemorySwap must be the test's memory limit")
	}
	if so, ok := hc["SecurityOpt"].([]any); !ok || len(so) != 1 || so[0] != noNewPrivileges {
		return errors.New("HostConfig.SecurityOpt must be [no-new-privileges:true]")
	}
	if cd, ok := hc["CapDrop"].([]any); !ok || len(cd) != 1 || cd[0] != NetRaw {
		return errors.New("HostConfig.CapDrop must be [NET_RAW]")
	}
	return nil
}

// exactStrings requires root[key] to be exactly want (absent when want is empty).
func exactStrings(root map[string]any, key string, want []string) error {
	raw, present := root[key]
	if !present && len(want) == 0 {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(want) == 0 || !slices.EqualFunc(arr, want, func(a any, b string) bool { return a == b }) {
		return errors.New(key + " is not the list the restore test built")
	}
	return nil
}

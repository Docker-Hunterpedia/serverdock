package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// The labels of a database helper of an upgrade (plan 0042): the deploy and the service.
// Neither is a service label, so nothing takes a helper for the live database.
const (
	LabelConvert        = "serverdock.convert"
	LabelConvertService = "serverdock.convert_service"
	// LabelConvertNew marks the helper of a new volume, which a clean-up throws away.
	LabelConvertNew = "serverdock.convert_new"
)

// ConvertExpect is what CheckConvert holds a database helper's create body to.
type ConvertExpect struct {
	Instance, Deploy, Service string
	ImageID, Volume, Target   string
	MemoryBytes               int64 // 0: the database has no limit
	Env, Cmd                  []string
	New                       bool // the volume is the upgrade's new one
}

// CheckConvert judges the final create body of a database helper, as strictly as
// CheckRestoreTest: exactly the four labels (and the fifth of a new volume), the network mode "none", no logs, the restart
// policy "no" and exactly one mount, the named volume at the engine's data directory. Any key
// that is not named here refuses the body, and no error echoes a value.
func CheckConvert(body []byte, exp ConvertExpect) error {
	if !instanceRe().MatchString(exp.Instance) || !idLabelRe().MatchString(exp.Deploy) || !idLabelRe().MatchString(exp.Service) ||
		!imageIDRe().MatchString(exp.ImageID) || exp.Volume == "" || exp.Target == "" || exp.MemoryBytes < 0 {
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
	labels := map[string]string{LabelManaged: "1", LabelInstance: exp.Instance, LabelConvert: exp.Deploy, LabelConvertService: exp.Service}
	if exp.New {
		labels[LabelConvertNew] = "1"
	}
	m, ok := root["Labels"].(map[string]any)
	if !ok || len(m) != len(labels) {
		return errors.New("Labels must be the helper's own")
	}
	for k, want := range labels {
		if m[k] != want {
			return fmt.Errorf("label %s has an unexpected value", k)
		}
	}
	if err := exactStrings(root, "Env", exp.Env); err != nil {
		return err
	}
	if err := exactStrings(root, "Cmd", exp.Cmd); err != nil {
		return err
	}
	if nc, ok := root["NetworkingConfig"].(map[string]any); !ok || len(nc) != 1 {
		return errors.New("NetworkingConfig must hold EndpointsConfig only")
	} else if ec, ok := nc["EndpointsConfig"].(map[string]any); !ok || len(ec) != 0 {
		return errors.New("NetworkingConfig.EndpointsConfig must be empty: a helper joins no network")
	}
	return checkConvertHost(root["HostConfig"], exp)
}

func checkConvertHost(v any, exp ConvertExpect) error {
	hc, ok := v.(map[string]any)
	if !ok {
		return errors.New("HostConfig must be an object")
	}
	keys := []string{"RestartPolicy", "LogConfig", "NetworkMode", "PidsLimit", "Mounts", "SecurityOpt", "CapDrop"}
	if exp.MemoryBytes > 0 {
		keys = append(keys, "Memory", "MemorySwap")
	}
	if err := keysOf(hc, "HostConfig", keys, nil); err != nil {
		return err
	}
	if rp, ok := hc["RestartPolicy"].(map[string]any); !ok || len(rp) != 1 || rp["Name"] != "no" {
		return errors.New("HostConfig.RestartPolicy must be no")
	}
	if lc, ok := hc["LogConfig"].(map[string]any); !ok || len(lc) != 2 || lc["Type"] != "none" {
		return errors.New("HostConfig.LogConfig must be none: a database's log can quote its rows")
	} else if c, ok := lc["Config"].(map[string]any); !ok || len(c) != 0 {
		return errors.New("HostConfig.LogConfig.Config must be empty")
	}
	if hc["NetworkMode"] != "none" {
		return errors.New("HostConfig.NetworkMode must be none")
	}
	if hc["PidsLimit"] != json.Number(strconv.Itoa(PidsLimit)) {
		return fmt.Errorf("HostConfig.PidsLimit must be %d", PidsLimit)
	}
	if exp.MemoryBytes > 0 {
		mem := json.Number(strconv.FormatInt(exp.MemoryBytes, 10))
		if hc["Memory"] != mem || hc["MemorySwap"] != mem {
			return errors.New("HostConfig.Memory and MemorySwap must be the database's memory limit")
		}
	}
	mounts, ok := hc["Mounts"].([]any)
	if !ok || len(mounts) != 1 {
		return errors.New("HostConfig.Mounts must hold one mount")
	}
	if m, ok := mounts[0].(map[string]any); !ok || len(m) != 3 || m["Type"] != "volume" || m["Source"] != exp.Volume || m["Target"] != exp.Target {
		return errors.New("HostConfig.Mounts must be the expected volume at its place")
	}
	if so, ok := hc["SecurityOpt"].([]any); !ok || !slices.EqualFunc(so, []string{noNewPrivileges}, func(a any, b string) bool { return a == b }) {
		return errors.New("HostConfig.SecurityOpt must be [no-new-privileges:true]")
	}
	if cd, ok := hc["CapDrop"].([]any); !ok || len(cd) != 1 || cd[0] != NetRaw {
		return errors.New("HostConfig.CapDrop must be [NET_RAW]")
	}
	return nil
}

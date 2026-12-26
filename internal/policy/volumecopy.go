package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// The helper of a volume copy (plan 0042) is a container that is never started: Docker reads and
// writes its volume through the archive endpoint. No program runs in it.

// LabelVolumeCopy marks the helper of a volume copy. Its value is the full ids of the containers
// the agent stopped for the copy, joined by commas, or "none": an agent that starts again finds it there.
const LabelVolumeCopy = "serverdock.volume_copy"

// VolumeHelperCmd is the helper's command. It does not exist, so starting the helper fails.
const VolumeHelperCmd = "/sd-volume-never-started"

// VolumeHelperExpect is what the agent knows about the helper it is about to create.
type VolumeHelperExpect struct {
	Instance string
	ImageID  string
	Volume   string // the Docker name
	Target   string // where the volume is mounted
	Held     string // LabelVolumeCopy's value
	ReadOnly bool
}

// CheckVolumeHelper judges the final create body of a volume copy's helper: exactly three
// labels, no network, no restart, no logs, one named volume with NoCopy and nothing else. Any
// key that is not named here refuses the body, and no error echoes a value.
func CheckVolumeHelper(body []byte, exp VolumeHelperExpect) error {
	if !instanceRe().MatchString(exp.Instance) || !imageIDRe().MatchString(exp.ImageID) || exp.Volume == "" || exp.Target == "" || exp.Held == "" {
		return errors.New("incomplete expectations")
	}
	root, err := parseStrict(body)
	if err != nil {
		return err
	}
	if err := keysOf(root, "body", []string{"Image", "Labels", "Cmd", "HostConfig", "NetworkingConfig"}, nil); err != nil {
		return err
	}
	if root["Image"] != exp.ImageID {
		return errors.New("Image must be the expected image id")
	}
	if cmd, ok := root["Cmd"].([]any); !ok || len(cmd) != 1 || cmd[0] != VolumeHelperCmd {
		return errors.New("Cmd must be the helper's")
	}
	labels := map[string]string{LabelManaged: "1", LabelInstance: exp.Instance, LabelVolumeCopy: exp.Held}
	m, ok := root["Labels"].(map[string]any)
	if !ok {
		return errors.New("Labels must be an object")
	}
	if err := keysOf(m, "Labels", []string{LabelManaged, LabelInstance, LabelVolumeCopy}, nil); err != nil {
		return err
	}
	for k, want := range labels {
		if m[k] != want {
			return fmt.Errorf("label %s has an unexpected value", k)
		}
	}
	if nc, ok := root["NetworkingConfig"].(map[string]any); !ok {
		return errors.New("NetworkingConfig must be an object")
	} else if err := keysOf(nc, "NetworkingConfig", []string{"EndpointsConfig"}, nil); err != nil {
		return err
	} else if ec, ok := nc["EndpointsConfig"].(map[string]any); !ok || len(ec) != 0 {
		return errors.New("a volume helper joins no network")
	}
	hc, ok := root["HostConfig"].(map[string]any)
	if !ok {
		return errors.New("HostConfig must be an object")
	}
	if err := keysOf(hc, "HostConfig", []string{"RestartPolicy", "LogConfig", "NetworkMode", "PidsLimit", "Mounts", "SecurityOpt"}, nil); err != nil {
		return err
	}
	if rp, ok := hc["RestartPolicy"].(map[string]any); !ok || rp["Name"] != "no" || len(rp) != 1 {
		return errors.New("HostConfig.RestartPolicy must be no")
	}
	if lc, ok := hc["LogConfig"].(map[string]any); !ok || lc["Type"] != "none" || len(lc) != 2 {
		return errors.New("HostConfig.LogConfig must be none")
	}
	if hc["NetworkMode"] != "none" || hc["PidsLimit"] != json.Number(strconv.Itoa(PidsLimit)) {
		return errors.New("HostConfig.NetworkMode must be none and PidsLimit the default")
	}
	if so, ok := hc["SecurityOpt"].([]any); !ok || len(so) != 1 || so[0] != noNewPrivileges {
		return errors.New("HostConfig.SecurityOpt must be [no-new-privileges:true]")
	}
	ms, ok := hc["Mounts"].([]any)
	if !ok || len(ms) != 1 {
		return errors.New("HostConfig.Mounts must hold the one volume")
	}
	mt, ok := ms[0].(map[string]any)
	if !ok {
		return errors.New("HostConfig.Mounts must hold the one volume")
	}
	want := []string{"Type", "Source", "Target", "VolumeOptions"}
	if exp.ReadOnly {
		want = append(want, "ReadOnly")
	}
	if err := keysOf(mt, "HostConfig.Mounts[0]", want, nil); err != nil {
		return err
	}
	vo, ok := mt["VolumeOptions"].(map[string]any)
	if mt["Type"] != "volume" || mt["Source"] != exp.Volume || mt["Target"] != exp.Target || (exp.ReadOnly && mt["ReadOnly"] != true) ||
		!ok || len(vo) != 1 || vo["NoCopy"] != true {
		return errors.New("HostConfig.Mounts[0] must be the expected volume with NoCopy")
	}
	return nil
}

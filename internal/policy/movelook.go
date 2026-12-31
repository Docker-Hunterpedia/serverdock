package policy

import (
	"encoding/json"
	"errors"
	"strconv"
)

// The helper of a look at another panel's proxy (plan 0056 D5) is a container that is never
// started: Docker reads one folder of the old proxy through the archive endpoint. No program
// runs in it.

// LabelMoveLook marks that helper.
const LabelMoveLook = "serverdock.movein_look"

// The only folders that may be mounted: where each known panel keeps its proxy's files.
const (
	DokployProxyDir = "/etc/dokploy/traefik"
	CoolifyProxyDir = "/data/coolify/proxy"
)

// MoveLookExpect is what the agent knows about the helper it is about to create.
type MoveLookExpect struct {
	Instance, ImageID, Source, Target string
}

// CheckMoveLookHelper judges the final create body: exactly three labels, no network, no
// restart, no logs, one of the two folders mounted read only with Mounts (Binds would create
// a missing folder on the old panel), and nothing else.
func CheckMoveLookHelper(body []byte, exp MoveLookExpect) error {
	if !instanceRe().MatchString(exp.Instance) || !imageIDRe().MatchString(exp.ImageID) || exp.Target == "" ||
		exp.Source != DokployProxyDir && exp.Source != CoolifyProxyDir {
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
	l, ok := root["Labels"].(map[string]any)
	if !ok || len(l) != 3 || l[LabelManaged] != "1" || l[LabelInstance] != exp.Instance || l[LabelMoveLook] != "1" {
		return errors.New("Labels must be the helper's")
	}
	nc, ok := root["NetworkingConfig"].(map[string]any)
	if !ok || len(nc) != 1 {
		return errors.New("NetworkingConfig must be empty")
	}
	if ec, ok := nc["EndpointsConfig"].(map[string]any); !ok || len(ec) != 0 {
		return errors.New("the helper joins no network")
	}
	hc, ok := root["HostConfig"].(map[string]any)
	if !ok {
		return errors.New("HostConfig must be an object")
	}
	if err := keysOf(hc, "HostConfig", []string{"RestartPolicy", "LogConfig", "NetworkMode", "PidsLimit", "Mounts", "SecurityOpt", "CapDrop"}, nil); err != nil {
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
	if cd, ok := hc["CapDrop"].([]any); !ok || len(cd) != 1 || cd[0] != "ALL" {
		return errors.New("HostConfig.CapDrop must be [ALL]")
	}
	ms, ok := hc["Mounts"].([]any)
	if !ok || len(ms) != 1 {
		return errors.New("HostConfig.Mounts must be one folder")
	}
	m, ok := ms[0].(map[string]any)
	if !ok || len(m) != 4 || m["Type"] != "bind" || m["Source"] != exp.Source || m["Target"] != exp.Target || m["ReadOnly"] != true {
		return errors.New("HostConfig.Mounts must be the proxy's folder, read only")
	}
	return nil
}

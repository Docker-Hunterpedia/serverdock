package policy

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// The helper of a connection test (plan 0053 D6): it shares the network of one of this
// install's containers and runs ServerDock's own program, mounted read only, from an empty
// image. It has no other mount, no environment, no capability and is not root.

// ProbePath is where the program is mounted in the helper, and ProbeUser who runs it.
const (
	ProbePath   = "/sd-probe"
	ProbeUser   = "65534:65534"
	ProbeMemory = 64 << 20
	ProbePids   = 16
)

// ProbeExpect is what the agent knows about the helper it is about to create.
type ProbeExpect struct {
	Instance string
	ImageID  string // the empty helper image
	Source   string // the full id of the container whose network it shares
	Binary   string // ServerDock's own program on this server
	Target   string // the name to probe
	Port     int
	// Within are the address ranges of the source's networks: nothing else is dialled.
	Within string
}

func rangeList(s string) bool {
	for _, part := range strings.Split(s, ",") {
		if p, err := netip.ParsePrefix(part); err != nil || p.Bits() < 8 {
			return false
		}
	}
	return true
}

// CheckNetProbe judges the final create body of a connection test's helper: every key that
// is not named here refuses the body.
func CheckNetProbe(body []byte, exp ProbeExpect) error {
	if !instanceRe().MatchString(exp.Instance) || !imageIDRe().MatchString(exp.ImageID) || len(exp.Source) != 64 || exp.Binary == "" ||
		(ValidateName(exp.Target) != nil && !ValidSharedAlias(exp.Target)) || !rangeList(exp.Within) || exp.Port < 1 || exp.Port > 65535 {
		return errors.New("incomplete expectations")
	}
	root, err := parseStrict(body)
	if err != nil {
		return err
	}
	if err := keysOf(root, "body", []string{"Image", "Labels", "Entrypoint", "User", "HostConfig", "NetworkingConfig"}, nil); err != nil {
		return err
	}
	if root["Image"] != exp.ImageID || root["User"] != ProbeUser {
		return errors.New("Image and User must be the helper's")
	}
	want := []string{ProbePath, "net-probe", exp.Target, strconv.Itoa(exp.Port), exp.Within}
	if ep, ok := root["Entrypoint"].([]any); !ok || fmt.Sprint(ep) != fmt.Sprint(want) {
		return errors.New("Entrypoint must be the probe")
	}
	m, ok := root["Labels"].(map[string]any)
	if !ok || len(m) != 3 || m[LabelManaged] != "1" || m[LabelInstance] != exp.Instance || m[LabelProbe] != "1" {
		return errors.New("Labels must be the helper's")
	}
	if nc, ok := root["NetworkingConfig"].(map[string]any); !ok || len(nc) != 1 {
		return errors.New("NetworkingConfig must be an object")
	} else if ec, ok := nc["EndpointsConfig"].(map[string]any); !ok || len(ec) != 0 {
		return errors.New("the helper joins no network of its own")
	}
	hc, ok := root["HostConfig"].(map[string]any)
	if !ok {
		return errors.New("HostConfig must be an object")
	}
	if err := keysOf(hc, "HostConfig", []string{"RestartPolicy", "LogConfig", "NetworkMode", "PidsLimit", "Mounts", "Memory", "MemorySwap", "SecurityOpt", "CapDrop", "ReadonlyRootfs"}, nil); err != nil {
		return err
	}
	strs := func(v any, want ...string) bool {
		l, ok := v.([]any)
		return ok && fmt.Sprint(l) == fmt.Sprint(want)
	}
	rp, rpOK := hc["RestartPolicy"].(map[string]any)
	lc, lcOK := hc["LogConfig"].(map[string]any)
	switch {
	case hc["NetworkMode"] != "container:"+exp.Source:
		return errors.New("HostConfig.NetworkMode must be the source container")
	case !rpOK || rp["Name"] != "no" || len(rp) != 1:
		return errors.New("HostConfig.RestartPolicy must be no")
	case !lcOK || lc["Type"] != "json-file":
		return errors.New("HostConfig.LogConfig must be json-file")
	case !strs(hc["CapDrop"], "ALL") || !strs(hc["SecurityOpt"], "no-new-privileges:true") || hc["ReadonlyRootfs"] != true:
		return errors.New("the helper must have no capability, no new privileges and a read-only file system")
	case fmt.Sprint(hc["Memory"]) != strconv.Itoa(ProbeMemory) || fmt.Sprint(hc["MemorySwap"]) != strconv.Itoa(ProbeMemory) || fmt.Sprint(hc["PidsLimit"]) != strconv.Itoa(ProbePids):
		return errors.New("the helper's limits must be set")
	}
	mounts, ok := hc["Mounts"].([]any)
	if !ok || len(mounts) != 1 {
		return errors.New("exactly one mount")
	}
	mt, ok := mounts[0].(map[string]any)
	if !ok || len(mt) != 5 || mt["Type"] != "bind" || mt["Source"] != exp.Binary || mt["Target"] != ProbePath || mt["ReadOnly"] != true {
		return errors.New("the mount must be ServerDock's program, read only")
	}
	if bo, ok := mt["BindOptions"].(map[string]any); !ok || len(bo) != 1 || bo["Propagation"] != "rprivate" {
		return errors.New("the mount's propagation must be rprivate")
	}
	return nil
}

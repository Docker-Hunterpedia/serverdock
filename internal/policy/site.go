package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// LabelSite marks the helper a static site is read out of (plan 0043, C); its value is the
// service's id. It is not a service label, so nothing that looks after services starts one.
const LabelSite = "serverdock.site"

// SiteHelperCmd is the helper's command. It never runs: an image of files alone has none and
// Docker refuses a create without one.
const SiteHelperCmd = "/serverdock-never-started"

// SiteHelperExpect is what the agent knows about the helper it is about to create.
type SiteHelperExpect struct {
	Instance string // the install id
	Service  string // the service's id (decimal)
	ImageID  string // the deploy's image id
	// Volumes are the folders the image declares with VOLUME: each gets an empty mount, so
	// that Docker copies nothing into a volume of its own. Empty: Mounts is absent.
	Volumes []string
}

// CheckSiteHelper judges the final create body of a site's helper, after the pattern of
// CheckRestoreTest: exactly three labels (managed, instance, site), no network, no mount but
// the empty ones over the image's volumes, no
// port, no environment, no logs, the restart policy "no" and the command that never runs.
// Any key that is not named here refuses the body.
func CheckSiteHelper(body []byte, exp SiteHelperExpect) error {
	if !instanceRe().MatchString(exp.Instance) || !idLabelRe().MatchString(exp.Service) || !imageIDRe().MatchString(exp.ImageID) {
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
	m, ok := root["Labels"].(map[string]any)
	if !ok {
		return errors.New("Labels must be an object")
	}
	if err := keysOf(m, "Labels", []string{LabelManaged, LabelInstance, LabelSite}, nil); err != nil {
		return err
	}
	for k, want := range map[string]string{LabelManaged: "1", LabelInstance: exp.Instance, LabelSite: exp.Service} {
		if m[k] != want {
			return fmt.Errorf("label %s has an unexpected value", k)
		}
	}
	if c, ok := root["Cmd"].([]any); !ok || !slices.Equal(c, []any{SiteHelperCmd}) {
		return errors.New("Cmd must be the command that never runs")
	}
	hc, ok := root["HostConfig"].(map[string]any)
	if !ok {
		return errors.New("HostConfig must be an object")
	}
	keys := []string{"RestartPolicy", "LogConfig", "NetworkMode", "PidsLimit", "SecurityOpt", "CapDrop"}
	if len(exp.Volumes) > 0 {
		keys = append(keys, "Mounts")
		ms, ok := hc["Mounts"].([]any)
		if !ok || len(ms) != len(exp.Volumes) {
			return errors.New("HostConfig.Mounts must be one empty mount for each volume of the image")
		}
		for i, v := range ms {
			m, ok := v.(map[string]any)
			if !ok || len(m) != 3 || m["Type"] != "tmpfs" || m["Source"] != "" || m["Target"] != exp.Volumes[i] {
				return errors.New("HostConfig.Mounts must be one empty mount for each volume of the image")
			}
		}
	}
	if err := keysOf(hc, "HostConfig", keys, nil); err != nil {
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
		return errors.New("HostConfig.LogConfig must be none")
	}
	if hc["NetworkMode"] != "none" || hc["PidsLimit"] != json.Number(strconv.Itoa(PidsLimit)) {
		return errors.New("HostConfig.NetworkMode must be none, with the usual PidsLimit")
	}
	if so, ok := hc["SecurityOpt"].([]any); !ok || !slices.Equal(so, []any{noNewPrivileges}) {
		return errors.New("HostConfig.SecurityOpt must be [no-new-privileges:true]")
	}
	if cd, ok := hc["CapDrop"].([]any); !ok || !slices.Equal(cd, []any{NetRaw}) {
		return errors.New("HostConfig.CapDrop must be [NET_RAW]")
	}
	nc, ok := root["NetworkingConfig"].(map[string]any)
	if !ok {
		return errors.New("NetworkingConfig must be an object")
	}
	if err := keysOf(nc, "NetworkingConfig", []string{"EndpointsConfig"}, nil); err != nil {
		return err
	}
	if ec, ok := nc["EndpointsConfig"].(map[string]any); !ok || len(ec) != 0 {
		return errors.New("NetworkingConfig.EndpointsConfig must be empty: the helper joins no network")
	}
	return nil
}

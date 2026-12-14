package release

import (
	"fmt"
	"path/filepath"
)

// The agent manifest (plan 0032 D4): a separately signed manifest for the slim worker agent.
// The main manifest is unchanged, because its parser refuses any file name it does not know, so
// naming the agent there would break `serverdock upgrade` on every existing hub. The format, the
// limits, the keys and the signing ceremony are the main manifest's; only the header and the
// list of names differ, so neither parser accepts the other's file.
const (
	// AgentHeaderLine is the first line of an agent manifest.
	AgentHeaderLine = "serverdock-agent-release-manifest 1"

	// AgentManifestName and AgentSigName are the release asset names.
	AgentManifestName = "serverdock-agent-release.txt"
	AgentSigName      = "serverdock-agent-release.txt.sig"

	NameAgentAMD64 = "serverdock-agent-linux-amd64"
	NameAgentARM64 = "serverdock-agent-linux-arm64"
)

var agentAllowed = []artifact{
	{NameAgentAMD64, "linux", "amd64"},
	{NameAgentARM64, "linux", "arm64"},
}

// AgentAllowedNames returns the artifact names an agent manifest may list, in canonical order.
func AgentAllowedNames() []string { return namesOf(agentAllowed) }

// AgentBinaryName is the slim agent's artifact name for an OS and architecture.
func AgentBinaryName(goos, goarch string) string { return "serverdock-agent-" + goos + "-" + goarch }

// ParseAgentManifest parses an agent manifest with the strictness of ParseManifest.
func ParseAgentManifest(b []byte) (*Manifest, error) {
	return parseManifest(b, AgentHeaderLine, agentAllowed)
}

// MarshalAgent writes the canonical text of an agent manifest.
func (m *Manifest) MarshalAgent() ([]byte, error) {
	return m.marshal(AgentHeaderLine, agentAllowed, ParseAgentManifest)
}

// FindAgent returns the slim agent's file for an OS and architecture.
func (m *Manifest) FindAgent(goos, goarch string) (File, bool) {
	return m.Find(AgentBinaryName(goos, goarch))
}

// CheckAgent is Verify followed by ParseAgentManifest: the manifest is parsed only after its
// signature is good.
func CheckAgent(manifest, sig []byte, keys *KeySet) (*Manifest, string, error) {
	id, err := Verify(manifest, sig, keys)
	if err != nil {
		return nil, "", err
	}
	m, err := ParseAgentManifest(manifest)
	if err != nil {
		return nil, id, err
	}
	return m, id, nil
}

// GenerateAgent reads the agent binaries from dir and returns the canonical agent manifest.
func GenerateAgent(version, floor, dir string) ([]byte, error) {
	m := &Manifest{Version: version, Floor: floor}
	for _, a := range agentAllowed {
		size, sum, err := hashFile(filepath.Join(dir, a.name))
		if err != nil {
			return nil, fmt.Errorf("release: %s: %w", a.name, err)
		}
		m.Files = append(m.Files, File{Name: a.name, OS: a.os, Arch: a.arch, Size: size, SHA256: sum})
	}
	return m.MarshalAgent()
}

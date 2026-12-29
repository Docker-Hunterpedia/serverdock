package release

import (
	"fmt"
	"path/filepath"
)

// The manifest of serverdock-host, the root helper of a connected server (plan 0062 D3). It
// has its own header and names, as the agent's manifest has, so that no parser takes
// another's file. The format, the limits, the keys and the ceremony are the main manifest's.
const (
	HostHeaderLine   = "serverdock-host-release-manifest 1"
	HostManifestName = "serverdock-host-release.txt"
	HostSigName      = "serverdock-host-release.txt.sig"

	NameHostAMD64 = "serverdock-host-linux-amd64"
	NameHostARM64 = "serverdock-host-linux-arm64"
)

var hostAllowed = []artifact{
	{NameHostAMD64, "linux", "amd64"},
	{NameHostARM64, "linux", "arm64"},
}

// HostBinaryName is the helper's artifact name for an OS and architecture.
func HostBinaryName(goos, goarch string) string { return "serverdock-host-" + goos + "-" + goarch }

// ParseHostManifest parses a helper manifest with the strictness of ParseManifest.
func ParseHostManifest(b []byte) (*Manifest, error) {
	return parseManifest(b, HostHeaderLine, hostAllowed)
}

// MarshalHost writes the canonical text of a helper manifest.
func (m *Manifest) MarshalHost() ([]byte, error) {
	return m.marshal(HostHeaderLine, hostAllowed, ParseHostManifest)
}

// CheckHost is Verify followed by ParseHostManifest: the manifest is parsed only after its
// signature is good.
func CheckHost(manifest, sig []byte, keys *KeySet) (*Manifest, string, error) {
	id, err := Verify(manifest, sig, keys)
	if err != nil {
		return nil, "", err
	}
	m, err := ParseHostManifest(manifest)
	if err != nil {
		return nil, id, err
	}
	return m, id, nil
}

// GenerateHost reads the helper's programs from dir and returns the canonical manifest.
func GenerateHost(version, floor, dir string) ([]byte, error) {
	m := &Manifest{Version: version, Floor: floor}
	for _, a := range hostAllowed {
		size, sum, err := hashFile(filepath.Join(dir, a.name))
		if err != nil {
			return nil, fmt.Errorf("release: %s: %w", a.name, err)
		}
		m.Files = append(m.Files, File{Name: a.name, OS: a.os, Arch: a.arch, Size: size, SHA256: sum})
	}
	return m.MarshalHost()
}

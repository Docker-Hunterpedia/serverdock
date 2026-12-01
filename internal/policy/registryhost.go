package policy

import (
	"errors"
	"strings"
)

// HubKey is the name a Docker Hub credential is stored under. The three Docker Hub
// names (docker.io, index.docker.io, registry-1.docker.io) are one registry;
// registries.set stores all of them as HubKey, and the deploy side reads the three.
const HubKey = "docker.io"

// IsHubHost reports whether host (as written in a reference, "" for none) names
// Docker Hub.
func IsHubHost(host string) bool {
	switch strings.ToLower(host) {
	case "", "docker.io", "index.docker.io", "registry-1.docker.io":
		return true
	}
	return false
}

// RegistryKey returns the key under which the credentials of a registry host are
// stored: the host exactly as ParseRef produces it for a reference, lowercase and
// with its port ("reg.example.com:5000"), or HubKey for a Docker Hub name. It
// refuses anything that is not a bare host with an optional port: a scheme, a
// path, a tag, spaces, a name that is not a registry (no dot, port or "localhost").
func RegistryKey(host string) (string, error) {
	if host == "" || len(host) > 261 {
		return "", errors.New("the registry host must be 1 to 261 bytes")
	}
	if strings.ContainsAny(host, "/@") {
		return "", errors.New("the registry host is a name and an optional port only (no scheme, no path)")
	}
	// Judged in its lowercase form, which is the key: ParseRef reads an uppercase first
	// component as a host whatever it looks like ("A/x"), but the key "a" is not one.
	key := strings.ToLower(host)
	r, err := ParseRef(key + "/x")
	if err != nil {
		return "", err
	}
	if r.Host == "" || r.Path != "x" || r.Tag != "" || r.Digest != "" || r.Host != key {
		return "", errors.New("that is not a registry host: it needs a dot, a port, or to be localhost")
	}
	return RegistryKeyOfRef(r), nil
}

// RegistryHostName returns the host part of a registry key or reference host,
// without its port ("[::1]:5000" gives "::1"). ok is false when it does not parse.
func RegistryHostName(h string) (name string, ok bool) {
	name, _, err := splitHost(h)
	return name, err == nil && name != ""
}

// RegistryKeyOfRef is the key under which the credentials of the registry a parsed
// reference names are stored: HubKey for Docker Hub (a reference with no host, or one
// of its three names), otherwise the host lowercase, with its port as written. It is
// the one place that decides it: registries.set, the pull's resolver and the redactor's
// lookup all call it.
func RegistryKeyOfRef(r Ref) string {
	if IsHubHost(r.Host) {
		return HubKey
	}
	return strings.ToLower(r.Host)
}

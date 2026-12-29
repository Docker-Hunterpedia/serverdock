package main

import (
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The agent's and the helper's manifests have their own headers and names: the signing
// person checks them with the same command (plan 0062, review 2).
func TestVerifyManifestCommandOtherManifests(t *testing.T) {
	setFloor(t, "0.1.0")
	for flag, names := range map[string][2]string{
		"--agent": {release.NameAgentAMD64, release.NameAgentARM64},
		"--host":  {release.NameHostAMD64, release.NameHostARM64},
	} {
		e := newVM(t, "0.1.0", "0.1.0")
		m := &release.Manifest{Version: "0.1.0", Floor: "0.1.0"}
		for i, arch := range []string{"amd64", "arm64"} {
			m.Files = append(m.Files, release.File{Name: names[i], OS: "linux", Arch: arch, Size: 3, SHA256: vmBinHash})
		}
		marshal := m.MarshalAgent
		if flag == "--host" {
			marshal = m.MarshalHost
		}
		text, err := marshal()
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(e.manifest, text, 0o644)
		os.WriteFile(e.sig, e.key.Sign(t, text), 0o644)
		if code, _, errb := e.run(e.base(flag)...); code != 0 {
			t.Errorf("%s: %d %s", flag, code, errb)
		}
		if code, _, _ := e.run(e.base()...); code != 1 {
			t.Errorf("%s: passes as the main manifest", flag)
		}
	}
	e := newVM(t, "0.1.0", "0.1.0")
	if code, _, errb := e.run(e.base("--agent", "--host")...); code != 2 || !strings.Contains(errb, "usage") {
		t.Errorf("both: %d %s", code, errb)
	}
}

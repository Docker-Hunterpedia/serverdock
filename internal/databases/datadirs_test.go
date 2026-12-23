package databases

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The database helpers accept a volume's mount path only where an offered version keeps its data.
func TestHelpersAcceptEveryVersionsDataDir(t *testing.T) {
	for engine := range versions {
		for _, v := range Versions(engine) {
			a := agentops.ConvertStartArgs{Deploy: 1, Service: 1, Engine: engine, Version: v.Version,
				Volume: policy.VolumeDockerName("0123456789abcdef", 1, "data"), Image: "sha256:" + strings.Repeat("a", 64)}
			if err := a.Check(); err != nil {
				t.Errorf("%s %s: %v", engine, v.Version, err)
			}
			if dir, _ := agentops.DataDir(engine, v.Version); dir != v.DataDir {
				t.Errorf("%s %s: the helper mounts %q, the version keeps its data in %q", engine, v.Version, dir, v.DataDir)
			}
		}
	}
}

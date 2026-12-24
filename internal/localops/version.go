package localops

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Which version of its engine a volume holds, read from the files the server itself writes
// (plan 0042, D): records can be older than the volume, a file in it cannot.

// versionFiles are, by engine, the files that say it, in the volume. Postgres 18 keeps its data
// in a folder of the version.
var versionFiles = map[string][]string{
	"postgres": {"PG_VERSION", "18/docker/PG_VERSION"},
	"mysql":    {"mysql_upgrade_history"},
	"redis":    {"dump.rdb"},
}

// versionReader stands for the deploy in the labels of the container a file is read through:
// no deploy has this id.
const versionReader = 999_999_999_999_999_999

// maxVersionFile is how much of a file is read.
const maxVersionFile = 64 << 10

func (h *handlers) volumeVersion(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.VolumeVersionArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	files, ok := versionFiles[a.Engine]
	if !ok {
		return nil, opErr(agent.CodeInvalid, "this engine's version is not read from its volume")
	}
	id, err := h.createHelper(ctx, helperSpec{deploy: versionReader, service: a.Service, volume: a.Volume, image: a.Image, version: a.Version, engine: a.Engine})
	if err != nil {
		return nil, err
	}
	defer h.drop(ctx, id)
	dir, _ := agentops.DataDir(a.Engine, a.Version)
	for _, f := range files {
		content, err := h.readFile(ctx, id, path.Join(dir, f))
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, dockerErr(ctx, err)
		}
		return agentops.VolumeVersionResult{Version: fileVersion(a.Engine, content)}, nil
	}
	return agentops.VolumeVersionResult{}, nil
}

// readFile is the start of a file in a container, through the archive API: nothing runs.
func (h *handlers) readFile(ctx context.Context, id, file string) ([]byte, error) {
	rc, err := h.Helpers.Docker.ArchiveGet(ctx, id, file)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	t := tar.NewReader(rc)
	hdr, err := t.Next()
	if err != nil || hdr.Typeflag != tar.TypeReg {
		return nil, errors.New("not a file")
	}
	return io.ReadAll(io.LimitReader(t, maxVersionFile))
}

// fileVersion is the version in a version file's content, "" when it is not there.
func fileVersion(engine string, content []byte) string {
	switch engine {
	case "postgres":
		return strings.TrimSpace(string(content))
	case "mysql": // every upgrade of the files appends an entry
		var f struct {
			History []struct {
				Version string `json:"version"`
			} `json:"upgrade_history"`
		}
		if json.Unmarshal(content, &f) != nil || len(f.History) == 0 {
			return ""
		}
		return f.History[len(f.History)-1].Version
	case "redis": // an auxiliary field near the start of the file: its name, then its length and value
		_, after, found := strings.Cut(string(content), "redis-ver")
		if !found || !strings.HasPrefix(string(content), "REDIS") || after == "" || int(after[0]) >= len(after) || after[0] > 32 {
			return ""
		}
		return after[1 : 1+int(after[0])]
	}
	return ""
}

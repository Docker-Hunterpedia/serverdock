package agentops

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// An enrolled server is a builder only when its own console said so (plan 0045, ADR 0030:
// the panel decides nothing the agent can decide itself). The setting is one small file in
// the agent's data directory; while it is absent nothing is built here.

const builderFile = "builder.json"

// BuilderLimits are a builder's own limits.
type BuilderLimits struct {
	MemoryMB  int `json:"memory_mb"`
	CPUsMilli int `json:"cpus_milli"`
	CacheMB   int `json:"cache_mb"`
}

// Settings are the limits as a build takes them. The time of a build is the panel's, sent
// with the request; without one it is the default.
func (l BuilderLimits) Settings() build.Settings {
	s := build.Defaults()
	s.MemoryMB, s.CPUsMilli, s.CacheMB = l.MemoryMB, l.CPUsMilli, l.CacheMB
	return s
}

// ReadBuilder reads the limits; on is false when this server is not a builder.
func ReadBuilder(data string) (l BuilderLimits, on bool, err error) {
	if data == "" {
		return l, false, nil
	}
	p := filepath.Join(data, builderFile)
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	if !fi.Mode().IsRegular() {
		return l, false, errors.New(builderFile + " is not a plain file")
	}
	f, err := os.Open(p)
	if err != nil {
		return l, false, err
	}
	defer func() { _ = f.Close() }()
	if err := json.NewDecoder(io.LimitReader(f, 4<<10)).Decode(&l); err != nil {
		return BuilderLimits{}, false, errors.New(builderFile + " cannot be read")
	}
	if err := l.Settings().Validate(); err != nil {
		return BuilderLimits{}, false, errors.New(builderFile + ": " + err.Error())
	}
	return l, true, nil
}

// WriteBuilder makes this server a builder with these limits. It is run by root in a
// directory the agent's user owns: a new file is renamed into place, so no link is followed.
func WriteBuilder(data string, l BuilderLimits) error {
	if err := l.Settings().Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(data, ".builder-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(data, builderFile))
}

// DropBuilder ends the builder; a missing file is fine.
func DropBuilder(data string) error {
	err := os.Remove(filepath.Join(data, builderFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

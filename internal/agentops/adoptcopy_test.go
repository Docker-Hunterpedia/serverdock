package agentops_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Plan 0044, D3-10 to D3-12: what a copy and a single file do with an archive that is not what
// it should be. The old container is faked beside the volume copy's Docker.

var oldID = strings.Repeat("e", 64)

type oldDocker struct {
	*volDocker
	mounts  []any
	archive []byte
	stat    dockerapi.ArchiveStat
	stall   chan struct{}
}

func (f *oldDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, p, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
	switch p {
	case "containers/" + oldID + "/json":
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": oldID, "Name": "/theirs", "Image": vcImage, "Created": "2026-12-25T04:00:00Z",
			"State": map[string]any{"Status": "exited"}, "Config": map[string]any{}, "HostConfig": map[string]any{}, "Mounts": f.mounts})
	case "containers/" + oldID + "/archive":
		if r.Method != http.MethodGet {
			f.log("unexpected " + r.Method + " on the old container")
		}
		stat, _ := json.Marshal(f.stat)
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(stat))
		_, _ = w.Write(f.archive)
		if f.stall != nil {
			w.(http.Flusher).Flush()
			select {
			case <-f.stall:
			case <-r.Context().Done():
			}
		}
	default:
		f.volDocker.ServeHTTP(w, r)
	}
}

var oldRef = agentops.AdoptRef{ID: oldID, Created: 1798171200}

func adoptRig(t *testing.T, f *oldDocker, free func() uint64) *agentops.Client {
	t.Helper()
	if free == nil {
		free = func() uint64 { return 1 << 40 }
	}
	return servedRig(t, f, func(d *agentops.Deps) {
		d.AdoptFolder = filepath.EvalSymlinks
		agentops.SetDiskProbes(d, free, func() uint64 { return 1 << 30 })
	})
}

func emptyRoot(t *testing.T) []byte {
	return tarOf(t, &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
}

func copyArgs() agentops.AdoptCopyArgs {
	return agentops.AdoptCopyArgs{Ref: oldRef, Target: "/data", Kind: agentops.AdoptVolume, Source: "oldvol", Volume: vcVolume, Service: 7}
}

func oldVolume(t *testing.T, archive []byte) *oldDocker {
	return &oldDocker{volDocker: &volDocker{archive: emptyRoot(t)}, archive: archive,
		mounts: []any{map[string]any{"Type": "volume", "Name": "oldvol", "Destination": "/data", "RW": true}}}
}

func TestAdoptCopyRefusesAHostileACutAndAStalledArchive(t *testing.T) {
	root := &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}
	file := &tar.Header{Name: "./f", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4096}
	good := tarOf(t, root, file)
	res, err := adoptRig(t, oldVolume(t, good), nil).AdoptCopy(context.Background(), copyArgs())
	if err != nil || res.Entries != 2 || res.Bytes != 4096 {
		t.Fatalf("the good one: %+v %v", res, err)
	}
	for name, c := range map[string]struct {
		archive []byte
		code    string
		says    string
	}{
		"a device":            {tarOf(t, root, &tar.Header{Name: "./dev", Typeflag: tar.TypeChar}), agent.CodePolicy, ""},
		"a name that leaves":  {tarOf(t, root, &tar.Header{Name: "../x", Typeflag: tar.TypeReg}), agent.CodePolicy, ""},
		"a link out of it":    {tarOf(t, root, &tar.Header{Name: "./l", Typeflag: tar.TypeLink, Linkname: "../../etc/shadow"}), agent.CodePolicy, ""},
		"cut in a file":       {good[:len(good)-2048-1024], agent.CodeDocker, "before it was complete"},
		"cut before the end":  {good[:len(good)-1024], agent.CodeDocker, "before it was complete"},
		"cut between entries": {good[:512], agent.CodeDocker, "before it was complete"},
	} {
		f := oldVolume(t, c.archive)
		_, err := adoptRig(t, f, nil).AdoptCopy(context.Background(), copyArgs())
		if !agentops.IsCode(err, c.code) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
		// The upload that was given up may be noted after the removal.
		if got := f.seen(); !slices.Contains(got, "remove") {
			t.Errorf("%s: the helper stays: %v", name, got)
		}
	}

	agentops.SetReadStall(t, 200*time.Millisecond)
	f := oldVolume(t, good[:512])
	f.stall = make(chan struct{})
	t.Cleanup(func() { close(f.stall) })
	_, err = adoptRig(t, f, nil).AdoptCopy(context.Background(), copyArgs())
	if !agentops.IsCode(err, agent.CodeTimeout) || !strings.Contains(err.Error(), "no progress") {
		t.Errorf("stall: %v", err)
	}
}

func TestAdoptCopyWatchesTheDisk(t *testing.T) {
	big := tarOf(t, &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}, &tar.Header{Name: "./f", Typeflag: tar.TypeReg, Mode: 0o644, Size: 65 << 20})
	f := oldVolume(t, big)
	_, err := adoptRig(t, f, func() uint64 { return 1 << 20 }).AdoptCopy(context.Background(), copyArgs())
	if !agentops.IsCode(err, agent.CodeDiskFull) || len(f.sent()) != 0 {
		t.Fatalf("a full disk at the start: %v", err)
	}
	// Full only after the copy began.
	_, err = adoptRig(t, oldVolume(t, big), after(1, 1<<40, 1<<20)).AdoptCopy(context.Background(), copyArgs())
	if !agentops.IsCode(err, agent.CodeDiskFull) {
		t.Fatalf("a disk that filled up: %v", err)
	}
}

func TestAdoptFileTakesOnlyASmallOrdinaryFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, size int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	small, large := put("small", 10), put("large", agentops.AdoptMaxFile+1)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(small, link); err != nil {
		t.Fatal(err)
	}
	run := func(source, confirmed string, hdr *tar.Header) ([]byte, error) {
		st, err := os.Stat(confirmed)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		_ = w.WriteHeader(hdr)
		_, _ = io.CopyN(w, strings.NewReader(strings.Repeat("x", int(hdr.Size))), hdr.Size)
		_ = w.Close()
		f := &oldDocker{volDocker: &volDocker{}, archive: b.Bytes(),
			stat:   dockerapi.ArchiveStat{Name: "c", Size: st.Size(), Mode: st.Mode() & (fs.ModeType | fs.ModePerm), Mtime: st.ModTime()},
			mounts: []any{map[string]any{"Type": "bind", "Source": source, "Destination": "/etc/c", "RW": true}}}
		return adoptRig(t, f, nil).AdoptFile(context.Background(), agentops.AdoptFileArgs{Ref: oldRef, Target: "/etc/c", Source: confirmed})
	}
	file := func(size int) *tar.Header {
		return &tar.Header{Name: "c", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(size)}
	}
	if data, err := run(small, small, file(10)); err != nil || string(data) != "xxxxxxxxxx" {
		t.Fatalf("the good one: %q %v", data, err)
	}
	if _, err := run(large, large, file(agentops.AdoptMaxFile+1)); err == nil {
		t.Error("a large file was taken")
	}
	if _, err := run(small, small, file(agentops.AdoptMaxFile+1)); err == nil {
		t.Error("an archive with a larger file than the one looked at was taken")
	}
	if _, err := run(link, small, &tar.Header{Name: "c", Typeflag: tar.TypeSymlink, Linkname: "/etc/shadow"}); err == nil {
		t.Error("an archive with a link was taken")
	}
	if _, err := run(link, link, file(10)); !agentops.IsCode(err, agent.CodeConflict) {
		t.Errorf("a link where a file was confirmed: %v", err)
	}
}

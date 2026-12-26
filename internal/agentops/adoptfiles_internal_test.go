package agentops

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// With the values come the single mounted files, so that the dry run can judge them while the
// container runs. One too large for a config file, or past what a service's files may hold
// together, is not read; one that cannot be read says so. The masked answer has none.
func TestAdoptReadGivesSingleFilesWithTheValues(t *testing.T) {
	const marker = "MARKER-file-7c1"
	d := newAdoptDocker()
	dir := t.TempDir()
	for _, n := range []string{"a", "gone"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mounts := []any{bindMount(filepath.Join(dir, "a"), "/etc/a.conf"), bindMount(filepath.Join(dir, "gone"), "/etc/gone.conf")}
	d.container(t, 'a', "web", mounts, nil)["Created"] = "2026-12-25T04:00:00.5Z"
	d.files = map[string]string{"/etc/a.conf": marker}
	a := &adopter{AdoptDeps{Docker: d.serve(t), Folder: func(p string) (string, error) { return p, nil }}}
	ask := func(values bool) AdoptContainer {
		raw, _ := json.Marshal(AdoptReadArgs{Containers: []AdoptRef{{ID: adoptID('a'), Created: 1798171200}}, Values: values})
		out, err := a.read(context.Background(), raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out.(AdoptReadResult).Containers[0]
	}
	if c := ask(false); c.Raw != nil {
		t.Fatal("content without being asked for")
	}
	c := ask(true)
	if len(c.Raw.Files) != 2 || string(c.Raw.Files[0].Data) != marker || c.Raw.Files[0].Unreadable || !c.Raw.Files[1].Unreadable {
		t.Fatalf("%d files", len(c.Raw.Files))
	}
	big := c
	big.Mounts = nil
	for _, n := range []int64{AdoptMaxFile + 1, policy.MaxFilesBytes - AdoptMaxFile - 1, 2} {
		big.Mounts = append(big.Mounts, AdoptMount{Target: "/etc/a.conf", Kind: AdoptFile, FileBytes: n})
	}
	// The large one; one that still fits; one past the total.
	got := a.rawFiles(context.Background(), big, "")
	if got[0].Data != nil || got[0].Unreadable || got[1].Data == nil || got[2].Data != nil {
		t.Errorf("read past the limits: %v %v %v", got[0].Data != nil, got[1].Data != nil, got[2].Data != nil)
	}
}

// A single file mounted inside a mount that is copied is refused by the dry run. Should one be
// there at the copy, it is not worked around.
func TestAdoptCopyRefusesAFileInsideTheMount(t *testing.T) {
	var in bytes.Buffer
	w := tar.NewWriter(&in)
	_ = w.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = w.WriteHeader(&tar.Header{Name: "./app.conf", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	_, _ = w.Write([]byte("x"))
	_ = w.Close()
	var out bytes.Buffer
	err := filterTar(&in, &out, []string{"app.conf"}, func() error { return nil })
	if !IsCode(err, agent.CodeConflict) || !strings.Contains(err.Error(), "single file") {
		t.Fatalf("err = %v", err)
	}
}

// The server's clock file is left out; inside a mount that is copied it cannot be.
func TestAdoptRefusesAClockFileInsideAMount(t *testing.T) {
	d := newAdoptDocker()
	d.container(t, 'a', "app", []any{bindMount(t.TempDir(), "/etc"), bindMount("/etc/localtime", "/etc/localtime")}, nil)
	c := read(t, d, 'a')[0]
	if len(c.Mounts) != 1 || !strings.Contains(c.Mounts[0].Refused, "clock file") {
		t.Fatalf("%+v", c.Mounts)
	}
}

// Many empty files fill the inodes without a byte to count: the disk is looked at by entries
// too, and the copy stops there.
func TestAdoptCopyLooksAtTheDiskAmongEmptyFiles(t *testing.T) {
	var in bytes.Buffer
	w := tar.NewWriter(&in)
	_ = w.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	for i := range 3 * adoptEntryStep {
		_ = w.WriteHeader(&tar.Header{Name: fmt.Sprintf("./f%d", i), Typeflag: tar.TypeReg, Mode: 0o644})
	}
	_ = w.Close()
	asked := 0
	err := filterTar(&in, io.Discard, nil, func() error {
		if asked++; asked == 2 {
			return opErr(agent.CodeDiskFull, "not enough free inodes")
		}
		return nil
	})
	if asked != 2 || !IsCode(err, agent.CodeDiskFull) {
		t.Fatalf("asked %d times, %v", asked, err)
	}
}

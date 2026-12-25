package deploy

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// An adoption's files are held to the path rule and the 20-file limit of every service's
// files, before the old app stops.
func TestCheckAdoptedFilePathAndCount(t *testing.T) {
	s := AdoptedService{Name: "web", Image: "nginx@sha256:" + strings.Repeat("1", 64)}
	check := func(files ...policy.ConfigFile) error {
		return CheckAdopted("shop", strings.Repeat("a", 32), nil, s, files)
	}
	file := func(path string) policy.ConfigFile {
		return policy.ConfigFile{Path: path, Mode: policy.DefaultFileMode, Content: "x"}
	}
	var files []policy.ConfigFile
	for i := range policy.MaxFiles {
		files = append(files, file("/etc/f"+strconv.Itoa(i)))
	}
	if err := check(files...); err != nil {
		t.Fatalf("%d files: %v", len(files), err)
	}
	if err := check(append(files, file("/etc/one-more"))...); err == nil || !strings.Contains(err.Error(), "at most 20 files") {
		t.Errorf("21 files: %v", err)
	}
	for _, path := range []string{"relative", "/etc/../shadow", "/etc/dir/", "/proc/x"} {
		if err := check(file(path)); err == nil {
			t.Errorf("the path %q was taken", path)
		}
	}
}

// A limit is held to the server's totals, and without them nothing is promised.
func TestCheckAdoptedLimitWithoutHostTotals(t *testing.T) {
	s := AdoptedService{Name: "web", Image: "nginx@sha256:" + strings.Repeat("1", 64), MemoryMB: 64}
	if err := CheckAdopted("shop", strings.Repeat("a", 32), nil, s, nil); err == nil {
		t.Error("a limit was taken although the host's totals could not be read")
	}
}

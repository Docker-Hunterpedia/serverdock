package checks

import (
	"errors"
	"testing"
)

type ctrFS struct {
	FS
	present map[string]bool
	cgroup  string
	cgErr   error
}

func (f ctrFS) Lstat(name string) (FileInfo, error) {
	if f.present[name] {
		return FileInfo{}, nil
	}
	return FileInfo{}, errors.New("absent")
}

func (f ctrFS) ReadFile(name string, _ int) ([]byte, error) {
	if name != "/proc/1/cgroup" {
		return nil, errors.New("unexpected read")
	}
	return []byte(f.cgroup), f.cgErr
}

func TestRunningInContainer(t *testing.T) {
	for _, c := range []struct {
		name string
		fs   ctrFS
		want bool
	}{
		{"host", ctrFS{cgroup: "0::/init.scope\n"}, false},
		{"unreadable cgroup", ctrFS{cgErr: errors.New("x")}, false},
		{"dockerenv", ctrFS{present: map[string]bool{"/.dockerenv": true}}, true},
		{"containerenv", ctrFS{present: map[string]bool{"/run/.containerenv": true}}, true},
		{"cgroup v1 docker", ctrFS{cgroup: "12:cpu:/docker/0123abcd\n"}, true},
		{"cgroup kubepods", ctrFS{cgroup: "0::/kubepods/besteffort/pod1\n"}, true},
		{"cgroup podman", ctrFS{cgroup: "0::/machine.slice/libpod-abc.scope\n"}, true},
		{"lxc is not a marker", ctrFS{cgroup: "0::/lxc/web\n"}, false},
		{"containerd on the host is not a marker", ctrFS{cgroup: "0::/system.slice/containerd.service\n"}, false},
	} {
		if got := RunningInContainer(c.fs); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestOSFSDiskSize(t *testing.T) {
	total, free, err := OSFS{}.DiskSize(t.TempDir())
	if err != nil || total == 0 || free > total {
		t.Fatalf("total %d free %d err %v", total, free, err)
	}
	if _, _, err := (OSFS{}).DiskSize("/nonexistent-serverdock-path"); err == nil {
		t.Fatal("a missing path must fail")
	}
}

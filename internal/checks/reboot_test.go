package checks

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// rbFS wraps memFS: it fails reads of chosen paths and records the files opened.
type rbFS struct {
	*memFS
	failRead  map[string]error // ReadFile
	failLstat map[string]error
	failDir   map[string]error
	ctime     map[string]int64
	opened    []string
}

func (r *rbFS) ReadFile(name string, limit int) ([]byte, error) {
	r.opened = append(r.opened, name)
	if err := r.failRead[name]; err != nil {
		return nil, err
	}
	if name == RebootFlagPath || strings.HasPrefix(name, "/boot/") || strings.HasPrefix(name, "/lib/modules") || strings.HasPrefix(name, "/usr/lib/modules") {
		return nil, fmt.Errorf("test: %s must never be read", name)
	}
	return r.memFS.ReadFile(name, limit)
}

func (r *rbFS) Lstat(name string) (FileInfo, error) {
	if err := r.failLstat[name]; err != nil {
		return FileInfo{}, err
	}
	fi, err := r.memFS.Lstat(name)
	if c, ok := r.ctime[name]; ok {
		fi.CtimeNS = c
	}
	return fi, err
}

func (r *rbFS) ReadDir(name string) ([]string, error) {
	r.opened = append(r.opened, name)
	if err := r.failDir[name]; err != nil {
		return nil, err
	}
	return r.memFS.ReadDir(name)
}

func newRB(osrel string) *rbFS {
	m := newMemFS().file(osReleasePath, osrel, 0o644, 0, 0)
	return &rbFS{memFS: m, failRead: map[string]error{}, failLstat: map[string]error{}, failDir: map[string]error{}}
}

const (
	ubuntuRel = "ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\n"
	debianRel = "ID=debian\nVERSION_ID=\"12\"\n"
)

func (r *rbFS) kernels(running string, installed ...string) *rbFS {
	r.file(KernelOSRelease, running+"\n", 0o444, 0, 0)
	r.dir(BootDir, 0o755, 0, 0)
	r.file("/boot/vmlinuz", "x", 0o644, 0, 0)
	r.link("/boot/vmlinuz.old", "vmlinuz-x")
	for _, k := range installed {
		r.file("/boot/vmlinuz-"+k, "x", 0o644, 0, 0)
	}
	return r
}

func (r *rbFS) flag(pkgs string) *rbFS {
	r.file(RebootFlagPath, "*** System restart required ***\n", 0o644, 0, 0)
	if pkgs != "" {
		r.file(RebootPkgsPath, pkgs, 0o644, 0, 0)
	}
	return r
}

func TestRebootRequiredFlag(t *testing.T) {
	t.Run("ubuntu no flag is off", func(t *testing.T) {
		r := RebootRequired(newRB(ubuntuRel), false)
		if r.State != TriOff || !r.Ubuntu {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("list cleaning", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("linux-image-6.8.0-51-generic\r\nlibc6\nlibc6\nbad name\n\x1b[31mred\nUpper\n../x\n  systemd  \n")
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&sb, "pkg%d\n", i)
		}
		r := RebootRequired(newRB(ubuntuRel).flag(sb.String()), false)
		if r.State != TriOn || !r.ListRead || !r.Flag {
			t.Fatalf("%+v", r)
		}
		if len(r.Packages) != 50 || r.Packages[0] != "linux-image-6.8.0-51-generic" || r.Packages[1] != "libc6" || r.Packages[2] != "systemd" {
			t.Fatalf("%v", r.Packages)
		}
		if r.More != 63-50 {
			t.Fatalf("more %d", r.More)
		}
	})
	t.Run("no list, too big list, unreadable list", func(t *testing.T) {
		big := newRB(ubuntuRel).flag(strings.Repeat("a\n", 9000))
		for name, f := range map[string]*rbFS{
			"missing": newRB(ubuntuRel).flag(""),
			"big":     big,
			"eacces": func() *rbFS {
				r := newRB(ubuntuRel).flag("libc6\n")
				r.failRead[RebootPkgsPath] = syscall.EACCES
				return r
			}(),
		} {
			r := RebootRequired(f, false)
			if r.State != TriOn || r.ListRead || len(r.Packages) != 0 {
				t.Errorf("%s: %+v", name, r)
			}
		}
	})
	t.Run("flag EACCES is not a no", func(t *testing.T) {
		r := newRB(ubuntuRel)
		r.failLstat[RebootFlagPath] = syscall.EACCES
		if got := RebootRequired(r, false); got.State != TriUnknown || got.Reason != reasonUnread {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("distributions", func(t *testing.T) {
		for _, c := range []struct {
			osrel string
			want  Tri
		}{
			{debianRel, TriUnknown}, // no flag on Debian says nothing
			{"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n", TriOff},
			{"ID=fedora\n", TriUnknown},
			{"ID=alpine\n", TriUnknown},
		} {
			r := RebootRequired(newRB(c.osrel), false)
			if r.State != c.want {
				t.Errorf("%q: %+v", c.osrel, r)
			}
		}
		if r := RebootRequired(newRB("ID=fedora\n"), false); r.Reason != reasonDistro {
			t.Fatal(r.Reason)
		}
		if r := RebootRequired(newRB(debianRel).flag("libc6\n"), false); r.State != TriOn {
			t.Fatalf("debian flag: %+v", r)
		}
		if r := RebootRequired(&rbFS{memFS: newMemFS(), failRead: map[string]error{}, failLstat: map[string]error{}, failDir: map[string]error{}}, false); r.State != TriUnknown || r.Reason != reasonDistro {
			t.Fatalf("missing os-release: %+v", r)
		}
		bad := newRB(ubuntuRel)
		bad.failRead[osReleasePath] = syscall.EACCES
		if r := RebootRequired(bad, false); r.State != TriUnknown || r.Reason != reasonDistro {
			t.Fatalf("unreadable os-release: %+v", r)
		}
	})
	t.Run("container", func(t *testing.T) {
		r := RebootRequired(newRB(ubuntuRel).flag("libc6\n"), true)
		if r.State != TriUnknown || r.Reason != reasonContainer {
			t.Fatalf("%+v", r)
		}
	})
}

func TestRebootKernelSignal(t *testing.T) {
	cases := []struct {
		name      string
		running   string
		installed []string
		want      Tri
		newer     string
	}{
		{"newer", "6.8.0-51-generic", []string{"6.8.0-51-generic", "6.8.0-52-generic"}, TriOn, "6.8.0-52-generic"},
		{"dpkg order", "6.8.0-99-generic", []string{"6.8.0-99-generic", "6.8.0-100-generic"}, TriOn, "6.8.0-100-generic"},
		{"other flavour ignored", "6.8.0-51-generic", []string{"6.8.0-51-generic", "6.8.0-60-lowlatency"}, TriOff, ""},
		{"debian cloud", "6.1.0-28-cloud-amd64", []string{"6.1.0-28-cloud-amd64", "6.1.0-29-amd64", "6.1.0-30-cloud-amd64"}, TriOn, "6.1.0-30-cloud-amd64"},
		{"same", "6.8.0-51-generic", []string{"6.8.0-51-generic"}, TriOff, ""},
		{"older only (running file removed)", "6.8.0-51-generic", []string{"6.8.0-50-generic"}, TriOff, ""},
		{"hostile names dropped", "6.8.0-51-generic", []string{"6.8.0-51-generic", "9.9.9 evil", "9.9.9\x1b[0m", "../9.9"}, TriOff, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newRB(debianRel).kernels(c.running, c.installed...)
			r := RebootRequired(f, false)
			if r.State != c.want || r.Newer != c.newer || r.Running != c.running || r.Flag {
				t.Fatalf("%+v", r)
			}
			for _, o := range f.opened {
				if strings.HasPrefix(o, "/boot/") || strings.Contains(o, "modules") {
					t.Fatalf("opened %s", o)
				}
			}
		})
	}
}

func TestRebootCombining(t *testing.T) {
	t.Run("debian no flag kernel no is off", func(t *testing.T) {
		r := RebootRequired(newRB(debianRel).kernels("6.1.0-28-amd64", "6.1.0-28-amd64"), false)
		if r.State != TriOff || r.Ubuntu || !r.KernelRead {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("debian no flag boot unreadable is unknown", func(t *testing.T) {
		f := newRB(debianRel).kernels("6.1.0-28-amd64", "6.1.0-28-amd64")
		f.failDir[BootDir] = syscall.EACCES
		if r := RebootRequired(f, false); r.State != TriUnknown || r.Reason != reasonUnread {
			t.Fatalf("%+v", r)
		}
		g := newRB(debianRel).kernels("6.1.0-28-amd64", "6.1.0-28-amd64")
		g.failRead[KernelOSRelease] = syscall.EACCES
		if r := RebootRequired(g, false); r.State != TriUnknown {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("debian boot without the running flavour is unknown", func(t *testing.T) {
		f := newRB(debianRel).kernels("6.1.0-28-amd64", "6.1.0-30-cloud-amd64")
		if r := RebootRequired(f, false); r.State != TriUnknown {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("ubuntu no flag boot unreadable is off without kernel", func(t *testing.T) {
		f := newRB(ubuntuRel)
		f.failDir[BootDir] = fs.ErrNotExist
		r := RebootRequired(f, false)
		if r.State != TriOff || r.KernelRead {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("ubuntu flag with kernel no is on from the flag", func(t *testing.T) {
		r := RebootRequired(newRB(ubuntuRel).flag("libc6\n").kernels("6.8.0-51-generic", "6.8.0-51-generic"), false)
		if r.State != TriOn || !r.Flag || r.Newer != "" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("flag and newer kernel", func(t *testing.T) {
		r := RebootRequired(newRB(ubuntuRel).flag("libc6\n").kernels("6.8.0-51-generic", "6.8.0-52-generic"), false)
		if r.State != TriOn || !r.Flag || r.Newer != "6.8.0-52-generic" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("flag EACCES and boot unreadable is unknown", func(t *testing.T) {
		f := newRB(debianRel)
		f.failLstat[RebootFlagPath] = syscall.EACCES
		f.failDir[BootDir] = syscall.EACCES
		if r := RebootRequired(f, false); r.State != TriUnknown {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("lib modules is never opened", func(t *testing.T) {
		f := newRB(ubuntuRel).kernels("6.8.0-51-generic", "6.8.0-51-generic")
		f.failDir["/lib/modules"] = syscall.ENOENT
		f.failDir["/usr/lib/modules"] = syscall.ENOENT
		want := RebootRequired(newRB(ubuntuRel).kernels("6.8.0-51-generic", "6.8.0-51-generic"), false)
		got := RebootRequired(f, false)
		if got.State != want.State || got.State != TriOff {
			t.Fatalf("%+v vs %+v", got, want)
		}
		for _, o := range f.opened {
			if strings.Contains(o, "modules") {
				t.Fatalf("opened %s", o)
			}
		}
	})
}

func TestDebVersionCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"6.8.0-100", "6.8.0-99", 1},
		{"6.8.0-51", "6.8.0-51", 0},
		{"6.8.0-51", "6.8.1-1", -1},
		{"1.0~rc1", "1.0", -1},
		{"1.0~~", "1.0~", -1},
		{"1.0a", "1.0", 1},
		{"1.0a", "1.0+", -1},
		{"1.a", "1.1", 1},
		{"1.010", "1.10", 0},
		{"", "", 0},
		{"", "1", -1},
	}
	for _, c := range cases {
		if got := debVersionCompare(c.a, c.b); got != c.want {
			t.Errorf("%q vs %q: %d, want %d", c.a, c.b, got, c.want)
		}
		if got := debVersionCompare(c.b, c.a); got != -c.want {
			t.Errorf("%q vs %q reversed: %d", c.b, c.a, got)
		}
	}
}

func TestSplitKernel(t *testing.T) {
	for in, want := range map[string][2]string{
		"6.8.0-51-generic":     {"6.8.0-51", "generic"},
		"6.1.0-28-cloud-amd64": {"6.1.0-28", "cloud-amd64"},
		"6.8.0":                {"6.8.0", ""},
	} {
		if v, f := splitKernel(in); v != want[0] || f != want[1] {
			t.Errorf("%s: %q %q", in, v, f)
		}
	}
}

func TestRebootReplacedKernelFile(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	boot := now.Add(-10 * 24 * time.Hour) // up ten days
	mk := func(ctime time.Time, uptime string) *rbFS {
		f := newRB(debianRel).kernels("6.1.0-28-amd64", "6.1.0-28-amd64")
		f.file(UptimePath, uptime, 0o444, 0, 0)
		f.ctime = map[string]int64{"/boot/vmlinuz-6.1.0-28-amd64": ctime.UnixNano()}
		return f
	}
	up := "864000.50 1.0\n"
	r := RebootRequiredAt(mk(boot.Add(3*24*time.Hour), up), false, now)
	if r.State != TriOn || !r.Replaced {
		t.Fatalf("replaced after boot: %+v", r)
	}
	if r := RebootRequiredAt(mk(boot.Add(-24*time.Hour), up), false, now); r.State != TriOff || r.Replaced {
		t.Fatalf("older than boot: %+v", r)
	}
	if r := RebootRequiredAt(mk(boot.Add(5*time.Second), up), false, now); r.Replaced {
		t.Fatalf("written during the boot: %+v", r)
	}
	if r := RebootRequiredAt(mk(boot.Add(3*24*time.Hour), "garbage"), false, now); r.Replaced || r.State != TriOff {
		t.Fatalf("no uptime means no claim: %+v", r)
	}
}

func TestOSFSReadDirPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/boot", 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i++ {
		_ = os.WriteFile(fmt.Sprintf("%s/boot/other-%03d", dir, i), nil, 0o644)
	}
	for _, n := range []string{"vmlinuz-6.8.0-52-generic", "vmlinuz-6.8.0-51-generic", "initrd.img-6.8.0-51-generic"} {
		_ = os.WriteFile(dir+"/boot/"+n, nil, 0o644)
	}
	got, err := OSFS{Root: dir}.ReadDirPrefix("/boot", "vmlinuz-")
	if err != nil || len(got) != 2 || got[0] != "vmlinuz-6.8.0-51-generic" || got[1] != "vmlinuz-6.8.0-52-generic" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := (OSFS{Root: dir}).ReadDirPrefix("/nope", "v"); err == nil {
		t.Fatal("a missing directory is an error")
	}
}

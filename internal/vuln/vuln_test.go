package vuln

import (
	"bytes"
	"compress/bzip2"
	"compress/zlib"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func status(t *testing.T, pkgs ...string) string {
	t.Helper()
	var b strings.Builder
	for _, p := range pkgs {
		f := strings.Fields(p) // name version [source]
		b.WriteString("Package: " + f[0] + "\nStatus: install ok installed\nVersion: " + f[1] + "\n")
		if len(f) > 2 {
			b.WriteString("Source: " + strings.Join(f[2:], " ") + "\n")
		}
		b.WriteString("Description: x\n Version: 9 (a continuation line)\n\n")
	}
	b.WriteString("Package: gone\nStatus: deinstall ok config-files\nVersion: 1\n")
	path := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func byKey(a Answer) map[string]Finding {
	m := map[string]Finding{}
	for _, f := range a.Findings {
		m[f.ID+" "+f.Source] = f
	}
	return m
}

func TestReadStatus(t *testing.T) {
	f, err := os.Open(status(t, "libssl3 3.0.2 openssl", "libfoo 1:2+b1 foo (1:2)", "bash 5.2"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := ReadStatus(f)
	want := []Package{{"libssl3", "3.0.2", "openssl", "3.0.2"}, {"libfoo", "1:2+b1", "foo", "1:2"}, {"bash", "5.2", "bash", "5.2"}}
	if err != nil || len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("%v %v", got, err)
	}
}

func TestUbuntu(t *testing.T) {
	task := Task{Distro: "ubuntu", Release: "noble", Number: "24.04", List: "testdata/noble.xml.bz2", Kernel: "6.8.0-31-generic",
		AptDir: t.TempDir(), Status: status(t,
			"libssl3t64 3.0.13-0ubuntu3.4 openssl", "openssl 3.0.13-0ubuntu3.11",
			"gcc-mingw-w64-base 13.2.0", "dmitry 1.3a-3ubuntu0", "linux-image-6.8.0-45-generic 6.8.0-45.45 linux-signed")}
	a, err := Run(task)
	if err != nil {
		t.Fatal(err)
	}
	got := byKey(a)
	ssl := got["CVE-2026-45447 openssl"]
	if ssl.Fixed != "3.0.13-0ubuntu3.11" || ssl.Priority != "high" || ssl.Installed != "3.0.13-0ubuntu3.4" || strings.Join(ssl.Binaries, " ") != "libssl3t64" || ssl.Pro || ssl.Summary == "" {
		t.Errorf("openssl: %+v", ssl)
	}
	if x := got["CVE-2002-2439 gcc-mingw-w64"]; x.ID == "" || x.Fixed != "" {
		t.Errorf("no fix: %+v", got)
	}
	if x := got["CVE-2017-7938 dmitry"]; !x.Pro || x.Fixed != "1.3a-3ubuntu0.1~esm1" {
		t.Errorf("pro: %+v", x)
	}
	k := got["CVE-2020-12351 linux"]
	if !k.Kernel || k.Fixed != "6.8.0-35" || k.Installed != "6.8.0-31-generic" || !k.Restart {
		t.Errorf("kernel: %+v", k)
	}
	if x := got["CVE-2012-4542 linux"]; x.ID == "" || x.Fixed != "" || !x.Kernel {
		t.Errorf("kernel without a fix: %+v", x)
	}
	if a.ListDate == "" || a.Packages != 5 || !a.OtherUnknown {
		t.Errorf("%+v", a)
	}

	// With the running image installed, its source says which flavour runs.
	if kernelSource([]Package{{Name: "linux-image-6.8.0-31-generic", Source: "linux-signed-hwe-6.8"}}, "6.8.0-31-generic") != "linux-hwe-6.8" {
		t.Error("kernel source")
	}
	for _, f := range a.Findings {
		if f.Source == "linux-riscv" {
			t.Errorf("another flavour of the same release pattern: %+v", f)
		}
	}

	// After the update, and on a new enough kernel, both are gone.
	task.Status = status(t, "libssl3t64 3.0.13-0ubuntu3.11 openssl")
	task.Kernel = "6.8.0-45-generic"
	a, err = Run(task)
	if err != nil {
		t.Fatal(err)
	}
	got = byKey(a)
	if got["CVE-2026-45447 openssl"].ID != "" || got["CVE-2020-12351 linux"].ID != "" {
		t.Errorf("still there: %+v", got)
	}
}

func TestDebian(t *testing.T) {
	task := Task{Distro: "debian", Release: "bookworm", Number: "12", List: "testdata/bookworm.z", Kernel: "6.1.0-28-amd64", AptDir: t.TempDir(),
		Status: status(t, "libssl3 3.0.15-1~deb12u1 openssl", "openssh-server 1:9.2p1-2+deb12u11 openssh",
			"linux-image-6.1.0-28-amd64 6.1.119-1 linux-signed-amd64 (6.1.119+1)", "linux-libc-dev 6.1.119-1 linux")}
	a, err := Run(task)
	if err != nil {
		t.Fatal(err)
	}
	var ssl, ssh, kernel []Finding
	for _, f := range a.Findings {
		switch f.Source {
		case "openssl":
			ssl = append(ssl, f)
		case "openssh":
			ssh = append(ssh, f)
		case "linux":
			kernel = append(kernel, f)
		}
	}
	if len(ssl) != 5 || len(kernel) != 5 || kernel[0].Installed != "6.1.119-1" || strings.Join(kernel[0].Binaries, "") != "linux-image-6.1.0-28-amd64" || !kernel[0].Kernel {
		t.Fatalf("ssl %+v\nkernel %+v", ssl, kernel)
	}
	for _, f := range ssl {
		if f.Fixed != "" && !strings.Contains(f.Fixed, "deb12") {
			t.Errorf("fixed version of another branch: %+v", f)
		}
	}
	// A later build of the release's own branch than a listed fix is fixed.
	for _, f := range ssh {
		if f.Fixed != "" {
			t.Errorf("openssh is newer than every fix: %+v", f)
		}
	}
}

// A damaged, cut or foreign file is an error, never an empty list of findings.
func TestBadLists(t *testing.T) {
	st := status(t, "openssl 1.0")
	raw, err := os.ReadFile("testdata/noble.xml.bz2")
	if err != nil {
		t.Fatal(err)
	}
	deb, err := os.ReadFile("testdata/bookworm.z")
	if err != nil {
		t.Fatal(err)
	}
	var empty bytes.Buffer
	z := zlib.NewWriter(&empty)
	_, _ = io.WriteString(z, "<html>")
	_ = z.Close()
	if _, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(raw[:len(raw)/2]))); err == nil {
		t.Fatal("the cut file reads")
	}
	for name, c := range map[string]struct {
		distro, release string
		data            []byte
	}{
		"cut": {"ubuntu", "noble", raw[:len(raw)/2]}, "not bzip2": {"ubuntu", "noble", []byte("<html>")},
		"other release": {"ubuntu", "jammy", raw}, "cut debian": {"debian", "bookworm", deb[:len(deb)-20]},
		"html debian": {"debian", "bookworm", empty.Bytes()}, "unknown distro": {"alpine", "3", deb},
	} {
		path := filepath.Join(t.TempDir(), "list")
		if err := os.WriteFile(path, c.data, 0o600); err != nil {
			t.Fatal(err)
		}
		a, err := Run(Task{Distro: c.distro, Release: c.release, Number: "12", List: path, Status: st, AptDir: t.TempDir()})
		if err == nil {
			t.Errorf("%s: no error, %d findings", name, len(a.Findings))
		}
	}
}

func TestOtherRepositories(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("archive.ubuntu.com_ubuntu_dists_noble_InRelease", "Origin: Ubuntu\n")
	write("download.docker.com_linux_dists_noble_InRelease", "Hash: x\nOrigin: Docker\n")
	write("archive.ubuntu.com_ubuntu_dists_noble_main_binary-amd64_Packages", "Package: bash\nVersion: 5.2\n")
	write("download.docker.com_linux_dists_noble_stable_binary-amd64_Packages", "Package: docker-ce\nVersion: 5:29.0\n\nPackage: bash\nVersion: 99\n")
	names, ok := otherRepositories(dir, []Package{{Name: "docker-ce", Version: "5:29.0"}, {Name: "bash", Version: "5.2"}})
	if !ok || len(names) != 1 || !names["docker-ce"] {
		t.Fatal(names, ok)
	}
	// A repository that lists only its newest version: the outdated package is marked by
	// its name, one that the distribution itself has is not.
	write("download.docker.com_linux_dists_noble_stable_binary-amd64_Packages", "Package: docker-ce\nVersion: 5:30.0\n\nPackage: bash\nVersion: 99\n")
	names, ok = otherRepositories(dir, []Package{{Name: "docker-ce", Version: "5:29.0"}, {Name: "bash", Version: "5.2"}})
	if !ok || len(names) != 1 || !names["docker-ce"] {
		t.Fatal(names, ok)
	}
	if _, ok := otherRepositories(t.TempDir(), nil); ok {
		t.Fatal("no lists is not known")
	}
}

func FuzzDefinitions(f *testing.F) {
	f.Add([]byte(`<definitions><definition class="vulnerability"><criteria><criterion test_ref="a" comment="x"/></criteria></definition></definitions>`))
	f.Add([]byte(`<definition <definition </definition></definitions`))
	f.Fuzz(func(t *testing.T, b []byte) {
		_ = blocks(bytes.NewReader(b), func(block []byte) error {
			named(block, map[string]ovalRef{"a": {kind: 'p'}})
			return nil
		})
	})
}

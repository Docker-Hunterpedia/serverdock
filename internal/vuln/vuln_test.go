package vuln

import (
	"bytes"
	"compress/bzip2"
	"compress/zlib"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
			"gcc-mingw-w64-base 13.2.0", "dmitry 1.3a-3ubuntu0", "linux-image-6.8.0-45-generic 6.8.0-45.45 linux-signed",
			"linux-image-6.8.0-31-generic 6.8.0-31.31 linux-signed")}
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
	if a.ListDate == "" || a.Packages != 6 || !a.OtherUnknown {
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
	task.Status = status(t, "libssl3t64 3.0.13-0ubuntu3.11 openssl", "linux-image-6.8.0-45-generic 6.8.0-45.45 linux-signed")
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
	if len(ssl) != 5 || len(kernel) != 5 || kernel[0].Installed != "6.1.119-1" || kernel[0].Flavour != "amd64" || strings.Join(kernel[0].Binaries, "") != "linux-image-6.1.0-28-amd64" || !kernel[0].Kernel {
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

// A list whose form changed is an error, never a list without problems.
func TestAListOfAnotherFormIsRefused(t *testing.T) {
	raw, err := os.ReadFile("testdata/noble.xml.bz2")
	if err != nil {
		t.Fatal(err)
	}
	xml, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	st := status(t, "libssl3t64 3.0.13-0ubuntu3.4 openssl")
	pack := func(b []byte) string {
		cmd := exec.Command("bzip2", "-c")
		cmd.Stdin = bytes.NewReader(b)
		out, err := cmd.Output()
		if err != nil {
			t.Skip("no bzip2 program: ", err)
		}
		p := filepath.Join(t.TempDir(), "list")
		if err := os.WriteFile(p, out, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	renamed := func(old string) []byte { return bytes.ReplaceAll(xml, []byte(old), []byte("x_"+old)) }
	end := bytes.Index(xml, []byte("</definitions>")) + len("</definitions>")
	for name, body := range map[string][]byte{
		"package tests renamed":   renamed("dpkginfo_"),
		"kernel tests renamed":    renamed("uname_"),
		"variables renamed":       renamed("constant_variable"),
		"ends after definitions":  xml[:end],
		"no definitions":          append([]byte(nil), bytes.ReplaceAll(xml, []byte("<definition "), []byte("<other "))...),
		"the closing tag is gone": xml[:bytes.LastIndex(xml, []byte("</"))],
		"test_ref renamed":        renamed("test_ref="),
		"criterion renamed":       renamed("criterion "),
		"criteria renamed":        renamed("criteria"),
		"class renamed":           renamed("class="),
		"source renamed":          renamed("source="),
		"os_release renamed":      renamed("os_release"),
		"object_ref renamed":      renamed("object_ref="),
		"state_ref renamed":       renamed("state_ref="),
		"var_ref renamed":         renamed("var_ref="),
		"objects renamed":         renamed("dpkginfo_object"),
		"versions renamed":        renamed("evr"),
		"comment renamed":         renamed("comment="),
		"severity renamed":        renamed("severity"),
		"advisory renamed":        renamed("advisory"),
		"severity words changed":  bytes.ReplaceAll(xml, []byte("<severity>"), []byte("<severity>P-")),
		"variable tests renamed":  renamed("variable_test"),
		"variable states renamed": renamed("variable_state"),
		"test_ref with spaces":    bytes.ReplaceAll(xml, []byte(`test_ref="`), []byte(`test_ref = "`)),
	} {
		a, err := Run(Task{Distro: "ubuntu", Release: "noble", List: pack(body), Status: st, AptDir: t.TempDir(), Kernel: "6.8.0-31-generic"})
		if err == nil {
			t.Errorf("%s: no error, %d findings, %d entries", name, len(a.Findings), a.Entries)
		}
	}
	for name, body := range map[string]string{"empty sections": "VERSION 1\n\n\n\n", "no rows": "VERSION 1\nCVE-1,,x\n\n\n\n",
		"no problems": "VERSION 1\n\nother,0,S  F,1.0,\n\n\n"} {
		var b bytes.Buffer
		z := zlib.NewWriter(&b)
		_, _ = io.WriteString(z, body)
		_ = z.Close()
		p := filepath.Join(t.TempDir(), "list")
		if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Run(Task{Distro: "debian", Release: "bookworm", Number: "12", List: p, Status: st, AptDir: t.TempDir()}); err == nil {
			t.Errorf("debian %s: no error", name)
		}
	}
}

// A problem line that changed its form must not lose its findings without a word.
func TestDebianProblemsOfAnotherFormAreRefused(t *testing.T) {
	raw, err := os.ReadFile("testdata/bookworm.z")
	if err != nil {
		t.Fatal(err)
	}
	r, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	head, rest, _ := strings.Cut(string(plain), "\n")
	problems, rows, _ := strings.Cut(rest, "\n\n")
	st := status(t, "libssl3 3.0.11-1~deb12u1 openssl")
	for name, change := range map[string]func(string) string{
		"unchanged":         func(l string) string { return l },
		"another separator": func(l string) string { return strings.ReplaceAll(l, ",", ";") },
		"two fields":        func(l string) string { n, d, _ := strings.Cut(l, ",,"); return n + "," + d },
		"a field in front":  func(l string) string { return "7," + l },
		"an empty field":    func(l string) string { return "," + l },
	} {
		lines := strings.Split(problems, "\n")
		for i, l := range lines {
			lines[i] = change(l)
		}
		var b bytes.Buffer
		z := zlib.NewWriter(&b)
		_, _ = io.WriteString(z, head+"\n"+strings.Join(lines, "\n")+"\n\n"+rows)
		_ = z.Close()
		p := filepath.Join(t.TempDir(), "list")
		if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		a, err := Run(Task{Distro: "debian", Release: "bookworm", Number: "12", List: p, Status: st, AptDir: t.TempDir()})
		if name == "unchanged" {
			if err != nil || len(a.Findings) == 0 {
				t.Fatalf("the check of the test itself: %d, %v", len(a.Findings), err)
			}
		} else if err == nil {
			t.Errorf("%s: no error, %d findings", name, len(a.Findings))
		}
	}
}

// A kernel that is not one of the distribution's packages is said to be not checked.
func TestAnotherKernelIsNotChecked(t *testing.T) {
	for _, task := range []Task{
		{Distro: "ubuntu", Release: "noble", Number: "24.04", List: "testdata/noble.xml.bz2"},
		{Distro: "debian", Release: "bookworm", Number: "12", List: "testdata/bookworm.z"},
	} {
		task.Kernel, task.AptDir, task.Status = "6.8.12-4-pve", t.TempDir(), status(t, "openssl 3.0.13-0ubuntu3.4")
		a, err := Run(task)
		if err != nil {
			t.Fatal(err)
		}
		if a.NotCheckedCount != 1 || !slices.Contains(a.NotChecked, "the running kernel") {
			t.Errorf("%s: %d %v", task.Distro, a.NotCheckedCount, a.NotChecked)
		}
	}
}

func TestUbuntuProIsTheDistribution(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"esm.ubuntu.com_apps_dists_noble-apps-security_InRelease":                  "Origin: UbuntuESMApps\n",
		"esm.ubuntu.com_infra_dists_noble-infra-security_InRelease":                "Origin: UbuntuESM\n",
		"esm.ubuntu.com_apps_dists_noble-apps-security_main_binary-amd64_Packages": "Package: bash\nVersion: 5.2\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if names, ok := otherRepositories(dir, []Package{{Name: "bash", Version: "5.2"}}); !ok || len(names) != 0 {
		t.Fatal(names, ok)
	}
}

// A list cut off at the unpacked limit must not read as whole.
func TestTheUnpackedLimitIsAnError(t *testing.T) {
	c := &capped{r: strings.NewReader("0123456789"), left: 4}
	if _, err := io.ReadAll(c); err != ErrTooBig {
		t.Fatal(err)
	}
}

func TestAnUnfinishedSetupIsStillInstalled(t *testing.T) {
	got, err := ReadStatus(strings.NewReader("Package: a\nStatus: install ok half-configured\nVersion: 1\n\nPackage: b\nStatus: install ok triggers-pending\nVersion: 1\n\nPackage: c\nStatus: install ok half-installed\nVersion: 1\n"))
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
}

func TestCISAReadIsSaid(t *testing.T) {
	task := Task{Distro: "debian", Release: "bookworm", Number: "12", List: "testdata/bookworm.z", AptDir: t.TempDir(), Status: status(t, "openssl 3.0.15-1~deb12u1"),
		CISA: filepath.Join(t.TempDir(), "cisa.json")}
	for body, want := range map[string]bool{`{"date":"2026-12-29T00:00:00Z","known":{}}`: true, "not json": false} {
		if err := os.WriteFile(task.CISA, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if a, err := Run(task); err != nil || a.CISARead != want {
			t.Fatalf("%s: %v %v", body, a.CISARead, err)
		}
	}
}

// The list's "F" says that this release has a fix. Debian's kernel versions carry no mark
// of their release, so without it the only other version known is unstable's.
func TestDebianKernelFixesAreThoseOfTheRelease(t *testing.T) {
	// The first row is one of trixie's (CVE-2024-58094); the second has a fix in unstable only.
	list := "VERSION 1\nCVE-2024-58094,,jfs: add check read-only before truncation\nCVE-2099-0001,,fixed in unstable only\n\n" +
		"linux,0,S  F,6.16.3-1,6.1.187-1 6.1.190-1 6.1.197-1 6.12.111-1 6.12.113-1 6.12.123-1\n" +
		"linux,1,S   ,7.3.10-1,\n\nlinux,linux-signed-amd64\n"
	var b bytes.Buffer
	z := zlib.NewWriter(&b)
	_, _ = io.WriteString(z, list)
	_ = z.Close()
	p := filepath.Join(t.TempDir(), "list")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	running := "linux-image-6.12.43+deb13-amd64 6.12.43-1 linux-signed-amd64 (6.12.43+1)"
	newer := "linux-image-6.12.123+deb13-amd64 6.12.123-1 linux-signed-amd64 (6.12.123+1)"
	for _, c := range []struct {
		name    string
		pkgs    []string
		restart bool
	}{{"only the old kernel", []string{running}, false}, {"the fixed one waits for a restart", []string{running, newer}, true}} {
		a, err := Run(Task{Distro: "debian", Release: "trixie", Number: "13", List: p, Kernel: "6.12.43+deb13-amd64", AptDir: t.TempDir(), Status: status(t, c.pkgs...)})
		if err != nil || len(a.Findings) != 2 {
			t.Fatalf("%s: %+v %v", c.name, a.Findings, err)
		}
		for _, f := range a.Findings {
			want, restart := "", false
			if f.ID == "CVE-2024-58094" {
				want, restart = "6.12.111-1", c.restart
			}
			if f.Fixed != want || f.Restart != restart {
				t.Errorf("%s: %s fixed %q restart %v, want %q %v", c.name, f.ID, f.Fixed, f.Restart, want, restart)
			}
		}
	}
}

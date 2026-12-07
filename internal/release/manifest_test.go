package release

import (
	"bytes"
	"strings"
	"testing"
)

const h1 = "2dc9e58454a2134275c7f12f9c708e44d5081b7a20681e51bae2037e0eb8c84a"

func goodManifest() string {
	return "serverdock-release-manifest 1\nversion 0.1.0\nfloor 0.1.0\n" +
		"file serverdock-linux-amd64 linux amd64 56664224 " + h1 + "\n" +
		"file serverdock-linux-arm64 linux arm64 55000000 " + h1 + "\n" +
		"file install.sh any any 9000 " + h1 + "\n" +
		"file docker.asc any any 3900 " + h1 + "\n"
}

func TestManifestAcceptsTheDocumentedShape(t *testing.T) {
	m, err := ParseManifest([]byte(goodManifest()))
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.1.0" || m.Floor != "0.1.0" || len(m.Files) != 4 {
		t.Fatalf("%+v", m)
	}
	if f, ok := m.FindBinary("linux", "arm64"); !ok || f.Name != NameARM64 || f.Size != 55000000 {
		t.Fatalf("FindBinary: %+v %v", f, ok)
	}
	if _, ok := m.FindBinary("linux", "riscv64"); ok {
		t.Error("an arch the manifest does not list was found")
	}
	if f, ok := m.Find(NameInstaller); !ok || f.OS != "any" {
		t.Errorf("Find: %+v", f)
	}
	// It writes back the same bytes.
	out, err := m.Marshal()
	if err != nil || string(out) != goodManifest() {
		t.Fatalf("round trip: %v\n%s", err, out)
	}
	// A subset and a pre-release are fine.
	sub := "serverdock-release-manifest 1\nversion 0.2.0-rc.1\nfloor 0.1.0\nfile serverdock-linux-amd64 linux amd64 5 " + h1 + "\nfile install.sh any any 6 " + h1 + "\n"
	if _, err := ParseManifest([]byte(sub)); err != nil {
		t.Fatal(err)
	}
}

func TestManifestStrictFormatTable(t *testing.T) {
	good := goodManifest()
	rep := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("test bug: %q not in the manifest", old)
		}
		return strings.Replace(good, old, new, 1)
	}
	line := "file install.sh any any 9000 " + h1 + "\n"
	cases := []struct{ name, in string }{
		{"empty", ""},
		{"no final line feed", strings.TrimSuffix(good, "\n")},
		{"wrong header", rep("manifest 1", "manifest 2")},
		{"header with a trailing space", rep("manifest 1\n", "manifest 1 \n")},
		{"carriage return", strings.ReplaceAll(good, "\n", "\r\n")},
		{"tab", rep("version 0.1.0", "version\t0.1.0")},
		{"double space", rep("version 0.1.0", "version  0.1.0")},
		{"leading space", rep("version 0.1.0", " version 0.1.0")},
		{"trailing space", rep("floor 0.1.0\n", "floor 0.1.0 \n")},
		{"empty line", rep("floor 0.1.0\n", "floor 0.1.0\n\n")},
		{"non-ASCII", rep("version 0.1.0", "version 0.1.0é")},
		{"control byte", rep("version 0.1.0", "version 0.1.0\x01")},
		{"NUL", rep("version 0.1.0", "version 0.1.0\x00")},
		{"unknown keyword", rep("floor 0.1.0\n", "floor 0.1.0\nnote hello\n")},
		{"keyword in upper case", rep("version 0.1.0", "Version 0.1.0")},
		{"version twice", rep("floor 0.1.0\n", "version 0.1.0\nfloor 0.1.0\n")},
		{"floor twice", rep("floor 0.1.0\n", "floor 0.1.0\nfloor 0.1.0\n")},
		{"floor before version", rep("version 0.1.0\nfloor 0.1.0\n", "floor 0.1.0\nversion 0.1.0\n")},
		{"no floor", rep("floor 0.1.0\n", "")},
		{"no version", rep("version 0.1.0\n", "")},
		{"version with two values", rep("version 0.1.0", "version 0.1.0 0.2.0")},
		{"version with a leading v", rep("version 0.1.0", "version v0.1.0")},
		{"version with two parts", rep("version 0.1.0", "version 0.1")},
		{"version with a leading zero", rep("version 0.1.0", "version 0.01.0")},
		{"version with build metadata", rep("version 0.1.0", "version 0.1.0+abc")},
		{"version with an empty pre-release", rep("version 0.1.0", "version 0.1.0-")},
		{"version too large a number", rep("version 0.1.0", "version 99999999999.1.0")},
		{"floor not SemVer", rep("floor 0.1.0", "floor latest")},
		{"floor above version", rep("floor 0.1.0", "floor 0.2.0")},
		{"no file", "serverdock-release-manifest 1\nversion 0.1.0\nfloor 0.1.0\n"},
		{"file before floor", "serverdock-release-manifest 1\nversion 0.1.0\n" + line + "floor 0.1.0\n"},
		{"file with five fields", rep("any any 9000 "+h1, "any 9000 "+h1)},
		{"file with seven fields", rep("any any 9000 "+h1, "any any 9000 "+h1+" extra")},
		{"upper-case hash", rep(h1+"\nfile serverdock-linux-arm64", strings.ToUpper(h1)+"\nfile serverdock-linux-arm64")},
		{"short hash", rep(h1+"\nfile serverdock-linux-arm64", h1[:63]+"\nfile serverdock-linux-arm64")},
		{"long hash", rep(h1+"\nfile serverdock-linux-arm64", h1+"0\nfile serverdock-linux-arm64")},
		{"non-hex hash", rep(h1+"\nfile serverdock-linux-arm64", h1[:63]+"g\nfile serverdock-linux-arm64")},
		{"size zero", rep("56664224", "0")},
		{"size with a leading zero", rep("56664224", "056664224")},
		{"size negative", rep("56664224", "-5")},
		{"size with a sign", rep("56664224", "+5")},
		{"size not a number", rep("56664224", "5e7")},
		{"size beyond a gibibyte", rep("56664224", "1073741825")},
		{"size beyond 64 bits", rep("56664224", "99999999999999999999")},
		{"os wrong for the name", rep("serverdock-linux-amd64 linux amd64", "serverdock-linux-amd64 darwin amd64")},
		{"arch wrong for the name", rep("serverdock-linux-amd64 linux amd64", "serverdock-linux-amd64 linux arm64")},
		{"install.sh with an os", rep("install.sh any any", "install.sh linux any")},
		{"duplicate file", rep(line, line+line)},
		{"files out of order", "serverdock-release-manifest 1\nversion 0.1.0\nfloor 0.1.0\n" + line + "file serverdock-linux-amd64 linux amd64 5 " + h1 + "\n"},
		{"larger than 16 KiB", good + strings.Repeat("x", MaxManifestSize)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if m, err := ParseManifest([]byte(c.in)); err == nil {
				t.Fatalf("accepted: %+v", m)
			}
		})
	}
}

func TestManifestFileNamesExact(t *testing.T) {
	if got := strings.Join(AllowedNames(), " "); got != "serverdock-linux-amd64 serverdock-linux-arm64 install.sh docker.asc" {
		t.Fatalf("allowed names: %s", got)
	}
	if BinaryName("linux", "arm64") != NameARM64 {
		t.Error("BinaryName")
	}
	pre := "serverdock-release-manifest 1\nversion 0.1.0\nfloor 0.1.0\n"
	for _, name := range []string{
		".serverdock-linux-amd64", "/serverdock-linux-amd64", "./install.sh", "../install.sh", "/install.sh", ".install.sh",
		"install.sh/", "sub/install.sh", "Install.sh", "INSTALL.SH", "install.sh.sig", "docker.asc.", ".docker.asc",
		"serverdock-linux-386", "serverdock-darwin-arm64", "serverdock-linux-amd64.sig", "serverdock-linux-AMD64", "serverdock",
		"SHA256SUMS", "sbom.cdx.json", "bench.txt", "serverdock-release.txt", "-", "*", "install.sh\\",
	} {
		in := pre + "file " + name + " any any 5 " + h1 + "\n"
		if _, err := ParseManifest([]byte(in)); err == nil {
			t.Errorf("name %q was accepted", name)
		}
		// With the os and arch an allowed file would carry, the name alone is still refused.
		in = pre + "file " + name + " linux amd64 5 " + h1 + "\n"
		if _, err := ParseManifest([]byte(in)); err == nil {
			t.Errorf("name %q was accepted for linux amd64", name)
		}
	}
	for _, a := range allowed {
		in := pre + "file " + a.name + " " + a.os + " " + a.arch + " 5 " + h1 + "\n"
		if _, err := ParseManifest([]byte(in)); err != nil {
			t.Errorf("%s: %v", a.name, err)
		}
	}
}

func TestManifestFloorRules(t *testing.T) {
	with := func(version, floor string) []byte {
		return []byte("serverdock-release-manifest 1\nversion " + version + "\nfloor " + floor + "\nfile install.sh any any 5 " + h1 + "\n")
	}
	ok := [][2]string{{"0.1.0", "0.1.0"}, {"0.2.0", "0.1.0"}, {"1.0.0", "0.9.9"}, {"0.1.0", "0.1.0-rc.1"}, {"0.1.0-rc.2", "0.1.0-rc.1"}, {"0.1.0-rc.1", "0.0.1"}, {"10.0.0", "9.99.99"}}
	for _, c := range ok {
		if _, err := ParseManifest(with(c[0], c[1])); err != nil {
			t.Errorf("version %s floor %s: %v", c[0], c[1], err)
		}
	}
	bad := [][2]string{{"0.1.0", "0.1.1"}, {"0.1.0", "0.2.0"}, {"0.1.0-rc.1", "0.1.0"}, {"0.1.0-rc.1", "0.1.0-rc.2"}, {"0.9.9", "0.10.0"}, {"1.0.0", "2.0.0"}}
	for _, c := range bad {
		if _, err := ParseManifest(with(c[0], c[1])); err == nil || !strings.Contains(err.Error(), "above") {
			t.Errorf("version %s floor %s: want 'floor above the version', got %v", c[0], c[1], err)
		}
	}
	// SemVer 2.0.0 section 11: the example ordering, and its reverse.
	order := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0"}
	for i := range order {
		for j := range order {
			got, err := CompareVersions(order[i], order[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if err != nil || got != want {
				t.Errorf("Compare(%s, %s) = %d, %v; want %d", order[i], order[j], got, err, want)
			}
		}
	}
	for _, v := range []string{"", "1", "1.0", "1.0.0.0", "v1.0.0", "1.0.0+x", "01.0.0", "1.0.0-01", "1.0.0-a..b", "1.0.0-a_b", strings.Repeat("1", 70) + ".0.0"} {
		if _, err := ParseSemVer(v); err == nil {
			t.Errorf("ParseSemVer(%q) accepted", v)
		}
	}
	if v, _ := ParseSemVer("1.2.3-rc.4"); v.String() != "1.2.3-rc.4" {
		t.Errorf("String: %s", v)
	}
}

func FuzzParseManifest(f *testing.F) {
	f.Add([]byte(goodManifest()))
	f.Add([]byte(""))
	f.Add([]byte("serverdock-release-manifest 1\nversion 0.1.0\nfloor 0.1.0\nfile install.sh any any 1 " + h1 + "\n"))
	f.Add([]byte(strings.ReplaceAll(goodManifest(), "\n", "\r\n")))
	f.Add(bytes.Repeat([]byte("file "), 5000))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := ParseManifest(b)
		if err != nil {
			return
		}
		// Whatever is accepted is exactly the canonical text: nothing is ignored or normalised.
		out, err := m.Marshal()
		if err != nil || !bytes.Equal(out, b) {
			t.Fatalf("accepted input is not canonical:\n%q\n%q\n%v", b, out, err)
		}
		if len(b) > MaxManifestSize || c(m) != 0 {
			t.Fatalf("limits: %d bytes, floor/version compare %d", len(b), c(m))
		}
	})
}

// c is -1 or 0 for an accepted manifest (the floor is never above the version).
func c(m *Manifest) int {
	r, _ := CompareVersions(m.Floor, m.Version)
	if r > 0 {
		return r
	}
	return 0
}

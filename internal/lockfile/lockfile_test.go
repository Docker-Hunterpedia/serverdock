package lockfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func parse(t testing.TB, file, body string) (string, int, error) {
	t.Helper()
	got, err := Parse(file, strings.NewReader(body), "github.com/acme")
	if err == nil {
		err = got.unique()
	}
	var s []string
	for _, p := range got.list {
		x := p.Name + " " + p.Version
		if p.Dev {
			x += " dev"
		}
		s = append(s, x)
	}
	return strings.Join(s, "; "), got.leftOut, err
}

func TestReaders(t *testing.T) {
	for _, c := range []struct {
		file, body, want string
		left             int
		err              error
	}{
		{"package-lock.json", `{"lockfileVersion":3,"packages":{"":{"name":"app"},
			"node_modules/a":{"version":"1.0.0","resolved":"https://registry.npmjs.org/a/-/a-1.0.0.tgz"},
			"node_modules/x/node_modules/@s/b":{"version":"2.0.0","dev":true,"resolved":"https://registry.npmjs.org/x/-/x.tgz"},
			"node_modules/alias":{"name":"real","version":"3.0.0","resolved":"https://registry.npmjs.org/x/-/x.tgz"},
			"node_modules/noaddress":{"version":"1.0.0"},
			"node_modules/local":{"link":true},"packages/w":{"version":"1.0.0"},
			"node_modules/g":{"version":"git+ssh://git@github.com/acme/g.git#abc"},
			"node_modules/p":{"version":"1.0.0","resolved":"https://user:pw@npm.acme.test/p.tgz"}}}`,
			"@s/b 2.0.0 dev; a 1.0.0; real 3.0.0", 5, nil},
		{"package-lock.json", `{"lockfileVersion":1,"dependencies":{"a":{"version":"1.0.0"}}}`, "", 0, ErrOldNPM},
		{"package-lock.json", `{"lockfileVersion":3,"packages":{"node_modules/a":`, "", 0, ErrForm},
		{"package-lock.json", `{"x":` + strings.Repeat("[", 20000), "", 0, ErrForm},
		{"pnpm-lock.yaml", "lockfileVersion: 5.4\n\npackages:\n\n  /a/1.0.0:\n    resolution: {integrity: sha512-x}\n    dev: false\n  /@s/b/2.0.0_peer@1.0.0:\n    resolution: {integrity: sha512-y}\n    dev: true\n", "@s/b 2.0.0 dev; a 1.0.0", 0, nil},
		{"pnpm-lock.yaml", "lockfileVersion: '6.0'\n\npackages:\n\n  /a@1.0.0:\n    resolution: {integrity: sha512-x}\n  /@s/b@2.0.0(peer@1.0.0):\n    resolution: {tarball: https://user:pw@x.test/b.tgz}\n", "a 1.0.0", 1, nil},
		{"pnpm-lock.yaml", "lockfileVersion: '9.0'\n\npackages:\n\n  a@1.0.0:\n    resolution: {integrity: sha512-x}\n  '@s/b@2.0.0':\n    resolution: {integrity: sha512-y}\n  c@https://codeload.github.com/o/c/tar.gz/abc:\n    version: 1.0.0\n\nsnapshots:\n\n  zz@1.0.0: {}\n", "@s/b 2.0.0; a 1.0.0", 1, nil},
		{"yarn.lock", "# yarn lockfile v1\n\n\"@s/b@^2.0.0\", \"@s/b@^2.1.0\":\n  version \"2.1.0\"\n  resolved \"https://registry.yarnpkg.com/@s/b/-/b-2.1.0.tgz#abc\"\n\na@^1.0.0:\n  version \"1.0.0\"\n  resolved \"https://registry.yarnpkg.com/a/-/a-1.0.0.tgz\"\n  dependencies:\n    zz \"^1\"\n\nalias@npm:real@^3:\n  version \"3.0.0\"\n  resolved \"https://registry.yarnpkg.com/real/-/real-3.0.0.tgz\"\n\nnoaddress@^1:\n  version \"1.0.0\"\n\ng@git+https://github.com/acme/g.git:\n  version \"1.0.0\"\n\np@^1:\n  version \"1.0.0\"\n  resolved \"https://u:pw@npm.acme.test/p.tgz\"\n", "@s/b 2.1.0; a 1.0.0; real 3.0.0", 3, nil},
		{"yarn.lock", "__metadata:\n  version: 8\n\n\"a@npm:^1.0.0\":\n  version: 1.0.0\n  resolution: \"a@npm:1.0.0\"\n\n\"w@workspace:.\":\n  version: 0.0.0\n  resolution: \"w@workspace:.\"\n", "a 1.0.0", 1, nil},
		{"composer.lock", `{"packages":[{"name":"a/b","version":"v1.2.0","notification-url":"https://packagist.org/downloads/"},
			{"name":"acme/private","version":"1.0.0"},{"name":"a/c","version":"dev-main","notification-url":"https://packagist.org/downloads/"}],
			"packages-dev":[{"name":"d/e","version":"2.0.0","notification-url":"https://packagist.org/downloads/"}]}`, "a/b 1.2.0; d/e 2.0.0 dev", 2, nil},
		{"poetry.lock", "[[package]]\nname = \"Flask_Login\"\nversion = \"1.0\"\ncategory = \"dev\"\nfiles = [\n    {file = \"x\"},\n]\n\n[package.dependencies]\nname = \"not-this\"\n\n[[package]]\nname = \"priv\"\nversion = \"1.0\"\n\n[package.source]\ntype = \"legacy\"\nurl = \"https://u:pw@pypi.acme.test/simple\"\n\n[[package]]\nname = \"g\"\nversion = \"1.0\"\n\n[package.source]\ntype = \"git\"\nurl = \"https://github.com/acme/g\"\n\n[metadata]\ncontent-hash = \"x\"\n", "flask-login 1.0 dev", 2, nil},
		{"uv.lock", "version = 1\n\n[[package]]\nname = \"a\"\nversion = \"1.0\"\nsource = { registry = \"https://pypi.org/simple\" }\n\n[package.metadata]\nx = 1\n\n[[package]]\nname = \"me\"\nversion = \"0.1\"\nsource = { editable = \".\" }\n", "a 1.0", 1, nil},
		{"Cargo.lock", "version = 3\n\n[[package]]\nname = \"serde\"\nversion = \"1.0.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n\n[[package]]\nname = \"mine\"\nversion = \"0.1.0\"\ndependencies = [\n \"serde\",\n]\n", "serde 1.0.0", 1, nil},
		{"Cargo.lock", "a = " + strings.Repeat("[", 100) + "\n", "", 0, ErrForm},
		{"Cargo.lock", strings.Repeat("x", 70<<10), "", 0, ErrForm},
		{"requirements.txt", "# c\nDjango==4.2.1 \\\n    --hash=sha256:aa\nrequests[socks] == 2.0 ; python_version > \"3\"  # why\nflask>=2\n-r other.txt\ngit+https://u:pw@github.com/acme/x.git\n--index-url https://pypi.org/simple\n", "django 4.2.1; requests 2.0", 3, nil},
		{"requirements.txt", "a==1\n--extra-index-url https://user:secret@pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "a==1\n-i http://pypi.org/simple\n", "", 0, ErrOtherSource},
		{"go.mod", "module github.com/acme/app\n\ngo 1.22\n\nrequire github.com/a/b v1.0.0\n\nrequire (\n\tgithub.com/acme/lib v1.0.0\n\tgithub.com/c/d v2.0.0+incompatible // indirect\n\tgithub.com/r/r v1.0.0\n)\n\nreplace github.com/r/r => ../r\n", "github.com/a/b 1.0.0; github.com/c/d 2.0.0+incompatible", 2, nil},
		{"go.mod", "require a.com/b v1.0.0\n", "", 0, ErrForm},
		// A host pip is told to trust is written for a private index, named elsewhere (pip.conf).
		{"requirements.txt", "acme-secret==1.0\n--trusted-host pypi.acme.test\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n--trusted-host=pypi.acme.test\n", "", 0, ErrOtherSource},
		{"requirements.txt", "a==1\n--trusted-host pypi.org --trusted-host files.pythonhosted.org\n--trusted-host=pypi.python.org\n", "a 1", 0, nil},
		// Go reads escapes in a quoted path, so the replaced module is known by what it says.
		{"go.mod", "module a.test/app\nrequire git.acme.test/s v1.0.0\nrequire github.com/c/d v1.0.0\nreplace \"git.acme.t\\x65st/s\" => ../s\n", "github.com/c/d 1.0.0", 1, nil},
		// "go mod edit" reads a block without a space before "(".
		{"go.mod", "module a.test/app\nrequire(\n\tgithub.com/r/r v1.0.0\n\tgithub.com/c/d v1.0.0\n)\nreplace(\n\tgithub.com/r/r => ../r\n)\n", "github.com/c/d 1.0.0", 1, nil},
		// pnpm: only an entry whose resolution is a checksum and nothing else.
		{"pnpm-lock.yaml", "lockfileVersion: '9.0'\n\npackages:\n\n  a@1.0.0:\n    resolution: {integrity: sha512-x}\n  b@1.0.0:\n    engines: {node: '>=1'}\n  c@1.0.0:\n    resolution: {integrity: sha512-x, type: other}\n  d@1.0.0:\n    resolution:\n      integrity: sha512-x\n      commit: abc\n  e@1.0.0:\n    resolution:\n      integrity: sha512-x\n  ? very-long-key@1.0.0\n  : resolution: {integrity: sha512-x}\n", "a 1.0.0; e 1.0.0", 4, nil},
		// Yarn 2 and later records another address after "::".
		{"yarn.lock", "__metadata:\n  version: 8\n\n\"@acme/secret@npm:1.0.0\":\n  version: 1.0.0\n  resolution: \"@acme/secret@npm:1.0.0::__archiveUrl=https%3A%2F%2Fnpm.pkg.github.com%2Fdownload%2Fx\"\n\n\"p@npm:1.0.0\":\n  version: 1.0.0\n  resolution: \"p@npm:1.0.0::__archiveUrl=https%3A%2F%2Fregistry.npmjs.org%2Fp%2F-%2Fp-1.0.0.tgz\"\n\n\"q@npm:1.0.0\":\n  version: 1.0.0\n  resolution: \"q@npm:1.0.0::registry=https%3A%2F%2Fnpm.acme.test\"\n", "p 1.0.0", 2, nil},
		{"requirements.txt", "acme-secret==1.0\n--index-url https://pypi.org/simple --extra-index-url https://u:pw@pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n--pre --extra-index-url https://pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n--no-index --find-links ./wheels\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n--extra-index https://pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n-ihttps://pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0 --hash=sha256:aa --index-url=https://pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "a==1\n--index-url=https://pypi.org/simple/\n--editable ./x\n-e .\n-c c.txt\n", "a 1", 3, nil},
		{"requirements.txt", "\ufeff--extra-index-url https://pypi.acme.test/simple\nacme-secret==1.0\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n--extra-index-url https://pypi.acme.test/simple \\\n", "", 0, ErrOtherSource},
		{"requirements.txt", "acme-secret==1.0\n# see the index \\\n--extra-index-url https://pypi.acme.test/simple\n", "", 0, ErrOtherSource},
		{"requirements.txt", "a==1\nb==2 \\\n", "a 1; b 2", 0, nil},
		{"requirements.txt", "a==1 \\\n# c\nb==2\n", "a 1; b 2", 0, nil},
		{"requirements.txt", "a==1\n-f https://files.acme.test/\n", "", 0, ErrOtherSource},
		{"requirements.txt", "a==1\n--find-links=https://files.acme.test/\n", "", 0, ErrOtherSource},
		// An entry with a key that is not read gives its proof to nobody.
		{"pnpm-lock.yaml", "lockfileVersion: '9.0'\n\npackages:\n\n  nokey:\n    resolution: {integrity: sha512-x}\n  b@1.0.0:\n    engines: {node: '>=1'}\n", "", 2, nil},
		{"go.mod", "module git.acme.test/team/app\n\nrequire a.test/b v1.0.0\n", "a.test/b 1.0.0", 0, nil},
	} {
		got, left, err := parse(t, c.file, c.body)
		if c.err != nil {
			if !errors.Is(err, c.err) || got != "" && !errors.Is(err, ErrForm) {
				t.Errorf("%s: %q %v, want %v", c.file, got, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want || left != c.left {
			t.Errorf("%s: %q, %d left out, %v; want %q, %d", c.file, got, left, err, c.want, c.left)
		}
	}
}

func TestAFormatThatIsNotReadIsNamed(t *testing.T) {
	a := Run(Task{Files: []File{{Name: "Gemfile.lock", Path: "unused"}}})
	if len(a.Files) != 1 || a.Files[0].Why != ErrNotYet.Error() {
		t.Fatalf("%+v", a)
	}
}

func TestRunChoosesFilesAndLimits(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, fmt.Sprintf("%d", len(body))+name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	npm := write("npm", `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":"1.0.0","resolved":"https://registry.npmjs.org/a.tgz"}}}`)
	yarn := write("yarn", "b@^1:\n  version \"1.0.0\"\n  resolved \"https://registry.yarnpkg.com/b.tgz\"\n")
	mod := write("mod", "module x.test/y\nrequire a.test/b v1.0.0\n")
	// The app folder's files, one for each ecosystem; the root's are not looked at.
	a := Run(Task{Files: []File{{Name: "yarn.lock", Path: yarn}, {Name: "package-lock.json", Path: npm}, {Name: "go.mod", Root: true, Path: mod}}})
	if a.WholeRepo || len(a.Files) != 1 || a.Files[0].Name != "package-lock.json" || len(a.Packages) != 1 {
		t.Fatalf("%+v", a)
	}
	a = Run(Task{Files: []File{{Name: "go.mod", Root: true, Path: mod}, {Name: "yarn.lock", Root: true, Why: "too large"}}})
	if !a.WholeRepo || len(a.Files) != 2 || a.Files[0].Why != "too large" || len(a.Packages) != 1 {
		t.Fatalf("%+v", a)
	}
	var big strings.Builder
	big.WriteString("module x.test/y\nrequire (\n")
	for i := range MaxPackages + 1 {
		fmt.Fprintf(&big, "a.test/b%d v1.0.0\n", i)
	}
	big.WriteString(")\n")
	a = Run(Task{Files: []File{{Name: "go.mod", Path: write("big", big.String())}}})
	if a.Files[0].Why != ErrTooMany.Error() || len(a.Packages) != 0 {
		t.Fatalf("%+v", a.Files)
	}
}

// Nothing that leaves a reader holds an address, whatever the file says.
func FuzzNothingSentHoldsAnAddress(f *testing.F) {
	f.Add("package-lock.json", `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":"https://u:p@h/x"}}}`)
	f.Add("yarn.lock", "\"a@https://u:p@h\":\n  version \"git@h:x\"\n")
	f.Add("go.mod", "module a.test/m\nrequire u:p@h.test/x v1\n")
	f.Add("requirements.txt", "a==https://h\nb @ https://u:p@h/b.whl\n")
	f.Add("Cargo.lock", "[[package]]\nname = \"a@b\"\nversion = \"://\"\n")
	f.Fuzz(func(t *testing.T, file, body string) {
		if !slices.Contains(Names, file) {
			return
		}
		got, err := Parse(file, strings.NewReader(body), "")
		if err != nil {
			return
		}
		for _, p := range got.list {
			name := strings.TrimPrefix(p.Name, "@")
			if strings.ContainsAny(name+p.Version, "@: ") || strings.Contains(p.Version, "/") {
				t.Errorf("%s: %q %q", file, p.Name, p.Version)
			}
		}
	})
}

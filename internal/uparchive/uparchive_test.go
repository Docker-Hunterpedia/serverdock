package uparchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

const canary = "CANARY-do-not-send-7f3a"

// tree makes a folder: a value "-> x" is a link to x, a name ending in "/" a folder.
func tree(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch to, link := strings.CutPrefix(body, "-> "); {
		case strings.HasSuffix(name, "/"):
			err = os.MkdirAll(p, 0o755)
		case link:
			err = os.Symlink(to, p)
		default:
			err = os.WriteFile(p, []byte(body), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// unpack reads an archive back and fails for anything the server would refuse.
func unpack(t testing.TB, b []byte, env bool) map[string]string {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(z)
	out, links, folders := map[string]string{}, map[string]bool{}, map[string]bool{".": true}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name != path.Clean(name) || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || !utf8.ValidString(name) {
			t.Fatalf("entry %q", h.Name)
		}
		if _, dup := out[name]; dup {
			t.Fatalf("twice: %q", name)
		}
		if !folders[path.Dir(name)] {
			t.Fatalf("%q before its folder, or below a link or a file", name)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Mode&^0o777 != 0 {
			t.Fatalf("%q: %+v", name, h)
		}
		for _, part := range strings.Split(name, "/") {
			if strings.EqualFold(part, ".git") || !env && envFile(part) {
				t.Fatalf("packed %q", name)
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			folders[name], out[name] = true, "/"
		case tar.TypeReg:
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			out[name] = string(data)
		case tar.TypeSymlink:
			links[name], out[name] = true, "-> "+h.Linkname
		default:
			t.Fatalf("%q: type %c", name, h.Typeflag)
		}
	}
	for name := range links {
		target := strings.TrimPrefix(out[name], "-> ")
		if path.IsAbs(target) {
			t.Fatalf("absolute link %q", name)
		}
		at := path.Dir(name)
		for part := range strings.SplitSeq(target, "/") {
			if part == ".." && at == "." {
				t.Fatalf("link %q leaves: %q", name, target)
			}
			at = path.Join(at, part)
			if links[at] {
				t.Fatalf("link %q passes %q", name, at)
			}
		}
	}
	return out
}

func pack(t testing.TB, root string, opts Options) (map[string]string, Report, error) {
	t.Helper()
	var b bytes.Buffer
	r, err := Write(context.Background(), &b, root, opts)
	if err != nil {
		return nil, r, err
	}
	if r.Packed != int64(b.Len()) {
		t.Fatalf("packed %d, wrote %d", r.Packed, b.Len())
	}
	return unpack(t, b.Bytes(), opts.IncludeEnv), r, nil
}

func names(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestWhatIsPackedAndWhatStays(t *testing.T) {
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + canary
	root := tree(t, map[string]string{
		"Dockerfile": "FROM scratch", "app/main.go": "package main", "empty/": "",
		"app/current": "-> main.go", "up": "-> app/../Dockerfile", "dangling": "-> nothing",
		".env": canary, ".env.local": canary, "app/.ENV": canary, ".env.example": "A=", ".env.local.sample": "B=",
		".git/config": canary, "sub/.git": canary,
		"id_rsa": key, "id_ed25519.pub": "ssh-ed25519 AAAA", ".ssh/x": canary, ".aws/credentials": canary,
		"tls/server.key": canary, "tls/both.pem": key, "c.p12": canary, "a.pfx": canary, "a.jks": canary, "a.keystore": canary, "a.ppk": canary,
		".envrc": canary, ".env-prod": canary, ".env_ci": canary, "prod.env": canary, ".env~": canary, ".env.bak": canary,
		"id_rsa.bak": canary, "id_rsa.old": canary, "id_rsa~": canary, "id_ed25519.orig": canary,
		".npmrc": canary, ".pypirc": canary, ".netrc": canary, ".git-credentials": canary, ".env.template": "C=",
		".dockerignore":  "node_modules\n**/*.log\nDockerfile\nbuild\n!build/keep.txt\n.dockerignore\n",
		"node_modules/a": canary, "app/x.log": canary, "build/out.bin": canary, "build/keep.txt": "K",
	})
	if err := os.Chmod(filepath.Join(root, "app/main.go"), 0o4755); err != nil {
		t.Fatal(err)
	}
	got, r, err := pack(t, root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".dockerignore", ".env.example", ".env.local.sample", ".env.template", "Dockerfile", "app", "app/current", "app/main.go",
		"build", "build/keep.txt", "dangling", "empty", "id_ed25519.pub", "sub", "tls", "up"}
	if !slices.Equal(names(got), want) {
		t.Errorf("packed %q", names(got))
	}
	for name, body := range got {
		if strings.Contains(body, canary) {
			t.Errorf("%s holds the canary", name)
		}
	}
	reasons := map[string]string{}
	for _, l := range append(slices.Clone(r.Secrets), r.LeftOut...) {
		reasons[l.Path] = l.Reason
	}
	for p, why := range map[string]string{".env": ReasonEnv, "app/.ENV": ReasonEnv, ".git": ReasonGit, "sub/.git": ReasonGit,
		"id_rsa": ReasonSecret, "tls/server.key": ReasonSecret, "tls/both.pem": ReasonSecret, ".ssh": ReasonSecret, ".aws": ReasonSecret, "c.p12": ReasonSecret,
		"a.pfx": ReasonSecret, "a.jks": ReasonSecret, "a.keystore": ReasonSecret, "a.ppk": ReasonSecret, "id_rsa.bak": ReasonSecret, "id_rsa~": ReasonSecret,
		".npmrc": ReasonSecret, ".pypirc": ReasonSecret, ".netrc": ReasonSecret, ".git-credentials": ReasonSecret,
		".envrc": ReasonEnv, ".env-prod": ReasonEnv, "prod.env": ReasonEnv, ".env~": ReasonEnv,
		"node_modules": ReasonIgnored, "app/x.log": ReasonIgnored, "build/out.bin": ReasonIgnored} {
		if reasons[p] != why {
			t.Errorf("%s: left out for %q, want %q", p, reasons[p], why)
		}
	}
	if r.Files != 8 || r.Links != 3 {
		t.Errorf("%+v", r)
	}
	with, _, err := pack(t, root, Options{IncludeEnv: true})
	if err != nil || with[".env"] != canary || with["id_rsa"] != "" || with[".git"] != "" {
		t.Errorf("with .env: %v %q", err, names(with))
	}
	// A Dockerfile below an ignored folder goes too.
	got, _, err = pack(t, tree(t, map[string]string{".dockerignore": "docker", "docker/Dockerfile": "FROM x", "docker/other": "o"}), Options{Dockerfile: "docker/Dockerfile"})
	if err != nil || !slices.Equal(names(got), []string{".dockerignore", "docker", "docker/Dockerfile"}) {
		t.Errorf("%v %q", err, names(got))
	}
}

func TestLinksThatStopTheWork(t *testing.T) {
	outside := tree(t, map[string]string{"secret": canary})
	for name, files := range map[string]map[string]string{
		"absolute":             {"l": "-> " + filepath.Join(outside, "secret")},
		"absolute inside":      {"l": "-> /etc/passwd"},
		"leaves":               {"l": "-> ../x"},
		"leaves from a folder": {"d/l": "-> ../../x"},
		"leaves and returns":   {"l": "-> ../" + "x/y"},
		"through a link":       {"d/f": "x", "a": "-> d", "l": "-> a/f"},
		"to a link":            {"f": "x", "a": "-> f", "l": "-> a"},
		"dots after a link":    {"d/e/": "", "a": "-> d/e", "l": "-> a/../../x"},
	} {
		_, _, err := pack(t, tree(t, files), Options{})
		if err == nil || !strings.Contains(err.Error(), "link") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Left out, a bad link stops nothing.
	if _, _, err := pack(t, tree(t, map[string]string{"l": "-> /etc", ".dockerignore": "l"}), Options{}); err != nil {
		t.Error(err)
	}
}

func TestOtherThingsThatStopTheWork(t *testing.T) {
	fifo := tree(t, map[string]string{"a": "x"})
	if err := syscall.Mkfifo(filepath.Join(fifo, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	badName := tree(t, map[string]string{"a\xff": "x"})
	linkedIgnore := tree(t, map[string]string{".dockerignore": "-> real", "real": "a"})
	badPattern := tree(t, map[string]string{".dockerignore": "[" + canary})
	big := tree(t, map[string]string{"a": strings.Repeat("x", 100), "b": strings.Repeat("y", 100)})
	for name, c := range map[string]struct {
		root string
		opts Options
		want string
	}{
		"fifo":             {fifo, Options{}, "not a file"},
		"not UTF-8":        {badName, Options{}, "not UTF-8"},
		"linked ignore":    {linkedIgnore, Options{}, "plain file"},
		"bad pattern":      {badPattern, Options{}, "pattern"},
		"unpacked":         {big, Options{Unpacked: 150}, "files are over"},
		"packed":           {big, Options{Packed: 40}, "larger than allowed"},
		"entries":          {big, Options{Entries: 1}, "more than 1 "},
		"no such folder":   {filepath.Join(big, "no"), Options{}, "cannot be opened"},
		"a file as folder": {filepath.Join(big, "a"), Options{}, ""},
	} {
		_, _, err := pack(t, c.root, c.opts)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), canary) {
			t.Errorf("%s: the error holds content: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Write(ctx, io.Discard, big, Options{}); err != context.Canceled {
		t.Error(err)
	}
}

// Whatever the names, link targets and patterns are, what comes out is safe to unpack and
// nothing from outside is in it.
func FuzzWrite(f *testing.F) {
	f.Add("a", "d/l", "../a", "d\n!d/l")
	f.Add("d/e/f", "x", "d/../..", "**")
	f.Add(".env", "l", ".env", "!.env")
	f.Add("k.pem", "s", "s", "[a")
	f.Fuzz(func(t *testing.T, file, link, target, ignore string) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "secret"), []byte(canary), 0o600); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(outside, "root")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		r, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		// What the file system refuses is simply not made.
		for _, n := range []string{file, link} {
			if fs.ValidPath(n) && n != "." {
				_ = r.MkdirAll(path.Dir(n), 0o755)
			}
		}
		_ = r.WriteFile(file, []byte("content"), 0o644)
		_ = r.Symlink(target, link)
		_ = r.Symlink("../secret", "out")
		_ = r.WriteFile(".dockerignore", []byte("out\n"+ignore), 0o644)
		got, _, err := pack(t, root, Options{Entries: 100})
		if err != nil {
			if strings.Contains(err.Error(), canary) {
				t.Fatal(err)
			}
			return
		}
		for name, body := range got {
			if strings.Contains(body, canary) {
				t.Fatalf("%q holds what stands outside", name)
			}
		}
	})
}

func put(t *testing.T, opts Options, files map[string]string) ([]string, Report) {
	t.Helper()
	got, r, err := pack(t, tree(t, files), opts)
	if err != nil {
		t.Fatal(err)
	}
	return names(got), r
}

// What the matcher keeps under an ignored folder is sent, wherever the "!" pattern has its
// wildcard.
func TestReincludedByAWildcard(t *testing.T) {
	for _, pattern := range []string{"!**/package.json", "!apps/*/package.json", "!a*/web/package.json", "!apps/web/p?ckage.json", "!apps/web/[p]ackage.json"} {
		got, _ := put(t, Options{}, map[string]string{".dockerignore": "*\n" + pattern, "apps/web/package.json": "{}", "apps/web/x.js": "x"})
		if !slices.Equal(got, []string{".dockerignore", "apps", "apps/web", "apps/web/package.json"}) {
			t.Errorf("%s: %q", pattern, got)
		}
	}
}

// The ignore file beside the Dockerfile wins, as in BuildKit.
func TestTheDockerfilesOwnIgnoreFile(t *testing.T) {
	for _, dockerfile := range []string{"Dockerfile", "docker/Dockerfile.prod"} {
		got, _ := put(t, Options{Dockerfile: dockerfile}, map[string]string{".dockerignore": "a", dockerfile + ".dockerignore": "b", dockerfile: "FROM x", "a": "1", "b": "2"})
		if !slices.Contains(got, "a") || slices.Contains(got, "b") || !slices.Contains(got, dockerfile+".dockerignore") || !slices.Contains(got, ".dockerignore") {
			t.Errorf("%s: %q", dockerfile, got)
		}
	}
}

func TestTheConfigFileAlwaysGoes(t *testing.T) {
	for _, config := range []string{"", "deploy/app.toml"} {
		name := config
		if name == "" {
			name = "serverdock.toml"
		}
		got, _ := put(t, Options{Config: config}, map[string]string{".dockerignore": "*.toml\ndeploy", name: "version=1"})
		if !slices.Contains(got, name) {
			t.Errorf("%q: %q", config, got)
		}
	}
}

// A link that stays inside is not opened in the place of a file or a folder: a swap during
// the walk would send another file under this name.
func TestOpenFollowsNoLink(t *testing.T) {
	root, err := os.OpenRoot(tree(t, map[string]string{".env": canary, "d/f": "x", "l": "-> .env", "ld": "-> d"}))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := &packer{root: root}
	for name, dir := range map[string]bool{"l": false, "ld": true} {
		if f, _, err := p.open(name, dir); err == nil {
			_ = f.Close()
			t.Errorf("%s was followed", name)
		}
	}
}

type brokenWriter struct{ n int }

var errGone = errors.New("connection lost")

func (w *brokenWriter) Write(p []byte) (int, error) {
	if w.n += len(p); w.n > 1<<16 {
		return 0, errGone
	}
	return len(p), nil
}

func TestALostConnectionSaysSo(t *testing.T) {
	noise := make([]byte, 4<<20)
	_, _ = rand.Read(noise)
	_, err := Write(context.Background(), &brokenWriter{}, tree(t, map[string]string{"big": string(noise)}), Options{})
	if !errors.Is(err, errGone) || strings.Contains(err.Error(), "changed") {
		t.Error(err)
	}
}

// What stayed behind as secret is all named, and can be asked for by name.
func TestIncludeAndTheListOfSecrets(t *testing.T) {
	files := map[string]string{"ca.pem": "c", "tls/b.pem": "b", ".ssh/config": "c", ".ssh/id_rsa": canary, ".npmrc": "r", ".git/x": canary, ".dockerignore": "*.log"}
	for i := range 150 {
		files[fmt.Sprintf("%03d.log", i)] = "l"
	}
	_, r := put(t, Options{}, files)
	var secrets []string
	for _, l := range r.Secrets {
		secrets = append(secrets, l.Path)
	}
	if !slices.Equal(secrets, []string{".npmrc", ".ssh", "ca.pem", "tls/b.pem"}) || len(r.LeftOut) != maxLeftOut || r.More != 51 {
		t.Errorf("%q, %d, %d", secrets, len(r.LeftOut), r.More)
	}
	got, _ := put(t, Options{Include: []string{"./ca.pem", ".ssh/config", ".git/x"}}, files)
	for name, want := range map[string]bool{"ca.pem": true, ".ssh/config": true, ".ssh/id_rsa": false, "tls/b.pem": false, ".git/x": false, ".npmrc": false} {
		if slices.Contains(got, name) != want {
			t.Errorf("%s: sent %v", name, !want)
		}
	}
}

func TestLeftOutPathsAreSafeToPrint(t *testing.T) {
	_, r := put(t, Options{}, map[string]string{"a\x1b[2J\u202e.pem": "x"})
	if len(r.Secrets) != 1 || strings.ContainsAny(r.Secrets[0].Path, "\x1b\u202e") {
		t.Errorf("%q", r.Secrets)
	}
}

func TestTooManyPatterns(t *testing.T) {
	if _, _, err := pack(t, tree(t, map[string]string{".dockerignore": strings.Repeat("a*b\n", maxPatterns+1)}), Options{}); err == nil || !strings.Contains(err.Error(), "patterns") {
		t.Error(err)
	}
}

// The most patterns there can be, over many files, is still quick.
func BenchmarkMostPatterns(b *testing.B) {
	files := map[string]string{}
	var ignore strings.Builder
	for i := range maxPatterns {
		fmt.Fprintf(&ignore, "**/*x%d*\n", i)
	}
	files[".dockerignore"] = ignore.String()
	for i := range 2000 {
		files[fmt.Sprintf("d%d/f%d", i%20, i)] = ""
	}
	root := tree(b, files)
	for b.Loop() {
		if _, err := Write(context.Background(), io.Discard, root, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

// A folder that is included covers the secret names in it, and they are named.
func TestIncludeAFolder(t *testing.T) {
	files := map[string]string{"certs/rds-ca.pem": "c", "certs/deep/x.key": "e", "certs/.git/x": canary, "certs/readme": "r", ".ssh/config": "c", "other.pem": "o"}
	got, r := put(t, Options{Include: []string{"certs/", ".ssh"}}, files)
	want := []string{".ssh", ".ssh/config", "certs", "certs/deep", "certs/deep/x.key", "certs/rds-ca.pem", "certs/readme"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if !slices.Equal(r.Included, []string{".ssh/config", "certs/deep/x.key", "certs/rds-ca.pem"}) {
		t.Errorf("%q", r.Included)
	}
}

func TestAnIncludeThatNamesNothing(t *testing.T) {
	root := tree(t, map[string]string{"certs/a.pem": "a"})
	for _, n := range []string{"cert", "certs/b.pem", ".", "..", "/etc"} {
		var b bytes.Buffer
		if _, err := Write(context.Background(), &b, root, Options{Include: []string{n}}); err == nil || !strings.Contains(err.Error(), n) || b.Len() > 0 {
			t.Errorf("%s: %v", n, err)
		}
	}
}

// Names that keys and sign-ins have stay behind; those that only sometimes hold one go,
// and are said.
func TestMoreSecretNames(t *testing.T) {
	stay := []string{"id_rsa_prod", "id_ed25519_github", "id_ecdsa.backup", "AuthKey.p8", "server.key.pem.1", "vault.kdbx",
		".docker/config.json", ".dockercfg", ".kube/config", "kubeconfig", ".pgpass", ".my.cnf", ".htpasswd", ".vault-token",
		".config/gh/hosts.yml", "infra/terraform.tfstate", "infra/terraform.tfstate.backup", "prod.tfvars", "a.tfvars.json",
		"credentials.json", "service-account.json", ".envrc.local",
		".cargo/credentials", "home/.cargo/credentials.toml", ".config/gcloud/legacy/tokens", ".azure/accessTokens", ".terraformrc", ".s3cfg", "application_default_credentials.json"}
	maybe := []string{".yarnrc.yml", "auth.json", "config/secrets.yml"}
	plain := []string{"id_rsa_prod.pub", ".docker/nginx.conf", "config.json", "hosts.yml", "release.v1.2", "main.go", "terraform.tf",
		".cargo/config.toml", "docs/credentials", "gcloud/setup.sh"}
	dir := t.TempDir()
	for _, name := range append(append(append([]string{}, stay...), maybe...), plain...) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := Write(context.Background(), io.Discard, dir, Options{List: true})
	if err != nil {
		t.Fatal(err)
	}
	sent := slices.Sorted(slices.Values(rep.Names))
	want := slices.Sorted(slices.Values(append(append([]string{}, maybe...), plain...)))
	if !slices.Equal(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
	if got := slices.Sorted(slices.Values(rep.Maybe)); !slices.Equal(got, slices.Sorted(slices.Values(maybe))) {
		t.Errorf("said may hold a secret: %v", got)
	}
}

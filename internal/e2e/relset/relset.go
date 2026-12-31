// Package relset builds the local release directory the install end-to-end job installs from
// (plan 0009 step 11): several releases of this tree, built with the test-only tag, a manifest for each,
// signed with a throwaway key made here, and an install.sh stamped with that key. Nothing here is linked
// into the serverdock binary, nothing is committed, and no key made here is a release key: the keys live
// only in the output directory of one job (retention one day). Standard library plus internal/release.
//
// How the code lets a test key be trusted: a binary built with -tags releasetestkeys reads the PEM file named
// by SERVERDOCK_RELEASE_TEST_KEYS, or else /etc/serverdock-e2e/test-keys.pem (internal/release/keys_testkeys.go).
// A release build has neither. install.sh is stamped with the same key by release.StampInstaller.
package relset

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The versions of the set. OLD is this tree as it is; every other release adds migrations after the last
// one the tree has (found by counting internal/store/migrations), through `go build -overlay`, so no file of
// the tree changes and no production code is touched.
const (
	Old       = "0.1.0" // this tree, floor 0.1.0
	New       = "0.2.0" // + one migration (the schema moves up by one)
	Slow      = "0.2.1" // + that migration + one that waits 150 s (past TimeoutStartSec=120s, under the 10 minute cap)
	Cap       = "0.2.2" // + that migration + one that never ends (the cap is reached: exit 78)
	Bad       = "0.2.3" // + that migration + one that fails at once (a refusal: exit 78)
	Sick      = "0.2.4" // + the migration; it never passes its health check, so its trial fails
	HighFloor = "0.2.5" // the same as New, with its security floor at its own version (0.2.5): going back to New is below it
)

// Release is one version of the set.
type Release struct {
	Version    string      `json:"version"`
	Floor      string      `json:"floor"`
	Migrations []Migration `json:"-"`
	// Schema is the number of the last migration this release carries.
	Schema int `json:"schema"`
	// Edits change source lines of this release only (through -overlay).
	Edits []Edit `json:"-"`
}

// Edit replaces one line, found exactly once, of a source file.
type Edit struct{ File, Old, New string }

// Migration is one extra migration file of a release.
type Migration struct{ Suffix, SQL string }

// Set is what Build wrote.
type Set struct {
	Dir      string    `json:"dir"`
	Arch     string    `json:"arch"`
	Base     int       `json:"base_schema"` // the migrations the tree has: OLD's schema
	Releases []Release `json:"releases"`
}

// File names under Dir.
const (
	SiteDir     = "site"               // site/download/v<version>/<artifact>
	KeysDir     = "keys"               // test-keys.pem (public, current then next), signing.key (private, current)
	TestKeys    = "keys/test-keys.pem" // what the test build trusts
	SigningKey  = "keys/signing.key"   // the throwaway private key (PKCS8 PEM, 0600)
	SetFile     = "set.json"           // the Set, for the tests
	TestAppDir  = "testapp"            // the test app's Dockerfile, for the job that builds its image
	artifactDoc = "docker.asc"         // a placeholder: no scenario installs Docker from it
	migDir      = "internal/store/migrations"
)

// Releases is the list Build makes, given the schema the tree is at.
func Releases(base int) []Release {
	marker := Migration{"e2e_marker", "CREATE TABLE e2e_marker (id INTEGER PRIMARY KEY, note TEXT NOT NULL) STRICT;\nINSERT INTO e2e_marker (note) VALUES ('e2e');\n"}
	slow := Migration{"e2e_slow", "SELECT e2e_sleep(150000);\n"}
	endless := Migration{"e2e_endless", "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT max(x) FROM c;\n"}
	bad := Migration{"e2e_bad", "INSERT INTO e2e_table_that_does_not_exist (id) VALUES (1);\n"}
	return []Release{
		{Version: Old, Floor: "0.1.0", Schema: base},
		{Version: New, Floor: "0.1.0", Migrations: []Migration{marker}, Schema: base + 1},
		{Version: Slow, Floor: "0.1.0", Migrations: []Migration{marker, slow}, Schema: base + 2},
		{Version: Cap, Floor: "0.1.0", Migrations: []Migration{marker, endless}, Schema: base + 2},
		{Version: Bad, Floor: "0.1.0", Migrations: []Migration{marker, bad}, Schema: base + 2},
		{Version: Sick, Floor: "0.1.0", Migrations: []Migration{marker}, Schema: base + 1, Edits: []Edit{{File: "cmd/serverdock/readiness.go",
			Old: `hooks.event("db-ping")`, New: `return errors.New("e2e: this build never passes its health check")`}}},
		{Version: HighFloor, Floor: "0.2.5", Migrations: []Migration{marker}, Schema: base + 1},
	}
}

// Options says where the tree is and where to write.
type Options struct {
	Repo string // the repository root (go.mod)
	Out  string // a new, empty or missing directory
	Log  io.Writer
	// Only lists the versions to build; empty means all.
	Only []string
	// SPA embeds the dashboard, built anew for each version (it needs npm and web/node_modules), for
	// the scenario a person watches in a browser.
	SPA bool
}

func (o Options) logf(format string, a ...any) {
	if o.Log != nil {
		fmt.Fprintf(o.Log, format+"\n", a...)
	}
}

// Build makes the whole set. It builds only the architecture it runs on and writes a marker file for the other
// (a manifest lists both, and nothing downloads the other one).
func Build(o Options) (*Set, error) {
	repo, err := filepath.Abs(o.Repo)
	if err != nil {
		return nil, err
	}
	out, err := filepath.Abs(o.Out)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(repo, "go.mod")); err != nil {
		return nil, fmt.Errorf("relset: %s is not the repository root: %w", repo, err)
	}
	ents, err := os.ReadDir(filepath.Join(repo, migDir))
	if err != nil {
		return nil, err
	}
	base := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sql") {
			base++
		}
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return nil, fmt.Errorf("relset: unsupported architecture %s", arch)
	}
	if err := os.MkdirAll(filepath.Join(out, KeysDir), 0o700); err != nil {
		return nil, err
	}
	cur, curPEM, err := newKey()
	if err != nil {
		return nil, err
	}
	_, nextPEM, err := newKey()
	if err != nil {
		return nil, err
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(cur)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, SigningKey), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, TestKeys), append(append([]byte{}, curPEM...), nextPEM...), 0o644); err != nil {
		return nil, err
	}
	script, err := os.ReadFile(filepath.Join(repo, "build", "install.sh"))
	if err != nil {
		return nil, err
	}
	set := &Set{Dir: out, Arch: arch, Base: base}
	want := map[string]bool{}
	for _, v := range o.Only {
		want[v] = true
	}
	for _, r := range Releases(base) {
		if len(want) > 0 && !want[r.Version] {
			continue
		}
		o.logf("relset: building %s (floor %s, schema %d)", r.Version, r.Floor, r.Schema)
		dir := filepath.Join(out, SiteDir, "download", "v"+r.Version)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if o.SPA {
			// As in a release, the two versions' pages have other file names.
			web := exec.Command("npm", "run", "build")
			web.Dir = filepath.Join(repo, "web")
			web.Env = append(os.Environ(), "SD_WEB_VERSION=e2e-"+r.Version)
			if b, err := web.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("relset: the dashboard of %s: %v\n%s", r.Version, err, b)
			}
		}
		if err := buildBinary(repo, filepath.Join(dir, "serverdock-linux-"+arch), r, base, o.SPA); err != nil {
			return nil, err
		}
		other := "arm64"
		if arch == "arm64" {
			other = "amd64"
		}
		if err := os.WriteFile(filepath.Join(dir, "serverdock-linux-"+other), []byte("e2e: no build for "+other+" in this set\n"), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, artifactDoc), []byte("e2e: not a real Docker key\n"), 0o644); err != nil {
			return nil, err
		}
		stamped, err := release.StampInstaller(script, curPEM, nextPEM, r.Floor)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "install.sh"), stamped, 0o755); err != nil {
			return nil, err
		}
		mf, err := release.Generate(r.Version, r.Floor, dir)
		if err != nil {
			return nil, err
		}
		if _, err := release.ParseManifest(mf); err != nil {
			return nil, fmt.Errorf("relset: the manifest of %s does not parse: %w", r.Version, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "serverdock-release.txt"), mf, 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "serverdock-release.txt.sig"), Sign(cur, mf), 0o644); err != nil {
			return nil, err
		}
		set.Releases = append(set.Releases, r)
	}
	// The test app (a Dockerfile and one script): the job builds its image from this copy.
	if err := copyTree(filepath.Join(repo, "internal", "agent", "dockerapi", "testdata", "app"), filepath.Join(out, TestAppDir)); err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(set, "", "  ")
	if err := os.WriteFile(filepath.Join(out, SetFile), append(b, '\n'), 0o644); err != nil {
		return nil, err
	}
	return set, nil
}

func newKey() (*ecdsa.PrivateKey, []byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	return k, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// Sign is the DER signature over the SHA-256 of the manifest, as `openssl dgst -sha256 -sign` makes it.
func Sign(k *ecdsa.PrivateKey, manifest []byte) []byte {
	h := sha256.Sum256(manifest)
	sig, err := ecdsa.SignASN1(rand.Reader, k, h[:])
	if err != nil {
		panic(err) // only a broken random source
	}
	return sig
}

// LoadSigningKey reads keys/signing.key of a set directory.
func LoadSigningKey(dir string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(filepath.Join(dir, SigningKey))
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("relset: no PEM block in the signing key")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("relset: the signing key is not ECDSA")
	}
	return ec, nil
}

// LoadSet reads set.json of a built directory.
func LoadSet(dir string) (*Set, error) {
	b, err := os.ReadFile(filepath.Join(dir, SetFile))
	if err != nil {
		return nil, err
	}
	var s Set
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	s.Dir = dir
	return &s, nil
}

// Find returns the release of a version.
func (s *Set) Find(version string) (Release, bool) {
	for _, r := range s.Releases {
		if r.Version == version {
			return r, true
		}
	}
	return Release{}, false
}

// ArtifactDir is where the files of one version are.
func (s *Set) ArtifactDir(version string) string {
	return filepath.Join(s.Dir, SiteDir, "download", "v"+version)
}

// buildBinary builds the test-tagged server of one release. The extra migrations are added with -overlay, so the
// tree is not touched. The build is static (CGO off), trimmed, with the version and floor stamped as release.mk does.
func buildBinary(repo, dst string, r Release, base int, spa bool) error {
	tmp, err := os.MkdirTemp("", "relset-overlay-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	replace := map[string]string{}
	for i, m := range r.Migrations {
		name := fmt.Sprintf("%04d_%s.sql", base+1+i, m.Suffix)
		src := filepath.Join(tmp, name)
		if err := os.WriteFile(src, []byte(m.SQL), 0o644); err != nil {
			return err
		}
		replace[filepath.Join(repo, migDir, name)] = src
	}
	tags := "releasetestkeys,nobadger,nomysql,nopgx"
	if spa {
		tags += ",spa"
	}
	args := []string{"build", "-trimpath", "-tags", tags,
		"-ldflags", fmt.Sprintf("-s -w -X main.version=%s -X main.floor=%s -X main.testNoSelfUpdate=1", r.Version, r.Floor), "-o", dst}
	for i, e := range r.Edits {
		path := filepath.Join(repo, filepath.FromSlash(e.File))
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Count(string(b), e.Old) != 1 {
			return fmt.Errorf("relset: %s must hold %q once", e.File, e.Old)
		}
		src := filepath.Join(tmp, fmt.Sprintf("edit%d.go", i))
		if err := os.WriteFile(src, []byte(strings.Replace(string(b), e.Old, e.New, 1)), 0o644); err != nil {
			return err
		}
		replace[path] = src
	}
	if len(replace) > 0 {
		ov, _ := json.Marshal(map[string]map[string]string{"Replace": replace})
		ovPath := filepath.Join(tmp, "overlay.json")
		if err := os.WriteFile(ovPath, ov, 0o600); err != nil {
			return err
		}
		args = append(args, "-overlay", ovPath)
	}
	args = append(args, "./cmd/serverdock")
	cmd := exec.Command("go", args...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("relset: go build %s: %v\n%s", r.Version, err, b)
	}
	return nil
}

func copyTree(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ArtifactSHA is the SHA-256 (hex) of this architecture's binary of a version, as its manifest lists it.
func (s *Set) ArtifactSHA(version string) string {
	b, err := os.ReadFile(filepath.Join(s.ArtifactDir(version), "serverdock-linux-"+s.Arch))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum)
}

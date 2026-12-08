package relset

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func repo(t *testing.T) string {
	t.Helper()
	r, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The set is what the install job relies on: a manifest the test key signs, an install.sh stamped with that key, a
// binary of the stamped version with the schema the release says, and a server that can serve a changed file.
func TestSetIsSignedStampedAndServed(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two binaries")
	}
	out := t.TempDir()
	set, err := Build(Options{Repo: repo(t), Out: out, Only: []string{Old, New}})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Releases) != 2 || set.Base < 6 {
		t.Fatalf("set: %+v", set)
	}
	pemBytes, err := os.ReadFile(filepath.Join(out, TestKeys))
	if err != nil {
		t.Fatal(err)
	}
	const endMark = "-----END PUBLIC KEY-----\n"
	first := bytes.Index(pemBytes, []byte(endMark)) + len(endMark)
	cur, next := pemBytes[:first], pemBytes[first:]
	ks, err := release.NewKeySet(cur, next)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range set.Releases {
		dir := set.ArtifactDir(r.Version)
		mf, _ := os.ReadFile(filepath.Join(dir, "serverdock-release.txt"))
		sig, _ := os.ReadFile(filepath.Join(dir, "serverdock-release.txt.sig"))
		m, _, err := release.Check(mf, sig, ks)
		if err != nil || m.Version != r.Version || m.Floor != r.Floor {
			t.Fatalf("%s: %v %+v", r.Version, err, m)
		}
		// The stamped script holds this key and this floor, nothing is left to fill.
		sc, _ := os.ReadFile(filepath.Join(dir, "install.sh"))
		if !bytes.Contains(sc, []byte("SD_FLOOR='"+r.Floor+"'")) || bytes.Contains(sc, []byte("@@")) {
			t.Errorf("%s: install.sh is not stamped", r.Version)
		}
		if body := strings.TrimSpace(string(cur[len("-----BEGIN PUBLIC KEY-----"):bytes.Index(cur, []byte("-----END"))])); !bytes.Contains(sc, []byte(body)) {
			t.Errorf("%s: install.sh does not hold the test key", r.Version)
		}
		// The binary is the stamped version, with the schema this release carries.
		cmd := exec.Command(filepath.Join(dir, "serverdock-linux-"+set.Arch), "version", "--json")
		b, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Version string
			Floor   string
			Schema  int
		}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		if v.Version != r.Version || v.Floor != r.Floor || v.Schema != r.Schema {
			t.Errorf("%s: the binary says %+v, want schema %d", r.Version, v, r.Schema)
		}
	}
	if _, err := LoadSigningKey(out); err != nil {
		t.Fatal(err)
	}

	// Serving: the layout of a release, the latest alias, and a file changed on demand.
	srv, err := NewServer(set, New)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	get := func(p string) ([]byte, int) {
		resp, err := http.Get(srv.URL() + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return b, resp.StatusCode
	}
	want, _ := os.ReadFile(filepath.Join(set.ArtifactDir(New), "serverdock-release.txt"))
	if b, code := get("/latest/download/serverdock-release.txt"); code != 200 || !bytes.Equal(b, want) {
		t.Errorf("latest: %d", code)
	}
	if b, code := get("/download/v" + New + "/serverdock-release.txt"); code != 200 || !bytes.Equal(b, want) {
		t.Errorf("versioned: %d", code)
	}
	if _, code := get("/download/v" + New + "/../v" + Old + "/install.sh"); code == 200 {
		// path.Clean makes this a valid path to another version; that is allowed, only names with a slash are not.
		t.Log("cleaned path served")
	}
	if _, code := get("/download/v9.9.9/serverdock-release.txt"); code != 404 {
		t.Errorf("unknown version: %d", code)
	}
	srv.Tamper(New, "serverdock-release.txt", true)
	b, code := get("/latest/download/serverdock-release.txt")
	if code != 200 || len(b) != len(want) || bytes.Equal(b, want) {
		t.Errorf("tamper: %d, same length %v, differs %v", code, len(b) == len(want), !bytes.Equal(b, want))
	}
	if _, _, err := release.Check(b, mustRead(t, filepath.Join(set.ArtifactDir(New), "serverdock-release.txt.sig")), ks); err == nil {
		t.Error("the changed manifest still verifies")
	}
	srv.Tamper(New, "serverdock-release.txt", false)
	if b, _ := get("/latest/download/serverdock-release.txt"); !bytes.Equal(b, want) {
		t.Error("the file stays changed after Tamper(false)")
	}
	if len(srv.Hits()) < 4 {
		t.Errorf("hits: %v", srv.Hits())
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Every release the set lists has a schema that moves only by what its extra migrations add, and the six versions differ.
func TestReleasesListIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Releases(6) {
		if seen[r.Version] {
			t.Errorf("version %s listed twice", r.Version)
		}
		seen[r.Version] = true
		if r.Schema != 6+len(r.Migrations) {
			t.Errorf("%s: schema %d with %d extra migrations", r.Version, r.Schema, len(r.Migrations))
		}
		if c, err := release.CompareVersions(r.Floor, r.Version); err != nil || c > 0 {
			t.Errorf("%s: floor %s is above the version (%v)", r.Version, r.Floor, err)
		}
	}
}

//go:build integration

package build

// The read of lock files on the pinned BuildKit and a private repository (plan 0061, S2):
// missing files, the app's folder apart from the root, a link that leads out, a pinned
// commit.

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestRealReadRepoFiles(t *testing.T) {
	r := newC1Rig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req := r.req
	req.Repo = Repo{URL: "http://" + r.authority + "/repo.git"}
	req.Ref, req.Commit = "main", r.commit
	read := func(appDir string, names ...string) (map[string]string, error) {
		log := NewLogBuffer(req.Secrets())
		start := time.Now()
		files, err := r.b.filesFromGit(ctx, r.id, req, appDir, names, t.TempDir(), log)
		text, _ := log.Text()
		t.Logf("read took %s", time.Since(start))
		r.clean("the log of the read", []byte(text))
		got := map[string]string{}
		for _, f := range files {
			key := f.Name
			if f.Root {
				key = "root/" + key
			}
			got[key] = f.Why
			if f.Path != "" {
				b, rerr := os.ReadFile(f.Path)
				if rerr != nil {
					t.Fatal(rerr)
				}
				got[key] = string(b)
			}
		}
		if err != nil {
			t.Log(text)
		}
		return got, err
	}
	got, err := read("site", "index.html", "serverdock.toml", "missing.lock", "later.toml")
	if err != nil || got["index.html"] != "INDEX" || got["root/serverdock.toml"] != "FILE" || len(got) != 2 {
		t.Fatal(got, err)
	}
	// A link that leads out of the repository never gives the builder's own file.
	got, err = read("", "passwd.toml")
	if err == nil && got["root/passwd.toml"] != FileNotPlain && len(got) != 0 {
		t.Fatal("a link out of the repository was followed:", got)
	}
}

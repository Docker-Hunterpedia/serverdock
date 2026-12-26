//go:build integration

package build

// The read of serverdock.toml as the builder runs it, on the pinned BuildKit and a private
// repository (plan 0044, A3): the branch's commit is learned from the run, so that the build
// that follows can be pinned to it.

import (
	"context"
	"testing"
	"time"
)

func TestRealConfigRead(t *testing.T) {
	r := newC1Rig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req := r.req
	req.Repo = Repo{URL: "http://" + r.authority + "/repo.git"}
	for _, c := range []struct {
		ref, commit, path, want string
		found, fails            bool
	}{
		{ref: "main", path: "serverdock.toml", want: "NEWER", found: true},
		{ref: "main", commit: r.commit, path: "serverdock.toml", want: "FILE", found: true},
		{ref: "main", path: "missing.toml"},
		{ref: "main", path: "passwd.toml", fails: true},
		{ref: "main", path: "site", fails: true},
	} {
		req.Ref, req.Commit = c.ref, c.commit
		log := NewLogBuffer(req.Secrets())
		if c.commit == "" {
			log.WatchBranch(c.ref)
		}
		data, found, err := r.b.configFromGit(ctx, r.id, req, c.path, log, Settings{})
		text, _ := log.Text()
		r.clean("the log of the read", []byte(text))
		if (err != nil) != c.fails || found != c.found || string(data) != c.want {
			t.Errorf("%+v: %q %v %v\n%s", c, data, found, err, text)
		}
		if c.commit == "" && !c.fails {
			if got := log.Commit(); ValidCommit(got) != nil || got == r.commit {
				t.Errorf("%s: the branch's commit was not learned: %q\n%s", c.path, got, text)
			}
		}
	}
}

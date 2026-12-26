//go:build integration && testhooks

package build

// Previews against the real, pinned BuildKit (plan 0045, C5): the caches are apart, the
// source is fetched in a run of its own so that the build has no git token, and a RUN step
// has the builder's OOM score. The repository is served from this machine. CI runs it by
// name.
//
//	go test -tags integration,testhooks -run RealPreview ./internal/build

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// imageFile is the content of one file of an image, "" when there is none.
func imageFile(t *testing.T, tag, file string) string {
	t.Helper()
	cid, err := exec.Command("docker", "create", tag, "x").Output()
	if err != nil {
		t.Fatal(err)
	}
	c := strings.TrimSpace(string(cid))
	defer func() { _ = exec.Command("docker", "rm", "-f", "-v", c).Run() }()
	out, err := exec.Command("docker", "cp", c+":"+file, "-").Output()
	if err != nil {
		return ""
	}
	tr := tar.NewReader(bytes.NewReader(out))
	if _, err := tr.Next(); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(tr)
	return string(got)
}

func TestRealPreviewCachesAndSource(t *testing.T) {
	r := newShareRig(t, "itestprev")
	inst := r.b.cfg.Instance
	// Every cache volume this test can leave.
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "-v", r.name).Run()
		out, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label="+LabelBuilder+"="+inst).Output()
		for _, v := range strings.Fields(string(out)) {
			_ = exec.Command("docker", "volume", "rm", v).Run()
		}
	})
	volumes := func() []string {
		t.Helper()
		out, err := exec.Command("docker", "volume", "ls", "-q", "--filter", "label="+LabelBuilder+"="+inst).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}

	set, _ := r.b.cfg.Settings(r.ctx)
	_, release, err := r.b.acquire(r.ctx, set, NewLogBuffer(nil), false) // makes the network
	if err != nil {
		t.Fatal(err)
	}
	release(false)
	gw, err := exec.Command("docker", "network", "inspect", r.b.network(), "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	head := "FROM scratch\nCOPY tool /tool\nARG N\n" // N: every build runs its steps again
	cached := func(cmd string) []byte {
		return []byte(head + `RUN --mount=type=cache,id=shared,target=/c ["/tool",` + cmd + "]\n")
	}
	var head1 string // main's commit, which the pull request's ref has too
	t.Setenv("SERVERDOCK_TESTHOOK_GIT_URL", serveRepo(t, strings.TrimSpace(string(gw)), map[string][]byte{
		"app/tool":        r.tool,
		"app/put":         cached(`"put","left by a preview"`),
		"app/use":         cached(`"use"`),
		"app/probe":       []byte(head + `RUN ["/tool","score"]` + "\n" + `RUN ["/tool","score"]` + "\n"),
		"app/secret":      []byte(head + `RUN --mount=type=secret,id=GIT_AUTH_HEADER.github.com,target=/t ["/tool","secret"]` + "\n"),
		"app/link":        []byte("-> use"),
		"app/outside":     []byte("-> /etc/passwd"),
		"site/index.html": []byte("hello"),
	}, func(bare string) {
		head1 = gitIn(t, bare, "rev-parse", "refs/heads/main")
		gitIn(t, bare, "update-ref", "refs/pull/1/head", head1)
	}))
	repo, err := ParseRepoURL("https://github.com/acme/app.git")
	if err != nil {
		t.Fatal(err)
	}
	const token = "not-a-real-token-0123456789"
	header := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	n := 0
	// Every build is of the same service, so the cache mount namespace is the same: what
	// keeps them apart here is the volume.
	run := func(dockerfile string, p *Preview, edit func(*Request)) (string, Result, string, error) {
		t.Helper()
		n++
		tag := ImageTag(999996, n)
		r.tags = append(r.tags, tag)
		req := Request{Repo: repo, Ref: "main", Dockerfile: dockerfile, ContextDir: "app", Tag: tag, Preview: p,
			BuildArgs: map[string]string{"N": strconv.Itoa(n)}}
		if p == nil || !p.Fork {
			req.Username, req.Token = "x-access-token", token
		}
		if p != nil {
			own := *p
			own.Ref = "refs/heads/main"
			if p.Fork {
				own.Ref = "refs/pull/1/head"
			}
			req.Commit, req.Preview = head1, &own
		}
		if edit != nil {
			edit(&req)
		}
		log := NewLogBuffer(nil) // nothing is scrubbed: what is in it was really written
		res, err := r.b.Run(r.ctx, req, log, nil)
		text, _ := log.Text()
		return tag, res, text, err
	}
	build := func(dockerfile string, p *Preview) (string, string) {
		t.Helper()
		tag, res, text, err := run(dockerfile, p, nil)
		if err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		if strings.Contains(text, token) || strings.Contains(text, header) {
			t.Fatalf("the credential is in the log: %s", text)
		}
		if p != nil && ValidCommit(res.Commit) != nil || res.Commit == "" {
			t.Fatalf("no commit was learned: %q\n%s", res.Commit, text)
		}
		return tag, imageFile(t, tag, "/out")
	}
	seven, eight, fork := &Preview{Project: 7}, &Preview{Project: 8}, &Preview{Project: 7, Fork: true}

	build("put", seven)
	if _, got := build("use", seven); got != "left by a preview" {
		t.Fatalf("control: the project's next preview read %q, so this test shows nothing", got)
	}
	for name, p := range map[string]*Preview{"production": nil, "another project": eight, "a fork": fork} {
		if _, got := build("use", p); got != "nothing" {
			t.Errorf("%s read what a preview wrote: %q", name, got)
		}
	}
	build("put", fork)
	if _, got := build("use", fork); got != "nothing" {
		t.Errorf("the next fork read %q", got)
	}
	for _, v := range volumes() {
		if strings.HasPrefix(v, CacheVolumeName(inst)+"-f") {
			t.Errorf("a fork's cache was left: %s", v)
		}
	}

	// A RUN step has the builder's score.
	if _, got := build("probe", seven); strings.TrimSpace(got) != strconv.Itoa(OOMScoreAdj) {
		t.Errorf("a RUN step has the OOM score %q", got)
	}

	// The git credential: a production build's Dockerfile can mount it (it is the app's own
	// code), a preview's build does not have it.
	if _, got := build("secret", nil); !strings.Contains(got, header) {
		t.Fatalf("control: the mount shows %q, so this test shows nothing", got)
	}
	tag, got := build("secret", seven)
	if got != "nothing" {
		t.Errorf("a preview's build was given %q", got)
	}
	hist, err := exec.Command("docker", "history", "--no-trunc", tag).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hist), token) || strings.Contains(string(hist), header) {
		t.Error("the credential is in the image's history")
	}
	// Nothing of the fetched repository is left in the builder.
	if out, err := exec.Command("docker", "exec", r.name, "ls", "-d", exportDir, exportOwn).CombinedOutput(); err == nil {
		t.Errorf("the fetched folder is still there: %s", out)
	}

	// A link in the repository works as in a production build, and one that points out of
	// it reads nothing of the builder.
	build("link", seven)
	if _, _, text, err := run("outside", seven, nil); err == nil || strings.Contains(text, "root:") {
		t.Errorf("a Dockerfile that is a link out of the repository: %v\n%s", err, text)
	}

	// A folder of files, without a Dockerfile.
	site, _, text, err := run("", seven, func(q *Request) { q.ContextDir, q.Folder, q.BuildArgs = "", "site", nil })
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if got := imageFile(t, site, StaticImageDir+"/index.html"); got != "hello" {
		t.Errorf("the folder's file is %q", got)
	}

	// A third project's cache: the one made first, project 7's, goes.
	ninth := CacheVolumeName(inst) + "-p9"
	build("use", &Preview{Project: 9})
	if got := volumes(); slices.Contains(got, CacheVolumeName(inst)+"-p7") || !slices.Contains(got, CacheVolumeName(inst)+"-p8") || !slices.Contains(got, ninth) {
		t.Errorf("the preview caches after a third project: %v", got)
	}

	// Sweep removes the container and a fork's cache that a killed process left.
	if out, err := exec.Command("docker", "volume", "create", "--label", LabelBuilder+"="+inst, CacheVolumeName(inst)+"-fleft").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	before := len(volumes())
	r.b.Sweep(r.ctx)
	if out, err := exec.Command("docker", "inspect", r.name).CombinedOutput(); err == nil {
		t.Errorf("the builder container is still there: %.200s", out)
	}
	if after := volumes(); len(after) != before-1 {
		t.Errorf("Sweep left %v", after)
	}
	// "Clear build cache" takes every one.
	if removed, err := r.b.ClearCache(r.ctx); err != nil || !removed {
		t.Fatalf("removed %v: %v", removed, err)
	}
	if left := volumes(); len(left) != 0 {
		t.Errorf("Clear build cache left %v", left)
	}
}

// gitIn runs git in a repository of a test and returns its output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// The commit a preview is built from has to be the head of the ref it names: a stranger's
// commit, which the repository holds under a pull request's ref, is not built as the
// repository's own, and neither is its serverdock.toml read.
func TestRealPreviewBuildsOnlyItsRefsCommit(t *testing.T) {
	r := newShareRig(t, "itestref")
	inst := r.b.cfg.Instance
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "-v", r.name).Run()
		out, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label="+LabelBuilder+"="+inst).Output()
		for _, v := range strings.Fields(string(out)) {
			_ = exec.Command("docker", "volume", "rm", v).Run()
		}
	})
	set, _ := r.b.cfg.Settings(r.ctx)
	_, release, err := r.b.acquire(r.ctx, set, NewLogBuffer(nil), false) // makes the network
	if err != nil {
		t.Fatal(err)
	}
	release(false)
	gw, err := exec.Command("docker", "network", "inspect", r.b.network(), "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	var own, stranger string
	t.Setenv("SERVERDOCK_TESTHOOK_GIT_URL", serveRepo(t, strings.TrimSpace(string(gw)), map[string][]byte{
		"app/Dockerfile":  []byte("FROM scratch\nCOPY who /out\n"),
		"app/who":         []byte("ours"),
		"serverdock.toml": []byte("# ours\n"),
	}, func(bare string) {
		own = gitIn(t, bare, "rev-parse", "refs/heads/main")
		gitIn(t, bare, "update-ref", "refs/heads/feature/x-1", own)
		work := t.TempDir()
		gitIn(t, work, "clone", "-q", bare, ".")
		if err := os.WriteFile(filepath.Join(work, "app", "who"), []byte("a stranger's"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "serverdock.toml"), []byte("# a stranger's\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, work, "commit", "-q", "-a", "-m", "two")
		gitIn(t, work, "push", "-q", "origin", "HEAD:refs/pull/7/head")
		stranger = gitIn(t, work, "rev-parse", "HEAD")
	}))
	repo, err := ParseRepoURL("https://github.com/acme/app.git")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	run := func(commit, ref string, fork, config bool) (string, string, string, error) {
		t.Helper()
		n++
		tag := ImageTag(999995, n)
		r.tags = append(r.tags, tag)
		req := Request{Repo: repo, Ref: "main", Commit: commit, Dockerfile: "Dockerfile", ContextDir: "app", Tag: tag,
			Preview: &Preview{Project: 7, Fork: fork, Ref: ref}}
		read := ""
		if config {
			req.Config = &ConfigStep{Path: "serverdock.toml", Use: func(data []byte, _ bool, _ *Request) error {
				read = string(data)
				return nil
			}}
		}
		log := NewLogBuffer(nil)
		_, err := r.b.Run(r.ctx, req, log, nil)
		text, _ := log.Text()
		return tag, read, text, err
	}
	for _, c := range []struct {
		commit, ref string
		fork        bool
		want, toml  string
	}{
		{own, "refs/heads/main", false, "ours", "# ours\n"},
		{own, "refs/heads/feature/x-1", false, "ours", "# ours\n"},
		{stranger, "refs/pull/7/head", true, "a stranger's", "# a stranger's\n"},
	} {
		tag, read, text, err := run(c.commit, c.ref, c.fork, true)
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.ref, err, text)
		}
		if got := imageFile(t, tag, "/out"); got != c.want || read != c.toml {
			t.Errorf("%s: built %q, read %q", c.ref, got, read)
		}
	}
	for name, commit := range map[string]string{"a stranger's commit": stranger, "a missing commit": testMissing} {
		for _, config := range []bool{false, true} {
			_, read, text, err := run(commit, "refs/heads/main", false, config)
			if err == nil || read != "" {
				t.Errorf("%s (serverdock.toml %v): built or read %q\n%s", name, config, read, text)
			}
			if !strings.Contains(text, "checksum") {
				t.Errorf("%s (serverdock.toml %v): refused for another reason: %v\n%s", name, config, err, text)
			}
		}
	}
}

const testMissing = "0123456789abcdef0123456789abcdef01234567"

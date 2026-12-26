//go:build integration && testhooks

package build

// Railpack against the real, pinned BuildKit and frontend image (plan 0045, 45-D): a small
// Node app and a small folder of pages, planned, built and started.
//
//	go test -tags integration,testhooks -v -timeout 40m -run '^TestRealRailpack' ./internal/build
//
// It needs the internet: the frontend, builder and runtime images of Railpack from ghcr.io,
// and what the plan downloads (Node, Caddy). No workflow runs it yet.

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

func TestRealRailpackNodeAndStatic(t *testing.T) {
	const secret = "railpack-it-value-6Qm2"
	for name, c := range map[string]struct {
		files   map[string][]byte
		secrets []BuildSecret
		command []string
		want    string
		// alpine: Railpack reads it, to hash the secrets that a step names.
		alpine bool
	}{
		"node": {
			files: map[string][]byte{
				"app/package.json": []byte(`{"name":"it","version":"1.0.0","scripts":{"build":"node build.js","start":"node server.js"}}`),
				// The build sees that the secret is there, and keeps no more of it than that.
				"app/build.js":  []byte(`require("fs").writeFileSync("seen.txt", process.env.IT_SECRET ? "node with the secret" : "no secret")`),
				"app/server.js": []byte(`require("http").createServer((q, r) => r.end(require("fs").readFileSync("seen.txt"))).listen(process.env.PORT)`),
			},
			// Railpack v0.46.2 names a Node plan's secrets that start with NODE, NPM and the like on its
			// install step (InstallNodeDeps), and only such a step reads alpine.
			secrets: []BuildSecret{{Name: "IT_SECRET", Value: secret}, {Name: "NODE_IT_SECRET", Value: secret}},
			alpine:  true,
			command: []string{"node", "server.js"},
			want:    "node with the secret",
		},
		"static": {
			files: map[string][]byte{"app/index.html": []byte("a page of the repository")},
			want:  "a page of the repository",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newShareRig(t, "itestrail"+name)
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", r.name).Run() })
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
			t.Setenv("SERVERDOCK_TESTHOOK_GIT_URL", serveRepo(t, strings.TrimSpace(string(gw)), c.files))
			repo, err := ParseRepoURL("https://github.com/acme/app.git")
			if err != nil {
				t.Fatal(err)
			}
			req := Request{Repo: repo, Ref: "main", Dockerfile: "Dockerfile", ContextDir: "app", Tag: ImageTag(999994, 1), Method: MethodRailpack,
				BuildSecrets: c.secrets, SecretsMAC: func([]byte) string { return strings.Repeat("5", 64) }}
			r.tags = append(r.tags, req.Tag)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			log := NewLogBuffer(nil) // nothing is scrubbed: what is in it was really written
			_, err = r.b.Run(ctx, req, log, nil)
			text, _ := log.Text()
			if err != nil {
				t.Fatalf("%v\n%s", err, text)
			}
			// The images the frontend names by tag were taken by the pinned digests.
			for _, rule := range strings.Split(railpackPolicy, `"updates":`)[1:] {
				_, digest, _ := strings.Cut(rule, "@")
				digest, _, _ = strings.Cut(digest, `"`)
				if (c.alpine || !strings.Contains(rule, "alpine")) && !strings.Contains(text, digest) {
					t.Errorf("the log does not show %s\n%s", digest, text)
				}
			}
			info, err := r.b.cfg.Docker.(*dockerapi.Client).ImageInspect(ctx, req.Tag)
			if err != nil || !info.Railpack {
				t.Errorf("not known as Railpack's image: %v %+v", err, info)
			}
			said, err := exec.Command("docker", "image", "inspect", req.Tag).Output()
			if err != nil {
				t.Fatal(err)
			}
			history, err := exec.Command("docker", "history", "--no-trunc", req.Tag).Output()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(text+string(said)+string(history), secret) {
				t.Error("the secret's value is in the log, the image or its history")
			}
			run := []string{"run", "-d", "-e", "PORT=8080", "-p", "127.0.0.1::8080"}
			after := []string{req.Tag}
			if len(c.command) > 0 {
				// As a deploy gives a service's own command: the words are the entrypoint.
				run = append(run, "--entrypoint", c.command[0])
				after = slices.Concat(after, c.command[1:])
			}
			id, err := exec.Command("docker", slices.Concat(run, after)...).Output()
			if err != nil {
				t.Fatal(err)
			}
			box := strings.TrimSpace(string(id))
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", box).Run() })
			addr, err := exec.Command("docker", "port", box, "8080/tcp").Output()
			if err != nil {
				logs, _ := exec.Command("docker", "logs", box).CombinedOutput()
				t.Fatalf("%v: %s", err, logs)
			}
			var got string
			for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && !strings.Contains(got, c.want); time.Sleep(time.Second) {
				res, err := http.Get("http://" + strings.TrimSpace(string(addr)) + "/")
				if err != nil {
					continue
				}
				body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
				res.Body.Close()
				got = string(body)
			}
			if !strings.Contains(got, c.want) {
				logs, _ := exec.Command("docker", "logs", box).CombinedOutput()
				t.Errorf("answered %q\n%s", got, logs)
			}
		})
	}
}

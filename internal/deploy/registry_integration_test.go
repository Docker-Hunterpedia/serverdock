//go:build integration

package deploy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const itRegistryImage = "registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"

// TestPrivateRegistryDeployWithAuth: a registry:2 with htpasswd auth on loopback, an
// image pushed to it, and the real chain (resolver, runner, agent, Docker). The
// deploy fails without a credential and with a wrong password, with neither
// password in the reason, and succeeds with the right one; the credential is the
// one stored at the pull, and it is sent only to that registry.
func TestPrivateRegistryDeployWithAuth(t *testing.T) {
	g, appRef := newSwitchRig(t)
	regImage := os.Getenv("SD_TEST_REGISTRY_IMAGE")
	if regImage == "" {
		regImage = itRegistryImage
	}
	if out, err := exec.Command("docker", "image", "inspect", "-f", "{{.Id}}", regImage).CombinedOutput(); err != nil {
		t.Skipf("registry image %s is not present locally: %s", regImage, out)
	}
	const user, pass, wrong = "sdtest", "right-pass-93f1-deploy", "wrong-pass-77aa-deploy"
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "htpasswd"), []byte(user+":"+string(hash)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := "sd-it-reg-" + g.inst[:8]
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", reg).Run() })
	// On the host's network namespace (the daemon's own, on Docker Desktop too), so the
	// daemon reaches it at 127.0.0.1 whichever way it runs.
	addr := "127.0.0.1:" + strconv.Itoa(itFreePort(t))
	itDocker(t, "run", "-d", "--name", reg, "--label", "serverdock.instance="+g.inst, "--network", "host", "-v", dir+":/auth:ro",
		"-e", "REGISTRY_HTTP_ADDR="+addr,
		"-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=sd-test", "-e", "REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd", regImage)
	// Up when /v2/ answers 401 (asked from the daemon's side with the app image's wget).
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		out, _ := exec.Command("docker", "run", "--rm", "--network", "host", "--entrypoint", "wget", appRef, "-qSO-", "-T", "2", "http://"+addr+"/v2/").CombinedOutput()
		if strings.Contains(string(out), "401") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the registry did not come up: %s", out)
		}
	}

	// An image that stays up (a worker, health "running"), pushed with the CLI's own
	// login in a throwaway config directory.
	tag := addr + "/sd-authdeploy:1"
	build := exec.Command("docker", "build", "-q", "-t", tag, "-")
	build.Stdin = strings.NewReader("FROM " + appRef + "\nCMD [\"sleep\", \"3600\"]\n")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", tag).Run() })
	cfg := t.TempDir()
	login := exec.Command("docker", "--config", cfg, "login", "-u", user, "--password-stdin", addr)
	login.Stdin = strings.NewReader(pass)
	if out, err := login.CombinedOutput(); err != nil {
		t.Fatalf("login: %v: %s", err, out)
	}
	itDocker(t, "--config", cfg, "push", tag)
	itDocker(t, "rmi", tag) // the deploy has to pull it

	box := testBox(t, 5)
	x := newITRunner(t, g, func(c *RunnerConfig) {
		c.Box = box
		c.Registries = &RegistryResolver{DB: c.DB, Box: box, AllowLoopback: true}
		c.Secrets = (&Secrets{DB: c.DB, Box: box}).For
		c.ServiceSecrets = (&Secrets{DB: c.DB, Box: box}).ForService
		c.Policy = policy.Options{AllowLoopbackRegistry: true}
		// The snapshot below carries limits: the check stage compares them with the host's totals.
		c.Host = fixedHost{dockerapi.HostFacts{MemTotal: 1 << 30, NCPU: 2}}
	})
	snap := Snapshot{V: 1, ImageRef: tag, Health: SnapHealth{Kind: "running", TimeoutS: 10, Passes: 2}, Strategy: "blue_green", DrainS: 10}
	store := func(p string) {
		ct, err := box.Seal("registries/"+addr+"/secret", []byte(p))
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, x.st, `INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES (?, ?, ?, 0, 'x', 'x')
			ON CONFLICT(host) DO UPDATE SET username = excluded.username, secret = excluded.secret`, addr, user, ct)
	}

	d, runErr := x.deploy(t, snap) // no credential stored
	status, code, reason, _ := x.row(t, d)
	if status != "failed" || code != CodePullFailed {
		t.Fatalf("no credential: %s %s %q (%v)", status, code, reason, runErr)
	}
	store(wrong)
	d, runErr = x.deploy(t, snap)
	status, code, reason, _ = x.row(t, d)
	if status != "failed" || code != CodePullFailed || strings.Contains(reason, wrong) || strings.Contains(reason, pass) {
		t.Fatalf("wrong password: %s %s %q", status, code, reason)
	}
	// A wrong password is one failed login, not three: the failure is not retryable and the job ran once.
	var attempt int
	x.st.R.QueryRow(`SELECT attempt FROM jobs ORDER BY id DESC LIMIT 1`).Scan(&attempt)
	if jobs.IsRetryable(runErr) || attempt != 1 {
		t.Errorf("a wrong password was retried: retryable=%v, attempt %d", jobs.IsRetryable(runErr), attempt)
	}
	store(pass) // the credential is read at each pull: no restart, no queue
	// Variables ride along (the agent's own check accepts what the runner built), and a
	// limit and no-new-privileges too.
	doc, _ := json.Marshal(envDoc{V: envDocVersion, Vars: []envDocVar{{Name: "PLAIN_ONE", Value: "plain-value-1"}, {Name: "TOKEN_ONE", Value: "SECRET-value-1234", Secret: true}}})
	ct, err := box.Seal(envAAD(x.svc, 1), doc)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, x.st, `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, 1, ?, '[]', 'user', '1', 'x')`, x.svc, ct)
	var vid int64
	x.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE service_id = ?`, x.svc).Scan(&vid)
	snap.EnvVersion, snap.EnvVersionID, snap.MemoryMB, snap.CPUsMilli, snap.NoNewPrivileges = 1, vid, 128, 500, true
	snap.V = SnapshotVersion
	d, runErr = x.deploy(t, snap)
	status, code, reason, _ = x.row(t, d)
	if runErr != nil || status != "succeeded" {
		t.Fatalf("right password: %v %s %s %q", runErr, status, code, reason)
	}
	if n := x.containersOfDeploy(t, d); n != 1 {
		t.Errorf("%d containers for the deploy", n)
	}
	cid := itDocker(t, "ps", "-aq", "--filter", "label="+policy.LabelDeploy+"="+strconv.FormatInt(d, 10))
	inspect := itDocker(t, "inspect", "-f", "{{json .Config.Env}} {{.HostConfig.Memory}} {{.HostConfig.NanoCpus}} {{json .HostConfig.SecurityOpt}}", cid)
	for _, want := range []string{"PLAIN_ONE=plain-value-1", "TOKEN_ONE=SECRET-value-1234", "SD_ENV=production", "SD_DEPLOY_ID=" + strconv.FormatInt(d, 10), "134217728 500000000", "no-new-privileges:true"} {
		if !strings.Contains(inspect, want) {
			t.Errorf("docker inspect lacks %q: %s", want, inspect)
		}
	}
	for _, p := range []string{pass, wrong} {
		if strings.Contains(reason, p) {
			t.Errorf("the reason holds %q", p)
		}
	}
}

// fixedHost is a host whose totals are known.
type fixedHost struct{ f dockerapi.HostFacts }

func (h fixedHost) Facts(context.Context) (dockerapi.HostFacts, error) { return h.f, nil }

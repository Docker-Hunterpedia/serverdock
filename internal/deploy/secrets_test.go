package deploy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

func snapFor(image string, envVersionID int64) string {
	s := `{"v":2,"image_ref":"` + image + `","container_port":8080,"health":{"kind":"tcp","timeout_s":5,"passes":1},"strategy":"blue_green","drain_s":10,"stop_grace_s":0`
	if envVersionID != 0 {
		s += `,"env_version":1,"env_version_id":` + strconv.FormatInt(envVersionID, 10)
	}
	return s + `}`
}

func TestSecretsForCoversTheDeploysVersionTheCurrentVersionAndTheRegistry(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "OLD", Value: "OLD-SECRET-value-1", Secret: true}, v{Name: "PLAIN", Value: "plain-visible-1"})
	v1 := e.currentID()
	e.mustSet(1, v{Name: "NEW", Value: "NEW-SECRET-value-2", Secret: true}, v{Name: "PLAIN", Value: "plain-visible-1"})
	for host, pw := range map[string]string{"ghcr.io": "GHCR-PASSWORD-value", "docker.io": "HUB-PASSWORD-value", "other.example": "OTHER-HOST-password"} {
		ct, err := e.box.Seal("registries/"+host+"/secret", []byte(pw))
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, e.st, `INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES (?, 'u', ?, 0, 'x', 'x')`, host, ct)
	}
	s := &Secrets{DB: e.st, Box: e.box}
	hide := func(deploy int64, text string) string {
		rd, err := s.For(context.Background(), deploy)
		if err != nil {
			t.Fatal(err)
		}
		return rd.String(text)
	}
	all := "OLD-SECRET-value-1 NEW-SECRET-value-2 plain-visible-1 GHCR-PASSWORD-value HUB-PASSWORD-value OTHER-HOST-password"
	// A deploy that ran version 1 of an image on ghcr.io: both versions' secrets and that host's password.
	d := addDeployWithSnap(t, e.st, e.svc, 1, "failed", "10.250.0.2", snapFor("ghcr.io/acme/web:1", v1))
	got := hide(d, all)
	if got != "[redacted] [redacted] plain-visible-1 [redacted] HUB-PASSWORD-value OTHER-HOST-password" {
		t.Errorf("ghcr deploy: %s", got)
	}
	// An image with no host is Docker Hub: its password is hidden, not the others.
	d2 := addDeployWithSnap(t, e.st, e.svc, 2, "failed", "10.250.0.3", snapFor("nginx:1", 0))
	if got := hide(d2, all); got != "OLD-SECRET-value-1 [redacted] plain-visible-1 GHCR-PASSWORD-value [redacted] OTHER-HOST-password" {
		t.Errorf("hub deploy: %s", got)
	}
	// The wrong key fails closed, with no cause in the error.
	bad := &Secrets{DB: e.st, Box: testBox(t, 9)}
	rd, err := bad.For(context.Background(), d)
	if !errors.Is(err, ErrSecretsUnavailable) || rd != nil || err.Error() != "secrets unavailable" {
		t.Errorf("wrong key: %v %v", rd, err)
	}
	if _, err := (&Secrets{DB: e.st}).For(context.Background(), d); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("no key: %v", err)
	}
	if _, err := s.For(context.Background(), 99999); !errors.Is(err, ErrSecretsUnavailable) {
		t.Errorf("unknown deploy: %v", err)
	}
	// A deploy with nothing secret needs no key.
	e3 := newEnvRig(t)
	d3 := addDeployWithSnap(t, e3.st, e3.svc, 1, "failed", "10.250.0.2", snapFor("ghcr.io/acme/web:1", 0))
	if rd, err := (&Secrets{DB: e3.st}).For(context.Background(), d3); err != nil || rd.String("x") != "x" {
		t.Errorf("no secrets, no key: %v", err)
	}
}

func TestReasonsRedactedBeforeTruncation(t *testing.T) {
	const secret = "SECRET-SENTINEL-straddles-the-cut"
	pad := strings.Repeat("a", 220)
	fail := func(g *rrig) {
		g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
			return agentops.PullResult{}, opErr(agent.CodeDocker, pad+secret+" and more text after it")
		}
	}
	run := func(opts ...rigOpt) (drow, string) {
		g := newRRig(t, opts...)
		fail(g)
		g.start(false)
		d, job := g.deploy(g.svc)
		g.wait(job)
		var detail string
		g.st.R.QueryRow(`SELECT COALESCE(detail, '') FROM deploy_stages WHERE deploy_id = ? AND state = 'failed'`, d).Scan(&detail)
		return g.row(d), detail
	}
	// Without redaction the cut falls inside the secret: its start is stored. This
	// is what a redact-after-truncate order would keep, so the test proves its own premise.
	plain, _ := run()
	if !strings.Contains(plain.reason, secret[:6]) || strings.Contains(plain.reason, secret) {
		t.Fatalf("the test cut does not fall inside the secret: %d %q", len(plain.reason), plain.reason[:60])
	}
	rd := redact.ForSecrets(secret)
	red, detail := run(func(c *RunnerConfig) {
		c.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	})
	if strings.Contains(red.reason, secret[:6]) || len(red.reason) > agent.MaxReasonText {
		t.Errorf("the reason keeps part of the secret or is too long (%d): %q", len(red.reason), red.reason)
	}
	if strings.Contains(detail, secret[:6]) {
		t.Errorf("the stage detail keeps part of the secret: %q", detail)
	}
	if !strings.Contains(red.reason, "[redacted]") && !strings.Contains(detail, "[redacted]") {
		t.Errorf("no placeholder: %q / %q", red.reason, detail)
	}
	// When the secrets cannot be gathered, the reason is a fixed text that names the stage.
	failed, fdetail := run(func(c *RunnerConfig) {
		c.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }
	})
	if failed.status != "failed" || !strings.Contains(failed.reason, "pull stage failed (details withheld: secrets unavailable)") || strings.Contains(failed.reason, pad[:20]) {
		t.Errorf("fail-closed reason: %q", failed.reason)
	}
	if strings.Contains(fdetail, pad[:20]) {
		t.Errorf("fail-closed detail: %q", fdetail)
	}
}

func TestSecretsForFailureKeepsNoLogAndRefusesTheRead(t *testing.T) {
	g := newLogRig(t)
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	g.src.set("c1", "output with SECRET-SENTINEL-in-a-log\n")
	// An earlier, unredacted log exists (kept before the secret store was in use).
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(g.root, strconv.FormatInt(g.svc, 10), strconv.FormatInt(d, 10)+".log.gz")
	os.Remove(file)

	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }
	err := g.dl.Keep(context.Background(), d, "c1")
	if !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("Keep with unavailable secrets: %v", err)
	}
	if _, serr := os.Stat(file); !os.IsNotExist(serr) {
		t.Errorf("a log was written without its secrets: %v", serr)
	}
	if ents, _ := os.ReadDir(filepath.Dir(file)); len(ents) != 0 {
		t.Errorf("leftovers: %v", ents)
	}
	// The read refuses too, even when a file is there.
	g.dl.Secrets = nil
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }
	text, _, err := g.dl.ReadRedacted(context.Background(), g.svc, d)
	if !errors.Is(err, ErrSecretsUnavailable) || text != "" {
		t.Fatalf("ReadRedacted with unavailable secrets: %q %v", text, err)
	}
	// With no Secrets hook at all the redacted read also refuses: it never falls back to the raw text.
	g.dl.Secrets = nil
	if text, _, err := g.dl.ReadRedacted(context.Background(), g.svc, d); !errors.Is(err, ErrSecretsUnavailable) || text != "" {
		t.Errorf("no hook: %q %v", text, err)
	}
}

func TestDeployLogsRedactAcrossChunksAndBeforeTheReadCut(t *testing.T) {
	const secret = "SECRET-SENTINEL-in-a-big-log"
	g := newLogRig(t)
	rd := redact.ForSecrets(secret)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	// The secret sits at many offsets around the 32 KiB copy buffer's edges.
	var out strings.Builder
	for _, off := range []int{32*1024 - 5, 64*1024 - 11, 96*1024 - 1} {
		for out.Len() < off {
			out.WriteString("x")
		}
		out.WriteString(secret + "\n")
	}
	g.src.set("c1", out.String())
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(g.root, strconv.FormatInt(g.svc, 10), strconv.FormatInt(d, 10)+".log.gz")
	b, _ := os.ReadFile(file)
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	if bytes.Contains(raw, []byte("SECRET-SENTINEL")) || bytes.Count(raw, []byte("[redacted]")) != 3 {
		t.Fatalf("the file holds the secret or misses placeholders (%d)", bytes.Count(raw, []byte("[redacted]")))
	}
	// The read cut: a file written without redaction, with the secret straddling LogMaxBytes.
	g.dl.Secrets = nil
	d2 := addDeploy(t, g.st, g.svc, 2, "failed", "10.250.0.3")
	body := strings.Repeat("y", LogMaxBytes-10) + secret + "\n"
	g.src.set("c2", body) // Keep caps the container output, so write the file by hand
	dir := filepath.Dir(file)
	f2 := filepath.Join(dir, strconv.FormatInt(d2, 10)+".log.gz")
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(body))
	w.Close()
	if err := os.WriteFile(f2, gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	text, truncated, err := g.dl.ReadRedacted(context.Background(), g.svc, d2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "SECRET-S") || !truncated {
		t.Errorf("the cut left the start of the secret (truncated=%v, tail %q)", truncated, text[len(text)-30:])
	}
	// The raw read does cut inside it: this is what the order of redaction and cut prevents.
	if raw, _, _ := g.dl.readUnredacted(g.svc, d2); !strings.HasSuffix(raw, "SECRET-SEN") {
		t.Errorf("the premise: the plain read ends %q", raw[len(raw)-20:])
	}
}

// readFile returns the decompressed deploy log file of a deploy.
func (l *logRig) fileText(deploy int64) string {
	l.t.Helper()
	file := filepath.Join(l.root, strconv.FormatInt(l.svc, 10), strconv.FormatInt(deploy, 10)+".log.gz")
	b, err := os.ReadFile(file)
	if err != nil {
		l.t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		l.t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	return string(raw)
}

func TestKeepCutAtTheCapNeverLeavesAPrefixOfASecret(t *testing.T) {
	const secret = "SECRET-SENTINEL-cut-0123456789"
	g := newLogRig(t)
	rd := redact.ForSecrets(secret)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	// How much container output fits: a probe with no secret.
	d0 := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	g.src.set("c1", strings.Repeat("y", 2*LogMaxBytes)+"\n")
	if err := g.dl.Keep(context.Background(), d0, "c1"); err != nil {
		t.Fatal(err)
	}
	fit := strings.Count(g.dl.rawFor(t, g, d0), "y")
	if fit < LogMaxBytes-8192 || fit > LogMaxBytes {
		t.Fatalf("the probe holds %d bytes of output", fit)
	}
	// The secret starts at every offset from "fully inside" to "fully outside" the cap.
	n := 1
	for k := fit - len(secret) - 3; k <= fit+3; k++ {
		n++
		d := addDeploy(t, g.st, g.svc, n, "failed", "10.250.0."+strconv.Itoa(n+1))
		g.src.set("c1", strings.Repeat("y", k)+secret+strings.Repeat("z", 3000)+"\n")
		if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
			t.Fatalf("offset %d: %v", k, err)
		}
		txt := g.fileText(d)
		if strings.Contains(txt, "SECRET-S") || strings.Contains(txt, secret[len(secret)-8:]) {
			i := strings.Index(txt, "SECRET-S")
			t.Fatalf("offset %d: a part of the secret is in the file: %q", k, txt[max(i, 0):min(len(txt), max(i, 0)+50)])
		}
		if !strings.Contains(txt, "output cut at") && k < fit-len(secret) {
			t.Errorf("offset %d: no cut marker", k)
		}
		g.dl.Prune(context.Background(), g.svc)
	}
}

// rawFor is the decompressed file (a helper so the test reads clearly).
func (l *DeployLogs) rawFor(t *testing.T, g *logRig, deploy int64) string { return g.fileText(deploy) }

func TestControlCharactersInASecretDoNotRebuildItAfterRedaction(t *testing.T) {
	const secret = "SECRETVALUE-abcdef"
	rd := redact.ForSecrets(secret)
	variants := []string{"SECRETV\x07ALUE-abcdef", "SECRETV‮ALUE-abcdef", "SECRETV​ALUE-abcdef", "SECRETV\x00ALUE-abcdef"}
	// A log read.
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	dir := filepath.Join(g.root, strconv.FormatInt(g.svc, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte("x " + strings.Join(variants, " | ") + " y\n"))
	w.Close()
	if err := os.WriteFile(filepath.Join(dir, strconv.FormatInt(d, 10)+".log.gz"), gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	text, _, err := g.dl.ReadRedacted(context.Background(), g.svc, d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "SECRETV") || strings.Contains(text, "abcdef") {
		t.Errorf("the log read rebuilt the secret: %q", text)
	}
	// Reasons and details (opText, the cut and the final write).
	rn := &run{r: &Runner{cfg: RunnerConfig{Secrets: func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }}}}
	for _, in := range variants {
		got := rn.opText(opErr(agent.CodeDocker, "failed: "+in+" end"), "x")
		if strings.Contains(got, "SECRETV") || strings.Contains(got, "abcdef") {
			t.Errorf("opText rebuilt the secret from %q: %q", in, got)
		}
		if got := rn.safeMsg(context.Background(), "failed: "+in+" end"); strings.Contains(agent.CleanText(got, 512), "abcdef") {
			t.Errorf("safeMsg rebuilt the secret from %q: %q", in, got)
		}
	}
}

func TestSafeMsgRedactsAndFailsClosed(t *testing.T) {
	rd := redact.ForSecrets("SECRET-SENTINEL-in-a-msg")
	// The stub refuses to work under a cancelled context, as the real lookup would.
	rn := &run{r: &Runner{cfg: RunnerConfig{Secrets: func(ctx context.Context, _ int64) (*redact.Redactor, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return rd, nil
	}}}, stage: StagePull}
	if got := rn.safeMsg(context.Background(), "boom SECRET-SENTINEL-in-a-msg boom"); got != "boom [redacted] boom" {
		t.Errorf("safeMsg: %q", got)
	}
	// A cancelled job context must not turn the real reason into "withheld".
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rn2 := &run{r: rn.r, stage: StagePull, jobCtx: ctx}
	if got := rn2.safeMsg(ctx, "boom SECRET-SENTINEL-in-a-msg boom"); got != "boom [redacted] boom" {
		t.Errorf("after a cancel: %q", got)
	}
	bad := &run{r: &Runner{cfg: RunnerConfig{Secrets: func(context.Context, int64) (*redact.Redactor, error) { return nil, ErrSecretsUnavailable }}}, stage: StagePull}
	if got := bad.safeMsg(context.Background(), "boom"); !strings.Contains(got, "pull stage failed (details withheld") {
		t.Errorf("fail closed: %q", got)
	}
}

func TestKeepHeaderHoldsNoSecretFromTheReasonTheNoteOrAStageDetail(t *testing.T) {
	const secret = "SECRET-SENTINEL-in-a-header"
	g := newLogRig(t)
	rd := redact.ForSecrets(secret)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return rd, nil }
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	mustExec(t, g.st, `UPDATE deploys SET reason_code = 'pull_failed', reason = ? WHERE id = ?`, "the pull said "+secret, d)
	mustExec(t, g.st, `INSERT INTO deploy_stages(deploy_id, stage, state, started_at, finished_at, detail) VALUES (?, 'pull', 'failed', 't0', 't1', ?)`, d, "detail "+secret)
	g.src.set("c1", "output\n")
	if err := g.dl.KeepWithNote(context.Background(), d, "c1", "note "+secret); err != nil {
		t.Fatal(err)
	}
	txt := g.fileText(d)
	if strings.Contains(txt, "SECRET-SENTINEL") || strings.Count(txt, "[redacted]") != 3 {
		t.Errorf("the header: %s", txt)
	}
}

func TestReadRedactedSaysTruncatedWhenTheReadHitItsLimit(t *testing.T) {
	const secret = "SECRET-SENTINEL-trunc"
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.ForSecrets(secret), nil }
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	dir := filepath.Join(g.root, strconv.FormatInt(g.svc, 10))
	os.MkdirAll(dir, 0o700)
	// Redaction shrinks the text below the cap, but the file held more than the read could take.
	body := strings.Repeat(secret+"\n", (LogMaxBytes+4096)/(len(secret)+1))
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(body))
	w.Close()
	os.WriteFile(filepath.Join(dir, strconv.FormatInt(d, 10)+".log.gz"), gz.Bytes(), 0o600)
	_, truncated, err := g.dl.ReadRedacted(context.Background(), g.svc, d)
	if err != nil || !truncated {
		t.Errorf("truncated=%v err=%v", truncated, err)
	}
}

// dbBytes reads every database file of dir: with the store open this includes the
// write-ahead log, which a checkpoint on Close would fold away.
func dbBytes(t *testing.T, dir string) []byte {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "serverdock.db*"))
	var all []byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	if len(all) == 0 {
		t.Fatal("no database files")
	}
	return all
}

// A real failing deploy (recordFinal, the stage detail, the job's error) with a
// secret that straddles the 240-byte cut and a copy with a control character
// inside: no database byte, open (WAL included) or closed, holds any part of it.
func TestSecretsNeverReachTheDatabaseThroughARealFailingRun(t *testing.T) {
	const secret = "SECRET-SENTINEL-real-run-1234"
	var g *rrig
	box := testBox(t, 7)
	g = newRRig(t, func(c *RunnerConfig) {
		c.Secrets = (&Secrets{DB: nil, Box: box}).For // replaced below, once the store exists
	})
	s := &Secrets{DB: g.st, Box: box}
	g.runner.cfg.Secrets = s.For
	doc, _ := json.Marshal(envDoc{V: 1, Vars: []envDocVar{{Name: "TOKEN", Value: secret, Secret: true}}})
	ct, err := box.Seal(envAAD(g.svc, 1), doc)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, 1, ?, '[]', 'user', '1', 'x')`, g.svc, ct)
	var vid int64
	g.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE service_id = ?`, g.svc).Scan(&vid)
	mustExec(t, g.st, `UPDATE services SET env_version_id = ? WHERE id = ?`, vid, g.svc)
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{}, opErr(agent.CodeDocker, strings.Repeat("a", 220)+secret+" again SECRET-S\x07ENTINEL-real-run-1234 end")
	}
	g.start(false)
	d, job := g.deploy(g.svc, func(sn *Snapshot) { sn.EnvVersion, sn.EnvVersionID = 1, vid })
	g.wait(job)
	r := g.row(d)
	if r.status != "failed" || !strings.Contains(r.reason, "[redacted]") {
		t.Fatalf("the run did not fail the way the test needs: %+v", r)
	}
	scan := func(when string, b []byte) {
		for _, bad := range []string{"SECRET-SENT", "ENTINEL-real", "real-run-1234", "SECRET-S"} {
			if bytes.Contains(b, []byte(bad)) {
				t.Errorf("%s: %q is in the database bytes", when, bad)
			}
		}
	}
	scan("open", dbBytes(t, g.st.Dir))
	g.stop()
	g.st.Close()
	scan("closed", dbBytes(t, g.st.Dir))
}

func TestReadRedactedLoneInvalidBytesDoNotCutTheTailBeforeRedaction(t *testing.T) {
	const secret = "SECRET-SENTINEL-in-a-big-log"
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.ForSecrets(secret), nil }
	write := func(n int, body string) int64 {
		d := addDeploy(t, g.st, g.svc, n, "failed", "10.250.0."+strconv.Itoa(n+1))
		dir := filepath.Join(g.root, strconv.FormatInt(g.svc, 10))
		os.MkdirAll(dir, 0o700)
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		w.Write([]byte(body))
		w.Close()
		if err := os.WriteFile(filepath.Join(dir, strconv.FormatInt(d, 10)+".log.gz"), gz.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return d
	}
	// Short file: the invalid bytes grow to 3 bytes each, which a cap of len(b) would cut off.
	short := strings.Repeat("\xffa", 5) + strings.Repeat("y", 100) + secret
	// A file longer than the read's room, the secret just inside it.
	long := strings.Repeat("\xffa", 2000) + strings.Repeat("y", LogMaxBytes-4000) + secret + strings.Repeat("z", 5000)
	for name, body := range map[string]string{"short": short, "long": long} {
		d := write(len(name), body)
		text, truncated, err := g.dl.ReadRedacted(context.Background(), g.svc, d)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "SECRET-S") || strings.Contains(text, "in-a-big") {
			t.Errorf("%s: a part of the secret is in the text: %q", name, text[max(len(text)-60, 0):])
		}
		if name == "short" && (truncated || !strings.HasSuffix(text, "[redacted]")) {
			t.Errorf("short: truncated=%v tail %q", truncated, text[max(len(text)-30, 0):])
		}
		if name == "long" && !truncated {
			t.Errorf("long: truncated must be true")
		}
	}
}

// A tail that is full can begin with the second half of a long line, and half a secret is
// not recognised: that first line is not kept. A tail that is not full keeps its first line.
func TestKeepLeavesOutTheFirstLineOfAFullTail(t *testing.T) {
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) {
		return redact.ForSecrets("SECRET-abcdef-123456"), nil
	}
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	g.src.set("c1", "ET-abcdef-123456 tail\n"+strings.Repeat("more\n", LogTail-1))
	if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	if got := g.fileText(d); strings.Contains(got, "ET-abcdef") || !strings.Contains(got, "is left out") || strings.Count(got, "more\n") != LogTail-1 {
		t.Errorf("a full tail: %.600q", got)
	}
	d2 := addDeploy(t, g.st, g.svc, 2, "failed", "10.250.0.3")
	g.src.set("c1", "Error: it did not start\nmore\n")
	if err := g.dl.Keep(context.Background(), d2, "c1"); err != nil {
		t.Fatal(err)
	}
	if got := g.fileText(d2); !strings.Contains(got, "Error: it did not start") || strings.Contains(got, "is left out") {
		t.Errorf("a short output: %q", got)
	}
}

// Docker's tail counts pieces of 16 KiB, not lines: one line of 40 KiB fills three places.
// And an output over the cap is read again with a shorter tail, which is full too.
func TestKeepSeesAFullTailOfLongAndOfTooMuchOutput(t *testing.T) {
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) {
		return redact.ForSecrets("SECRET-abcdef-123456"), nil
	}
	half := "ET-abcdef-123456 tail\n"
	for number, out := range []string{
		half + strings.Repeat("x", 40<<10) + "\n" + strings.Repeat("more\n", LogTail-4),
		half + strings.Repeat(strings.Repeat("y", 1023)+"\n", 1500),
	} {
		d := addDeploy(t, g.st, g.svc, number+1, "failed", "10.250.0."+strconv.Itoa(number+2))
		g.src.set("c1", out)
		if err := g.dl.Keep(context.Background(), d, "c1"); err != nil {
			t.Fatal(err)
		}
		if got := g.fileText(d); strings.Contains(got, "ET-abcdef") || !strings.Contains(got, logSkippedNote) {
			t.Errorf("output %d: %.700q", number+1, got)
		}
	}
}

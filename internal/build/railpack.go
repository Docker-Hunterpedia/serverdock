package build

// Railpack (plan 0045, 45-D): a repository without a Dockerfile, built in two runs of one
// pinned image after the source was fetched in a run of its own (export.go). The plan run is
// our constant Dockerfile, which starts `railpack prepare` in a RUN step: what of the
// repository runs, runs there. It is given the names of the secrets, never a value. The build
// run hands the plan to the same image as BuildKit's frontend, with the values as secrets.

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// RailpackImage is the pinned frontend image (v0.46.2): the digest is the multi-arch index
// (amd64 and arm64). Changing it is a reviewed change, together with railpackPolicy.
const RailpackImage = "ghcr.io/railwayapp/railpack-frontend:v0.46.2@sha256:89ecf01c32063c9b554e775e6dd47e35bc27f8645edb00350d6ed1caf0585a0a"

// railpackPolicy pins the images the frontend of RailpackImage names by tag: each tag is
// turned into the multi-arch index it stood for. Its commands run with every build secret,
// and the runtime image is the base of the app. BuildKit applies the policy to what a
// frontend asks for too.
const railpackPolicy = `{"rules":[` +
	`{"action":"CONVERT","selector":{"identifier":"docker-image://ghcr.io/railwayapp/railpack-builder:mise-2026.12.12"},"updates":{"identifier":"docker-image://ghcr.io/railwayapp/railpack-builder:mise-2026.12.12@sha256:630ec001fcbeef021702450f45eae82988b2f303a46a0d2bc8907ad1824f7497"}},` +
	`{"action":"CONVERT","selector":{"identifier":"docker-image://ghcr.io/railwayapp/railpack-runtime:mise-2026.12.12"},"updates":{"identifier":"docker-image://ghcr.io/railwayapp/railpack-runtime:mise-2026.12.12@sha256:a7595ce8fa7a552b6326e26655b27107d6594556e788f23111b6fd967e9d3740"}},` +
	`{"action":"CONVERT","selector":{"identifier":"docker-image://docker.io/library/alpine:latest"},"updates":{"identifier":"docker-image://docker.io/library/alpine:latest@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e"}}]}`

const (
	policyFile = "/tmp/sd-railpack-policy.json"
	planDir    = "/tmp/sd-plan"    // the plan, the info file and prepare's exit code
	planOwn    = "/tmp/sd-plan-df" // our Dockerfile of the plan run
	planFile   = planDir + "/railpack-plan.json"
	infoFile   = planDir + "/railpack-info.json"
	exitFile   = planDir + "/status"
	// railpackTransient is prepare's exit code for a passing fault (a download that failed).
	railpackTransient = "75"
	// readPlanned reads a file of the plan run's output. Never through a link: the step that
	// wrote the folder ran the repository's settings.
	readPlanned = `test -f "$1" && ! test -L "$1" && head -c 65536 "$1"`
)

// planStep runs prepare and keeps its exit code: a failed step would export nothing, and the
// info file says why it failed. The arguments after "sh" are passed on, never parsed.
const planStep = `mkdir -p /out; /railpack prepare /app --plan-out /out/railpack-plan.json --info-out /out/railpack-info.json --hide-pretty-plan "$@"; echo $? > /out/status`

// planDockerfile is the Dockerfile of the plan run. A secret is named with a stand-in value,
// because prepare leaves out a name that has none.
func (r Request) planDockerfile() string {
	argv := []string{"/bin/sh", "-c", planStep, "sh"}
	names := make([]string, 0, len(r.BuildSecrets))
	for _, s := range r.BuildSecrets {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	for _, n := range names {
		argv = append(argv, "--env", n+"=x")
	}
	run, _ := json.Marshal(argv) // strings only: it cannot fail
	return "FROM " + RailpackImage + " AS plan\nCOPY . /app\nRUN " + string(run) + "\nFROM scratch\nCOPY --from=plan /out /\n"
}

// planArgv is the plan run. No cache: prepare asks what the newest versions are, and a
// second try must not be answered with the first one's failure.
func planArgv() []string {
	return []string{"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain", "--frontend", "dockerfile.v0",
		"--local", "context=" + exportDir, "--local", "dockerfile=" + planOwn, "--no-cache", "--output", "type=local,dest=" + planDir}
}

// railpackArgv is the build run. The source and the plan are folders of the BuildKit
// container; the image leaves as every build's does.
func (r Request) railpackArgv() []string {
	argv := []string{"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain", "--frontend", "gateway.v0",
		"--opt", "source=" + RailpackImage, "--local", "context=" + exportDir, "--local", "dockerfile=" + planDir,
		"--opt", "build-arg:cache-key=" + r.app(), "--source-policy-file", policyFile}
	if h := r.secretsHash(); h != "" {
		argv = append(argv, "--opt", "build-arg:secrets-hash="+h)
	}
	argv = append(argv, "--output", "type=docker,name="+r.Tag)
	for i, s := range r.BuildSecrets {
		argv = append(argv, "--secret", "id="+s.Name+",env="+buildSecretEnv+strconv.Itoa(i+1))
	}
	return argv
}

// secretsHash tells Railpack that a secret changed, so that the steps that use it run again.
// It is an HMAC under the install's key, so what we hand over says nothing about the values;
// a builder has no such key and is sent the result. Railpack itself still puts a plain
// SHA-256 of the secrets a step names into the builder's cache (docs/security.md).
func (r Request) secretsHash() string {
	if len(r.BuildSecrets) == 0 {
		return ""
	}
	if r.SecretsMAC == nil {
		return r.SecretsHash
	}
	pairs := make([][2]string, 0, len(r.BuildSecrets))
	for _, s := range r.BuildSecrets {
		pairs = append(pairs, [2]string{s.Name, s.Value})
	}
	slices.SortFunc(pairs, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	data, _ := json.Marshal(pairs)
	return r.SecretsMAC(data)
}

// railpackPlan is the plan run, tried once more after a passing fault. It leaves the plan in
// planDir. The source is in exportDir.
func (b *Builder) railpackPlan(ctx context.Context, id string, req Request, log *LogBuffer, set Settings) error {
	fail := func(msg string) error { return &Failure{Code: CodeBuild, Msg: msg} }
	for try := 1; ; try++ {
		code, err := b.exec(ctx, id, []string{"sh", "-c", "rm -rf " + planDir + " " + planOwn + " && mkdir -m 700 " + planDir + " " + planOwn +
			` && printf %s "$1" > ` + policyFile, "sh", railpackPolicy}, nil, io.Discard, log)
		if err != nil || code != 0 {
			return fail("the builder's folder for the plan could not be made")
		}
		write, err := b.cfg.Docker.ExecCreateStdin(ctx, id, []string{"sh", "-c", `cat > "$1"`, "sh", planOwn + "/Dockerfile"}, nil)
		if err == nil {
			err = b.cfg.Docker.ExecStdin(ctx, write, strings.NewReader(req.planDockerfile()), io.Discard, io.Discard)
		}
		if err == nil {
			var c int
			if c, err = b.cfg.Docker.ExecExitCode(ctx, write); err == nil && c != 0 {
				return fail("the plan run could not be prepared in the builder")
			}
		}
		if err != nil {
			return fail("the plan run could not be prepared: " + log.Redact(agent.CleanText(err.Error(), 200)))
		}
		log.Line("== Railpack is planning the build")
		code, err = b.exec(ctx, id, planArgv(), nil, log, log)
		log.Flush()
		if err != nil || code != 0 {
			if f := b.builderStopped(ctx, id, set); f != nil {
				return f
			}
			if err != nil {
				return fail("the run broke: " + log.Redact(agent.CleanText(err.Error(), 200)))
			}
			return b.classify(log, code, set)
		}
		read := func(name string) []byte {
			out := &cappedBuffer{n: 64 << 10}
			if code, err := b.exec(ctx, id, []string{"sh", "-c", readPlanned, "sh", name}, nil, out, io.Discard); err != nil || code != 0 {
				return nil
			}
			return out.Bytes()
		}
		switch status := strings.TrimSpace(string(read(exitFile))); {
		case status == "0":
			return nil
		case status == "137": // prepare was killed, which its own info file cannot say
			return b.classify(log, 137, set)
		case status == railpackTransient && try == 1:
			log.Line("== Railpack met a passing fault: trying the plan once more")
		default:
			return fail(log.Redact(planWhy(read(infoFile))))
		}
	}
}

// planWhy is what prepare's info file says went wrong, cleaned: it quotes the repository.
func planWhy(info []byte) string {
	var res struct {
		Logs []struct{ Level, Msg string }
	}
	_ = json.Unmarshal(info, &res)
	var said []string
	for _, l := range res.Logs {
		if l.Level == "error" {
			said = append(said, l.Msg)
		}
	}
	if len(said) == 0 {
		return "Railpack could not plan this repository (the build log may say why)"
	}
	return agent.CleanText(strings.Join(said, " / "), 400)
}

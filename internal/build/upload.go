package build

// An upload's build context (plan 0044, C): the plain tar is fed through the standard input of
// an exec to tar, which runs as the builder's user in a fresh folder outside its cache. Docker's
// archive call is never used on the running container.

import (
	"archive/tar"
	"context"
	"io"
	"path"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/uparchive"
)

// uploadDir is where an upload is unpacked in the builder. One build runs at a time.
const (
	uploadDir = "/tmp/sd-upload"
	shortExec = time.Minute

	// The sources an upload may not use. The file is beside the folder, out of its reach.
	uploadPolicyPath = "/tmp/sd-upload-policy.json"
	uploadPolicy     = `{"rules":[{"action":"DENY","selector":{"identifier":"git://*"}}]}`
)

// forgetSources drops BuildKit's kept copies of earlier build folders. The copies have the
// same names for every app, and BuildKit takes a file it has as unchanged when path, size,
// mode and time are equal: an upload could get another app's file, or give it one. No copy
// is made between this and the build: builds run one at a time (build.concurrency is 1),
// and the builder was just started, so no earlier build's process is left in it.
func (b *Builder) forgetSources(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if code, err := b.exec(ctx, id, pruneSourcesArgv(), nil, io.Discard, io.Discard); err != nil || code != 0 {
		return &Failure{Code: CodeBuild, Msg: "the builder could not forget the folders of earlier builds, so nothing was built; try again"}
	}
	return nil
}

// noteSyntax says in the log that a "# syntax=" line of the uploaded Dockerfile is not
// followed. A file that cannot be read is for the build to report.
func noteSyntax(ctx context.Context, src Source, dockerfile string, log *LogBuffer) {
	rc, err := src.Open(ctx)
	if err != nil {
		return
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err != nil {
			return
		}
		if strings.TrimPrefix(path.Clean("/"+h.Name), "/") != dockerfile {
			continue
		}
		head, err := io.ReadAll(io.LimitReader(tr, uparchive.SyntaxHead))
		if line := uparchive.SyntaxLine(head); err == nil && line != "" {
			log.Line("== " + uparchive.SyntaxIgnored(line))
		}
		return
	}
}

func (b *Builder) unpack(ctx context.Context, id string, src Source, log *LogBuffer) error {
	fail := func(msg string) error { return &Failure{Code: CodeBuild, Msg: msg} }
	// A build that was cut off may have left files.
	code, err := b.exec(ctx, id, []string{"sh", "-c", "rm -rf " + uploadDir + " && mkdir -m 700 " + uploadDir + ` && printf %s "$1" > ` + uploadPolicyPath,
		"sh", uploadPolicy}, nil, io.Discard, log)
	if err != nil || code != 0 {
		return fail("the builder's upload folder could not be made")
	}
	rc, err := src.Open(ctx)
	if err != nil {
		return fail("the uploaded files could not be opened; run serverdock up again")
	}
	defer rc.Close()
	eid, err := b.cfg.Docker.ExecCreateStdin(ctx, id, []string{"tar", "-x", "-f", "-", "-C", uploadDir}, nil)
	if err != nil {
		return fail("the uploaded files could not be unpacked: " + log.Redact(agent.CleanText(err.Error(), 200)))
	}
	if err := b.cfg.Docker.ExecStdin(ctx, eid, rc, io.Discard, log); err != nil {
		b.cut.Store(true)
		return fail("the uploaded files could not be sent to the builder: " + log.Redact(agent.CleanText(err.Error(), 200)))
	}
	if code, err = b.cfg.Docker.ExecExitCode(ctx, eid); err != nil || code != 0 {
		return fail("the uploaded files could not be unpacked")
	}
	return nil
}

func (b *Builder) removeUpload(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, shortExec)
	defer cancel()
	_, _ = b.exec(ctx, id, []string{"rm", "-rf", uploadDir}, nil, io.Discard, io.Discard)
}

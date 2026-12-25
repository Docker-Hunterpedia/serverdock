package build

// An upload's build context (plan 0044, C): the plain tar is fed through the standard input of
// an exec to tar, which runs as the builder's user in a fresh folder outside its cache. Docker's
// archive call is never used on the running container.

import (
	"context"
	"io"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// uploadDir is where an upload is unpacked in the builder. One build runs at a time.
const (
	uploadDir = "/tmp/sd-upload"
	shortExec = time.Minute
)

func (b *Builder) unpack(ctx context.Context, id string, src Source, log *LogBuffer) error {
	fail := func(msg string) error { return &Failure{Code: CodeBuild, Msg: msg} }
	// A build that was cut off may have left files.
	code, err := b.exec(ctx, id, []string{"sh", "-c", "rm -rf " + uploadDir + " && mkdir -m 700 " + uploadDir}, nil, io.Discard, log)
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

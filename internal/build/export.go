package build

// The source of a preview is fetched in a run of its own (plan 0045, C5): our constant
// Dockerfile copies the repository, as the named context "src", into an empty image, which
// is exported into a fresh folder of the BuildKit container. The build then reads that
// folder and gets no git token. A Railpack build reads its source the same way.

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Preview marks a build as a preview's.
type Preview struct {
	Project int64 `json:"project"` // the project the previews are of: its previews share one cache
	Fork    bool  `json:"fork"`    // a stranger's commit: a cache of its own, removed at the end
	// Ref is where Request.Commit has to be: refs/heads/<branch> for the repository's own
	// branch, refs/pull/<n>/head or refs/merge-requests/<n>/head for a fork.
	Ref string `json:"ref"`
}

const (
	exportDir  = "/tmp/sd-export"    // the repository, in the BuildKit container
	exportOwn  = "/tmp/sd-export-df" // our Dockerfile, beside it and out of its reach
	exportFile = "FROM scratch\nCOPY --from=src / /\n"
)

// exportMax caps the exported folder, as the bytes of its tar. A test lowers it.
var exportMax int64 = 1 << 30

var errExportTooLarge = errors.New("build: the exported folder is too large")

// exportArgv is the run that fetches the repository and writes it as a tar.
func (r Request) exportArgv() []string {
	argv := []string{
		"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain", "--frontend", "dockerfile.v0",
		"--local", "context=" + exportOwn, "--local", "dockerfile=" + exportOwn,
		"--opt", "context:src=" + r.gitContext(), "--output", "type=tar,dest=-",
	}
	if r.Token != "" {
		argv = append(argv, "--secret", r.gitSecret())
	}
	return argv
}

// capWriter passes at most n bytes on and fails after that.
type capWriter struct {
	w    io.Writer
	n    int64
	over bool
	// broken: what it writes to stopped taking it.
	broken bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.n {
		c.over = true
		return 0, errExportTooLarge
	}
	c.n -= int64(len(p))
	n, err := c.w.Write(p)
	if err != nil {
		c.broken = true
	}
	return n, err
}

// export leaves the repository's folder in exportDir. BuildKit's tar is piped to tar in the
// same container, so nothing is held here and no more than exportMax reaches that folder.
// What BuildKit fetches and checks out before that is not capped: watchDisk guards it.
func (b *Builder) export(ctx context.Context, id string, req Request, log *LogBuffer, set Settings) error {
	fail := func(msg string) error { return &Failure{Code: CodeBuild, Msg: msg} }
	code, err := b.exec(ctx, id, []string{"sh", "-c", "rm -rf " + exportDir + " " + exportOwn + " && mkdir -m 700 " + exportDir + " " + exportOwn +
		` && printf %s "$1" > ` + exportOwn + "/Dockerfile", "sh", exportFile}, nil, io.Discard, log)
	if err != nil || code != 0 {
		return fail("the builder's folder for the repository could not be made")
	}
	untar, err := b.cfg.Docker.ExecCreateStdin(ctx, id, []string{"tar", "-x", "-f", "-", "-C", exportDir}, nil)
	if err != nil {
		return fail("the repository could not be unpacked: " + log.Redact(agent.CleanText(err.Error(), 200)))
	}
	fetch, err := b.cfg.Docker.ExecCreate(ctx, id, req.exportArgv(), req.gitEnv())
	if err != nil {
		return fail("the repository could not be fetched: " + log.Redact(agent.CleanText(err.Error(), 200)))
	}
	pr, pw := io.Pipe()
	unpacked := make(chan error, 1)
	said := &limitedBuffer{max: 4 << 10} // tar's own words: a full disk shows only there
	go func() {
		err := b.cfg.Docker.ExecStdin(ctx, untar, pr, io.Discard, said)
		pr.CloseWithError(errors.New("unpacking ended"))
		unpacked <- err
	}()
	out := &capWriter{w: pw, n: exportMax}
	code, err = b.start(ctx, fetch, out, log)
	if err != nil || code != 0 {
		pw.CloseWithError(errors.New("fetch failed"))
	} else {
		pw.Close()
	}
	uerr := <-unpacked
	log.Flush()
	notUnpacked := func() error {
		b.cut.Store(true)
		for _, l := range strings.Split(strings.TrimSpace(agent.CleanLogText(said.b.String(), 4<<10)), "\n") {
			if l != "" {
				log.Line("tar: " + agent.CleanText(l, 400))
			}
		}
		return fail("the repository could not be unpacked in the builder (the log may say why; a full disk looks like this)")
	}
	switch {
	case out.over:
		if req.Preview == nil {
			return fail("the repository's folder is larger than 1 GB, which Railpack may not be given")
		}
		return fail("the repository's folder is larger than 1 GB, which a preview may not be built from")
	case out.broken: // unpacking ended first, and the fetch failed because of it
		if f := b.builderStopped(ctx, id, set); f != nil {
			return f
		}
		return notUnpacked()
	case err != nil || code != 0:
		if f := b.builderStopped(ctx, id, set); f != nil {
			return f
		}
		if err != nil {
			return fail("the repository could not be fetched: " + log.Redact(agent.CleanText(err.Error(), 200)))
		}
		return b.classify(log, code, set)
	}
	if uerr == nil {
		var c int
		if c, uerr = b.cfg.Docker.ExecExitCode(ctx, untar); uerr == nil && c != 0 {
			uerr = errors.New("tar failed")
		}
	}
	if uerr != nil {
		return notUnpacked()
	}
	return nil
}

func (b *Builder) removeExport(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, shortExec)
	defer cancel()
	_, _ = b.exec(ctx, id, []string{"rm", "-rf", exportDir, exportOwn, planDir, planOwn, policyFile}, nil, io.Discard, io.Discard)
}

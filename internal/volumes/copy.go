package volumes

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// The bytes of a copy: the volume's tar, gzip, the encrypted object, and the read-back.

// keyAAD is the class of the database backups' wrapped keys: like theirs, it is stored only in
// the object's header, so a restore opens it with a retired master key too.
const keyAAD = "backups/"

// copied is what was stored.
type copied struct {
	res                    agentops.VolumeStreamResult
	tree                   agentops.TreeSum
	dumpBytes, storedBytes int64
	dumpSHA                string
}

type counter struct {
	n int64
	h hash.Hash
}

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if c.h != nil {
		c.h.Write(p)
	}
	return len(p), nil
}

// progressWriter counts what the target took.
type progressWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (p progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.n.Add(int64(n))
	return n, err
}

var errStalled = errors.New("no progress")

// watch cancels once the progress stands still for stall, from when armed is true: before the
// first byte of the volume the app is still being stopped, which the copy's time limit bounds.
// It may start after its caller returned, so it is given stall and reads nothing of Deps.
func watch(ctx context.Context, cancel context.CancelCauseFunc, stall time.Duration, progress *atomic.Int64, armed *atomic.Bool) {
	t := time.NewTicker(max(stall/4, time.Millisecond))
	defer t.Stop()
	last, since := int64(-1), time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if p := progress.Load(); p != last || !armed.Load() {
				last, since = p, now
			} else if now.Sub(since) >= stall {
				cancel(errStalled)
				return
			}
		}
	}
}

// progressReader counts what was read: a restore and a read-back send nothing to the target.
type progressReader struct {
	r io.Reader
	n *atomic.Int64
}

func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n.Add(int64(n))
	return n, err
}

// uploadExtra is what completing the upload may take after the longest copy.
const uploadExtra = 10 * time.Minute

// serverPath is an absolute path inside a sentence; the slashes of a URL do not start one.
var serverPath = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(^|[\s"'(=])/[^/\s"'),:][^\s"'),:]*`)
})

// targetReason is why the target did not take a copy. Read tokens and MCP read it on the
// copy's row, and it goes out in the alert: a network error names hosts, addresses and the
// DNS server, so it becomes fixed words. The other sentences (ServerDock's own, and an S3
// status and code) are kept, without a path of this server. text is err with the secret
// taken out; the whole of it is only in the log.
func targetReason(err error, text string) string {
	var ne *stream.NetError
	cause := err
	if errors.As(err, &ne) {
		cause = ne.Cause
	}
	var dns *net.DNSError
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var late net.Error
	switch {
	case errors.As(cause, &dns) && dns.IsNotFound:
		return "its name was not found"
	case errors.As(cause, &cert):
		return "its certificate was not accepted"
	case ne == nil && dns == nil && !errors.As(cause, &op):
		return serverPath().ReplaceAllString(agent.CleanText(text, 250), "${1}(a path on the server)")
	case errors.Is(cause, context.DeadlineExceeded), errors.As(cause, &late) && late.Timeout():
		return "it did not answer in time"
	}
	return "the target could not be reached"
}

// copyOut streams the volume to the target under key. On any error nothing is left there.
func (d *Deps) copyOut(parent context.Context, key string, target, estimate int64, args agentops.VolumeOutArgs) (got copied, err error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	ctx, stop := context.WithTimeout(ctx, time.Duration(args.MaxS)*time.Second+uploadExtra)
	defer stop()
	var progress atomic.Int64
	var armed atomic.Bool
	go watch(ctx, cancel, d.stall, &progress, &armed)

	var place Place
	// explain says which limit, if any, ended the copy.
	explain := func(err error) error {
		var oe *agent.OpError
		var s *said
		switch {
		case errors.Is(context.Cause(ctx), errSilent):
			return &said{msg: errSilent.Error(), limit: true}
		case errors.As(err, &s):
			return s
		case errors.Is(context.Cause(ctx), errStalled):
			return &said{msg: "the upload made no progress for " + d.stall.String(), limit: true}
		case errors.Is(context.Cause(ctx), errTrickle):
			return &said{msg: "the copy " + errTrickle.Error(), limit: true}
		case parent.Err() != nil:
			return parent.Err()
		case errors.Is(err, deploy.ErrServerDisconnected):
			return &said{msg: serverGone}
		case errors.Is(err, yamux.ErrConnectionReset):
			return &said{msg: "the connection to the server was cut"}
		case errors.As(err, &oe) && oe.Code == agent.CodeTimeout, errors.Is(ctx.Err(), context.DeadlineExceeded):
			return &said{msg: "the copy did not finish within its time limit", limit: true}
		case errors.Is(err, agentops.ErrTarTooLarge), errors.As(err, &oe) && strings.Contains(oe.Msg, "size limit"):
			return &said{msg: "the volume is over the size limit of a copy (100 GB, 5 million entries)", limit: true}
		case errors.As(err, &oe):
			return &said{msg: agent.CleanText(oe.Msg, 300)}
		}
		d.Log.Warn("a volume copy could not be stored", "err", place.Scrub(err))
		return &said{msg: "the copy could not be stored in the backup target: " + targetReason(err, place.Scrub(err))}
	}
	place, err = d.Open(ctx, target, estimate, func(n int) { progress.Add(int64(n)) })
	if err != nil {
		return got, failf("the backup target could not be opened")
	}
	defer place.Close()

	var dataKey [32]byte
	if _, err := rand.Read(dataKey[:]); err != nil {
		return got, err
	}
	wrapped, err := d.Box.Seal(keyAAD+key, dataKey[:])
	if err != nil {
		return got, err
	}
	up, err := place.NewUpload(ctx, key)
	if err != nil {
		return got, explain(err)
	}
	done := false
	defer func() {
		if !done {
			up.Abort()
		}
	}()
	stored := &counter{}
	enc, err := stream.NewWriter(io.MultiWriter(progressWriter{up, &progress}, stored), dataKey[:], wrapped)
	if err != nil {
		return got, explain(err)
	}
	dump := &counter{h: sha256.New()}
	gz, _ := gzip.NewWriterLevel(io.MultiWriter(enc, dump), gzip.BestSpeed)
	// An enrolled server that never sends does not hold the job for the whole time limit: the
	// watches below start with the first byte.
	sent := d.silence(ctx, cancel, time.Duration(args.Grace)*time.Second+d.quiet)
	defer sent()
	got.res, err = d.ops(ctx).VolumeOut(ctx, args, func(r io.Reader) error {
		sent()
		armed.Store(true)
		r, slow := d.floor(ctx, cancel, r)
		defer slow()
		if a, ok := r.(interface{ OnAlive(func()) }); ok {
			a.OnAlive(func() { progress.Add(1) })
		}
		tee := io.TeeReader(progressReader{r, &progress}, gz)
		sum, err := agentops.SumTree(agentops.NewVolumeTar(bufio.NewReaderSize(tee, 32<<10), agentops.TarOptions{}))
		if err != nil {
			return err
		}
		got.tree = sum
		// What follows the archive is stored too, so it is bounded as the agent bounds it.
		switch n, err := io.CopyN(io.Discard, tee, maxAfterArchive+1); {
		case n > maxAfterArchive:
			return failf("the server sent more than 1 MB after the end of the archive")
		case !errors.Is(err, io.EOF):
			return err
		}
		return nil
	})
	if err != nil {
		return got, explain(err)
	}
	for _, c := range []io.Closer{gz, enc, up} {
		if err := c.Close(); err != nil {
			return got, explain(err)
		}
	}
	done = true
	got.dumpBytes, got.dumpSHA, got.storedBytes = dump.n, hex.EncodeToString(dump.h.Sum(nil)), stored.n
	return got, nil
}

// verify reads the object back, decrypts it and reads the tar to its end mark.
func (d *Deps) verify(parent context.Context, key string, target int64, want copied) (err error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	var progress atomic.Int64
	var armed atomic.Bool
	armed.Store(true)
	go watch(ctx, cancel, d.stall, &progress, &armed)
	defer func() {
		if err != nil && errors.Is(context.Cause(ctx), errStalled) {
			err = &said{msg: "the copy could not be read back: no progress for " + d.stall.String(), limit: true}
		}
	}()
	place, err := d.Open(ctx, target, 0, func(int) {})
	if err != nil {
		return failf("the copy could not be read back: the backup target could not be opened")
	}
	defer place.Close()
	bad := func(err error) error {
		d.Log.Warn("a volume copy did not pass its read-back", "err", place.Scrub(err))
		return failf("the copy could not be read back from the backup target")
	}
	body, _, err := place.GetObject(ctx, key)
	if err != nil {
		return bad(err)
	}
	defer body.Close()
	wrapped, rest, digest, err := stream.ReadHeader(progressReader{body, &progress})
	if err != nil {
		return bad(err)
	}
	open := d.OpenWrapped
	if open == nil {
		open = d.Box.Open
	}
	dataKey, err := open(keyAAD+key, wrapped)
	if err != nil {
		return bad(err)
	}
	rd, err := stream.NewReader(rest, dataKey, digest)
	if err != nil {
		return bad(err)
	}
	dump := &counter{h: sha256.New()}
	plain := io.TeeReader(rd, dump)
	gz, err := gzip.NewReader(plain)
	if err != nil {
		return bad(err)
	}
	sum, err := agentops.SumTree(agentops.NewVolumeTar(gz, agentops.TarOptions{}))
	if err != nil {
		return bad(err)
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return bad(err)
	}
	if _, err := io.Copy(io.Discard, plain); err != nil {
		return bad(err)
	}
	if sum != want.tree || dump.n != want.dumpBytes || hex.EncodeToString(dump.h.Sum(nil)) != want.dumpSHA ||
		sum.Entries != want.res.Entries || sum.Bytes != want.res.Bytes {
		return failf("the copy read back is not what was read from the volume")
	}
	return nil
}

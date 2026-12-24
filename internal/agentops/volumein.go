package agentops

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// volume_in (plan 0042): a restore fills a new, empty volume through a helper that is never
// started. The rules for Docker's archive endpoint, which TestVolumeInSendsOnlyACheckedPlainTar
// pins: a plain tar only (a compressed one can make an old Docker run a program of the image as
// root on the host), written again entry by entry, and never to a running container. Never send
// the bytes that came in as they are.

// drainMax bounds what may follow the tar's end mark in the data.
const drainMax = 1 << 20

const (
	// blockBytes is what the smallest file takes on disk.
	blockBytes = 4 << 10
	// minFreeInodes is kept free for everything else on Docker's disk.
	minFreeInodes = 100_000
)

// readStall is how long a reading of a volume may give nothing before it is given up.
var readStall = time.Minute

var errReadStalled = errors.New("agentops: the reading of the volume stands still")

func (h *handlers) volumeIn(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	var a VolumeInArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.Check(); err != nil {
		return nil, opErr(agent.CodeInvalid, "%v", err)
	}
	if err := h.checkVolumeName(VolumeArgs{Name: a.Volume, Service: a.Service}); err != nil {
		return nil, err
	}
	v, err := h.Docker.VolumeInspect(ctx, a.Volume)
	if err != nil {
		return nil, h.fail(ctx, agent.OpVolumeIn, err)
	}
	if err := h.checkOurVolume(v, a.Service); err != nil {
		return nil, err
	}
	if a.Bytes > 0 {
		if err := h.checkRestoreDisk(ctx, a.Bytes, a.Entries); err != nil {
			return nil, err
		}
	}
	in, done, release, err := out.Input(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	h.recoverCopies(ctx, true)
	helper, target, err := h.volumeHelper(ctx, a.Service, a.Volume, a.Image, heldNone, false)
	if err != nil {
		return nil, h.fail(ctx, agent.OpVolumeIn, err)
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), copyCleanupBound)
		defer ccancel()
		if err := h.Docker.ContainerRemove(cctx, helper); err != nil {
			h.Log.Warn("a volume copy's helper could not be removed", "id", helper[:12], "err", opLogText(cctx, err))
		}
	}()

	// The volume is proven empty here: a name that looked new can have been taken meanwhile.
	empty, err := h.sumVolume(ctx, helper, target)
	if err != nil {
		return nil, h.fail(ctx, agent.OpVolumeIn, err)
	}
	if empty.Entries > 1 {
		return nil, opErr(agent.CodeConflict, "the volume is not empty, so nothing was written")
	}

	// How much the volume takes on disk is only known once it is there, and the apps write to
	// the same disk.
	var got TreeSum
	full, err := h.watchDisk(ctx, func(ctx context.Context) error {
		fr := NewFrameReader(in)
		want, err := h.putTar(ctx, helper, target, fr)
		if err != nil {
			return h.copyInError(ctx, err)
		}
		if _, err := io.CopyN(io.Discard, fr, drainMax+1); !errors.Is(err, io.EOF) {
			if err == nil {
				err = opErr(agent.CodeInvalid, "data after the end of the archive")
			}
			return h.copyInError(ctx, err)
		}
		done()

		if got, err = h.sumVolume(ctx, helper, target); err != nil {
			return h.copyInError(ctx, err)
		}
		if got != want {
			return opErr(agent.CodeConflict, "the volume that was written is not what the copy holds")
		}
		return nil
	})
	if full {
		h.Log.Warn("a restore was stopped for lack of disk space", "volume", a.Volume)
	}
	if err != nil {
		return nil, err
	}
	return VolumeStreamResult{Entries: got.Entries, Bytes: got.Bytes, TreeSHA256: got.SHA256}, nil
}

func (h *handlers) sumVolume(ctx context.Context, helper, target string) (TreeSum, error) {
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(readStall, func() { cancel(errReadStalled) })
	defer quiet.Stop()
	sum, err := func() (TreeSum, error) {
		body, err := h.Docker.ArchiveGet(rctx, helper, target+"/.")
		if err != nil {
			return TreeSum{}, err
		}
		defer func() { _ = body.Close() }()
		return SumTree(NewVolumeTar(&aliveReader{body, quiet}, TarOptions{SkipDevices: true}))
	}()
	if err != nil && errors.Is(context.Cause(rctx), errReadStalled) {
		return sum, opErr(agent.CodeTimeout, "reading the volume back made no progress for %s", readStall)
	}
	return sum, err
}

// aliveReader puts off the end of a stalled reading with every byte.
type aliveReader struct {
	r     io.Reader
	quiet *time.Timer
}

func (a *aliveReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.quiet.Reset(readStall)
	}
	return n, err
}

// putTar checks the tar from r, writes it again under the volume's mount path and gives that to
// Docker at "/": only so do the root's owner and mode, setuid bits and relative links survive.
func (h *handlers) putTar(ctx context.Context, helper, target string, r io.Reader) (TreeSum, error) {
	prefix := strings.TrimPrefix(target, "/") + "/"
	pr, pw := io.Pipe()
	type written struct {
		sum TreeSum
		err error
	}
	done := make(chan written, 1)
	go func() {
		vt := NewVolumeTar(r, TarOptions{})
		tw := tar.NewWriter(pw)
		var t treeHasher
		err := func() error {
			for {
				hdr, err := vt.Next()
				if errors.Is(err, io.EOF) {
					return tw.Close()
				}
				if err != nil {
					return err
				}
				out := *hdr
				out.Format, out.Uname, out.Gname = tar.FormatPAX, "", ""
				out.Name = prefix + walkName(hdr.Name)
				if hdr.Typeflag == tar.TypeDir && !strings.HasSuffix(out.Name, "/") {
					out.Name += "/"
				}
				if hdr.Typeflag == tar.TypeLink {
					out.Linkname = prefix + walkName(hdr.Linkname)
				}
				// A record of the old name would win over Name and Linkname.
				out.PAXRecords = maps.Clone(hdr.PAXRecords)
				maps.DeleteFunc(out.PAXRecords, func(k, _ string) bool {
					return k == "path" || k == "linkpath"
				})
				if err := tw.WriteHeader(&out); err != nil {
					return err
				}
				if err := t.add(hdr, vt, tw); err != nil {
					return err
				}
			}
		}()
		pw.CloseWithError(err) // nil: the end of a complete tar
		done <- written{t.result(), err}
	}()
	perr := h.Docker.ArchivePut(ctx, helper, "/", pr)
	pr.CloseWithError(errors.New("docker stopped reading")) // ends the writer if Docker gave up
	w := <-done
	if w.err != nil && !errors.Is(w.err, io.ErrClosedPipe) && !strings.Contains(w.err.Error(), "docker stopped reading") {
		return w.sum, w.err // what was wrong with the data says more than Docker's answer
	}
	if perr != nil {
		return w.sum, perr
	}
	return w.sum, w.err
}

func (h *handlers) copyInError(ctx context.Context, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case errors.Is(err, ErrFrameAborted):
		return opErr(agent.CodeCancelled, "the sender gave up before the copy was complete")
	case errors.Is(err, ErrTarRefused), errors.Is(err, ErrTarTooLarge):
		return opErr(agent.CodePolicy, "%v", err)
	case ctx.Err() == nil && (errors.Is(err, ErrTarTruncated) || errors.Is(err, io.ErrUnexpectedEOF)):
		return opErr(agent.CodeInvalid, "the copy's data ended early")
	}
	return h.fail(ctx, agent.OpVolumeIn, err)
}

// checkRestoreDisk refuses a restore that would leave Docker's disk full. A figure that cannot
// be read refuses too: how large the volume gets is known, the room for it is not.
func (h *handlers) checkRestoreDisk(ctx context.Context, bytes, entries int64) error {
	root, err := h.Docker.DataRoot(ctx)
	if err != nil {
		return h.fail(ctx, agent.OpVolumeIn, err)
	}
	free, ferr := uint64(0), errors.New("no data root")
	if root != "" {
		free, ferr = h.freeBytes(root)
	}
	if ferr != nil {
		return opErr(agent.CodeDiskFull, "the free disk space cannot be read, so nothing was restored")
	}
	if total := uint64(bytes) + uint64(entries)*blockBytes + policy.MinFreeBytes; free < total {
		return opErr(agent.CodeDiskFull, "not enough free disk space: the restore needs %d MB and %d MB are free", (total+1<<20-1)>>20, free>>20)
	}
	if inodes, ok := h.freeInodes(root); ok && inodes < uint64(entries)+minFreeInodes {
		return opErr(agent.CodeDiskFull, "not enough free inodes on Docker's disk: the restore needs %d and %d are free", uint64(entries)+minFreeInodes, inodes)
	}
	return nil
}

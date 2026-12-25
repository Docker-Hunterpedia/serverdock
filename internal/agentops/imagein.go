package agentops

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// image_in and built_images_remove (plan 0045): a built image comes to this server over the
// agent channel, under the panel's name for it, and goes again when it is no version of its
// service any more. The panel is not trusted with more than that: the archive is checked
// here as the panel checks it (but for unpacking the layers, ADR 0044), and only names this
// agent gave are ever removed.

// ImageInResult is the image_in result: the id this server's Docker gives the image.
type ImageInResult struct {
	ID string `json:"id"`
}

// BuiltImagesRemoveResult is how many names built_images_remove removed.
type BuiltImagesRemoveResult struct {
	Removed int `json:"removed"`
}

// mayRun reports whether a container may be made from the image: on a remote agent only one
// it pulled or loaded itself.
func (h *handlers) mayRun(id string) bool {
	return h.pulled == nil || h.pulled.has(id) || h.built.hasID(id)
}

const msgImageBusy = "another built image is being loaded or removed on this server; try again when it has ended"

// gone reports that Docker has no image under ref. Anything else than "not found" is no.
func (h *handlers) gone(ctx context.Context, ref string) bool {
	_, err := h.Docker.ImageInspect(ctx, ref)
	return errors.Is(err, dockerapi.ErrNotFound)
}

func (h *handlers) imageIn(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	ctx = context.WithValue(ctx, quietDocker{}, true)
	var a ImageInArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.Check(); err != nil {
		return nil, opErr(agent.CodeInvalid, "%v", err)
	}
	// A clean-up after a deploy holds the lock for a moment: a finished build waits for it.
	wait := time.NewTimer(h.imageWait)
	defer wait.Stop()
	select {
	case h.imageLock <- struct{}{}:
		defer func() { <-h.imageLock }()
	case <-wait.C:
		return nil, opErr(agent.CodeConflict, msgImageBusy)
	case <-ctx.Done():
		return nil, opErr(agent.CodeCancelled, "cancelled")
	}
	old, listed := h.built.get(a.Ref)
	switch info, err := h.Docker.ImageInspect(ctx, a.Ref); {
	case errors.Is(err, dockerapi.ErrNotFound):
	case err != nil:
		return nil, h.fail(ctx, agent.OpImageIn, err)
	case !listed || old.notOurs(info.ID):
		return nil, opErr(agent.CodeConflict, "an image of this name is here already and ServerDock did not load it")
	}
	// The name is saved before the load, so that what a cut-off load left can be removed.
	err := h.built.add(a.Ref, func(ref string) bool { return h.gone(ctx, ref) })
	switch {
	case errors.Is(err, errBuiltFull):
		return nil, opErr(agent.CodeConflict, "this server's list of built images is full (%d); deploy or remove services to free it", maxBuilt)
	case err != nil:
		h.Log.Warn("the built image's name could not be saved", "err", agent.CleanText(err.Error(), 128))
		return nil, opErr(agent.CodeUnavailable, "the image's name could not be saved, so it was not loaded")
	}

	ictx, interrupt := context.WithCancelCause(ctx)
	defer interrupt(nil)
	in, done, release, err := out.Input(ictx)
	if err != nil {
		return nil, err
	}
	defer release()
	id, err := build.Load(ctx, h.Docker, &doneAtEnd{r: NewFrameReader(in), done: done}, build.LoadOptions{
		Ref: a.Ref, Arch: runtime.GOARCH, Free: h.DiskFree, Interrupt: interrupt, FromStart: true,
	})
	if err != nil {
		if build.NameLeft(err) {
			h.Log.Warn("the image of a failed load could not be removed", "image", a.Ref)
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if !listed && !build.NameMayAppear(err) && h.gone(cctx, a.Ref) {
			if derr := h.built.drop(a.Ref); derr != nil {
				h.Log.Warn("the list of built images could not be saved", "err", agent.CleanText(derr.Error(), 128))
			}
		}
		return nil, h.imageInError(ctx, err)
	}
	// Without its id on the list the image cannot be started after a restart. The name stays,
	// so a clean-up takes it.
	if err := h.built.setID(a.Ref, id); err != nil {
		h.Log.Warn("the built image's id could not be saved", "err", agent.CleanText(err.Error(), 128))
		return nil, opErr(agent.CodeUnavailable, "the image was loaded, but its id could not be saved")
	}
	return ImageInResult{ID: id}, nil
}

// doneAtEnd tells the protocol that the data is complete, so that from then on a panel that
// goes away ends the load while Docker is still unpacking it.
type doneAtEnd struct {
	r    io.Reader
	done func()
}

func (d *doneAtEnd) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if errors.Is(err, io.EOF) {
		d.done()
	}
	return n, err
}

// imageInError words why a load was not done. Docker's own words stay in the log.
func (h *handlers) imageInError(ctx context.Context, err error) error {
	code := ""
	switch {
	case errors.Is(err, ErrFrameAborted):
		return opErr(agent.CodeCancelled, "the sender gave up before the image was complete")
	case build.Refused(err), errors.Is(err, build.ErrLoadLabel), errors.Is(err, build.ErrLoadPlatform), errors.Is(err, build.ErrLoadOtherID), errors.Is(err, build.ErrLoadNotExact):
		code = agent.CodePolicy
	case errors.Is(err, build.ErrLoadTooBig):
		code = agent.CodeInvalid
	case errors.Is(err, build.ErrLoadTooLong):
		code = agent.CodeTimeout
	case errors.Is(err, build.ErrLoadStalled):
		code = agent.CodeStalled
	case errors.Is(err, build.ErrLoadDiskFull), errors.Is(err, build.ErrLoadNoDisk):
		code = agent.CodeDiskFull
	case errors.Is(err, build.ErrLoadDocker), errors.Is(err, build.ErrLoadNotThere):
		h.Log.Warn("a built image could not be loaded", "err", agent.CleanText(err.Error(), 200))
		if errors.Is(err, dockerapi.ErrDiskFull) {
			return opErr(agent.CodeDiskFull, "no space left on device")
		}
		return opErr(agent.CodeDocker, msgDockerFailed)
	case errors.Is(err, ErrFrameTooLarge), errors.Is(err, io.ErrUnexpectedEOF):
		return opErr(agent.CodeInvalid, "the image's data ended early")
	default:
		return h.fail(ctx, agent.OpImageIn, err)
	}
	return opErr(code, "%v", err)
}

// newerName reports that Docker holds the image id under a name of this service that was
// listed later, so that an older name can go without the image: a build from cache gives one
// image the next name, and a list full of them would refuse every load. The newest stays.
func (h *handlers) newerName(ctx context.Context, later []builtImage, prefix, id string) bool {
	for _, e := range later {
		if !strings.HasPrefix(e.Ref, prefix) || e.ID != id {
			continue
		}
		if info, err := h.Docker.ImageInspect(ctx, e.Ref); err == nil && info.ID == id {
			return true
		}
	}
	return false
}

func (h *handlers) builtImagesRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a BuiltImagesRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.Check(); err != nil {
		return nil, opErr(agent.CodeInvalid, "%v", err)
	}
	select {
	case h.imageLock <- struct{}{}:
		defer func() { <-h.imageLock }()
	default: // a clean-up runs again later
		return nil, opErr(agent.CodeConflict, msgImageBusy)
	}
	containers, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true})
	if err != nil {
		return nil, h.fail(ctx, agent.OpBuiltImagesRemove, err)
	}
	stays := map[string]bool{}
	for _, c := range containers {
		stays[c.ImageID] = true
	}
	for _, id := range a.Keep {
		stays[id] = true
	}
	var res BuiltImagesRemoveResult
	var failed error
	prefix := "serverdock.invalid/s" + strconv.FormatInt(a.Service, 10) + ":b"
	list := h.built.all()
	for i, e := range list {
		number, ours := strings.CutPrefix(e.Ref, prefix)
		if n, err := strconv.ParseInt(number, 10, 64); !ours || err != nil || n >= a.Below {
			continue
		}
		info, err := h.Docker.ImageInspect(ctx, e.Ref)
		switch {
		case errors.Is(err, dockerapi.ErrNotFound) && e.unsure():
			continue
		case errors.Is(err, dockerapi.ErrNotFound):
		case err != nil:
			failed = err
			continue
		case (stays[info.ID] || stays[e.ID]) && !h.newerName(ctx, list[i+1:], prefix, info.ID):
			continue
		case e.notOurs(info.ID): // somebody else's image: only our entry goes
		default:
			// By name and unforced: an image with another name too loses only ours.
			if err := h.Docker.ImageUntag(ctx, e.Ref); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				failed = err
				continue
			}
			res.Removed++
		}
		if err := h.built.drop(e.Ref); err != nil {
			h.Log.Warn("the list of built images could not be saved", "err", agent.CleanText(err.Error(), 128))
		}
	}
	if failed != nil {
		return nil, h.fail(ctx, agent.OpBuiltImagesRemove, failed)
	}
	return res, nil
}

// imageWriter is what ImageIn gives its producer: a writer that also says when the server
// has answered already.
type imageWriter struct {
	*bufio.Writer
	answered <-chan struct{} // nil when the caller cannot tell
}

func (w imageWriter) Answered() <-chan struct{} { return w.answered }

// ImageIn sends the archive produce writes to the server, under ref, and returns the id its
// Docker reports. The writer has an Answered() channel, closed when the server has answered
// before the end, so that a producer that waits on its source can give up. An error of produce ends the send without the data's end mark, so nothing
// is loaded.
func (c *Client) ImageIn(ctx context.Context, ref string, produce func(w io.Writer) error) (string, error) {
	a := ImageInArgs{Ref: ref}
	if err := a.Check(); err != nil {
		return "", err
	}
	ic, ok := c.c.(InputCaller)
	if !ok {
		return "", errors.New("agentops: this caller cannot send images")
	}
	var perr error
	early := false
	sw := &streamWriter{}
	raw, err := ic.CallInput(ctx, agent.OpImageIn, a, func(w io.Writer) error {
		sw.w = w
		fw := NewFrameWriter(sw)
		bw := bufio.NewWriterSize(fw, MaxFrame)
		out := imageWriter{Writer: bw}
		if a, ok := w.(interface{ Answered() <-chan struct{} }); ok {
			out.answered = a.Answered()
		}
		if perr = produce(out); perr == nil {
			perr = bw.Flush()
		}
		select {
		case <-out.answered:
			early = true
		default:
		}
		if perr != nil {
			_ = fw.Abort()
			return nil // the agent answers, and has dropped the image when it does
		}
		return fw.Close()
	})
	var oe *agent.OpError
	// A write that the agent's refusal ended is not the data's own failure.
	refused := (early || sw.err != nil && errors.Is(perr, sw.err)) && errors.As(err, &oe)
	if perr != nil && !refused {
		return "", perr
	}
	if err != nil {
		return "", err
	}
	var res ImageInResult
	if err := agent.DecodeArgs(raw, &res); err != nil || !imageIDRe().MatchString(res.ID) {
		return "", bad(agent.OpImageIn, "result")
	}
	return res.ID, nil
}

// BuiltImagesRemove removes a service's built images that are no version any more.
func (c *Client) BuiltImagesRemove(ctx context.Context, a BuiltImagesRemoveArgs) (int, error) {
	if err := a.Check(); err != nil {
		return 0, err
	}
	var res BuiltImagesRemoveResult
	if err := c.call(ctx, agent.OpBuiltImagesRemove, a, &res, nil); err != nil {
		return 0, err
	}
	if res.Removed < 0 || res.Removed > maxBuilt {
		return 0, bad(agent.OpBuiltImagesRemove, "result")
	}
	return res.Removed, nil
}

package agentops

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Volume copies (plan 0042): the volume is read through the archive endpoint of a helper
// container that is never started, and its tar goes to the control plane in frames.

const (
	volumeHelperRepo = "serverdock.local/volume-helper"
	volumeHelperTag  = "1"
	heldNone         = "none"
	// copyCleanupBound bounds the app's start and the helper's removal, which run whatever
	// happened to the copy.
	copyCleanupBound = 2 * time.Minute

	msgCopyCutOff = "the volume could not be read to its end: a file changed while it was read, or could not be read"
)

// helperImage is the image of a volume copy's helper: an empty one imported here, so that no
// foreign file system is involved, or fallback when that cannot be made.
func (h *handlers) helperImage(ctx context.Context, fallback string) (string, error) {
	ref := volumeHelperRepo + ":" + volumeHelperTag
	info, err := h.Docker.ImageInspect(ctx, ref)
	if errors.Is(err, dockerapi.ErrNotFound) {
		if err = h.Docker.ImageImportEmpty(ctx, volumeHelperRepo, volumeHelperTag); err == nil {
			info, err = h.Docker.ImageInspect(ctx, ref)
		}
	}
	if err == nil && len(info.Volumes) == 0 {
		return info.ID, nil
	}
	if fallback != "" {
		return fallback, nil
	}
	if err == nil {
		err = errors.New("the helper image's name is taken by another image")
	}
	return "", err
}

// volumeHelper creates the never-started container through which the volume is reached. It
// returns the container and where the volume is mounted in it.
func (h *handlers) volumeHelper(ctx context.Context, service int64, volume, fallback, held string, readOnly bool) (id, target string, err error) {
	img, err := h.helperImage(ctx, fallback)
	if err != nil {
		return "", "", err
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	nonce := hex.EncodeToString(b[:])
	target = "/sd-volume-" + nonce
	spec := dockerapi.CreateSpec{
		Image:  img,
		Cmd:    []string{policy.VolumeHelperCmd},
		Labels: map[string]string{LabelManaged: "1", LabelInstance: h.Instance, policy.LabelVolumeCopy: held},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "none", Config: map[string]string{}},
			NetworkMode:   "none", PidsLimit: policy.PidsLimit,
			Mounts:      []dockerapi.Mount{{Type: "volume", Source: volume, Target: target, ReadOnly: readOnly, VolumeOptions: &dockerapi.VolumeOptions{NoCopy: true}}},
			SecurityOpt: []string{"no-new-privileges:true"},
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	exp := policy.VolumeHelperExpect{Instance: h.Instance, ImageID: img, Volume: volume, Target: target, Held: held, ReadOnly: readOnly}
	id, err = h.Docker.ContainerCreate(ctx, "sd-"+h.Instance[:8]+"-volume-copy-s"+strconv.FormatInt(service, 10)+"-"+nonce, spec, func(body []byte) error {
		return policy.CheckVolumeHelper(body, exp)
	})
	return id, target, err
}

// holdTarget is the container to stop for a copy: the service's own, with this volume. A
// stopped one is not held, so that the copy does not start what someone stopped.
func (h *handlers) holdTarget(ctx context.Context, op, id string, service int64, volume string) (*dockerapi.ContainerInfo, error) {
	info, err := h.owned(ctx, op, id)
	if err != nil {
		return nil, err
	}
	if info.Labels[LabelService] != strconv.FormatInt(service, 10) ||
		!slices.ContainsFunc(info.Mounts, func(m dockerapi.ContainerMount) bool { return m.Name == volume }) {
		return nil, opErr(agent.CodeConflict, "the container to stop does not use this volume")
	}
	if !info.State.Running && !info.State.Restarting {
		return nil, nil
	}
	return &info, nil
}

// noOtherWriter refuses a copy of a stopped app while another container can write to the
// volume: the copy would pass as a whole one. Every running container counts, whoever made it,
// but those in holds.
func (h *handlers) noOtherWriter(ctx context.Context, v dockerapi.VolumeInfo, holds []dockerapi.ContainerInfo) error {
	running, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{})
	if err != nil {
		return h.fail(ctx, agent.OpVolumeOut, err)
	}
	for _, c := range running {
		if slices.ContainsFunc(holds, func(i dockerapi.ContainerInfo) bool { return i.ID == c.ID }) {
			continue
		}
		other, err := h.Docker.ContainerInspect(ctx, c.ID)
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue
		} else if err != nil {
			return h.fail(ctx, agent.OpVolumeOut, err)
		}
		if (other.State.Running || other.State.Restarting) && slices.ContainsFunc(other.Mounts, func(m dockerapi.ContainerMount) bool { return writesTo(m, v) }) {
			return opErr(agent.CodeConflict, "another running container can write to this volume, so the copy could not be trusted: stop that container, or copy while the app runs")
		}
	}
	return nil
}

// writesTo reports whether a container can write to the volume through this mount: the volume
// itself, or a bind of its folder or of a folder inside it. A bind of a folder above it is what
// backup and monitoring tools have, and does not count. A path given through a symbolic link is
// not recognised.
func writesTo(m dockerapi.ContainerMount, v dockerapi.VolumeInfo) bool {
	if !m.Writable {
		return false
	}
	if m.Name == v.Name {
		return true
	}
	if m.Source == "" || v.Mountpoint == "" {
		return false
	}
	source, folder := path.Clean(m.Source), path.Clean(v.Mountpoint)
	return source == folder || strings.HasPrefix(source, folder+"/")
}

// startHeld starts the container that was stopped for a copy.
func (h *handlers) startHeld(ctx context.Context, info dockerapi.ContainerInfo) error {
	if err := h.noHelper(ctx, agent.OpVolumeOut, info); err != nil {
		return err
	}
	if err := h.Docker.ContainerStart(ctx, info.ID); err != nil && !errors.Is(err, dockerapi.ErrNotModified) {
		return err
	}
	return nil
}

// startAllHeld starts every one of them; one that cannot does not keep the others down.
func (h *handlers) startAllHeld(ctx context.Context, infos []dockerapi.ContainerInfo) error {
	errs := make([]error, len(infos))
	eachHeld(len(infos), startsAtOnce, func(i int) {
		if err := h.startHeld(ctx, infos[i]); err != nil {
			errs[i] = fmt.Errorf("%s: %w", infos[i].ID[:12], err)
		}
	})
	return errors.Join(errs...)
}

// startsAtOnce is how many containers are started side by side: a small server starts five
// together at most. They are stopped all at once, since each stop takes up to the app's grace
// time, which one after the other would add to the time the app is down.
const startsAtOnce = 5

// eachHeld runs fn(0..n-1), at most limit at a time, and waits.
func eachHeld(n, limit int, fn func(i int)) {
	var wg sync.WaitGroup
	gate := make(chan struct{}, limit)
	for i := range n {
		gate <- struct{}{}
		wg.Go(func() {
			defer func() { <-gate }()
			fn(i)
		})
	}
	wg.Wait()
}

func (h *handlers) volumeOut(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	ctx = context.WithValue(ctx, quietDocker{}, true)
	var a VolumeOutArgs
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
		return nil, h.fail(ctx, agent.OpVolumeOut, err)
	}
	if err := h.checkOurVolume(v, a.Service); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(a.MaxS)*time.Second)
	defer cancel()
	data, release, err := out.Data(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	var holds []dockerapi.ContainerInfo // the ones that run: a stopped one stays stopped
	if a.Hold != "" {
		for _, id := range append([]string{a.Hold}, a.Also...) {
			info, err := h.holdTarget(ctx, agent.OpVolumeOut, id, a.Service, a.Volume)
			if err != nil {
				return nil, err
			}
			if info != nil {
				holds = append(holds, *info)
			}
		}
	}
	if !a.Live {
		if err := h.noOtherWriter(ctx, v, holds); err != nil {
			return nil, err
		}
	}
	held := heldNone
	if len(holds) > 0 {
		ids := make([]string, len(holds))
		for i, c := range holds {
			ids[i] = c.ID
		}
		held = strings.Join(ids, ",")
	}
	h.recoverCopies(ctx, true)
	helper, target, err := h.volumeHelper(ctx, a.Service, a.Volume, a.Image, held, true)
	if err != nil {
		return nil, h.fail(ctx, agent.OpVolumeOut, err)
	}

	// The app comes back when the copy is read, and at once when the op is cancelled, the
	// connection is lost or the time is up, even while a write to the hub still hangs. The
	// helper stays while the app could not be started: an agent that starts again tries then.
	var once sync.Once
	var stopped time.Time
	var holdMS int64
	started := true
	restart := func() {
		once.Do(func() {
			if len(holds) == 0 {
				return
			}
			cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), copyCleanupBound)
			defer ccancel()
			if err := h.startAllHeld(cctx, holds); err != nil {
				started = false
				h.Log.Error("the app could not be started again after its volume was copied", "err", opLogText(cctx, err))
			}
			holdMS = time.Since(stopped).Milliseconds()
		})
	}
	defer func() {
		restart()
		if !started {
			return
		}
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), copyCleanupBound)
		defer ccancel()
		h.removeHelper(cctx, helper)
	}()
	if len(holds) > 0 {
		stopped = time.Now()
		// A stop that Docker has begun goes on when its request is cancelled: a start sent
		// meanwhile would find the app "already running", and it would stop afterwards. So the
		// stop is waited for, whatever happens to the copy.
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(a.Grace)*time.Second+copyCleanupBound)
		errs := make([]error, len(holds))
		eachHeld(len(holds), len(holds), func(i int) { errs[i] = h.Docker.Stop(sctx, holds[i].ID, a.Grace) })
		scancel()
		if err := errors.Join(errs...); err != nil {
			return nil, h.fail(ctx, agent.OpVolumeOut, err)
		}
		if ctx.Err() != nil {
			return nil, h.copyError(ctx, ctx.Err())
		}
		unwatch := context.AfterFunc(ctx, restart)
		defer unwatch()
	}

	fw := NewFrameWriter(data)
	res, err := h.copyOut(ctx, helper, target, fw, a.Live, fw.Alive)
	if err != nil {
		_ = fw.Abort()
		return nil, err
	}
	// Looked again while the app is still stopped: a container started during the stop or the
	// reading, one of the app's own started by hand too, would have written unseen. One that both
	// starts and ends between the two looks is missed.
	if !a.Live {
		if err := h.noOtherWriter(ctx, v, nil); err != nil {
			_ = fw.Abort()
			return nil, err
		}
	}
	restart()
	res.HoldMS = holdMS
	if err := fw.Close(); err != nil {
		return nil, opErr(agent.CodeCancelled, "the copy could not be sent")
	}
	return res, nil
}

// The bounds of a copy beside the running app, whose files change while Docker reads them.
const (
	maxCopyAttempts = 20 // readings of the archive in all
	maxStuck        = 5  // readings in a row that got no further
	maxChangedNames = 5
)

// copyOut reads the helper's volume and writes its tar, checked and written again, to w.
//
// Docker cuts its archive off at a file that shrank, or could not be opened, while it was read
// (one that only grew is simply cut at its old size). Beside a running app (live) that does not
// fail the copy: the file is padded to its size, or left out when nothing of it was read, the
// archive is read again and everything up to that name is skipped. Docker walks a directory in
// byte order of the names, so "up to that name" means the same in every reading.
func (h *handlers) copyOut(ctx context.Context, helper, target string, w io.Writer, live bool, alive func() error) (VolumeStreamResult, error) {
	bw := bufio.NewWriterSize(w, MaxFrame)
	c := &volumeCopy{tw: tar.NewWriter(bw), live: live, buf: make([]byte, 32<<10), left: map[string]bool{}, alive: alive}
	stuck := 0
	for attempt := 1; ; attempt++ {
		before, had := c.resume, c.resumed
		err := c.read(ctx, h, helper, target)
		if err == nil {
			break
		}
		if !live || !errors.Is(err, errCut) || ctx.Err() != nil {
			return c.res, h.copyError(ctx, err)
		}
		if c.resumed && (!had || walksAfter(c.resume, before)) {
			stuck = 0
		} else {
			stuck++
		}
		if stuck >= maxStuck || attempt >= maxCopyAttempts {
			// No name: this text is stored, alerted and readable with a read token. The agent's
			// log has it.
			h.Log.Warn("a live volume copy was given up: a file kept changing", "names", c.res.ChangedNames)
			return c.res, opErr(agent.CodeConflict, "a file kept changing while it was read, so the copy was given up: choose Stop the app")
		}
	}
	if err := c.tw.Close(); err != nil {
		return c.res, h.copyError(ctx, err)
	}
	if err := bw.Flush(); err != nil {
		return c.res, h.copyError(ctx, err)
	}
	return c.res, nil
}

func (h *handlers) copyError(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return opErr(agent.CodeTimeout, "the copy took longer than its limit")
	case ctx.Err() != nil:
		return opErr(agent.CodeCancelled, "cancelled")
	case errors.Is(err, ErrTarTooLarge):
		return opErr(agent.CodeConflict, "the volume is over the size limit of a copy")
	case errors.Is(err, ErrTarRefused):
		return opErr(agent.CodeConflict, "%v", err)
	case errors.Is(err, errCut), errors.Is(err, ErrTarTruncated), errors.Is(err, io.ErrUnexpectedEOF):
		return opErr(agent.CodeDocker, msgCopyCutOff)
	}
	return h.fail(ctx, agent.OpVolumeOut, err)
}

// errCut marks a reading of Docker's archive that ended early.
var errCut = errors.New("agentops: Docker's archive ended early")

// volumeCopy is one volume_out's output over one or more readings.
type volumeCopy struct {
	tw      *tar.Writer
	live    bool
	buf     []byte
	res     VolumeStreamResult
	resume  string // the walk name of the last entry dealt with
	resumed bool
	left    map[string]bool // walk names left out, so that no hard link points at nothing

	alive    func() error // tells the reader of the copy that a reading is going on
	skipping bool         // the present reading has not yet got past what was sent
	told     time.Time
}

// aliveEvery is how often a reading that sends nothing says so; the copy's limit for no
// progress is a minute.
var aliveEvery = 5 * time.Second

// skipReader says that the agent is at work while it reads what was sent before.
type skipReader struct {
	r io.Reader
	c *volumeCopy
}

func (s skipReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if c := s.c; n > 0 && c.skipping && time.Since(c.told) >= aliveEvery {
		c.told = time.Now()
		if werr := c.alive(); werr != nil {
			return n, werr
		}
	}
	return n, err
}

// walkName is an entry's path as Docker walks it; "" is the volume's root.
func walkName(name string) string {
	return strings.Trim(strings.TrimPrefix(name, "."), "/")
}

// walksAfter reports whether Docker's walk reaches a after b.
func walksAfter(a, b string) bool {
	return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/")) > 0
}

func (c *volumeCopy) changed(name string) {
	c.res.Changed++
	if len(c.res.ChangedNames) < maxChangedNames {
		c.res.ChangedNames = append(c.res.ChangedNames, agent.CleanText(name, 120))
	} else { // the last is the newest, for the message of a copy that is given up
		c.res.ChangedNames[maxChangedNames-1] = agent.CleanText(name, 120)
	}
}

// read takes one reading of the archive and writes what comes after the last one.
func (c *volumeCopy) read(ctx context.Context, h *handlers, helper, target string) error {
	body, err := h.Docker.ArchiveGet(ctx, helper, target+"/.")
	if err != nil {
		return err
	}
	defer body.Close()
	c.skipping = c.resumed
	vt := NewVolumeTar(skipReader{body, c}, TarOptions{SkipDevices: true})
	cut := func(err error) error {
		if errors.Is(err, ErrTarTruncated) || errors.Is(err, io.ErrUnexpectedEOF) {
			return errCut
		}
		return err
	}
	for {
		hdr, err := vt.Next()
		if errors.Is(err, io.EOF) {
			c.res.Skipped = vt.Skipped()
			return nil
		}
		if err != nil {
			return cut(err)
		}
		name := walkName(hdr.Name)
		if c.resumed && !walksAfter(name, c.resume) {
			continue
		}
		c.skipping = false
		if hdr.Typeflag == tar.TypeLink && c.left[walkName(hdr.Linkname)] {
			c.left[name] = true
			c.changed(name)
			continue
		}
		// The first piece before the header: a file of which nothing can be read is left out.
		n, rerr := 0, error(nil)
		if hdr.Typeflag == tar.TypeReg && hdr.Size > 0 {
			n, rerr = io.ReadAtLeast(vt, c.buf, 1)
			if n == 0 {
				if c.live {
					c.left[name] = true
					c.changed(name)
					c.resume, c.resumed = name, true
				}
				return cut(rerr)
			}
		}
		hdr.Format, hdr.Uname, hdr.Gname = tar.FormatPAX, "", ""
		if err := c.tw.WriteHeader(hdr); err != nil {
			return err
		}
		written := int64(0)
		for {
			if n > 0 {
				if _, err := c.tw.Write(c.buf[:n]); err != nil {
					return err
				}
				written += int64(n)
			}
			if rerr != nil || hdr.Typeflag != tar.TypeReg || hdr.Size == 0 {
				break
			}
			n, rerr = vt.Read(c.buf)
		}
		if hdr.Typeflag == tar.TypeReg && written < hdr.Size {
			if !c.live {
				return errCut
			}
			clear(c.buf)
			for left := hdr.Size - written; left > 0; {
				k := min(left, int64(len(c.buf)))
				if _, err := c.tw.Write(c.buf[:k]); err != nil {
					return err
				}
				left -= k
			}
			c.changed(name)
		}
		c.res.Entries++
		if hdr.Typeflag == tar.TypeReg {
			c.res.Bytes += hdr.Size
		}
		c.resume, c.resumed = name, true
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return cut(rerr)
		}
	}
}

// removeHelper removes a copy's helper, or remembers it: left there, it keeps its volume from
// being removed, and the next start would start the app it names, stopped by a person or not.
func (h *handlers) removeHelper(ctx context.Context, id string) {
	if err := h.Docker.ContainerRemove(ctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		h.leftHelpers.Store(id, nil)
		h.Log.Warn("a volume copy's helper could not be removed; the next container list tries again", "id", id[:12], "err", opLogText(ctx, err))
		return
	}
	h.leftHelpers.Delete(id)
}

// recoverAtStartBound bounds the look at start: the agent has to report ready and dial.
const recoverAtStartBound = time.Minute

// RecoverCopies starts what a cut-off volume copy left stopped, without waiting for the control
// plane to ask for the containers: an enrolled agent calls it with its container_list handler
// before it dials, so that a server that restarted during a copy with Stop runs its app also
// while the panel is away. If listing the helpers failed here, the first container list does it
// again; an app that did not start is not tried again, the control plane's sync starts it.
func RecoverCopies(ctx context.Context, list agent.Handler, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, recoverAtStartBound)
	defer cancel()
	if _, err := list(ctx, json.RawMessage("{}"), nil); err != nil {
		log.Warn("the containers could not be looked at; a cut-off volume copy is looked at again when the panel asks", "err", agent.CleanText(err.Error(), 200))
	}
}

// recoverCopies runs once per process, at the first container list (the resync's, as it
// starts) or before the first copy: a copy that was cut off by the agent's end left its
// helper, which names the container it had stopped. That container is started, unless another
// running container mounts the volume or a database helper of the service exists (the resync
// settles it then, so that an old version never starts beside a newer one). starting says that
// a copy is about to make a helper, after which this must never run again.
func (h *handlers) recoverCopies(ctx context.Context, starting bool) {
	h.recoverMu.Lock()
	defer h.recoverMu.Unlock()
	// Only what this process failed to remove: another helper may be a copy that runs.
	h.leftHelpers.Range(func(id, _ any) bool {
		h.removeHelper(ctx, id.(string))
		return ctx.Err() == nil
	})
	if h.recovered {
		return
	}
	h.recovered = starting
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{h.labels[0], policy.LabelVolumeCopy}})
	if err != nil {
		h.Log.Warn("the helpers of volume copies could not be listed", "err", opLogText(ctx, err))
		return
	}
	h.recovered = true
	for _, c := range all {
		if c.Labels[LabelInstance] != h.Instance { // the filter is Docker's; check anyway
			continue
		}
		held := c.Labels[policy.LabelVolumeCopy]
		ids := strings.Split(held, ",")
		if held != heldNone && slices.ContainsFunc(ids, func(id string) bool { return !dockerapi.ValidFullID(id) }) {
			// The helper stays: it is what says that an app may still be down.
			h.Log.Error("a volume copy was interrupted and its helper does not say which containers it had stopped: none was started by it; check that the app runs, redeploy it if not, and remove the helper", "helper", c.ID[:12])
			continue
		}
		if held != heldNone {
			for _, id := range ids {
				if err := h.recoverHeld(ctx, id, ids); err != nil {
					h.Log.Warn("an app stopped for a volume copy was not started; the next resync looks at it", "id", id[:12], "err", opLogText(ctx, err))
				}
			}
		}
		h.removeHelper(ctx, c.ID)
	}
}

// recoverHeld starts held, one of together: the containers one copy had stopped, which mount
// the same volume by design.
func (h *handlers) recoverHeld(ctx context.Context, held string, together []string) error {
	info, err := h.owned(ctx, agent.OpVolumeOut, held)
	if err != nil || info.State.Running || info.State.Restarting {
		return err
	}
	running, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: h.labels})
	if err != nil {
		return err
	}
	for _, c := range running {
		if slices.Contains(together, c.ID) || c.State != "running" {
			continue
		}
		other, err := h.Docker.ContainerInspect(ctx, c.ID)
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		for _, m := range other.Mounts {
			if m.Name != "" && slices.ContainsFunc(info.Mounts, func(o dockerapi.ContainerMount) bool { return o.Name == m.Name && !o.Anonymous }) {
				return errors.New("another running container mounts its volume")
			}
		}
	}
	return h.startHeld(ctx, info)
}

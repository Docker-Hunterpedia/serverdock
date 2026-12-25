package agentops

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D: what an adoption does. Five ops of this server's own agent. Each names one
// foreign container by its full id and creation time and refuses any serverdock.* label. None
// removes or renames a container, or deletes anything of it: the only things removed are the
// copy's own never-started helpers.

const (
	// adoptStopWait is how long after its grace time a stop is still waited for.
	adoptStopWait = 30 * time.Second
	// adoptDiskStep is how much is copied between two looks at the free space.
	adoptDiskStep = 64 << 20
	// Entries without much content fill a disk and its inodes too.
	adoptEntryStep = 4096
	adoptMaxGrace  = 300
)

// AdoptPolicyArgs sets one container's restart policy.
type AdoptPolicyArgs struct {
	Ref  AdoptRef `json:"ref"`
	Name string   `json:"name"`
	Max  int      `json:"max,omitempty"`
}

// AdoptStopArgs stops one container.
type AdoptStopArgs struct {
	Ref    AdoptRef `json:"ref"`
	GraceS int      `json:"grace_s"`
}

// AdoptStartArgs starts one container again.
type AdoptStartArgs struct {
	Ref AdoptRef `json:"ref"`
}

// AdoptState is a container after a stop.
type AdoptState struct {
	Running   bool   `json:"running"`
	StartedAt string `json:"started_at"`
}

// AdoptCopyArgs copies one mount of a stopped container into a new volume of a service.
type AdoptCopyArgs struct {
	Ref     AdoptRef `json:"ref"`
	Target  string   `json:"target"`
	Kind    string   `json:"kind"`   // volume or folder
	Source  string   `json:"source"` // the volume's name or the resolved path, as adopt_read said
	Volume  string   `json:"volume"` // the new volume's full name
	Service int64    `json:"service"`
}

// AdoptCopyResult is what was written.
type AdoptCopyResult struct {
	Entries int64 `json:"entries"`
	Bytes   int64 `json:"bytes"`
}

// AdoptFileArgs reads one mounted file of a stopped container.
type AdoptFileArgs struct {
	Ref    AdoptRef `json:"ref"`
	Target string   `json:"target"`
	Source string   `json:"source"` // the resolved path, as adopt_read said
}

// AdoptFileResult is the file. Data may hold a secret: it is sealed at once.
type AdoptFileResult struct {
	Data []byte `json:"data"`
}

func (h *handlers) adoptOps() map[string]agent.Handler {
	return map[string]agent.Handler{
		agent.OpAdoptPolicy: h.adoptPolicy,
		agent.OpAdoptStop:   h.adoptStop,
		agent.OpAdoptStart:  h.adoptStart,
		agent.OpAdoptCopy:   h.adoptCopy,
		agent.OpAdoptFile:   h.adoptFile,
	}
}

// adoptFail is an op's error without Docker's own words, which may repeat what the
// container's author wrote.
func adoptFail(ctx context.Context, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return opErr(agent.CodeTimeout, "timed out")
	case ctx.Err() != nil:
		return opErr(agent.CodeCancelled, "cancelled")
	case errors.Is(err, dockerapi.ErrNotFound):
		return opErr(agent.CodeNotFound, "it is gone")
	}
	return opErr(agent.CodeDocker, msgDockerFailed)
}

// adoptOld reads the container an adoption names, and refuses any other: another one under the
// same id, or one that belongs to ServerDock.
func (h *handlers) adoptOld(ctx context.Context, r AdoptRef) (inspected, error) {
	if !isHex(r.ID, 64) || r.Created <= 0 {
		return inspected{}, opErr(agent.CodeInvalid, "a container needs its full id and creation time")
	}
	body, err := h.Docker.AdoptInspect(ctx, r.ID)
	if err != nil {
		return inspected{}, adoptFail(ctx, err)
	}
	in, err := parseInspect(body)
	if err != nil || in.ID != r.ID {
		return inspected{}, opErr(agent.CodeDocker, msgDockerFailed)
	}
	if t, ok := dockerapi.NormTime(in.Created); !ok || !madeAt(t, r.Created) {
		return inspected{}, opErr(agent.CodeConflict, "the container is not the one that was read: it was made again")
	}
	for k := range in.labels() {
		if policy.IsReservedLabelKey(k) {
			return inspected{}, opErr(agent.CodeRefusedUnowned, "the container belongs to ServerDock (a serverdock.* label)")
		}
	}
	return in, nil
}

func (h *handlers) adoptPolicy(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a AdoptPolicyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if _, err := h.adoptOld(ctx, a.Ref); err != nil {
		return nil, err
	}
	if err := h.Docker.SetRestartPolicy(ctx, a.Ref.ID, a.Name, a.Max); err != nil {
		return nil, adoptFail(ctx, err)
	}
	return struct{}{}, nil
}

func (h *handlers) adoptStop(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a AdoptStopArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.GraceS < 0 || a.GraceS > adoptMaxGrace {
		return nil, opErr(agent.CodeInvalid, "the stop grace is 0 to %d seconds", adoptMaxGrace)
	}
	if _, err := h.adoptOld(ctx, a.Ref); err != nil {
		return nil, err
	}
	// Docker goes on with a stop whose caller is gone, and a start sent meanwhile does nothing
	// (proven, plan 0044 M2). So a stop that is sent is waited for, whatever happens to the op.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(a.GraceS)*time.Second+adoptStopWait)
	defer cancel()
	if err := h.Docker.Stop(sctx, a.Ref.ID, a.GraceS); err != nil {
		return nil, adoptFail(sctx, err)
	}
	in, err := h.adoptOld(sctx, a.Ref)
	if err != nil {
		return nil, err
	}
	started, _ := dockerapi.NormTime(in.State.StartedAt)
	return AdoptState{Running: in.State.Status != "exited" && in.State.Status != "created", StartedAt: started}, nil
}

func (h *handlers) adoptStart(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a AdoptStartArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	in, err := h.adoptOld(ctx, a.Ref)
	if err != nil {
		return nil, err
	}
	if in.State.Status != "running" {
		if err := h.Docker.ContainerStart(ctx, a.Ref.ID); err != nil {
			return nil, adoptFail(ctx, err)
		}
	}
	return struct{}{}, nil
}

// adoptSource is the mount a copy reads, checked again, and what its folder looked like.
type adoptSource struct {
	mount  inspectMount
	real   string      // a folder or file: the resolved path
	before os.FileInfo // and what is there
}

// adoptMount finds the mount of a stopped container at target, and checks that it still holds
// what the person confirmed.
func (h *handlers) adoptMount(ctx context.Context, r AdoptRef, target, source string, bind bool) (inspected, adoptSource, error) {
	var s adoptSource
	in, err := h.adoptOld(ctx, r)
	if err != nil {
		return in, s, err
	}
	if in.State.Status != "exited" && in.State.Status != "created" {
		return in, s, opErr(agent.CodeConflict, "the container runs: its data is copied only while it is stopped")
	}
	i := slices.IndexFunc(in.Mounts, func(m inspectMount) bool { return m.Destination == target })
	changed := opErr(agent.CodeConflict, "the mount at this path is not the one that was confirmed")
	if i < 0 {
		return in, s, changed
	}
	s.mount = in.Mounts[i]
	if !bind {
		if s.mount.Type != "volume" || s.mount.Name != source {
			return in, s, changed
		}
		return in, s, nil
	}
	if s.mount.Type != "bind" {
		return in, s, changed
	}
	s.real, s.before, err = h.adoptFolder(ctx, s.mount.Source)
	if err != nil {
		return in, s, err
	}
	if s.real != source {
		return in, s, changed
	}
	return in, s, nil
}

// adoptFolder judges a host path again and says what is there.
func (h *handlers) adoptFolder(ctx context.Context, src string) (string, os.FileInfo, error) {
	real, err := onDisk(ctx, func() (string, error) { return h.AdoptFolder(src) })
	if err != nil {
		return "", nil, opErr(agent.CodePolicy, "%s", agent.CleanText(err.Error(), 300))
	}
	st, err := onDisk(ctx, func() (os.FileInfo, error) { return os.Stat(real) })
	if err != nil {
		return "", nil, opErr(agent.CodePolicy, "the path cannot be read")
	}
	return real, st, nil
}

func errFolderChanged() error {
	return opErr(agent.CodeConflict, "the folder or file changed while it was copied, so the copy cannot be trusted")
}

// sameAs reports whether what Docker read is what stands at the path: its mode and time.
func sameAs(st os.FileInfo, docker dockerapi.ArchiveStat) bool {
	const bits = fs.ModeType | fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
	return st.Mode()&bits == docker.Mode&bits && st.ModTime().Equal(docker.Mtime)
}

// adoptUnchanged looks at the path once more, after the copy.
func (h *handlers) adoptUnchanged(ctx context.Context, s adoptSource) error {
	real, st, err := h.adoptFolder(ctx, s.mount.Source)
	if err != nil {
		return err
	}
	if real != s.real || !os.SameFile(st, s.before) || st.Mode() != s.before.Mode() || !st.ModTime().Equal(s.before.ModTime()) {
		return errFolderChanged()
	}
	return nil
}

// nestedMounts are the other mounts of the container below target, relative to it: they are
// copied by themselves, or left out.
func nestedMounts(mounts []inspectMount, target string) []string {
	var out []string
	for _, m := range mounts {
		if m.Destination != target && underPath(m.Destination, target) {
			out = append(out, strings.TrimPrefix(strings.TrimPrefix(m.Destination, target), "/"))
		}
	}
	return out
}

// filterTar writes the archive of a mount to w again, without what the nested mounts hold:
// their mount points stay, empty. A cut stream is an error, never an end. Device nodes, names
// that leave the mount and hard links out of the copy are refused. free is asked every
// adoptDiskStep bytes and every adoptEntryStep entries.
func filterTar(r io.Reader, w io.Writer, nested []string, free func() error) error {
	vt := NewVolumeTar(r, TarOptions{})
	tw := tar.NewWriter(w)
	below := func(name string) (at, inside bool) {
		for _, n := range nested {
			at = at || name == n
			inside = inside || strings.HasPrefix(name, n+"/")
		}
		return at, inside
	}
	written, entries := int64(0), 0
	for {
		hdr, err := vt.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return err
		}
		at, inside := below(walkName(hdr.Name))
		if inside {
			continue
		}
		if at && hdr.Typeflag != tar.TypeDir {
			return opErr(agent.CodeConflict, "a single file is mounted inside this mount, which is not copied")
		}
		out := *hdr
		out.Format = tar.FormatPAX
		if out.Typeflag == tar.TypeLink {
			if a, i := below(walkName(out.Linkname)); a || i {
				return opErr(agent.CodeConflict, "a hard link points into another mount")
			}
		}
		if err := tw.WriteHeader(&out); err != nil {
			return err
		}
		if entries++; entries%adoptEntryStep == 0 {
			if err := free(); err != nil {
				return err
			}
		}
		if out.Typeflag != tar.TypeReg {
			continue
		}
		for left := out.Size; left > 0; {
			n, err := io.CopyN(tw, vt, min(left, adoptDiskStep-written%adoptDiskStep))
			left, written = left-n, written+n
			if written%adoptDiskStep == 0 && n > 0 {
				if ferr := free(); ferr != nil {
					return ferr
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return ErrTarTruncated
				}
				return err
			}
		}
	}
}

// adoptDisk refuses to go on when Docker's disk has less than what must stay free. A figure
// that cannot be read refuses too.
func (h *handlers) adoptDisk(ctx context.Context) (func() error, error) {
	root, err := h.Docker.DataRoot(ctx)
	if err != nil || root == "" {
		return nil, opErr(agent.CodeDiskFull, "the free disk space cannot be read, so nothing was copied")
	}
	look := func() error {
		free, err := h.freeBytes(root)
		if err != nil {
			return opErr(agent.CodeDiskFull, "the free disk space cannot be read, so the copy was stopped")
		}
		if free < policy.MinFreeBytes {
			return opErr(agent.CodeDiskFull, "not enough free disk space: the copy was stopped when only %d MB were free", free>>20)
		}
		if inodes, ok := h.freeInodes(root); ok && inodes < minFreeInodes {
			return opErr(agent.CodeDiskFull, "not enough free inodes on Docker's disk: the copy was stopped")
		}
		return nil
	}
	return look, look()
}

func (h *handlers) adoptCopy(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	ctx = context.WithValue(ctx, quietDocker{}, true)
	var a AdoptCopyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if (a.Kind != AdoptVolume && a.Kind != AdoptFolder) || a.Source == "" || policy.ValidateMountTarget(a.Target) != nil {
		return nil, opErr(agent.CodeInvalid, "a copy needs the mount's path, kind and source")
	}
	if err := h.checkVolumeName(VolumeArgs{Name: a.Volume, Service: a.Service}); err != nil {
		return nil, err
	}
	in, src, err := h.adoptMount(ctx, a.Ref, a.Target, a.Source, a.Kind == AdoptFolder)
	if err != nil {
		return nil, err
	}
	v, err := h.Docker.VolumeInspect(ctx, a.Volume)
	if err != nil {
		return nil, adoptFail(ctx, err)
	}
	if err := h.checkOurVolume(v, a.Service); err != nil {
		return nil, err
	}
	free, err := h.adoptDisk(ctx)
	if err != nil {
		return nil, err
	}
	h.recoverCopies(ctx, true)
	helper, target, err := h.volumeHelper(ctx, a.Service, a.Volume, in.Image, heldNone, false)
	if err != nil {
		return nil, adoptFail(ctx, err)
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), copyCleanupBound)
		defer ccancel()
		h.removeHelper(cctx, helper)
	}()
	empty, err := h.sumVolume(ctx, helper, target)
	if err != nil {
		return nil, adoptFail(ctx, err)
	}
	if empty.Entries > 1 {
		return nil, opErr(agent.CodeConflict, "the new volume is not empty, so nothing was written")
	}
	sum, err := h.adoptStream(ctx, a, src, nestedMounts(in.Mounts, a.Target), helper, target, free)
	if err != nil {
		return nil, err
	}
	got, err := h.sumVolume(ctx, helper, target)
	if err != nil {
		return nil, adoptFail(ctx, err)
	}
	if got != sum {
		return nil, opErr(agent.CodeConflict, "the volume that was written is not what was read")
	}
	if a.Kind == AdoptFolder {
		if err := h.adoptUnchanged(ctx, src); err != nil {
			return nil, err
		}
	}
	return AdoptCopyResult{Entries: got.Entries, Bytes: got.Bytes}, nil
}

// adoptStream reads the mount out of the stopped container into the helper's volume. A
// reading that gives nothing for readStall ends it.
func (h *handlers) adoptStream(ctx context.Context, a AdoptCopyArgs, src adoptSource, nested []string, helper, target string, free func() error) (TreeSum, error) {
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(readStall, func() { cancel(errReadStalled) })
	defer quiet.Stop()
	// "." gives names relative to the mount itself.
	body, stat, err := h.Docker.ArchiveGetStat(rctx, a.Ref.ID, strings.TrimSuffix(a.Target, "/")+"/.")
	if err != nil {
		return TreeSum{}, h.adoptStreamError(rctx, err)
	}
	defer body.Close()
	if a.Kind == AdoptFolder && !sameAs(src.before, stat) {
		return TreeSum{}, errFolderChanged()
	}
	pr, pw := io.Pipe()
	read := make(chan error, 1)
	go func() {
		err := filterTar(&aliveReader{body, quiet}, pw, nested, free)
		pw.CloseWithError(err) // nil: the end of a complete tar
		read <- err
	}()
	sum, perr := h.putTar(rctx, helper, target, pr)
	pr.CloseWithError(errors.New("docker stopped reading"))
	rerr := <-read
	// What was wrong with what was read says more than what became of the writing.
	if rerr != nil && !errors.Is(rerr, io.ErrClosedPipe) && !strings.Contains(rerr.Error(), "docker stopped reading") {
		return sum, h.adoptStreamError(rctx, rerr)
	}
	if perr != nil {
		return sum, h.adoptStreamError(rctx, perr)
	}
	return sum, nil
}

func (h *handlers) adoptStreamError(ctx context.Context, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case errors.Is(context.Cause(ctx), errReadStalled):
		return opErr(agent.CodeTimeout, "the copy made no progress for %s", readStall)
	case errors.Is(err, ErrTarRefused), errors.Is(err, ErrTarTooLarge):
		return opErr(agent.CodePolicy, "%v", err)
	case ctx.Err() == nil && (errors.Is(err, ErrTarTruncated) || errors.Is(err, io.ErrUnexpectedEOF)):
		return opErr(agent.CodeDocker, "the data ended before it was complete")
	}
	return adoptFail(ctx, err)
}

func (h *handlers) adoptFile(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	ctx = context.WithValue(ctx, quietDocker{}, true)
	var a AdoptFileArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Source == "" || policy.ValidateMountTarget(a.Target) != nil {
		return nil, opErr(agent.CodeInvalid, "a file needs its path and source")
	}
	_, src, err := h.adoptMount(ctx, a.Ref, a.Target, a.Source, true)
	if err != nil {
		return nil, err
	}
	notFile := opErr(agent.CodePolicy, "only an ordinary file of at most %d KiB can be taken", AdoptMaxFile>>10)
	if !src.before.Mode().IsRegular() || src.before.Size() > AdoptMaxFile {
		return nil, notFile
	}
	rctx, cancel := context.WithTimeout(ctx, readStall)
	defer cancel()
	body, stat, err := h.Docker.ArchiveGetStat(rctx, a.Ref.ID, a.Target)
	if err != nil {
		return nil, adoptFail(rctx, err)
	}
	defer body.Close()
	if !sameAs(src.before, stat) {
		return nil, errFolderChanged()
	}
	data, err := oneFile(body, path.Base(a.Target))
	if err != nil {
		return nil, notFile
	}
	if err := h.adoptUnchanged(ctx, src); err != nil {
		return nil, err
	}
	return AdoptFileResult{Data: data}, nil
}

// oneFile is the content of an archive that holds one ordinary file called name, of at most
// AdoptMaxFile bytes, and ends as an archive does.
func oneFile(body io.Reader, name string) ([]byte, error) {
	bad := errors.New("not one ordinary file")
	vt := NewVolumeTar(body, TarOptions{MaxEntries: 1, MaxBytes: AdoptMaxFile})
	hdr, err := vt.Next()
	if err != nil || hdr.Typeflag != tar.TypeReg || walkName(hdr.Name) != name {
		return nil, bad
	}
	data, err := io.ReadAll(io.LimitReader(vt, AdoptMaxFile+1))
	if err != nil || int64(len(data)) != hdr.Size {
		return nil, bad
	}
	if _, err := vt.Next(); !errors.Is(err, io.EOF) { // the end mark, or the stream was cut
		return nil, bad
	}
	return data, nil
}

// ---- the control plane's side ----

// AdoptPolicy sets a container's restart policy.
func (c *Client) AdoptPolicy(ctx context.Context, a AdoptPolicyArgs) error {
	var r struct{}
	return c.call(ctx, agent.OpAdoptPolicy, a, &r, nil)
}

// AdoptStop stops a container and says how it is then.
func (c *Client) AdoptStop(ctx context.Context, a AdoptStopArgs) (AdoptState, error) {
	var r AdoptState
	err := c.call(ctx, agent.OpAdoptStop, a, &r, nil)
	return r, err
}

// AdoptStart starts a container.
func (c *Client) AdoptStart(ctx context.Context, ref AdoptRef) error {
	var r struct{}
	return c.call(ctx, agent.OpAdoptStart, AdoptStartArgs{Ref: ref}, &r, nil)
}

// AdoptCopy copies one mount into a new volume.
func (c *Client) AdoptCopy(ctx context.Context, a AdoptCopyArgs) (AdoptCopyResult, error) {
	var r AdoptCopyResult
	if err := c.call(ctx, agent.OpAdoptCopy, a, &r, nil); err != nil {
		return AdoptCopyResult{}, err
	}
	if r.Entries < 0 || r.Bytes < 0 {
		return AdoptCopyResult{}, bad(agent.OpAdoptCopy, "size")
	}
	return r, nil
}

// AdoptFile reads one mounted file.
func (c *Client) AdoptFile(ctx context.Context, a AdoptFileArgs) ([]byte, error) {
	var r AdoptFileResult
	if err := c.call(ctx, agent.OpAdoptFile, a, &r, nil); err != nil {
		return nil, err
	}
	if len(r.Data) > AdoptMaxFile {
		return nil, bad(agent.OpAdoptFile, "size")
	}
	return r.Data, nil
}

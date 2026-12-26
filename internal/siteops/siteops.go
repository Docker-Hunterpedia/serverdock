// Package siteops serves site_put, site_remove and site_list (plan 0043, C), which only the
// server's own agent has: the agent of an enrolled server does not link this package.
//
// The files of a site are read out of its image through a helper container that is never
// started, into Data/sites/s<service>/d<deploy>. They come from an image nobody vouches for:
// symbolic links and special files are skipped (a hard link to a file of the site becomes a
// copy of it: which of the two names Docker sends as the link is only their order), every
// entry counts towards a limit, everything is written through os.Root, and a folder gets its
// final name only after all of it is on the disk. So a d<deploy> folder that exists is
// whole, also after a power cut; removing one first takes its name away.
package siteops

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The limits of one site.
const (
	MaxSiteEntries = 50_000
	MaxSiteBytes   = 1 << 30
	MaxSiteDepth   = 32
	MaxSitePath    = 1024
	// MaxSiteVolumes is the most VOLUME lines an image of a site may have. Each gets an empty
	// mount in the helper; a longer list is refused.
	MaxSiteVolumes = 16

	// What must stay free on the disk of the data folder, besides policy.MinFreeBytes.
	siteFreeInodes = 10_000
	// How much is written between two looks at the free space.
	siteCheckBytes   = 16 << 20
	siteCheckEntries = 500
	// The most folders site_list reports.
	maxSiteFolders = 5000
	// How long the clean-up at the agent's start may take.
	sweepTimeout = time.Minute
)

const siteTmp = "tmp-"

// Docker is what the ops need of the Docker client.
type Docker interface {
	ImageInspect(ctx context.Context, ref string) (dockerapi.ImageInfo, error)
	ContainerCreate(ctx context.Context, name string, spec dockerapi.CreateSpec, verify func(body []byte) error) (string, error)
	ContainerInspect(ctx context.Context, idOrName string) (dockerapi.ContainerInfo, error)
	ContainerList(ctx context.Context, opt dockerapi.ListOptions) ([]dockerapi.ContainerSummary, error)
	ContainerRemove(ctx context.Context, id string) error
}

// Archiver reads a folder of a container as a plain tar: plan 0042's ArchiveGet.
type Archiver interface {
	ArchiveGet(ctx context.Context, id, path string) (io.ReadCloser, error)
}

// Deps is what New needs. Instance is this install's id and Data its data folder.
type Deps struct {
	Docker   Docker
	Instance string
	Data     string
	Log      *slog.Logger
	// Archive reads the folder; nil: Docker, if it can. Without either, site_put says that
	// static sites are not available.
	Archive Archiver
	// Space is the free bytes and free file entries of the disk holding path; nil is the
	// system's. counted is false for a file system with no fixed number of entries.
	Space func(path string) (bytes, inodes uint64, counted bool, err error)
}

// Sites serves the ops.
type Sites struct {
	Deps
	// One site is written, or cleaned up after, at a time.
	slot chan struct{}
}

// New makes the ops' server. It calls nothing.
func New(d Deps) *Sites {
	if d.Archive == nil {
		d.Archive, _ = d.Docker.(Archiver)
	}
	if d.Space == nil {
		d.Space = statSpace
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	return &Sites{Deps: d, slot: make(chan struct{}, 1)}
}

// Handlers are the ops served here, to add to the local agent's table.
func (h *Sites) Handlers() map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpSitePut: h.sitePut, agent.OpSiteRemove: h.siteRemove, agent.OpSiteList: h.siteList}
}

// Sweep removes what a site_put that was stopped left behind. The server calls it once at its
// start; it does nothing while a site is being written, which cleans up first itself. A server
// that never published a site has nothing to look for, and Docker is not asked.
func (h *Sites) Sweep(ctx context.Context) {
	if _, err := os.Stat(filepath.Join(h.Data, "sites")); errors.Is(err, fs.ErrNotExist) {
		return // the folder is made before the first helper is
	}
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	select {
	case h.slot <- struct{}{}:
		h.sweepSites(ctx, filepath.Join(h.Data, "sites"))
		<-h.slot
	default:
	}
}

var imageIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^sha256:[0-9a-f]{64}$`) })

func opErr(code, format string, a ...any) *agent.OpError {
	return &agent.OpError{Code: code, Msg: fmt.Sprintf(format, a...)}
}

func decode(raw json.RawMessage, dst any) error {
	if err := agent.DecodeArgs(raw, dst); err != nil {
		return opErr(agent.CodeInvalid, "%v", err)
	}
	return nil
}

func logText(err error) string {
	if err == nil {
		return ""
	}
	return agent.CleanText(err.Error(), 300)
}

func (h *Sites) takeSlot(ctx context.Context) (func(), error) {
	select {
	case h.slot <- struct{}{}:
		return func() { <-h.slot }, nil
	case <-ctx.Done():
		return nil, opErr(agent.CodeCancelled, "stopped while another site was being written")
	}
}

// siteFail is ServerDock's own words for a failure; Docker's and the system's go to the log.
func (h *Sites) siteFail(ctx context.Context, msg string, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case errors.Is(err, dockerapi.ErrDiskFull), errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return opErr(agent.CodeDiskFull, "no space left on device")
	case errors.Is(err, context.DeadlineExceeded):
		return opErr(agent.CodeTimeout, "timed out")
	case errors.Is(err, context.Canceled):
		return opErr(agent.CodeCancelled, "stopped")
	}
	h.Log.Warn("a static site operation failed", "step", msg, "err", logText(err))
	return opErr(agent.CodeDocker, "%s", msg)
}

// checkSiteDir is StaticSpec.Validate at the agent's boundary: a clean folder of the image.
func checkSiteDir(dir string) error {
	if len(dir) < 2 || len(dir) > 255 || dir[0] != '/' || path.Clean(dir) != dir ||
		strings.ContainsFunc(dir, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return opErr(agent.CodeInvalid, "dir must be a clean absolute folder of the image, not /")
	}
	return nil
}

func (h *Sites) sitePut(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.SitePutArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sites := filepath.Join(h.Data, "sites")
	if a.Service < 1 || a.Deploy < 1 {
		return nil, opErr(agent.CodeInvalid, "service and deploy must be positive ids")
	}
	if !imageIDRe().MatchString(a.ImageID) {
		return nil, opErr(agent.CodeInvalid, "the image must be a sha256:<64 hex> image id")
	}
	if err := checkSiteDir(a.Dir); err != nil {
		return nil, err
	}
	if h.Archive == nil {
		return nil, opErr(agent.CodeInvalid, "static sites are not available on this server")
	}
	release, err := h.takeSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	h.sweepSites(ctx, sites)

	const noFolder = "the site's folder could not be written"
	if err := os.MkdirAll(sites, 0o755); err != nil {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	all, err := os.OpenRoot(sites)
	if err != nil {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	defer all.Close()
	service := "s" + strconv.FormatInt(a.Service, 10)
	if err := mkdirMode(all, service); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	site, err := all.OpenRoot(service)
	if err != nil {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	defer site.Close()
	final := "d" + strconv.FormatInt(a.Deploy, 10)
	if info, err := site.Lstat(final); err == nil && info.IsDir() {
		return agentops.SitePutResult{Existed: true, Index: hasIndex(site, final)}, nil
	}
	if err := h.siteSpace(sites, 0); err != nil {
		return nil, err
	}

	img, err := h.Docker.ImageInspect(ctx, a.ImageID)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return nil, opErr(agent.CodeNotFound, "the site's image is not on this server")
	}
	if err != nil {
		return nil, h.siteFail(ctx, "the site's image could not be read", err)
	}
	if img.ID != a.ImageID || img.HasReservedLabel {
		return nil, opErr(agent.CodePolicy, "the image is not the expected one, or carries serverdock.* labels")
	}
	volumes, err := siteVolumes(img)
	if err != nil {
		return nil, err
	}
	id, err := h.createSiteHelper(ctx, a, volumes)
	if err != nil {
		return nil, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := h.Docker.ContainerRemove(cctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			h.Log.Warn("a site's helper container could not be removed; it is removed before the next site", "id", id[:12], "err", logText(err))
		}
	}()

	if err := h.noVolumes(ctx, id); err != nil {
		return nil, err
	}

	tmp := siteTmp + randomName()
	if err := mkdirMode(site, tmp); err != nil {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	published := false
	defer func() {
		if !published {
			if err := site.RemoveAll(tmp); err != nil {
				h.Log.Warn("a site's temporary folder could not be removed", "err", logText(err))
			}
		}
	}()
	res, err := h.extractSite(ctx, id, a.Dir, sites, site, tmp)
	if err != nil {
		return nil, err
	}
	res.Index = hasIndex(site, tmp)
	if err := site.Rename(tmp, final); err != nil {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	published = true
	// The new name must be on the disk too, with the folders above it.
	for _, d := range []string{filepath.Join(sites, service), sites, h.Data} {
		if err := syncPath(d); err != nil {
			return nil, h.siteFail(ctx, noFolder, err)
		}
	}
	return res, nil
}

func hasIndex(site *os.Root, dir string) bool {
	info, err := site.Lstat(dir + "/index.html")
	return err == nil && info.Mode().IsRegular()
}

func randomName() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

// mkdirMode makes a folder that the proxy can read whatever the umask is.
func mkdirMode(r *os.Root, name string) error {
	if err := r.Mkdir(name, 0o755); err != nil {
		return err
	}
	return r.Chmod(name, 0o755)
}

func syncPath(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// siteVolumes are the folders the image declares with VOLUME, as Docker compares them. Docker
// copies what the image holds there into a new volume when a container is made, as much as
// there is and once for each folder, nested ones again. An empty mount over each keeps it from
// doing so, and hides nothing: the helper is never started, so nothing is mounted when the
// archive is read. A list that cannot be matched exactly is refused.
func siteVolumes(img dockerapi.ImageInfo) ([]string, error) {
	bad := opErr(agent.CodePolicy, "the image declares volumes (VOLUME) that a static site cannot be read from: "+
		"at most %d, each an absolute path other than /", MaxSiteVolumes)
	if img.VolumesAltered || len(img.Volumes) > MaxSiteVolumes {
		return nil, bad
	}
	var out []string
	for _, v := range img.Volumes {
		p := path.Clean(v)
		if !path.IsAbs(v) || p == "/" {
			return nil, bad
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// noVolumes is the last check that Docker made no volume for the helper, so that a Docker that
// copies all the same is named and not left to fill the disk site after site.
func (h *Sites) noVolumes(ctx context.Context, id string) error {
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return h.siteFail(ctx, "the site's image could not be opened", err)
	}
	for _, m := range info.Mounts {
		if m.Name != "" || m.Anonymous {
			return opErr(agent.CodePolicy, "this Docker makes volumes for the image's VOLUME folders, so the site cannot be read safely")
		}
	}
	return nil
}

func (h *Sites) createSiteHelper(ctx context.Context, a agentops.SitePutArgs, volumes []string) (string, error) {
	service := strconv.FormatInt(a.Service, 10)
	spec := dockerapi.CreateSpec{
		Image: a.ImageID, Cmd: []string{policy.SiteHelperCmd},
		Labels: map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: h.Instance, policy.LabelSite: service},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "none", Config: map[string]string{}},
			NetworkMode:   "none", PidsLimit: policy.PidsLimit,
			SecurityOpt: []string{"no-new-privileges:true"},
			CapDrop:     []string{policy.NetRaw},
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	for _, v := range volumes {
		spec.HostConfig.Mounts = append(spec.HostConfig.Mounts, dockerapi.Mount{Type: "tmpfs", Target: v})
	}
	exp := policy.SiteHelperExpect{Instance: h.Instance, Service: service, ImageID: a.ImageID, Volumes: volumes}
	// The name holds the install id: two installs may use one Docker.
	id, err := h.Docker.ContainerCreate(ctx, "sd-"+h.Instance[:8]+"-site-"+randomName(), spec, func(body []byte) error {
		return policy.CheckSiteHelper(body, exp)
	})
	if err != nil {
		// Docker may have made it although the answer did not come.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweepTimeout)
		defer cancel()
		h.sweepSites(cctx, filepath.Join(h.Data, "sites"))
		return "", h.siteFail(ctx, "the site's image could not be opened", err)
	}
	return id, nil
}

// siteSpace refuses to go on when writing need bytes more could fill the disk or use up its
// file entries. An unreadable figure refuses too.
func (h *Sites) siteSpace(sites string, need int64) error {
	// The sites folder may not exist yet; the data folder does.
	free, inodes, counted, err := h.Space(h.Data)
	if err != nil {
		return opErr(agent.CodeDiskFull, "the free disk space cannot be read, so the site was not published")
	}
	if free < policy.MinFreeBytes+uint64(need) {
		return opErr(agent.CodeDiskFull, "not enough free disk space for the site: %d MB are free", free>>20)
	}
	if counted && inodes < siteFreeInodes {
		return opErr(agent.CodeDiskFull, "the disk has too few free file entries (inodes) for the site: %d are free", inodes)
	}
	return nil
}

// extractSite writes the folder dir of the helper into site/tmp and syncs all of it.
func (h *Sites) extractSite(ctx context.Context, id, dir, sites string, site *os.Root, tmp string) (agentops.SitePutResult, error) {
	var res agentops.SitePutResult
	const unreadable, unwritable = "the folder could not be read from the image", "the site's folder could not be written"
	body, err := h.Archive.ArchiveGet(ctx, id, dir)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return res, opErr(agent.CodeNotFound, "the image has no folder %s", dir)
	}
	if err != nil {
		return res, h.siteFail(ctx, unreadable, err)
	}
	defer body.Close()
	out, err := site.OpenRoot(tmp)
	if err != nil {
		return res, h.siteFail(ctx, unwritable, err)
	}
	defer out.Close()

	in := agentops.NewVolumeTar(body, agentops.TarOptions{MaxBytes: MaxSiteBytes, MaxEntries: MaxSiteEntries, SkipDevices: true})
	var (
		base            string // the archive's name of dir itself
		implicit        int64  // folders that had no entry of their own
		unchecked, seen int64
	)
	tooLarge := opErr(agent.CodePolicy, "the site is too large: at most %d files and folders and %d MB", MaxSiteEntries, MaxSiteBytes>>20)
	// folder makes name and what is above it. Nothing is remembered of the folders: an
	// archive can name very many with long names.
	var folder func(name string, listed bool) error
	folder = func(name string, listed bool) error {
		if name == "." {
			return nil
		}
		err := mkdirMode(out, name)
		if errors.Is(err, fs.ErrNotExist) {
			if err := folder(path.Dir(name), false); err != nil {
				return err
			}
			err = mkdirMode(out, name)
		}
		if errors.Is(err, fs.ErrExist) {
			if info, lerr := out.Lstat(name); lerr == nil && info.IsDir() {
				return nil
			}
		}
		if err != nil {
			return h.siteFail(ctx, unwritable, err)
		}
		if !listed {
			if implicit++; implicit+in.Entries()+in.Skipped() > MaxSiteEntries {
				return tooLarge
			}
		}
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return res, h.siteFail(ctx, unreadable, err)
		}
		hdr, err := in.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		switch {
		case errors.Is(err, agentops.ErrTarTooLarge):
			return res, tooLarge
		case errors.Is(err, agentops.ErrTarRefused):
			return res, opErr(agent.CodePolicy, "the folder holds a name or an entry that is not allowed")
		case errors.Is(err, agentops.ErrTarTruncated):
			return res, opErr(agent.CodeDocker, "%s: it was cut off", unreadable)
		case err != nil:
			return res, h.siteFail(ctx, unreadable, err)
		}
		name := path.Clean(hdr.Name)
		if base == "" {
			if hdr.Typeflag != tar.TypeDir || name == "." || strings.Contains(name, "/") {
				return res, opErr(agent.CodeInvalid, "%s is not a folder of the image", dir)
			}
			base = name
			continue
		}
		if name == base && hdr.Typeflag == tar.TypeDir {
			continue
		}
		name, inside := strings.CutPrefix(name, base+"/")
		if !inside {
			return res, opErr(agent.CodePolicy, "the folder holds a name or an entry that is not allowed")
		}
		if len(name) > MaxSitePath || strings.Count(name, "/") >= MaxSiteDepth {
			return res, opErr(agent.CodePolicy, "a path of the site is too long: at most %d bytes and %d levels", MaxSitePath, MaxSiteDepth)
		}
		for part := range strings.SplitSeq(name, "/") {
			if len(part) > 255 {
				return res, opErr(agent.CodePolicy, "a name of the site is over 255 bytes")
			}
		}
		if seen++; seen%siteCheckEntries == 0 || unchecked+hdr.Size > siteCheckBytes {
			if err := h.siteSpace(sites, hdr.Size); err != nil {
				return res, err
			}
			unchecked = 0
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := folder(name, true); err != nil {
				return res, err
			}
		case tar.TypeReg:
			// The archive reader bounds what the files hold, not what copies of them add.
			if res.Bytes+hdr.Size > MaxSiteBytes {
				return res, tooLarge
			}
			if err := folder(path.Dir(name), false); err != nil {
				return res, err
			}
			n, err := writeSiteFile(out, name, in)
			if err != nil {
				return res, h.siteFail(ctx, unwritable, err)
			}
			res.Files++
			res.Bytes += n
			unchecked += n
		case tar.TypeLink:
			target, ok := strings.CutPrefix(path.Clean(hdr.Linkname), base+"/")
			info, err := out.Lstat(target)
			if !ok || err != nil || !info.Mode().IsRegular() {
				res.Links++
				continue
			}
			if res.Bytes+info.Size() > MaxSiteBytes {
				return res, tooLarge
			}
			if err := h.siteSpace(sites, info.Size()); err != nil {
				return res, err
			}
			if err := folder(path.Dir(name), false); err != nil {
				return res, err
			}
			n, err := copySiteFile(out, name, target)
			if err != nil {
				return res, h.siteFail(ctx, unwritable, err)
			}
			res.Files++
			res.Bytes += n
		case tar.TypeSymlink:
			res.Links++
		default:
			res.Special++
		}
	}
	if base == "" {
		return res, opErr(agent.CodeInvalid, "%s is not a folder of the image", dir)
	}
	res.Special += in.Skipped() // devices
	if err := syncTree(out, "."); err != nil {
		return res, h.siteFail(ctx, unwritable, err)
	}
	return res, nil
}

// syncTree puts the folders below dir, and dir, on the disk. It is at most MaxSiteDepth deep,
// and reads a folder in pieces: one can hold every entry of the site.
func syncTree(r *os.Root, dir string) (err error) {
	f, err := r.Open(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	for {
		entries, err := f.ReadDir(256)
		for _, e := range entries {
			if e.IsDir() {
				if err := syncTree(r, path.Join(dir, e.Name())); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return f.Sync()
		}
		if err != nil {
			return err
		}
	}
}

// copySiteFile writes name with the content of target, a file of the site.
func copySiteFile(out *os.Root, name, target string) (int64, error) {
	f, err := out.Open(target)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return writeSiteFile(out, name, f)
}

// writeSiteFile writes one new file and syncs it. A name that is there already is refused.
func writeSiteFile(out *os.Root, name string, content io.Reader) (n int64, err error) {
	f, err := out.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return 0, opErr(agent.CodePolicy, "the folder names a file twice")
	}
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if n, err = io.Copy(f, content); err != nil {
		return n, err
	}
	if err := f.Chmod(0o644); err != nil {
		return n, err
	}
	return n, f.Sync()
}

// siteHelper is the ownership rule of a site's helper: exactly our three labels, this
// install's id among them, and never started. A container that only has the label, or
// another install's helper, is left alone.
func siteHelper(labels map[string]string, dropped bool, state, instance string) bool {
	return !dropped && state == "created" && len(labels) == 3 && labels[agentops.LabelManaged] == "1" &&
		labels[agentops.LabelInstance] == instance && folderID("s"+labels[policy.LabelSite], 's') != 0
}

// sweepSites removes what a stopped site_put left: its helper and its temporary folder. The
// caller holds the site slot. A failure is logged and tried again at the next time.
func (h *Sites) sweepSites(ctx context.Context, sites string) {
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{policy.LabelSite, agentops.LabelInstance + "=" + h.Instance}})
	if err != nil {
		h.Log.Warn("the helpers of static sites could not be listed", "err", logText(err))
	}
	for _, c := range all {
		if !siteHelper(c.Labels, c.LabelsDropped, c.State, h.Instance) {
			continue
		}
		if err := h.Docker.ContainerRemove(ctx, c.ID); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			h.Log.Warn("a site's helper container could not be removed", "id", c.ID[:12], "err", logText(err))
		}
	}
	left, _ := filepath.Glob(filepath.Join(sites, "s*", siteTmp+"*"))
	for _, p := range left {
		if err := os.RemoveAll(p); err != nil {
			h.Log.Warn("a site's temporary folder could not be removed", "err", logText(err))
		}
	}
}

func (h *Sites) siteRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.SiteRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sites := filepath.Join(h.Data, "sites")
	if a.Service < 1 || a.Deploy < 0 {
		return nil, opErr(agent.CodeInvalid, "service must be an id and deploy an id, or 0 for the whole site")
	}
	// No slot: a publish may hold it for minutes, and this must not wait. The caller's
	// service lock keeps a put and a remove of one site apart, and a folder that was renamed
	// is safe beside a sweep that removes it too.
	const msg = "the site's folder could not be removed"
	all, err := os.OpenRoot(sites)
	if errors.Is(err, fs.ErrNotExist) {
		return agentops.Empty{}, nil
	}
	if err != nil {
		return nil, h.siteFail(ctx, msg, err)
	}
	defer all.Close()
	service := "s" + strconv.FormatInt(a.Service, 10)
	site, err := all.OpenRoot(service)
	if errors.Is(err, fs.ErrNotExist) {
		return agentops.Empty{}, nil
	}
	if err != nil {
		return nil, h.siteFail(ctx, msg, err)
	}
	defer site.Close()
	names := []string{"d" + strconv.FormatInt(a.Deploy, 10)}
	if a.Deploy == 0 {
		if names, err = dirNames(site); err != nil {
			return nil, h.siteFail(ctx, msg, err)
		}
	}
	for _, name := range names {
		// The folder loses its name first: a half removed one is never served or kept.
		gone := siteTmp + randomName()
		switch err := site.Rename(name, gone); {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, h.siteFail(ctx, msg, err)
		}
		if err := errors.Join(syncPath(filepath.Join(sites, service)), site.RemoveAll(gone)); err != nil {
			return nil, h.siteFail(ctx, msg, err)
		}
	}
	_ = all.Remove(service) // only when nothing is left in it
	return agentops.Empty{}, nil
}

func dirNames(r *os.Root) ([]string, error) {
	f, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// folderID is the id in a folder name such as s12 or d34, or 0.
func folderID(name string, prefix byte) int64 {
	if len(name) < 2 || name[0] != prefix {
		return 0
	}
	n, err := strconv.ParseInt(name[1:], 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != name[1:] {
		return 0
	}
	return n
}

// siteList lists the published folders. It also removes what a stopped site_put left, when
// none is running.
func (h *Sites) siteList(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &agentops.Empty{}); err != nil {
		return nil, err
	}
	sites := filepath.Join(h.Data, "sites")
	h.Sweep(ctx)
	res := agentops.SiteListResult{Sites: []agentops.SiteFolders{}}
	entries, err := os.ReadDir(sites)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, h.siteFail(ctx, "the sites could not be listed", err)
	}
	folders := 0
	for _, e := range entries {
		s := agentops.SiteFolders{Service: folderID(e.Name(), 's')}
		if s.Service == 0 || !e.IsDir() {
			continue
		}
		deploys, err := os.ReadDir(filepath.Join(sites, e.Name()))
		if err != nil {
			return nil, h.siteFail(ctx, "the sites could not be listed", err)
		}
		for _, d := range deploys {
			if id := folderID(d.Name(), 'd'); id != 0 && d.IsDir() {
				if folders++; folders > maxSiteFolders {
					res.Truncated = true
					break
				}
				s.Deploys = append(s.Deploys, id)
			}
		}
		if len(s.Deploys) > 0 {
			slices.Sort(s.Deploys)
			res.Sites = append(res.Sites, s)
		}
	}
	slices.SortFunc(res.Sites, func(a, b agentops.SiteFolders) int { return int(a.Service - b.Service) })
	return res, nil
}

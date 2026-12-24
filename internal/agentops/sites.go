package agentops

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Static sites (plan 0043, C). The files of a site are read out of its image through a
// helper container that is never started, into Deps.Data/sites/s<service>/d<deploy>. They
// come from an image nobody vouches for: symbolic links and special files are skipped (a
// hard link to a file of the site becomes a copy of it: which of the two names Docker sends
// as the link is only their order), every entry
// counts towards a limit, everything is written through os.Root, and a folder gets its final
// name only after all of it is on the disk. So a d<deploy> folder that exists is whole, also
// after a power cut; removing one first takes its name away.

// The limits of one site.
const (
	MaxSiteEntries = 50_000
	MaxSiteBytes   = 1 << 30
	MaxSiteDepth   = 32
	MaxSitePath    = 1024

	// What must stay free on the disk of the data folder, besides policy.MinFreeBytes.
	siteFreeInodes = 10_000
	// How much is written between two looks at the free space.
	siteCheckBytes   = 16 << 20
	siteCheckEntries = 500
	// The most folders site_list reports.
	maxSiteFolders = 5000
)

const siteTmp = "tmp-"

// SitePutArgs is the site_put request.
type SitePutArgs struct {
	Service int64  `json:"service"`
	Deploy  int64  `json:"deploy"`
	ImageID string `json:"image_id"`
	Dir     string `json:"dir"` // the folder of the image
}

// SitePutResult says what was published.
type SitePutResult struct {
	Files   int64 `json:"files"`
	Bytes   int64 `json:"bytes"`
	Links   int64 `json:"links"`   // symbolic and hard links that were left out
	Special int64 `json:"special"` // devices and pipes that were left out
	Index   bool  `json:"index"`   // index.html is there
	Existed bool  `json:"existed"` // the deploy's folder was there already; nothing was read
}

// SiteRemoveArgs is the site_remove request: one deploy's folder, or with Deploy 0 the site.
type SiteRemoveArgs struct {
	Service int64 `json:"service"`
	Deploy  int64 `json:"deploy"`
}

// SiteFolders are the published folders of one site.
type SiteFolders struct {
	Service int64   `json:"service"`
	Deploys []int64 `json:"deploys"`
}

// SiteListResult is the site_list result.
type SiteListResult struct {
	Sites     []SiteFolders `json:"sites"`
	Truncated bool          `json:"truncated"`
}

// imageArchiver reads a folder of a container as a plain tar: plan 0042's ArchiveGet.
type imageArchiver interface {
	ArchiveGet(ctx context.Context, id, path string) (io.ReadCloser, error)
}

var (
	archiverOf = func(c *dockerapi.Client) (imageArchiver, bool) {
		a, ok := any(c).(imageArchiver)
		return a, ok
	}
	freeInodes = statInodes
	// One site is written, or cleaned up after, at a time.
	siteSlot = sync.OnceValue(func() chan struct{} { return make(chan struct{}, 1) })
)

// notBuilt answers ops whose track has not built them yet (ports.go still does).
func notBuilt(msg string, ops ...string) map[string]agent.Handler {
	out := map[string]agent.Handler{}
	for _, op := range ops {
		out[op] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return nil, opErr(agent.CodeInvalid, "%s", msg)
		}
	}
	return out
}

// siteOps are site_put, site_remove and site_list.
func (h *handlers) siteOps() map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpSitePut: h.sitePut, agent.OpSiteRemove: h.siteRemove, agent.OpSiteList: h.siteList}
}

func (h *handlers) sitesDir() (string, error) {
	if h.Remote || h.Data == "" {
		return "", opErr(agent.CodeInvalid, "static sites are not available on this server")
	}
	return filepath.Join(h.Data, "sites"), nil
}

func takeSiteSlot(ctx context.Context) (func(), error) {
	select {
	case siteSlot() <- struct{}{}:
		return func() { <-siteSlot() }, nil
	case <-ctx.Done():
		return nil, opErr(agent.CodeCancelled, "stopped while another site was being written")
	}
}

// siteFail is ServerDock's own words for a failure; Docker's and the system's go to the log.
func (h *handlers) siteFail(ctx context.Context, msg string, err error) error {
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
	h.Log.Warn("a static site operation failed", "step", msg, "err", opLogText(ctx, err))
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

func (h *handlers) sitePut(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a SitePutArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sites, err := h.sitesDir()
	if err != nil {
		return nil, err
	}
	if a.Service < 1 || a.Deploy < 1 {
		return nil, opErr(agent.CodeInvalid, "service and deploy must be positive ids")
	}
	if !imageIDRe().MatchString(a.ImageID) {
		return nil, opErr(agent.CodeInvalid, "the image must be a sha256:<64 hex> image id")
	}
	if err := checkSiteDir(a.Dir); err != nil {
		return nil, err
	}
	archive, ok := archiverOf(h.Docker)
	if !ok {
		return nil, opErr(agent.CodeInvalid, "static sites are not available on this server")
	}
	release, err := takeSiteSlot(ctx)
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
		return SitePutResult{Existed: true, Index: hasIndex(site, final)}, nil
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
	id, err := h.createSiteHelper(ctx, a)
	if err != nil {
		return nil, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := h.Docker.ContainerRemove(cctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			h.Log.Warn("a site's helper container could not be removed; it is removed before the next site", "id", id[:12], "err", opLogText(cctx, err))
		}
	}()

	tmp := siteTmp + randomName()
	if err := mkdirMode(site, tmp); err != nil {
		return nil, h.siteFail(ctx, noFolder, err)
	}
	published := false
	defer func() {
		if !published {
			if err := site.RemoveAll(tmp); err != nil {
				h.Log.Warn("a site's temporary folder could not be removed", "err", opLogText(ctx, err))
			}
		}
	}()
	res, err := h.extractSite(ctx, archive, id, a.Dir, sites, site, tmp)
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

func (h *handlers) createSiteHelper(ctx context.Context, a SitePutArgs) (string, error) {
	service := strconv.FormatInt(a.Service, 10)
	spec := dockerapi.CreateSpec{
		Image: a.ImageID, Cmd: []string{policy.SiteHelperCmd},
		Labels: map[string]string{LabelManaged: "1", LabelInstance: h.Instance, policy.LabelSite: service},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "none", Config: map[string]string{}},
			NetworkMode:   "none", PidsLimit: policy.PidsLimit,
			SecurityOpt: []string{"no-new-privileges:true"},
			CapDrop:     []string{policy.NetRaw},
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	exp := policy.SiteHelperExpect{Instance: h.Instance, Service: service, ImageID: a.ImageID}
	// The name holds the install id: two installs may use one Docker.
	id, err := h.Docker.ContainerCreate(ctx, "sd-"+h.Instance[:8]+"-site-"+randomName(), spec, func(body []byte) error {
		return policy.CheckSiteHelper(body, exp)
	})
	if err != nil {
		return "", h.siteFail(ctx, "the site's image could not be opened", err)
	}
	return id, nil
}

// siteSpace refuses to go on when writing need bytes more could fill the disk or use up its
// file entries. An unreadable figure refuses too.
func (h *handlers) siteSpace(sites string, need int64) error {
	// The sites folder may not exist yet; the data folder does.
	free, err := h.freeBytes(h.Data)
	if err != nil {
		return opErr(agent.CodeDiskFull, "the free disk space cannot be read, so the site was not published")
	}
	if free < policy.MinFreeBytes+uint64(need) {
		return opErr(agent.CodeDiskFull, "not enough free disk space for the site: %d MB are free", free>>20)
	}
	inodes, counted, err := freeInodes(h.Data)
	if err != nil {
		return opErr(agent.CodeDiskFull, "the free file entries of the disk cannot be read, so the site was not published")
	}
	if counted && inodes < siteFreeInodes {
		return opErr(agent.CodeDiskFull, "the disk has too few free file entries (inodes) for the site: %d are free", inodes)
	}
	return nil
}

// extractSite writes the folder dir of the helper into site/tmp and syncs all of it.
func (h *handlers) extractSite(ctx context.Context, archive imageArchiver, id, dir, sites string, site *os.Root, tmp string) (SitePutResult, error) {
	var res SitePutResult
	const unreadable, unwritable = "the folder could not be read from the image", "the site's folder could not be written"
	body, err := archive.ArchiveGet(ctx, id, dir)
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

	in := NewVolumeTar(body, TarOptions{MaxBytes: MaxSiteBytes, MaxEntries: MaxSiteEntries, SkipDevices: true})
	var (
		base            string // the archive's name of dir itself
		made            = map[string]bool{".": true}
		implicit        int64 // folders that had no entry of their own
		unchecked, seen int64
	)
	tooLarge := opErr(agent.CodePolicy, "the site is too large: at most %d files and folders and %d MB", MaxSiteEntries, MaxSiteBytes>>20)
	// folder makes name and what is above it.
	var folder func(name string, listed bool) error
	folder = func(name string, listed bool) error {
		if made[name] {
			return nil
		}
		if err := folder(path.Dir(name), false); err != nil {
			return err
		}
		if !listed {
			if implicit++; implicit+in.Entries()+in.Skipped() > MaxSiteEntries {
				return tooLarge
			}
		}
		if err := mkdirMode(out, name); err != nil {
			return h.siteFail(ctx, unwritable, err)
		}
		made[name] = true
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
		case errors.Is(err, ErrTarTooLarge):
			return res, tooLarge
		case errors.Is(err, ErrTarRefused):
			return res, opErr(agent.CodePolicy, "the folder holds a name or an entry that is not allowed")
		case errors.Is(err, ErrTarTruncated):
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
	for name := range made {
		d, err := out.Open(name)
		if err == nil {
			err = errors.Join(d.Sync(), d.Close())
		}
		if err != nil {
			return res, h.siteFail(ctx, unwritable, err)
		}
	}
	return res, nil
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
	return !dropped && state == "created" && len(labels) == 3 && labels[LabelManaged] == "1" &&
		labels[LabelInstance] == instance && labelValueRe().MatchString(labels[policy.LabelSite])
}

// sweepSites removes what a stopped site_put left: its helper and its temporary folder. The
// caller holds the site slot. A failure is logged and tried again at the next time.
func (h *handlers) sweepSites(ctx context.Context, sites string) {
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: append([]string{policy.LabelSite}, h.labels...)})
	if err != nil {
		h.Log.Warn("the helpers of static sites could not be listed", "err", opLogText(ctx, err))
	}
	for _, c := range all {
		if !siteHelper(c.Labels, c.LabelsDropped, c.State, h.Instance) {
			continue
		}
		if err := h.Docker.ContainerRemove(ctx, c.ID); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			h.Log.Warn("a site's helper container could not be removed", "id", c.ID[:12], "err", opLogText(ctx, err))
		}
	}
	left, _ := filepath.Glob(filepath.Join(sites, "s*", siteTmp+"*"))
	for _, p := range left {
		if err := os.RemoveAll(p); err != nil {
			h.Log.Warn("a site's temporary folder could not be removed", "err", opLogText(ctx, err))
		}
	}
}

func (h *handlers) siteRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a SiteRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sites, err := h.sitesDir()
	if err != nil {
		return nil, err
	}
	if a.Service < 1 || a.Deploy < 0 {
		return nil, opErr(agent.CodeInvalid, "service must be an id and deploy an id, or 0 for the whole site")
	}
	release, err := takeSiteSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	const msg = "the site's folder could not be removed"
	all, err := os.OpenRoot(sites)
	if errors.Is(err, fs.ErrNotExist) {
		return Empty{}, nil
	}
	if err != nil {
		return nil, h.siteFail(ctx, msg, err)
	}
	defer all.Close()
	service := "s" + strconv.FormatInt(a.Service, 10)
	site, err := all.OpenRoot(service)
	if errors.Is(err, fs.ErrNotExist) {
		return Empty{}, nil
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
	return Empty{}, nil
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
func (h *handlers) siteList(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	sites, err := h.sitesDir()
	if err != nil {
		return nil, err
	}
	select {
	case siteSlot() <- struct{}{}:
		h.sweepSites(ctx, sites)
		<-siteSlot()
	default:
	}
	res := SiteListResult{Sites: []SiteFolders{}}
	entries, err := os.ReadDir(sites)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, h.siteFail(ctx, "the sites could not be listed", err)
	}
	folders := 0
	for _, e := range entries {
		s := SiteFolders{Service: folderID(e.Name(), 's')}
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
	slices.SortFunc(res.Sites, func(a, b SiteFolders) int { return int(a.Service - b.Service) })
	return res, nil
}

// ---- the client side ----

// SitePut publishes the folder of an image as a deploy of a site.
func (c *Client) SitePut(ctx context.Context, a SitePutArgs) (SitePutResult, error) {
	var r SitePutResult
	if err := c.call(ctx, agent.OpSitePut, a, &r, nil); err != nil {
		return SitePutResult{}, err
	}
	if r.Files < 0 || r.Bytes < 0 || r.Links < 0 || r.Special < 0 {
		return SitePutResult{}, bad(agent.OpSitePut, "count")
	}
	return r, nil
}

// SiteRemove removes one deploy's folder of a site, or with deploy 0 the whole site.
func (c *Client) SiteRemove(ctx context.Context, service, deploy int64) error {
	return c.call(ctx, agent.OpSiteRemove, SiteRemoveArgs{Service: service, Deploy: deploy}, &Empty{}, nil)
}

// SiteList lists the published folders.
func (c *Client) SiteList(ctx context.Context) (SiteListResult, error) {
	var r SiteListResult
	err := c.call(ctx, agent.OpSiteList, Empty{}, &r, nil)
	return r, err
}

// checkSite refuses a route or a domain that serves a site this agent cannot: only the
// server's own agent has the folders (an enrolled server is never sent one).
func (h *handlers) checkSite(s *proxyspec.SiteRef) error {
	switch {
	case s == nil:
		return nil
	case h.Remote || h.Data == "":
		return opErr(agent.CodeInvalid, "static sites are not available on this server")
	case s.Service <= 0 || s.Deploy <= 0:
		return opErr(agent.CodeInvalid, "a site needs its service and deploy")
	}
	return nil
}

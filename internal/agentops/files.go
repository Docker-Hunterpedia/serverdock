package agentops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Config files (plan 0038, track E). files_put writes one file into a container that was
// just created and never started. The agent trusts nothing it is told about the path: a
// symlink in the image could lead a file into a bind mount, and so onto the host.

// FileMount is one config file of a container. Its content can be a secret, so no way of
// printing it shows it.
type FileMount struct {
	Path    string
	Mode    int
	Secret  bool
	Content string
}

// String, GoString and Format keep the content out of any log line or error.
func (f FileMount) String() string             { return fmt.Sprintf("file{%s %04o}", f.Path, f.Mode) }
func (f FileMount) GoString() string           { return f.String() }
func (f FileMount) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, f.String()) }

// FilePutArgs is the files_put request. The content travels as base64: JSON writes "<" as six
// bytes, and a request line is at most 64 KiB.
type FilePutArgs struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Mode    int    `json:"mode"`
	Content string `json:"content"`
}

// String, GoString and Format keep the content out of any log line or error.
func (a FilePutArgs) String() string             { return fmt.Sprintf("files_put{%s %04o}", a.Path, a.Mode) }
func (a FilePutArgs) GoString() string           { return a.String() }
func (a FilePutArgs) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, a.String()) }

// fresh inspects a version or a task of this install that was created and never started.
func (h *handlers) fresh(ctx context.Context, op, id string) (dockerapi.ContainerInfo, error) {
	if !dockerapi.ValidFullID(id) {
		return dockerapi.ContainerInfo{}, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return info, h.fail(ctx, op, err)
	}
	if info.ID != id || !(ownedLabels(info.Labels, info.LabelsDropped, h.Instance) || taskLabels(info.Labels, info.LabelsDropped, h.Instance)) {
		return info, opErr(agent.CodeRefusedUnowned, "this container is not owned by this ServerDock install")
	}
	if info.State.Status != "created" || info.State.Running || !info.State.StartedAt.IsZero() {
		return info, opErr(agent.CodeConflict, "files are written only into a container that was never started")
	}
	return info, nil
}

func (h *handlers) filesPut(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a FilePutArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	content, err := base64.StdEncoding.DecodeString(a.Content)
	if err != nil {
		return nil, opErr(agent.CodeInvalid, "content must be base64")
	}
	f := policy.ConfigFile{Path: a.Path, Mode: a.Mode, Content: string(content)}
	if err := policy.ValidateFile(f); err != nil {
		return nil, opErr(agent.CodePolicy, "%v", err)
	}
	info, err := h.fresh(ctx, agent.OpFilesPut, a.ID)
	if err != nil {
		return nil, err
	}
	if err := h.checkFileMounts(ctx, info, a.Path); err != nil {
		return nil, err
	}
	uid, gid, err := fileOwner(info.User, a.Path, a.Mode)
	if err != nil {
		return nil, err
	}
	dir, newDirs, err := fileParents(ctx, h.Docker, info.ID, a.Path)
	if oe := new(*agent.OpError); errors.As(err, oe) {
		return nil, *oe
	} else if err != nil {
		return nil, h.fail(ctx, agent.OpFilesPut, err)
	}
	put := dockerapi.ArchiveFile{Name: strings.TrimPrefix(strings.TrimPrefix(a.Path, dir), "/"), Mode: int64(a.Mode), UID: uid, GID: gid}
	if err := h.Docker.PutSmallFile(ctx, info.ID, dir, newDirs, put, f.Content); err != nil {
		return nil, h.fail(ctx, agent.OpFilesPut, err)
	}
	return Empty{}, nil
}

// checkFileMounts refuses a file inside or above a mount. A mount's own target may lead
// through a symlink of the image, so the place it really has is compared too.
func (h *handlers) checkFileMounts(ctx context.Context, info dockerapi.ContainerInfo, file string) error {
	for _, m := range info.Mounts {
		if m.Anonymous {
			continue // a fresh volume of this container alone
		}
		real, err := h.realPath(ctx, info.ID, m.Target)
		if err != nil {
			return err
		}
		if err := errors.Join(policy.CheckFileMount(file, m.Target), policy.CheckFileMount(file, real)); err != nil {
			return opErr(agent.CodePolicy, "file %s is inside or above the mount at %s", agent.CleanText(file, 80), agent.CleanText(m.Target, 80))
		}
	}
	return nil
}

// realPath is p with the symlinks of its parents and its own followed.
func (h *handlers) realPath(ctx context.Context, id, p string) (string, error) {
	real := "/"
	for i, name := range strings.Split(strings.Trim(path.Clean(p), "/"), "/") {
		if i == 64 {
			return "", opErr(agent.CodePolicy, "a mount's path is too deep")
		}
		real = path.Join(real, name)
		st, err := h.Docker.StatPath(ctx, id, real)
		switch {
		case errors.Is(err, dockerapi.ErrNotFound):
			continue // the rest is made when the container starts
		case err != nil:
			return "", h.fail(ctx, agent.OpFilesPut, err)
		case isLink(st):
			if !strings.HasPrefix(st.LinkTarget, "/") {
				return "", opErr(agent.CodePolicy, "the mount at %s leads through a symbolic link that cannot be followed", agent.CleanText(p, 80))
			}
			real = path.Clean(st.LinkTarget)
		}
	}
	return real, nil
}

func isLink(st dockerapi.PathStat) bool { return st.Mode&fs.ModeSymlink != 0 || st.LinkTarget != "" }

// pathStater is what fileParents needs of Docker.
type pathStater interface {
	StatPath(ctx context.Context, id, p string) (dockerapi.PathStat, error)
}

// fileParents looks at every parent of file and at file itself. It returns the deepest parent
// that exists and the ones to make below it. A rule that file breaks is an *agent.OpError;
// every other error is Docker's.
func fileParents(ctx context.Context, d pathStater, id, file string) (dir string, newDirs []string, err error) {
	dir = "/"
	names := strings.Split(file[1:], "/")
	for i := range names {
		p := "/" + strings.Join(names[:i+1], "/")
		st, err := d.StatPath(ctx, id, p)
		last := i == len(names)-1
		switch {
		case errors.Is(err, dockerapi.ErrNotFound):
			for j := i; j < len(names)-1; j++ { // nothing below a missing directory exists
				newDirs = append(newDirs, strings.Join(names[i:j+1], "/"))
			}
			return dir, newDirs, nil
		case err != nil:
			return "", nil, err
		case isLink(st):
			return "", nil, opErr(agent.CodePolicy, "%s is a symbolic link in this image and leads to %s: a config file cannot go through a link, so use the real path",
				agent.CleanText(p, 80), agent.CleanText(st.LinkTarget, 80))
		case !last && !st.Mode.IsDir():
			return "", nil, opErr(agent.CodePolicy, "%s is a file in this image, not a directory", agent.CleanText(p, 120))
		case last && st.Mode.IsDir():
			return "", nil, opErr(agent.CodePolicy, "%s is a directory in this image: a config file cannot replace it", agent.CleanText(p, 120))
		case last && !st.Mode.IsRegular():
			return "", nil, opErr(agent.CodePolicy, "%s is a special file in this image: a config file cannot replace it", agent.CleanText(p, 120))
		case !last:
			dir = p
		}
	}
	return dir, nil, nil
}

// fileOwner is who a file belongs to: the image's user when that is a number, else root. Who a
// name is only the image knows, so a file such a user could not read is refused.
func fileOwner(user, file string, mode int) (uid, gid int, err error) {
	name, group, _ := strings.Cut(user, ":")
	if name == "" || name == "root" {
		return 0, 0, nil
	}
	if uid, ok := numericID(name); ok {
		gid, _ := numericID(group)
		return uid, gid, nil
	}
	if mode&0o004 == 0 {
		return 0, 0, opErr(agent.CodePolicy, "the image runs as the user %s, a name and not a number, who could not read %s with mode %04o: use mode 0444",
			agent.CleanText(name, 32), agent.CleanText(file, 80), mode)
	}
	return 0, 0, nil
}

// numericID reads a user or group id.
func numericID(s string) (int, bool) {
	n, err := strconv.ParseUint(s, 10, 31)
	return int(n), err == nil
}

// ---- the client side ----

// FilesPut writes files into a container that was created and never started. An agent's error
// names the path, never the content.
func (c *Client) FilesPut(ctx context.Context, id string, files []FileMount) error {
	for _, f := range files {
		if err := c.idOp(ctx, agent.OpFilesPut, id, FilePutArgs{ID: id, Path: f.Path, Mode: f.Mode, Content: base64.StdEncoding.EncodeToString([]byte(f.Content))}); err != nil {
			return err
		}
	}
	return nil
}

package targets

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Dirs says which folders a local target may be: the default one in the data directory,
// which needs no setup, or one below a --backup-root, judged by the rules of bind roots. The
// panel can name no other path.
type Dirs struct {
	Data  string
	Rules *policy.BindRules // of the backup roots; nil: none
	// Unusable are the backup roots that were refused when ServerDock started, for example
	// on a disk that was not mounted. They stay out until the next start judges them again.
	Unusable []UnusableRoot
}

// UnusableRoot is a --backup-root nothing may be written to, and why.
type UnusableRoot struct{ Root, Reason string }

// errUnusable is what a backup says that fails for it: members, read tokens and MCP clients
// read that text, so it names no path and no reason.
var errUnusable = errors.New("its backup root could not be used when ServerDock started. Mount its disk, then restart ServerDock")

// Error says what to do about it, for an administrator.
func (u UnusableRoot) Error() string {
	return "the backup root " + u.Root + " could not be used when ServerDock started: " + u.Reason + ". Mount its disk or correct the folder, then restart ServerDock"
}

func (d Dirs) unusable(dir string) error {
	for _, u := range d.Unusable {
		if under(dir, u.Root) {
			return u
		}
	}
	return nil
}

// Default is the folder that works without any setup.
func (d Dirs) Default() string { return path.Join(d.Data, "backups", "local") }

// Roots are the --backup-root directories.
func (d Dirs) Roots() []string {
	if d.Rules == nil {
		return nil
	}
	return d.Rules.Roots()
}

func under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

var errNotAllowed = errors.New("a local folder is the default one, or is below a directory given to ServerDock with --backup-root")

// Check judges the folder before each use. A link on the way is refused: what was judged
// when the target was made must be what is used now.
func (d Dirs) Check(dir string) error {
	if dir != d.Default() && d.unusable(dir) != nil {
		return errUnusable
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return errors.New("the folder is not there. Is the disk mounted?")
	}
	if dir == d.Default() {
		data, err := filepath.EvalSymlinks(d.Data)
		if err != nil || real != path.Join(data, "backups", "local") {
			return errors.New("the folder is a link")
		}
		return nil
	}
	if real != dir {
		return errors.New("the folder, or one above it, is a link: give the real path")
	}
	if d.Rules == nil || !d.Rules.On() {
		return errNotAllowed
	}
	if slices.Contains(d.Rules.Roots(), real) {
		return errors.New("the backup root itself cannot be a target: use a folder inside it")
	}
	return d.Rules.CheckSource(real)
}

// Prepare makes the folder of a new target, never outside a backup root, and checks it.
func (d Dirs) Prepare(ctx context.Context, dir string) error {
	_, err := onDisk(ctx, dir, looking, lookLimit, func(*atomic.Bool) (struct{}, error) {
		DiskCall("mkdir")
		return struct{}{}, d.prepare(dir)
	}, nil)
	return err
}

func (d Dirs) prepare(dir string) error {
	if dir != d.Default() {
		if path.Clean(dir) != dir || !path.IsAbs(dir) {
			return errNotAllowed
		}
		if err := d.unusable(dir); err != nil {
			return err
		}
		var root string
		for _, r := range d.Roots() {
			if under(dir, r) {
				root = r
			}
		}
		if root == "" {
			return errNotAllowed
		}
		if rel := strings.TrimPrefix(strings.TrimPrefix(dir, root), "/"); rel != "" {
			r, err := os.OpenRoot(root)
			if err != nil {
				return errors.New("the backup root cannot be opened")
			}
			defer r.Close()
			if err := r.MkdirAll(rel, 0o700); err != nil {
				return errors.New("the folder cannot be made (under systemd the backup root also needs ReadWritePaths=)")
			}
		}
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.New("the folder cannot be made")
	}
	return d.Check(dir)
}

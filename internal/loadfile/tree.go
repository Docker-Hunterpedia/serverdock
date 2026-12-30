package loadfile

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Tree is what an archive of files holds (D5).
type Tree struct {
	Names   []string `json:"names"` // the first 20, cleaned
	Entries int64    `json:"entries"`
	Bytes   int64    `json:"bytes"`
	// Top is the one folder that holds everything, "" when there is none.
	Top string `json:"top,omitempty"`
	// Owner is the volume's one owner now, "" when it has none or it is not known.
	Owner string `json:"owner,omitempty"`
}

// maxFolders bounds what a rewrite keeps in memory.
const maxFolders = 100_000

// Options are the two choices of the page.
type Options struct {
	StripTop string // the folder to leave out
	Owner    bool   // give every entry UID and GID
	UID, GID int
}

// entryName is a name without the "./" tar likes to write. Nothing else is changed: what
// comes out of it is judged as it is.
func entryName(name string) string {
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	return strings.TrimSuffix(name, "/")
}

// safeName is the rule of a volume copy: relative and without "..".
func safeName(name string) bool {
	if name == "" || name[0] == '/' || strings.IndexByte(name, 0) >= 0 {
		return false
	}
	return !slices.Contains(strings.Split(name, "/"), "..")
}

// Volume reads an archive of files once completely. It refuses what a volume copy refuses:
// devices, names that leave the folder, hard links out of it, and too much.
func Volume(ctx context.Context, path string) (Findings, error) {
	var f Findings
	s, err := Open(path)
	if err != nil {
		return f, err
	}
	defer s.Close()
	f.Gzip = s.Gzip
	t := &Tree{Names: []string{}}
	tops, onTop := map[string]bool{}, false
	vt := agentops.NewVolumeTar(ctxReader{ctx, s.Reader}, agentops.TarOptions{})
	for {
		h, err := vt.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if ctx.Err() != nil {
			return f, ctx.Err()
		}
		if err != nil {
			return f, tarRefusal(err)
		}
		if _, err := io.Copy(io.Discard, vt); err != nil {
			if ctx.Err() != nil {
				return f, ctx.Err()
			}
			return f, tarRefusal(err)
		}
		name := entryName(h.Name)
		if name == "" || name == "." {
			continue
		}
		t.Entries++
		t.Bytes = vt.Bytes()
		if len(t.Names) < 20 {
			t.Names = append(t.Names, agent.CleanText(name, 200))
		}
		first, _, deeper := strings.Cut(name, "/")
		if len(tops) < 2 {
			tops[first] = true
		}
		if !deeper && h.Typeflag != tar.TypeDir {
			onTop = true
		}
	}
	if t.Entries == 0 {
		return f, refuse("the archive is empty")
	}
	if len(tops) == 1 && !onTop && t.Entries > 1 {
		for name := range tops {
			t.Top = agent.CleanText(name, 200)
			if t.Top != name {
				t.Top = "" // a name that cannot be shown is not offered
			}
		}
	}
	f.Unpacked, f.Volume = t.Bytes, t
	return f, nil
}

func tarRefusal(err error) error {
	var ref *Refused
	switch {
	case errors.As(err, &ref):
		return ref
	case errors.Is(err, agentops.ErrTarRefused):
		return refuse("the archive cannot be loaded: %s", strings.TrimPrefix(err.Error(), agentops.ErrTarRefused.Error()+": "))
	case errors.Is(err, agentops.ErrTarTooLarge):
		return refuse("the archive is over 100 GB or 5 million files")
	case errors.Is(err, agentops.ErrTarTruncated), errors.Is(err, io.ErrUnexpectedEOF):
		return refuse("the end of the archive is missing: it is not complete")
	}
	return refuse("this is not a tar or tar.gz archive")
}

// Sum is what a rewritten archive holds.
type Sum struct{ Entries, Bytes int64 }

// Rewrite reads the archive from r and writes it to w with the choices applied, before
// anything that checks names sees it: the agent judges the final ones. A name that would not
// stay inside the volume is refused here too.
func Rewrite(r io.Reader, w io.Writer, o Options) (Sum, error) {
	var sum Sum
	vt := agentops.NewVolumeTar(r, agentops.TarOptions{})
	tw := tar.NewWriter(w)
	// The agent reads the volume back and compares it entry by entry, so every folder,
	// the volume's own included, has an entry: the ones the archive leaves out are added.
	needed, written := map[string]bool{".": true}, map[string]bool{}
	var first time.Time
	strip := func(name string) (string, bool) {
		name = entryName(name)
		if name == "." {
			name = ""
		}
		if o.StripTop == "" || name == "" {
			return name, true
		}
		if name == o.StripTop {
			return "", true
		}
		rest, ok := strings.CutPrefix(name, o.StripTop+"/")
		return rest, ok
	}
	for {
		h, err := vt.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return sum, tarRefusal(err)
		}
		name, inside := strip(h.Name)
		// The volume's own folder is written too: its owner and mode are the root entry's, or
		// with a folder left out, that folder's.
		if name == "" && inside {
			own := entryName(h.Name)
			isRoot := own == "" || own == "."
			if h.Typeflag != tar.TypeDir || (o.StripTop == "") != isRoot {
				continue
			}
			if o.StripTop != "" && own != o.StripTop {
				continue
			}
			name = "."
		} else if !inside || !safeName(name) {
			return sum, refuse("a name in the archive would not stay inside the volume")
		}
		out := *h
		out.Name, out.Format, out.Uname, out.Gname = name, tar.FormatPAX, "", ""
		if h.Typeflag == tar.TypeDir {
			out.Name += "/"
		}
		if h.Typeflag == tar.TypeLink {
			link, inside := strip(h.Linkname)
			if !inside || !safeName(link) {
				return sum, refuse("a hard link in the archive would not stay inside the volume")
			}
			out.Linkname = link
		}
		if o.Owner {
			out.Uid, out.Gid = o.UID, o.GID
		}
		// A stranger's archive brings no program that runs as another user: no setuid or
		// setgid bit and no file capability (nor any other extended attribute), whatever
		// owner is chosen. Of its records only the times are kept.
		out.Mode &= 0o1777
		out.Xattrs = nil //nolint:staticcheck // the old field is written too
		out.PAXRecords = maps.Clone(h.PAXRecords)
		maps.DeleteFunc(out.PAXRecords, func(k, _ string) bool {
			return k != "mtime" && k != "atime" && k != "ctime"
		})
		if first.IsZero() {
			first = h.ModTime
		}
		if h.Typeflag == tar.TypeDir {
			written[path.Clean(name)] = true
		}
		for dir := path.Dir(path.Clean(name)); dir != "." && !needed[dir]; dir = path.Dir(dir) {
			needed[dir] = true
		}
		if len(needed) > maxFolders || len(written) > maxFolders {
			return sum, refuse("the archive has more than %d folders", maxFolders)
		}
		if err := tw.WriteHeader(&out); err != nil {
			return sum, fmt.Errorf("loadfile: %w", err)
		}
		if _, err := io.Copy(tw, vt); err != nil {
			return sum, tarRefusal(err)
		}
		sum.Entries++
		sum.Bytes = vt.Bytes()
	}
	for _, dir := range slices.Sorted(maps.Keys(needed)) {
		if written[dir] {
			continue
		}
		h := &tar.Header{Name: dir + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: first, Format: tar.FormatPAX}
		if o.Owner {
			h.Uid, h.Gid = o.UID, o.GID
		}
		if err := tw.WriteHeader(h); err != nil {
			return sum, fmt.Errorf("loadfile: %w", err)
		}
		sum.Entries++
	}
	if err := tw.Close(); err != nil {
		return sum, fmt.Errorf("loadfile: %w", err)
	}
	return sum, nil
}

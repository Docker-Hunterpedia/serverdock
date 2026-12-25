package uploads

// The server's reading of an archive. What uparchive checks on the laptop counts for
// nothing here: every entry is judged again, and only a new header with a name, a type, a
// mode, a size and a time goes into the plain tar.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxName    = 4096
	maxSegment = 255
	// maxDepth bounds the parts of a name and of a link's target: each part is looked up
	// by the path up to it.
	maxDepth = 256
	// maxNames bounds the memory of the names that are kept to judge later entries.
	maxNames = 16 << 20
	// overhead is what headers and padding may add to the files, for each entry allowed.
	overhead = 4 << 10
)

type limits struct {
	packed   int64 // the bytes announced: exactly so many are sent
	unpacked int64 // the bytes of the files, at most
	entries  int
}

type kind int8

const (
	implied kind = iota + 1 // a folder that only an entry below names
	folder
	regular
	symlink
)

// meter counts and hashes what comes in, and stops above the announced size.
type meter struct {
	ctx      context.Context
	r        io.Reader
	n, limit int64
	h        io.Writer
	failed   error
}

func (m *meter) Read(p []byte) (int, error) {
	if err := m.ctx.Err(); err != nil {
		m.failed = err
		return 0, err
	}
	n, err := m.r.Read(p)
	m.n += int64(n)
	m.h.Write(p[:n])
	if m.n > m.limit {
		m.failed = refuse("more bytes were sent than announced")
		return 0, m.failed
	}
	if err != nil && err != io.EOF {
		m.failed = refuse("the upload was cut off, or was too slow")
		return n, m.failed
	}
	return n, err
}

// bomb stops an archive that unpacks to far more than its files can need.
type bomb struct {
	r    io.Reader
	left int64
}

func (b *bomb) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, refuse("the archive unpacks to more than announced")
	}
	n, err := b.r.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	return n, err
}

type checker struct {
	paths map[string]kind
	links map[string]string
	names int
}

// rewrite reads a gzip tar from in and writes it to out as a plain tar. It returns the
// SHA-256 of what came in.
func rewrite(ctx context.Context, out io.Writer, in io.Reader, lim limits) (string, error) {
	h := sha256.New()
	m := &meter{ctx: ctx, r: in, limit: lim.packed, h: h}
	// A failure below is reported as what the input did, when it did something.
	broken := func(err error) error {
		var r *Refused
		switch {
		case m.failed != nil:
			return m.failed
		case errors.As(err, &r):
			return r
		}
		return refuse("this is not a gzip tar, or it is damaged")
	}
	gz, err := gzip.NewReader(m)
	if err != nil {
		return "", broken(err)
	}
	un := &bomb{r: gz, left: lim.unpacked + int64(lim.entries)*overhead + 1<<20}
	tr, tw := tar.NewReader(un), tar.NewWriter(out)
	c := &checker{paths: map[string]kind{}, links: map[string]string{}}
	now := time.Now()
	left := lim.unpacked
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if errors.Is(err, tar.ErrInsecurePath) {
			err = nil // judged below, whatever GODEBUG says
		}
		if err != nil {
			return "", broken(err)
		}
		clean, size, err := c.entry(hdr, lim.entries)
		if err != nil {
			return "", err
		}
		mod := hdr.ModTime.Truncate(time.Second)
		if mod.Unix() < 0 || mod.After(now) {
			mod = now.Truncate(time.Second)
		}
		w := &tar.Header{Typeflag: hdr.Typeflag, Name: clean, Mode: 0o755, ModTime: mod, Format: tar.FormatPAX}
		switch hdr.Typeflag {
		case tar.TypeDir:
			w.Name += "/"
		case tar.TypeReg:
			if size > left {
				return "", refuse("the files are larger than announced")
			}
			left -= size
			w.Size = size
			if hdr.Mode&0o111 == 0 {
				w.Mode = 0o644
			}
		case tar.TypeSymlink:
			w.Linkname, w.Mode = hdr.Linkname, 0o777
		}
		if err := tw.WriteHeader(w); err != nil {
			return "", outErr(err)
		}
		if w.Size > 0 {
			src := &from{r: tr}
			if _, err := io.CopyN(tw, src, w.Size); err != nil {
				if src.err != nil || errors.Is(err, io.EOF) {
					return "", broken(src.err)
				}
				return "", outErr(err)
			}
		}
	}
	// What follows the end of the tar is read and thrown away, so that the checksum and the
	// length are those of all that was sent.
	if _, err := io.Copy(io.Discard, un); err != nil {
		return "", broken(err)
	}
	if m.n != lim.packed {
		return "", refuse("fewer bytes were sent than announced")
	}
	if err := c.judgeLinks(ctx); err != nil {
		return "", err
	}
	if err := tw.Close(); err != nil {
		return "", outErr(err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// from keeps apart a failure to read from a failure to write.
type from struct {
	r   io.Reader
	err error
}

func (f *from) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

func outErr(err error) error {
	if errors.Is(err, ErrNoSpace) {
		return ErrNoSpace
	}
	return ErrDir
}

// quoted names a path in a refusal: bounded, and without control or bidi characters.
func quoted(p string) string {
	if len(p) > 200 {
		p = strings.ToValidUTF8(p[:200], "") + "..."
	}
	return fmt.Sprintf("%+q", p)
}

// entry judges one header and remembers its path.
func (c *checker) entry(h *tar.Header, max int) (name string, size int64, err error) {
	name = h.Name
	switch h.Typeflag {
	case tar.TypeDir:
		name = strings.TrimSuffix(name, "/")
	case tar.TypeReg, tar.TypeSymlink:
	default:
		return "", 0, refuse("%s is not a file, a folder or a link (devices and hard links are refused)", quoted(name))
	}
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse") {
			return "", 0, refuse("%s is a sparse file, which is not taken", quoted(name))
		}
	}
	if !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return "", 0, refuse("the name %s is not UTF-8", quoted(name))
	}
	if name == "" || name == "." || len(name) > maxName || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return "", 0, refuse("the name %s is absolute, has .. in it, or is not a plain path", quoted(name))
	}
	if strings.Count(name, "/") >= maxDepth {
		return "", 0, refuse("the name %s has more than %d parts", quoted(name), maxDepth)
	}
	for seg := range strings.SplitSeq(name, "/") {
		if len(seg) > maxSegment {
			return "", 0, refuse("the name %s is too long", quoted(name))
		}
	}
	k := regular
	switch h.Typeflag {
	case tar.TypeDir:
		k = folder
	case tar.TypeSymlink:
		k = symlink
		t := h.Linkname
		if t == "" || len(t) > maxName || path.IsAbs(t) || !utf8.ValidString(t) || strings.ContainsRune(t, 0) {
			return "", 0, refuse("the link %s is absolute or cannot be taken", quoted(name))
		}
		if strings.Count(t, "/") >= maxDepth {
			return "", 0, refuse("the link %s has a target of more than %d parts", quoted(name), maxDepth)
		}
		c.links[name] = t
		c.names += len(t)
	}
	// The folders above: nothing lies below a file or a link.
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		switch c.paths[name[:i]] {
		case 0:
			c.paths[name[:i]] = implied
		case regular, symlink:
			return "", 0, refuse("%s lies below a file or a link", quoted(name))
		}
	}
	if was := c.paths[name]; was != 0 && !(was == implied && k == folder) {
		return "", 0, refuse("there is more than one entry for %s", quoted(name))
	}
	c.paths[name] = k
	c.names += len(name)
	if len(c.paths) > max || c.names > maxNames {
		return "", 0, refuse("more than %d files and folders, or their names are too long together", max)
	}
	if k != regular {
		return name, 0, nil
	}
	if h.Size < 0 {
		return "", 0, refuse("%s has no size", quoted(name))
	}
	return name, h.Size, nil
}

// judgeLinks runs after the last entry, so that a link sent later counts too: each target
// stays inside and passes through no link.
func (c *checker) judgeLinks(ctx context.Context) error {
	var at []byte // the path so far, grown and cut in place
	for name, target := range c.links {
		if err := ctx.Err(); err != nil {
			return err
		}
		at = at[:0]
		if d := path.Dir(name); d != "." {
			at = append(at, d...)
		}
		for part := range strings.SplitSeq(target, "/") {
			switch part {
			case "", ".":
			case "..":
				if len(at) == 0 {
					return refuse("the link %s leaves the folder", quoted(name))
				}
				at = at[:max(bytes.LastIndexByte(at, '/'), 0)]
			default:
				if len(at) > 0 {
					at = append(at, '/')
				}
				at = append(at, part...)
				if c.paths[string(at)] == symlink {
					return refuse("the link %s leads through another link", quoted(name))
				}
			}
		}
	}
	return nil
}

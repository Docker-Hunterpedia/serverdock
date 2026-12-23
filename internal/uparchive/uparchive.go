// Package uparchive writes the archive that "serverdock up" sends: a folder on a person's
// computer as a gzip tar (plan 0044, section C "On the laptop").
//
// What the folder holds is not trusted (it may be a stranger's clone), and the person's
// secrets may be in it. So: no link is followed, a link that leads out stops the work,
// ".git", ".env" files and private keys stay behind, and an error names a path at most,
// never what a file holds.
//
// The server checks the archive again (step C2); nothing here is its protection.
package uparchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

// The limits of an upload (plan 0044).
const (
	MaxPacked   = 100 << 20
	MaxUnpacked = 512 << 20
	MaxEntries  = 50000

	maxIgnoreFile = 1 << 20
	// maxLeftOut bounds the list of what stayed behind; the rest is only counted.
	maxLeftOut = 100
	ignoreName = ".dockerignore"
	keyProbe   = 64 << 10
)

// Why a path stayed behind.
const (
	ReasonGit     = "git"
	ReasonEnv     = "may hold secrets"
	ReasonKey     = "may hold a private key"
	ReasonIgnored = ".dockerignore"
)

// Options of an archive.
type Options struct {
	// IncludeEnv keeps the .env files. Private keys and .git stay behind regardless.
	IncludeEnv bool
	// Dockerfile is sent even when .dockerignore names it, as Docker does; "" is
	// "Dockerfile". Relative, with "/".
	Dockerfile string
	// Lower limits than the usual ones; 0 keeps the usual one.
	Packed, Unpacked int64
	Entries          int
}

// LeftOut is a file or a folder (with all in it) that was not packed.
type LeftOut struct{ Path, Reason string }

// Report says what went into the archive.
type Report struct {
	Files    int
	Links    int
	Entries  int   // files, links and folders
	Unpacked int64 // bytes of the files
	Packed   int64 // bytes written
	LeftOut  []LeftOut
	More     int // left out beyond the list
}

// errFull is kept apart so that it is not taken for a failure of the writer below.
var errPacked = errors.New("the upload would be larger than allowed; leave files out with .dockerignore")

type counter struct {
	w        io.Writer
	n, limit int64
}

func (c *counter) Write(p []byte) (int, error) {
	if c.n+int64(len(p)) > c.limit {
		return 0, errPacked
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type packer struct {
	ctx    context.Context
	root   *os.Root
	tw     *tar.Writer
	opts   Options
	ignore *patternmatcher.PatternMatcher
	keep   []string        // sent even when .dockerignore names them
	dirs   map[string]bool // folders already in the archive
	report Report
}

// quoted names a path in an error: bounded, and without control or bidi characters.
func quoted(p string) string {
	if len(p) > 200 {
		p = strings.ToValidUTF8(p[:200], "") + "..."
	}
	return fmt.Sprintf("%+q", p)
}

// Write packs folder into w. On an error what w got is not an archive to send.
func Write(ctx context.Context, w io.Writer, folder string, opts Options) (Report, error) {
	lower := func(v, max int64) int64 {
		if v <= 0 || v > max {
			return max
		}
		return v
	}
	opts.Packed, opts.Unpacked = lower(opts.Packed, MaxPacked), lower(opts.Unpacked, MaxUnpacked)
	opts.Entries = int(lower(int64(opts.Entries), MaxEntries))
	if opts.Dockerfile == "" {
		opts.Dockerfile = "Dockerfile"
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return Report{}, fmt.Errorf("the folder cannot be opened: %w", err)
	}
	defer root.Close()
	out := &counter{w: w, limit: opts.Packed}
	gz := gzip.NewWriter(out)
	p := &packer{ctx: ctx, root: root, tw: tar.NewWriter(gz), opts: opts, dirs: map[string]bool{},
		keep: []string{ignoreName, path.Clean(opts.Dockerfile)}}
	if err := p.readIgnore(); err != nil {
		return Report{}, err
	}
	if err := p.walk(".", patternmatcher.MatchInfo{}); err != nil {
		return Report{}, err
	}
	if err := p.tw.Close(); err != nil {
		return Report{}, err
	}
	if err := gz.Close(); err != nil {
		return Report{}, err
	}
	p.report.Packed = out.n
	return p.report, nil
}

// open opens a regular file of the folder, never through a link at its end.
func (p *packer) open(name string) (*os.File, fs.FileInfo, error) {
	f, err := p.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be read", quoted(name))
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s changed while it was read, or is not a file", quoted(name))
	}
	return f, st, nil
}

func (p *packer) readIgnore() error {
	st, err := p.root.Lstat(ignoreName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return errors.New(".dockerignore is not a plain file")
	}
	f, _, err := p.open(ignoreName)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxIgnoreFile+1))
	if err != nil || len(b) > maxIgnoreFile {
		return errors.New(".dockerignore cannot be read, or is over 1 MB")
	}
	patterns, err := ignorefile.ReadAll(bytes.NewReader(b))
	if err == nil {
		p.ignore, err = patternmatcher.New(patterns)
	}
	if err != nil {
		return errors.New(".dockerignore has a pattern that cannot be read")
	}
	return nil
}

func (p *packer) leaveOut(name, reason string) {
	if len(p.report.LeftOut) < maxLeftOut {
		p.report.LeftOut = append(p.report.LeftOut, LeftOut{name, reason})
	} else {
		p.report.More++
	}
}

// envFile: ".env" and ".env.*", but for the examples.
func envFile(base string) bool {
	b := strings.ToLower(base)
	return (b == ".env" || strings.HasPrefix(b, ".env.")) && !strings.HasSuffix(b, ".example") && !strings.HasSuffix(b, ".sample")
}

// never says why a name stays behind whatever .dockerignore says.
func (p *packer) never(base string, dir bool) string {
	switch b := strings.ToLower(base); {
	case b == ".git":
		return ReasonGit
	case !p.opts.IncludeEnv && envFile(base):
		return ReasonEnv
	case dir && (b == ".ssh" || b == ".aws" || b == ".gnupg"):
		return ReasonKey
	case !dir && (b == "id_rsa" || b == "id_dsa" || b == "id_ecdsa" || b == "id_ed25519" ||
		strings.HasSuffix(b, ".p12") || strings.HasSuffix(b, ".pfx")):
		return ReasonKey
	}
	return ""
}

// privateKey looks into the files whose names keys have, beside certificates.
func privateKey(name string, f io.ReaderAt) bool {
	b := strings.ToLower(path.Base(name))
	if !strings.HasSuffix(b, ".pem") && !strings.HasSuffix(b, ".key") {
		return false
	}
	head := make([]byte, keyProbe)
	n, _ := f.ReadAt(head, 0)
	return bytes.Contains(head[:n], []byte("PRIVATE KEY-----")) || bytes.Contains(head[:n], []byte("PRIVATE KEY BLOCK-----"))
}

// under says whether one of the kept paths is below dir.
func (p *packer) under(dir string) bool {
	return slices.ContainsFunc(p.keep, func(k string) bool { return strings.HasPrefix(k, dir+"/") })
}

// reincluded says whether a "!" pattern may bring back something below dir.
func (p *packer) reincluded(dir string) bool {
	return p.ignore.Exclusions() && slices.ContainsFunc(p.ignore.Patterns(), func(pt *patternmatcher.Pattern) bool {
		return pt.Exclusion() && strings.HasPrefix(pt.String()+"/", dir+"/")
	})
}

func (p *packer) walk(dir string, parent patternmatcher.MatchInfo) error {
	f, err := p.root.Open(dir)
	if err != nil {
		return fmt.Errorf("the folder %s cannot be read", quoted(dir))
	}
	// No folder may hold more than the archive may.
	entries, err := f.ReadDir(4 * MaxEntries)
	_ = f.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("the folder %s cannot be read", quoted(dir))
	}
	if len(entries) == 4*MaxEntries {
		return fmt.Errorf("the folder %s holds too many files", quoted(dir))
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, e := range entries {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		name := path.Join(dir, e.Name())
		isDir := e.IsDir() // of the entry itself: a link to a folder is a link
		if reason := p.never(e.Name(), isDir); reason != "" {
			p.leaveOut(name, reason)
			continue
		}
		ignored := false
		var info patternmatcher.MatchInfo
		if p.ignore != nil {
			ignored, info, err = p.ignore.MatchesUsingParentResults(name, parent)
			if err != nil {
				return errors.New(".dockerignore has a pattern that cannot be read")
			}
		}
		if ignored && !slices.Contains(p.keep, name) {
			if !isDir || !p.under(name) && !p.reincluded(name) {
				p.leaveOut(name, ReasonIgnored)
				continue
			}
		}
		if !utf8.ValidString(name) {
			return fmt.Errorf("the name %s is not UTF-8", quoted(name))
		}
		switch t := e.Type(); {
		case t.IsDir():
			if !ignored { // an ignored folder is written only if something below is
				if err := p.folder(name); err != nil {
					return err
				}
			}
			if err := p.walk(name, info); err != nil {
				return err
			}
		case t&fs.ModeSymlink != 0:
			if err := p.link(name); err != nil {
				return err
			}
		case t.IsRegular():
			if err := p.file(name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is not a file, a folder or a link (a device or a socket?): leave it out with .dockerignore", quoted(name))
		}
	}
	return nil
}

func (p *packer) header(h *tar.Header) error {
	if p.report.Entries++; p.report.Entries > p.opts.Entries {
		return fmt.Errorf("more than %d files and folders; leave some out with .dockerignore", p.opts.Entries)
	}
	h.Format = tar.FormatPAX
	return p.tw.WriteHeader(h)
}

// folder writes a folder and those above it, once.
func (p *packer) folder(name string) error {
	if name == "." || p.dirs[name] {
		return nil
	}
	if err := p.folder(path.Dir(name)); err != nil {
		return err
	}
	st, err := p.root.Lstat(name)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%s changed while it was read", quoted(name))
	}
	p.dirs[name] = true
	return p.header(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755, ModTime: st.ModTime().Truncate(1e9)})
}

func (p *packer) file(name string) error {
	f, st, err := p.open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	if privateKey(name, f) {
		p.leaveOut(name, ReasonKey)
		return nil
	}
	if st.Size() > p.opts.Unpacked-p.report.Unpacked {
		return fmt.Errorf("the files are over %d MB at %s; leave some out with .dockerignore", p.opts.Unpacked>>20, quoted(name))
	}
	if err := p.folder(path.Dir(name)); err != nil {
		return err
	}
	mode := int64(0o644)
	if st.Mode()&0o111 != 0 {
		mode = 0o755
	}
	if err := p.header(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: st.Size(), ModTime: st.ModTime().Truncate(1e9)}); err != nil {
		return err
	}
	if _, err := io.CopyN(p.tw, f, st.Size()); err != nil {
		if errors.Is(err, errPacked) {
			return errPacked
		}
		return fmt.Errorf("%s changed while it was read", quoted(name))
	}
	p.report.Files++
	p.report.Unpacked += st.Size()
	return nil
}

// link writes a link as a link, if it is relative, stays inside and passes through no other
// link.
func (p *packer) link(name string) error {
	target, err := p.root.Readlink(name)
	if err != nil {
		return fmt.Errorf("the link %s cannot be read", quoted(name))
	}
	if target == "" || path.IsAbs(target) || !utf8.ValidString(target) {
		return fmt.Errorf("the link %s is absolute or cannot be sent; make it relative or leave it out with .dockerignore", quoted(name))
	}
	var at []string
	if d := path.Dir(name); d != "." {
		at = strings.Split(d, "/")
	}
	// Step by step as the system resolves it: "x/.." is not nothing when x is a link.
	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(at) == 0 {
				return fmt.Errorf("the link %s leaves the folder", quoted(name))
			}
			at = at[:len(at)-1]
		default:
			at = append(at, part)
			st, err := p.root.Lstat(strings.Join(at, "/"))
			if err == nil && st.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("the link %s leads through another link", quoted(name))
			}
		}
	}
	if err := p.folder(path.Dir(name)); err != nil {
		return err
	}
	p.report.Links++
	return p.header(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777})
}

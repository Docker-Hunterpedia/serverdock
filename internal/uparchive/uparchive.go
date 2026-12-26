// Package uparchive writes the archive that "serverdock up" sends: a folder on a person's
// computer as a gzip tar (plan 0044, section C "On the laptop").
//
// What the folder holds is not trusted (it may be a stranger's clone), and the person's
// secrets may be in it. So: no link is followed, a link that leads out stops the work,
// ".git" and whatever by its name may hold a secret stay behind, and are listed, and an
// error names a path at most, never what a file holds.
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
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

// The limits of an upload (plan 0044).
const (
	MaxPacked   = 100 << 20
	MaxUnpacked = 512 << 20
	MaxEntries  = 50000

	maxIgnoreFile = 64 << 10
	maxPatterns   = 256
	// maxSecrets bounds the list of what stayed behind as secret: every one is named, so
	// more than this stops the work.
	maxSecrets = 1000
	// maxLeftOut bounds the list of what stayed behind; the rest is only counted.
	maxLeftOut = 100
	ignoreName = ".dockerignore"
)

// Why a path stayed behind.
const (
	ReasonGit     = "git"
	ReasonEnv     = "may hold secrets"
	ReasonSecret  = "may hold a key or a password"
	ReasonIgnored = ".dockerignore"
	ReasonOutside = "outside the folder that is built"
)

// Options of an archive.
type Options struct {
	// IncludeEnv keeps the .env files.
	IncludeEnv bool
	// Include names files and folders (relative, with "/") that are no secret, whatever
	// their name says; a folder covers all in it. Each must exist. It does not override
	// .dockerignore, and never sends ".git".
	Include []string
	// Dockerfile is sent even when .dockerignore names it, as Docker does; "" is
	// "Dockerfile". Relative, with "/".
	Dockerfile string
	// Context is the folder inside the folder that is built, relative with "/"; "" is all
	// of it. BuildKit reads the ignore file there, with patterns relative to it, and uses
	// nothing outside it, so only the config file is sent from there.
	Context string
	// Config is the app's config file, sent even when .dockerignore names it; "" is
	// "serverdock.toml".
	Config string
	// List fills Report.Names.
	List bool
	// Lower limits than the usual ones; 0 keeps the usual one.
	Packed, Unpacked int64
	Entries          int
}

// LeftOut is a file or a folder (with all in it) that was not packed. A path with
// characters that do not print is written quoted, so it can be shown as it is.
type LeftOut struct{ Path, Reason string }

// Report says what went into the archive.
type Report struct {
	Files    int
	Links    int
	Entries  int   // files, links and folders
	Unpacked int64 // bytes of the files
	Packed   int64 // bytes written
	// Secrets are all that stayed behind as secrets; show them first.
	Secrets []LeftOut
	// Included are the files sent although by name they may be secret, because Include
	// names them or their folder; show them too.
	Included []string
	// Maybe are files sent whose names sometimes hold a secret, up to 100; say so.
	Maybe []string
	// Names are all files and links that are sent, when Options.List asks for them.
	Names []string
	// LeftOut is .git and what .dockerignore names, up to 100; More counts the rest.
	LeftOut []LeftOut
	More    int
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
	if opts.Config == "" {
		opts.Config = "serverdock.toml"
	}
	opts.Dockerfile, opts.Config = path.Clean(opts.Dockerfile), path.Clean(opts.Config)
	if opts.Context = path.Clean(opts.Context); opts.Context == "." {
		opts.Context = ""
	}
	include := make([]string, len(opts.Include))
	for i, n := range opts.Include {
		include[i] = path.Clean(n)
	}
	opts.Include = include
	root, err := os.OpenRoot(folder)
	if err != nil {
		return Report{}, fmt.Errorf("the folder cannot be opened: %w", err)
	}
	defer root.Close()
	out := &counter{w: w, limit: opts.Packed}
	gz := gzip.NewWriter(out)
	for _, n := range opts.Include {
		if _, err := root.Lstat(n); err != nil || n == "." {
			return Report{}, fmt.Errorf("%s was asked to be included, but names no file or folder in the folder", quoted(n))
		}
	}
	p := &packer{ctx: ctx, root: root, tw: tar.NewWriter(gz), opts: opts, dirs: map[string]bool{},
		keep: []string{path.Join(opts.Context, ignoreName), opts.Dockerfile, opts.Dockerfile + ignoreName, opts.Config}}
	if err := p.readIgnore(); err != nil {
		return Report{}, err
	}
	if err := p.walk(".", patternmatcher.MatchInfo{}, false); err != nil {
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

// open opens a file or a folder of the tree, never through a link at its end: os.Root
// follows a link that stays inside whatever the flags say, so what was opened is compared
// with what the name itself is.
func (p *packer) open(name string, dir bool) (*os.File, fs.FileInfo, error) {
	fail := func() (*os.File, fs.FileInfo, error) {
		return nil, nil, fmt.Errorf("%s changed while it was read, or cannot be read", quoted(name))
	}
	named, err := p.root.Lstat(name)
	if err != nil || named.IsDir() != dir || !dir && !named.Mode().IsRegular() {
		return fail()
	}
	f, err := p.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fail()
	}
	st, err := f.Stat()
	if err != nil || !os.SameFile(named, st) {
		_ = f.Close()
		return fail()
	}
	return f, st, nil
}

// readIgnore reads the patterns as BuildKit chooses them: "<Dockerfile>.dockerignore"
// beside the Dockerfile when there is one, else ".dockerignore" of the context folder.
func (p *packer) readIgnore() error {
	name := p.opts.Dockerfile + ignoreName
	st, err := p.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		name = path.Join(p.opts.Context, ignoreName)
		st, err = p.root.Lstat(name)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	plain := err == nil && st.Mode().IsRegular()
	for d := path.Dir(name); plain && d != "."; d = path.Dir(d) {
		up, err := p.root.Lstat(d)
		plain = err == nil && up.IsDir()
	}
	if !plain {
		return fmt.Errorf("%s is not a plain file", quoted(name))
	}
	f, _, err := p.open(name, false)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxIgnoreFile+1))
	if err != nil || len(b) > maxIgnoreFile {
		return fmt.Errorf("%s cannot be read, or is over %d KB", quoted(name), maxIgnoreFile>>10)
	}
	patterns, err := ignorefile.ReadAll(bytes.NewReader(b))
	if len(patterns) > maxPatterns {
		return fmt.Errorf("%s has more than %d patterns", quoted(name), maxPatterns)
	}
	if err == nil {
		p.ignore, err = patternmatcher.New(patterns)
	}
	if err != nil {
		return fmt.Errorf("%s has a pattern that cannot be read", quoted(name))
	}
	return nil
}

// shown is a path as it may be printed.
func shown(p string) string {
	if utf8.ValidString(p) && !strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return p
	}
	return strconv.QuoteToASCII(p)
}

func (p *packer) leaveOut(name, reason string) error {
	out := LeftOut{shown(name), reason}
	switch {
	case reason == ReasonEnv || reason == ReasonSecret:
		if len(p.report.Secrets) == maxSecrets {
			return fmt.Errorf("more than %d files may hold secrets; leave their folder out with .dockerignore", maxSecrets)
		}
		p.report.Secrets = append(p.report.Secrets, out)
	case len(p.report.LeftOut) < maxLeftOut:
		p.report.LeftOut = append(p.report.LeftOut, out)
	default:
		p.report.More++
	}
	return nil
}

// plainName takes off what marks a copy: "id_rsa.bak", ".npmrc.orig~", "server.key.pem.1".
func plainName(base string) string {
	for {
		was := base
		for _, suffix := range []string{"~", ".bak", ".old", ".orig", ".backup", ".save", ".swp", ".copy"} {
			base = strings.TrimSuffix(base, suffix)
		}
		if n := strings.TrimRight(base, "0123456789"); n != base && strings.HasSuffix(n, ".") {
			base = strings.TrimSuffix(n, ".")
		}
		if base == was {
			return base
		}
	}
}

// template says whether a name marks an example, which holds no secret.
func template(base string) bool {
	return slices.ContainsFunc([]string{".example", ".sample", ".template", ".dist"}, func(s string) bool { return strings.HasSuffix(base, s) })
}

// envFile: ".env" and its near forms (".env.local", ".env-prod", ".envrc.local",
// "prod.env"), but for the examples.
func envFile(base string) bool {
	b := plainName(strings.ToLower(base))
	if template(b) {
		return false
	}
	return b == ".env" || b == ".envrc" || strings.HasSuffix(b, ".env") || strings.HasPrefix(b, ".envrc.") ||
		strings.HasPrefix(b, ".env.") || strings.HasPrefix(b, ".env-") || strings.HasPrefix(b, ".env_")
}

// secretName says whether a name is one that private keys and passwords have. parent is
// the name of the folder it is in.
func secretName(parent, base string, dir bool) bool {
	b, parent := plainName(strings.ToLower(base)), strings.ToLower(parent)
	if dir {
		return b == ".ssh" || b == ".aws" || b == ".gnupg" || b == ".kube" || b == ".azure" || parent == ".config" && b == "gcloud"
	}
	switch b {
	case ".npmrc", ".pypirc", ".netrc", "_netrc", ".git-credentials", ".dockercfg", "kubeconfig",
		".pgpass", ".my.cnf", ".htpasswd", ".vault-token", "credentials.json", "service-account.json",
		".terraformrc", ".s3cfg", "application_default_credentials.json":
		return true
	}
	// Files that are secret only where they are: the sign-ins of Docker, the GitHub CLI and Cargo.
	if parent == ".docker" && b == "config.json" || parent == "gh" && b == "hosts.yml" ||
		parent == ".cargo" && (b == "credentials" || b == "credentials.toml") {
		return true
	}
	// Private keys under whatever follows the usual name; the public half may go.
	for _, key := range []string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(b, key) && !strings.HasSuffix(b, ".pub") {
			return true
		}
	}
	if strings.HasSuffix(b, ".tfvars.json") || strings.HasSuffix(b, ".tfstate") || strings.Contains(b, ".tfstate.") {
		return true
	}
	return slices.Contains([]string{".pem", ".key", ".p8", ".p12", ".pfx", ".jks", ".keystore", ".ppk", ".kdbx", ".tfvars"}, path.Ext(b))
}

// maybeSecret are names that hold a secret in some projects and a plain setting in others.
func maybeSecret(base string) bool {
	switch plainName(strings.ToLower(base)) {
	case "auth.json", "secrets.yml", "secrets.yaml", "secrets.json", "secrets.toml", ".yarnrc.yml":
		return true
	}
	return false
}

// never says why a name stays behind whatever .dockerignore says, unless Include covers it.
func (p *packer) never(parent, base string, dir bool) string {
	switch {
	case strings.EqualFold(base, ".git"):
		return ReasonGit
	case !p.opts.IncludeEnv && envFile(base):
		return ReasonEnv
	case secretName(parent, base, dir):
		return ReasonSecret
	}
	return ""
}

// covered says whether Include names name, or a folder it is in.
func (p *packer) covered(name string) bool {
	return slices.ContainsFunc(p.opts.Include, func(n string) bool { return name == n || strings.HasPrefix(name, n+"/") })
}

// inContext is name relative to the context folder ("" for the folder itself), and false
// when it lies outside.
func (p *packer) inContext(name string) (string, bool) {
	c := p.opts.Context
	if c == "" {
		return name, true
	}
	if name == c {
		return "", true
	}
	return strings.CutPrefix(name, c+"/")
}

// under says whether one of the kept paths is below dir.
func (p *packer) under(dir string) bool {
	return slices.ContainsFunc(p.keep, func(k string) bool { return strings.HasPrefix(k, dir+"/") })
}

// reincluded says whether a "!" pattern may bring back something below dir: only the part
// of the pattern before its first wildcard says where it cannot.
func (p *packer) reincluded(dir string) bool {
	dir += "/"
	return p.ignore.Exclusions() && slices.ContainsFunc(p.ignore.Patterns(), func(pt *patternmatcher.Pattern) bool {
		if !pt.Exclusion() {
			return false
		}
		fixed := pt.String() + "/"
		if i := strings.IndexAny(fixed, `*?[\`); i >= 0 {
			fixed = fixed[:i]
		}
		return strings.HasPrefix(fixed, dir) || strings.HasPrefix(dir, fixed)
	})
}

// walk packs what dir holds. secret: dir stayed behind as secret and is only looked into
// for the files that Include names.
func (p *packer) walk(dir string, parent patternmatcher.MatchInfo, secret bool) error {
	f, _, err := p.open(dir, true)
	if err != nil {
		return err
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
		reason := p.never(path.Base(dir), e.Name(), isDir)
		if reason == "" && secret {
			reason = ReasonSecret
		}
		into := false // a secret folder with a file that is asked for
		if reason != "" && (reason == ReasonGit || !p.covered(name)) {
			into = isDir && reason != ReasonGit && slices.ContainsFunc(p.opts.Include, func(n string) bool { return strings.HasPrefix(n, name+"/") })
			if !into {
				if err := p.leaveOut(name, reason); err != nil {
					return err
				}
				continue
			}
		}
		rel, inside := p.inContext(name)
		if !inside && !slices.Contains(p.keep, name) && (!isDir || !p.under(name)) {
			if err := p.leaveOut(name, ReasonOutside); err != nil {
				return err
			}
			continue
		}
		ignored := false
		var info patternmatcher.MatchInfo
		if p.ignore != nil && inside && rel != "" {
			ignored, info, err = p.ignore.MatchesUsingParentResults(rel, parent)
			if err != nil {
				return errors.New(".dockerignore has a pattern that cannot be read")
			}
		}
		if ignored && !slices.Contains(p.keep, name) {
			if !isDir || !p.under(name) && !p.reincluded(rel) {
				if err := p.leaveOut(name, ReasonIgnored); err != nil {
					return err
				}
				continue
			}
		}
		if !utf8.ValidString(name) {
			return fmt.Errorf("the name %s is not UTF-8", quoted(name))
		}
		switch {
		case isDir:
		case reason != "":
			p.report.Included = append(p.report.Included, shown(name))
		case maybeSecret(e.Name()) && len(p.report.Maybe) < maxLeftOut:
			p.report.Maybe = append(p.report.Maybe, shown(name))
		}
		if !isDir && p.opts.List {
			p.report.Names = append(p.report.Names, shown(name))
		}
		switch t := e.Type(); {
		case t.IsDir():
			if !ignored && !into { // else it is written only if something below is
				if err := p.folder(name); err != nil {
					return err
				}
			}
			if err := p.walk(name, info, reason != ""); err != nil {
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
	f, st, err := p.open(name, false)
	if err != nil {
		return err
	}
	defer f.Close()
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
		switch {
		case errors.Is(err, errPacked):
			return errPacked
		case errors.Is(err, io.EOF): // it got shorter
			return fmt.Errorf("%s changed while it was read", quoted(name))
		}
		return fmt.Errorf("sending stopped at %s: %w", quoted(name), err)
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

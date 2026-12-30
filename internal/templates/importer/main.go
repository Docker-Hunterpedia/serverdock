// The importer writes templates/community.zip from a checkout of github.com/Dokploy/templates
// (MIT; docs/decisions, ADR 0051). It is a tool for a person with a checkout:
//
//	go run ./internal/templates/importer -src <checkout> -logos <dir of <id>.webp> -commit <sha>
//
// The layout of the archive is in internal/templates/community.go.
//
// Nothing of the checkout is run, and it is never linked into the server. A template is taken
// only when it can be said in our format without guessing and the Compose reader accepts it.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/BurntSushi/toml"

	"github.com/Docker-Hunterpedia/serverdock/internal/templates"
)

func main() {
	src := flag.String("src", "", "a checkout of github.com/Dokploy/templates")
	logos := flag.String("logos", "", "a folder with <id>.webp pictures")
	commit := flag.String("commit", "", "the checkout's commit")
	out := flag.String("out", "templates/community.zip", "the file to write")
	ours := flag.String("ours", "templates", "the folder of the tested templates")
	verbose := flag.Bool("v", false, "say for each template left out why")
	flag.Parse()
	if *src == "" || *logos == "" || *commit == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*src, *logos, *commit, *out, *ours, *verbose, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "importer:", err)
		os.Exit(1)
	}
}

// meta is what one template says about itself (meta.json, or meta.json of the whole
// collection).
type meta struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Links       struct {
		GitHub  string `json:"github"`
		Website string `json:"website"`
		Docs    string `json:"docs"`
	} `json:"links"`
}

// skipped is why a template is left out: a short reason, which is counted.
type skipped struct{ why, detail string }

func (s skipped) Error() string { return s.why + ": " + s.detail }

func skip(why, format string, args ...any) error { return skipped{why, fmt.Sprintf(format, args...)} }

// picture reads a logo; anything that is not a small WebP counts as none.
func picture(dir, id string) []byte {
	data, err := os.ReadFile(filepath.Join(dir, id+".webp"))
	if err != nil || len(data) < 16 || len(data) > 64<<10 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil
	}
	return data
}

// repo is the owner/name of a GitHub address, in lower case.
func repo(url string) string {
	_, path, ok := strings.Cut(strings.ToLower(url), "github.com/")
	if !ok {
		return ""
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")
}

type file struct {
	name string
	data []byte
}

func run(src, logos, commit, out, ours string, verbose bool, log io.Writer) error {
	blueprints := filepath.Join(src, "blueprints")
	dirs, err := os.ReadDir(blueprints)
	if err != nil {
		return err
	}
	tested, err := templates.Catalog(os.DirFS(ours))
	if err != nil {
		return err
	}
	previous, err := readPrevious(out)
	if err != nil {
		return err
	}
	idx := templates.Index{Commit: commit, Templates: []templates.Entry{}, Logos: []string{}}
	var files []file
	why := map[string]int{}
	seen := map[string]bool{}
	ourRepo := map[string]string{} // repository to our id
	for _, t := range tested {
		seen[t.ID] = true
		if r := repo(t.Source); r != "" {
			ourRepo[r] = t.ID
		}
	}
	ourLogo := map[string][]byte{}
	rewritten := 0
	for _, d := range dirs { // ReadDir sorts by name
		if !d.IsDir() {
			continue
		}
		upstream := d.Name()
		var m meta
		raw, err := os.ReadFile(filepath.Join(blueprints, upstream, "meta.json"))
		if err == nil {
			err = json.Unmarshal(raw, &m)
		}
		if err != nil {
			why["no readable meta.json"]++
			continue
		}
		id := strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(upstream))
		own := ourRepo[repo(m.Links.GitHub)]
		if own == "" && slices.ContainsFunc(tested, func(t *templates.Template) bool { return t.ID == id }) {
			own = id
		}
		if own != "" {
			// The same app as a tested template: ours stays, with the collection's picture.
			if p := picture(logos, upstream); p != nil && (ourLogo[own] == nil || upstream == own) {
				ourLogo[own] = p
			}
			why["ServerDock has a tested template of the app"]++
			continue
		}
		c, err := convert(filepath.Join(blueprints, upstream), id, m)
		if err == nil && seen[id] {
			err = skip("the name is taken", "%s", id)
		}
		var t *templates.Template
		if err == nil {
			t, err = c.check(previous)
		}
		if err != nil {
			var s skipped
			if !errors.As(err, &s) {
				s = skipped{"refused by the Compose reader or the template reader", err.Error()}
			}
			why[s.why]++
			if verbose {
				fmt.Fprintf(log, "left out %s: %s: %s\n", upstream, s.why, s.detail)
			}
			continue
		}
		seen[id] = true
		rewritten += c.rewritten
		files = append(files, file{id + "/compose.yaml", c.compose}, file{id + "/template.toml", c.toml})
		logo := picture(logos, upstream)
		if logo != nil {
			files = append(files, file{id + "/logo.webp", logo})
		}
		idx.Templates = append(idx.Templates, templates.Entry{ID: id, Name: t.Name, Version: t.Version, AppVersion: t.AppVersion, Summary: t.Summary,
			Category: t.Category, Origin: t.Origin, Logo: logo != nil, Needs: t.Needs, Databases: t.Databases})
	}
	for _, id := range slices.Sorted(maps.Keys(ourLogo)) {
		idx.Logos = append(idx.Logos, id)
		files = append(files, file{id + "/logo.webp", ourLogo[id]})
	}
	slices.SortFunc(idx.Templates, func(a, b templates.Entry) int { return strings.Compare(a.ID, b.ID) })
	if err := write(out, idx, files); err != nil {
		return err
	}
	fmt.Fprintf(log, "taken: %d of %d templates (%d values rewritten from fixed passwords), %d pictures for tested templates\n", len(idx.Templates), len(dirs), rewritten, len(idx.Logos))
	for _, k := range slices.SortedFunc(maps.Keys(why), func(a, b string) int { return why[b] - why[a] }) {
		fmt.Fprintf(log, "left out %4d: %s\n", why[k], k)
	}
	return nil
}

// partSize is how many templates a part of the texts holds: enough to compress well (deflate
// looks back 32 KB), small enough that opening one template unpacks little.
const partSize = 64

// write makes the archive the same, byte for byte, from the same index and files. files
// holds the texts and the pictures, in any order.
func write(path string, idx templates.Index, files []file) error {
	idx.PartSize = partSize
	index, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestCompression) })
	add := func(name string, method uint16, data []byte) error {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err == nil {
			_, err = w.Write(data)
		}
		return err
	}
	if err := add("index.json", zip.Deflate, index); err != nil {
		return err
	}
	byName := map[string][]byte{}
	for _, f := range files {
		byName[f.name] = f.data
	}
	// The parts follow the order of the index: that is how a template is found.
	n := 0
	for part := range slices.Chunk(idx.Templates, partSize) {
		var tarred bytes.Buffer
		t := tar.NewWriter(&tarred)
		for _, e := range part {
			for _, name := range []string{e.ID + "/compose.yaml", e.ID + "/template.toml"} {
				data, ok := byName[name]
				if !ok {
					return fmt.Errorf("%s is missing", name)
				}
				if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Format: tar.FormatUSTAR}); err != nil {
					return err
				}
				if _, err := t.Write(data); err != nil {
					return err
				}
			}
		}
		if err := t.Close(); err != nil {
			return err
		}
		if err := add(templates.PartName(n), zip.Deflate, tarred.Bytes()); err != nil {
			return err
		}
		n++
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		if !strings.HasSuffix(name, ".webp") {
			continue
		}
		if err := add(name, zip.Store, byName[name]); err != nil { // compressed already
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	// What the server would refuse to read is not written.
	made, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		return err
	}
	if _, err := templates.Texts(made); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// readPrevious is the texts of the archive that is there, for the versions of the templates,
// and nothing when there is none yet. An archive that is there and cannot be read is an error:
// taken as none, every template would start at version 1 again and no update would be offered.
func readPrevious(path string) (fs.FS, error) {
	out := fstest.MapFS{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("the archive that is there, %s: %w", path, err)
	}
	texts, err := templates.Texts(z)
	if err != nil {
		return nil, fmt.Errorf("the archive that is there, %s: %w", path, err)
	}
	for name, data := range texts {
		out[name] = &fstest.MapFile{Data: data}
	}
	return out, nil
}

// check gives the template its version and reads it as the installer does. The version
// grows only when what would be installed changed, so that no update is offered for a
// template whose upstream did not change.
func (c *converted) check(previous fs.FS) (*templates.Template, error) {
	version := 1
	old, err := fs.ReadFile(previous, c.id+"/template.toml")
	if err == nil {
		var was document
		if _, err := toml.Decode(string(old), &was); err == nil {
			fmt.Sscan(was.Version, &version)
			c.doc.Version = was.Version
			now, err := c.encode()
			oldFile, ferr := fs.ReadFile(previous, c.id+"/compose.yaml")
			if err != nil {
				return nil, err
			}
			// Words about the app may change; what is installed is the file and its values.
			same := ferr == nil && bytes.Equal(oldFile, c.compose) && sameInstall(was, c.doc) && len(now) > 0
			if !same {
				version++
			}
		}
	}
	c.doc.Version = fmt.Sprint(version)
	read := func() (*templates.Template, error) {
		var err error
		if c.toml, err = c.encode(); err != nil {
			return nil, err
		}
		return templates.CheckCommunity(fstest.MapFS{
			c.id + "/template.toml": {Data: c.toml}, c.id + "/compose.yaml": {Data: c.compose},
		}, c.id)
	}
	return read()
}

func sameInstall(a, b document) bool {
	x, _ := json.Marshal([]any{a.Web, a.Needs, a.Database, a.Variable})
	y, _ := json.Marshal([]any{b.Web, b.Needs, b.Database, b.Variable})
	return bytes.Equal(x, y)
}

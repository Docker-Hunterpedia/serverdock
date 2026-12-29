package templates

// The community templates are one file, community.zip, written by internal/templates/importer:
//
//	index.json         what a list needs
//	text/00, text/01   the compose.yaml and template.toml of PartSize templates each, as one
//	                   tar, so that they are compressed together
//	<id>/logo.webp     a picture, stored as it is
//
// It is opened when a page asks, and nothing of it is kept. The list reads the index only;
// one template unpacks one part.

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
)

// CommunityFile is the archive's name in the catalog.
const CommunityFile = "community.zip"

// What is read of the archive at most, so that a damaged one cannot take the memory.
const (
	maxIndex = 1 << 20
	maxPart  = 2 << 20
	maxText  = 64 << 10
	maxLogo  = 64 << 10
)

// PartName is the name of part n of the texts. Template i of the index is in part
// i / PartSize.
func PartName(n int) string { return fmt.Sprintf("text/%02d", n) }

// Index is community.zip's index.json: what a list needs, without opening every template.
type Index struct {
	Commit    string  `json:"commit"` // of the collection it was imported from
	Templates []Entry `json:"templates"`
	// Logos are the tested templates that have a picture in this file.
	Logos []string `json:"logos"`
	// PartSize is how many templates a part of the texts holds.
	PartSize int `json:"part_size,omitempty"`
}

// Entry is one template as templates.list shows it.
type Entry struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Version    string     `json:"version" doc:"of the template"`
	AppVersion string     `json:"app_version" doc:"the tag of the web service's image"`
	Summary    string     `json:"summary"`
	Category   string     `json:"category"`
	Origin     string     `json:"origin" doc:"serverdock (tested by ServerDock) or community (imported, not tested)"`
	Logo       bool       `json:"logo" doc:"GET /api/v1/templates/{id}/logo has a picture"`
	Needs      Needs      `json:"needs"`
	Databases  []Database `json:"databases,omitempty"`
}

func (t *Template) entry() Entry {
	return Entry{ID: t.ID, Name: t.Name, Version: t.Version, AppVersion: t.AppVersion, Summary: t.Summary,
		Category: t.Category, Origin: t.Origin, Logo: t.Logo, Needs: t.Needs, Databases: t.Databases}
}

// community opens the archive and reads its index. Without one there are no community
// templates. The caller closes it.
func community(fsys fs.FS) (z *zip.Reader, idx Index, done func(), err error) {
	done = func() {}
	f, err := fsys.Open(CommunityFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, idx, done, nil
	}
	if err != nil {
		return nil, idx, done, err
	}
	done = func() { _ = f.Close() }
	info, err := f.Stat()
	if err != nil {
		return nil, idx, done, err
	}
	at, ok := f.(io.ReaderAt)
	size := info.Size()
	if !ok { // an embedded file reads at any place; another one is read whole
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, idx, done, err
		}
		at, size = bytes.NewReader(data), int64(len(data))
	}
	if z, err = zip.NewReader(at, size); err != nil {
		return nil, idx, done, err
	}
	raw, err := readEntry(z, "index.json", maxIndex)
	if err != nil {
		return nil, idx, done, err
	}
	return z, idx, done, json.Unmarshal(raw, &idx)
}

// readEntry is one file of the archive, of at most limit bytes. The size its header claims
// is not believed.
func readEntry(z *zip.Reader, name string, limit int64) ([]byte, error) {
	f, err := z.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("%s: %s is too large", CommunityFile, name)
	}
	return data, err
}

// readPart unpacks part n as it goes and keeps only the files that want names. It reads to
// the end, where the archive's checksum is compared.
func readPart(z *zip.Reader, n int, want func(string) bool, into map[string][]byte) error {
	f, err := z.Open(PartName(n))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	bounded := &io.LimitedReader{R: f, N: maxPart + 1}
	t := tar.NewReader(bounded)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %s: %w", CommunityFile, PartName(n), err)
		}
		if !want(h.Name) {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size > maxText {
			return fmt.Errorf("%s: %s is not a small file", CommunityFile, h.Name)
		}
		if into[h.Name], err = io.ReadAll(t); err != nil {
			return fmt.Errorf("%s: %s: %w", CommunityFile, h.Name, err)
		}
	}
	if _, err := io.Copy(io.Discard, bounded); err != nil {
		return fmt.Errorf("%s: %s: %w", CommunityFile, PartName(n), err)
	}
	if bounded.N == 0 {
		return fmt.Errorf("%s: %s is too large", CommunityFile, PartName(n))
	}
	return nil
}

// texts are the compose.yaml and template.toml of template i of the index.
func texts(z *zip.Reader, idx Index, i int) (meta, file []byte, err error) {
	if idx.PartSize < 1 {
		return nil, nil, fmt.Errorf("%s: the index has no part size", CommunityFile)
	}
	metaName, fileName := idx.Templates[i].ID+"/template.toml", idx.Templates[i].ID+"/compose.yaml"
	found := map[string][]byte{}
	if err := readPart(z, i/idx.PartSize, func(name string) bool { return name == metaName || name == fileName }, found); err != nil {
		return nil, nil, err
	}
	meta, haveMeta := found[metaName]
	file, haveFile := found[fileName]
	if !haveMeta || !haveFile {
		return nil, nil, fmt.Errorf("%s: %s is not in %s", CommunityFile, idx.Templates[i].ID, PartName(i/idx.PartSize))
	}
	return meta, file, nil
}

// Texts are all compose.yaml and template.toml files of an archive, by name. The server never
// wants them all at once; the importer and the tests do.
func Texts(z *zip.Reader) (map[string][]byte, error) {
	raw, err := readEntry(z, "index.json", maxIndex)
	if err != nil {
		return nil, err
	}
	var idx Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, err
	}
	if idx.PartSize < 1 {
		return nil, fmt.Errorf("%s: the index has no part size", CommunityFile)
	}
	out := map[string][]byte{}
	for n := 0; n*idx.PartSize < len(idx.Templates); n++ {
		if err := readPart(z, n, func(string) bool { return true }, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// listed is every template of the catalog as a list shows it, by id. A tested template
// hides a community one of the same id.
func listed(fsys fs.FS) ([]Entry, error) {
	tested, err := Catalog(fsys)
	if err != nil {
		return nil, err
	}
	_, idx, done, err := community(fsys)
	defer done()
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(tested)+len(idx.Templates))
	for _, t := range tested {
		t.Logo = slices.Contains(idx.Logos, t.ID)
		out = append(out, t.entry())
	}
	for _, e := range idx.Templates {
		if !slices.ContainsFunc(tested, func(t *Template) bool { return t.ID == e.ID }) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// lookup is one template, tested or community, or nil.
func lookup(fsys fs.FS, id string) (*Template, error) {
	tested, err := Catalog(fsys)
	if err != nil {
		return nil, err
	}
	z, idx, done, err := community(fsys)
	defer done()
	if err != nil {
		return nil, err
	}
	for _, t := range tested {
		if t.ID == id {
			t.Logo = slices.Contains(idx.Logos, id)
			return t, nil
		}
	}
	// The id is looked up in the index and only then used as a name inside the archive.
	i := slices.IndexFunc(idx.Templates, func(e Entry) bool { return e.ID == id })
	if i < 0 {
		return nil, nil
	}
	meta, file, err := texts(z, idx, i)
	if err != nil {
		return nil, err
	}
	t, err := parseTemplate(idx.Templates[i].ID, meta, file, nil, true)
	if err != nil {
		return nil, err
	}
	t.Logo = idx.Templates[i].Logo
	return t, nil
}

// Logo is the picture of a template, a WebP image, or false when there is none.
func Logo(fsys fs.FS, id string) ([]byte, bool, error) {
	z, idx, done, err := community(fsys)
	defer done()
	if err != nil || z == nil {
		return nil, false, err
	}
	// Only a name the index holds is opened.
	name := ""
	if i := slices.Index(idx.Logos, id); i >= 0 {
		name = idx.Logos[i]
	} else if i := slices.IndexFunc(idx.Templates, func(e Entry) bool { return e.ID == id && e.Logo }); i >= 0 {
		name = idx.Templates[i].ID
	} else {
		return nil, false, nil
	}
	data, err := readEntry(z, name+"/logo.webp", maxLogo)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// CheckCommunity reads one community template, as the two files id/compose.yaml and
// id/template.toml of fsys, as the installer does: the importer keeps only what passes.
func CheckCommunity(fsys fs.FS, id string) (*Template, error) {
	if !communityID().MatchString(id) {
		return nil, errors.New("not a template name")
	}
	return readTemplate(fsys, id, nil, true)
}

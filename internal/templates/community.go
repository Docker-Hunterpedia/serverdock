package templates

// The community templates are one file, community.zip: index.json, and per template its
// compose.yaml, template.toml and logo.webp. internal/templates/importer writes it. It is
// opened when a page asks, and nothing of it is kept.

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
)

// CommunityFile is the archive's name in the catalog.
const CommunityFile = "community.zip"

// Index is community.zip's index.json: what a list needs, without opening every template.
type Index struct {
	Commit    string  `json:"commit"` // of the collection it was imported from
	Templates []Entry `json:"templates"`
	// Logos are the tested templates that have a picture in this file.
	Logos []string `json:"logos"`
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
	raw, err := fs.ReadFile(z, "index.json")
	if err != nil {
		return nil, idx, done, err
	}
	return z, idx, done, json.Unmarshal(raw, &idx)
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
	t, err := readTemplate(z, idx.Templates[i].ID, nil, true)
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
	data, err := fs.ReadFile(z, name+"/logo.webp")
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// CheckCommunity reads one community template as the installer does: the importer keeps
// only what passes.
func CheckCommunity(fsys fs.FS, id string) (*Template, error) {
	if !communityID().MatchString(id) {
		return nil, errors.New("not a template name")
	}
	return readTemplate(fsys, id, nil, true)
}

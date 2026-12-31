package vuln

import (
	"bytes"
	"compress/bzip2"
	"encoding/xml"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/debver"
)

// Ubuntu's CVE OVAL file. The definitions come first (340 of its 345 MB) and the tests,
// objects, states and variables they point to come last. So pass 1 skips to the end of
// the definitions and reads the tables; pass 2 reads the definitions one block at a time
// and parses only those that name a test which concerns an installed package or the
// running kernel.

const (
	endDefinitions = "</definitions>"
	startDef       = "<definition "
	endDef         = "</definition>"
)

// ovalTest is what a test of the file means for this server.
type ovalTest struct {
	object, state string
	uname, kver   bool
	flavour       string // of a running-kernel test: the source it is about
}

type ovalRef struct {
	// bins are the installed binaries a package test is about, below the fixed version
	// (all of them when no version is named).
	bins  []Package
	fixed string
	kind  byte // 'p' package, 'u' running kernel flavour, 'k' kernel version below the fixed one
}

func openList(path string) (*os.File, io.Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return f, &capped{r: bzip2.NewReader(f), left: maxUnpacked}, nil
}

// capped is a reader that fails past its limit: a list cut off there must not look whole.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, ErrTooBig
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// seek reads until marker and returns a reader that begins with it. head, when not nil, is
// given the first bytes of the stream.
func seek(r io.Reader, marker string, head *[]byte) (io.Reader, error) {
	buf := make([]byte, 64<<10)
	n := 0
	for {
		m, err := r.Read(buf[n:])
		n += m
		if head != nil && (n >= 4096 || err != nil) {
			*head, head = bytes.Clone(buf[:min(n, 4096)]), nil
		}
		if head == nil {
			if i := bytes.Index(buf[:n], []byte(marker)); i >= 0 {
				return io.MultiReader(bytes.NewReader(buf[i:n]), r), nil
			}
			keep := min(n, len(marker)-1)
			copy(buf, buf[n-keep:n])
			n = keep
		}
		if err != nil {
			return nil, ErrFormat
		}
	}
}

// tokenLimit fails when the reader takes more than maxToken for one token: each call of
// Token starts again.
type tokenLimit struct {
	r    io.Reader
	left int
}

func (t *tokenLimit) Read(p []byte) (int, error) {
	if t.left <= 0 {
		return 0, ErrTooBig
	}
	n, err := t.r.Read(p)
	t.left -= n
	return n, err
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

var (
	ovalTime    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`<oval:timestamp>([0-9T:-]{19})</oval:timestamp>`) })
	testRefMark = []byte(`test_ref="`)
)

// ovalTables is pass 1.
func ovalTables(t Task, pkgs []Package, a *Answer) (refs map[string]ovalRef, known map[string]bool, err error) {
	f, r, err := openList(t.List)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var head []byte
	tail, err := seek(r, endDefinitions, &head)
	if err != nil {
		return nil, nil, err
	}
	if m := ovalTime().FindSubmatch(head); m != nil {
		if at, err := time.Parse("2006-01-02T15:04:05", string(m[1])); err == nil {
			a.ListDate = at.UTC().Format(time.RFC3339)
		}
	}
	// The file names its release in every id.
	if !bytes.Contains(head, []byte("com.ubuntu."+t.Release+":")) {
		return nil, nil, ErrRelease
	}
	installed := map[string]Package{}
	for _, p := range pkgs {
		installed[p.Name] = p
	}
	var (
		tests   = map[string]ovalTest{}
		objects = map[string]string{}    // object -> variable
		states  = map[string]string{}    // state -> version
		unames  = map[string]bool{}      // state: the running kernel matches
		vars    = map[string][]Package{} // variable -> installed binaries
		varIDs  = map[string]bool{}      // every variable
	)
	lim := &tokenLimit{r: tail, left: maxToken}
	d := xml.NewDecoder(lim)
	var id, capture string
	var text []byte
	// What a list of the known form must hold; without all of it a problem could be
	// missed without a word.
	var pkgTests, unameTests, objectRefs, versions int
	whole := false
	for {
		lim.left = maxToken
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, ErrFormat
		}
		switch e := tok.(type) {
		case xml.StartElement:
			name := e.Name.Local
			switch name {
			case "dpkginfo_test", "uname_test", "variable_test":
				id = attr(e, "id")
				if len(tests) >= maxTests {
					return nil, nil, ErrTooBig
				}
				switch name {
				case "dpkginfo_test":
					pkgTests++
				case "uname_test":
					unameTests++
				}
				x := ovalTest{uname: name == "uname_test", kver: name == "variable_test"}
				if x.uname {
					x.flavour = quoted(attr(e, "comment"))
				}
				tests[id] = x
			case "object":
				if v, ok := tests[id]; ok {
					v.object = attr(e, "object_ref")
					tests[id] = v
				}
			case "state":
				if v, ok := tests[id]; ok {
					v.state = attr(e, "state_ref")
					tests[id] = v
				}
			case "dpkginfo_object", "dpkginfo_state", "uname_state", "variable_state", "constant_variable":
				id = attr(e, "id")
				if name == "constant_variable" {
					varIDs[id] = true
				}
			case "name":
				objects[id] = attr(e, "var_ref")
				objectRefs++
			case "evr", "value", "os_release":
				capture, text = name, text[:0]
			}
		case xml.CharData:
			if capture != "" && len(text)+len(e) <= 4096 {
				text = append(text, e...)
			}
		case xml.EndElement:
			whole = whole || e.Name.Local == "oval_definitions"
			if capture == "" || e.Name.Local != capture {
				continue
			}
			v := strings.TrimSpace(string(text))
			switch {
			case capture == "os_release":
				re, err := regexp.Compile("^(?:" + v + ")$")
				unames[id] = err == nil && re.MatchString(t.Kernel)
			case capture == "evr":
				states[id] = v
				versions++
			case strings.Contains(id, ":var:"):
				if p, ok := installed[v]; ok {
					vars[id] = append(vars[id], p)
				}
			default:
				states[id] = v
			}
			capture = ""
		}
	}
	// The parts must point at each other: a renamed reference loses findings silently.
	var pkgLinked, unameLinked, kernelLinked bool
	known = make(map[string]bool, len(tests))
	for id, ts := range tests {
		known[id] = true
		switch {
		case ts.uname:
			_, ok := unames[ts.state]
			unameLinked = unameLinked || ok
		case ts.kver:
			kernelLinked = kernelLinked || states[ts.state] != ""
		default:
			pkgLinked = pkgLinked || varIDs[objects[ts.object]] && states[ts.state] != ""
		}
	}
	if !whole || pkgTests == 0 || unameTests == 0 || objectRefs == 0 || versions == 0 || len(vars) == 0 || !pkgLinked || !unameLinked || !kernelLinked {
		return nil, nil, ErrFormat
	}
	running := kernelVersion(t.Kernel)
	// Several flavours share one release pattern (linux and linux-riscv both end in
	// -generic): the source of the running image settles it.
	mine := kernelSource(pkgs, t.Kernel)
	refs = map[string]ovalRef{}
	for id, ts := range tests {
		switch {
		case ts.uname:
			if unames[ts.state] && ts.flavour == mine {
				refs[id] = ovalRef{kind: 'u'}
			}
		case ts.kver:
			if fixed := states[ts.state]; running != "" && fixed != "" && debver.Less(running, fixed) {
				refs[id] = ovalRef{kind: 'k', fixed: strings.TrimPrefix(fixed, "0:")}
			}
		default:
			fixed := states[ts.state]
			if ts.state != "" && fixed == "" {
				continue
			}
			var bins []Package
			for _, p := range vars[objects[ts.object]] {
				if fixed == "" || debver.Less(p.Version, fixed) {
					bins = append(bins, p)
				}
			}
			if len(bins) > 0 {
				refs[id] = ovalRef{kind: 'p', bins: bins, fixed: fixed}
			}
		}
	}
	return refs, known, nil
}

// kernelSource is the source the running kernel image was built from, "" when its package
// is not installed. Signed images name "linux-signed-x" for the source "linux-x".
func kernelSource(pkgs []Package, release string) string {
	for _, p := range pkgs {
		if (p.Name == "linux-image-"+release || p.Name == "linux-image-unsigned-"+release) && strings.HasPrefix(p.Source, "linux") {
			return strings.Replace(p.Source, "linux-signed", "linux", 1)
		}
	}
	return ""
}

// kernelVersion is "0:6.8.0-35" of "6.8.0-35-generic".
func kernelVersion(release string) string {
	m := regexp.MustCompile(`^([0-9.]+-[0-9]+)`).FindString(release)
	if m == "" {
		return ""
	}
	return "0:" + m
}

type ovalCriteria struct {
	Operator string         `xml:"operator,attr"`
	Criteria []ovalCriteria `xml:"criteria"`
	Criteri  []struct {
		Ref     string `xml:"test_ref,attr"`
		Comment string `xml:"comment,attr"`
	} `xml:"criterion"`
}

type ovalCVE struct {
	ID     string `xml:"ref_id,attr"`
	Source string `xml:"source,attr"`
}

type ovalDefinition struct {
	Class       string       `xml:"class,attr"`
	CVE         []ovalCVE    `xml:"metadata>reference"`
	Description string       `xml:"metadata>description"`
	Severity    string       `xml:"metadata>advisory>severity"`
	Criteria    ovalCriteria `xml:"criteria"`
}

// ovalHit is one true criterion, with the other true ones of the same AND.
type ovalHit struct {
	ref     ovalRef
	comment string
	flavour string // the comment of the running-kernel test
}

// eval walks the criteria: a test is true when it is in refs. An AND is true when all of
// its parts are, and gives one hit.
func eval(c ovalCriteria, refs map[string]ovalRef, depth int) (hits []ovalHit) {
	if depth > 8 {
		return nil
	}
	and := c.Operator == "AND"
	for _, k := range c.Criteri {
		r, ok := refs[k.Ref]
		switch {
		case ok:
			hits = append(hits, ovalHit{ref: r, comment: k.Comment})
		case and:
			return nil
		}
	}
	for _, sub := range c.Criteria {
		h := eval(sub, refs, depth+1)
		if len(h) == 0 && and {
			return nil
		}
		hits = append(hits, h...)
	}
	if !and || len(hits) == 0 {
		return hits
	}
	one := hits[0]
	for _, h := range hits {
		if h.ref.kind == 'u' {
			one.flavour = h.comment
		}
		if h.ref.kind != 'u' {
			one.ref, one.comment = h.ref, h.comment
		}
	}
	return []ovalHit{one}
}

// quoted is the first 'word' of a comment.
func quoted(s string) string {
	_, s, ok := strings.Cut(s, "'")
	if !ok {
		return ""
	}
	v, _, ok := strings.Cut(s, "'")
	if !ok {
		return ""
	}
	return v
}

// ubuntu reads the file twice and returns the findings.
func ubuntu(t Task, pkgs []Package, a *Answer) ([]Finding, error) {
	refs, known, err := ovalTables(t, pkgs, a)
	if err != nil {
		return nil, err
	}
	f, r, err := openList(t.List)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Finding
	proved := false // one definition has been seen to lead to a test of this file
	err = blocks(r, func(block []byte) error {
		a.Entries++
		if !proved {
			proved = leads(block, known)
		}
		if !named(block, refs) {
			return nil
		}
		var d ovalDefinition
		if err := xml.Unmarshal(block, &d); err != nil {
			return ErrFormat
		}
		if d.Class != "vulnerability" {
			return nil
		}
		id := ""
		for _, c := range d.CVE {
			if c.Source == "CVE" {
				id = c.ID
			}
		}
		if id == "" {
			return nil
		}
		bySource := map[string]*Finding{}
		var order []string
		for _, h := range eval(d.Criteria, refs, 0) {
			x := Finding{ID: id, Priority: priority(d.Severity)}
			switch h.ref.kind {
			case 'p':
				x.Source, _, _ = strings.Cut(h.comment, " ")
				x.Fixed = h.ref.fixed
				x.Pro = strings.Contains(h.comment, "source package in esm-")
				x.Installed = h.ref.bins[0].Version
				for _, p := range h.ref.bins[:min(len(h.ref.bins), maxBinaries)] {
					x.Binaries = append(x.Binaries, p.Name)
				}
			case 'u', 'k':
				x.Kernel, x.Installed = true, t.Kernel
				if h.ref.kind == 'u' {
					x.Source = quoted(h.comment)
				} else {
					if x.Source = quoted(h.flavour); x.Source == "" {
						continue // a version test without a matching flavour
					}
					x.Fixed = h.ref.fixed
					x.Restart = restartOnly(pkgs, t.Kernel, x.Fixed)
				}
			}
			if x.Source == "" {
				continue
			}
			if have := bySource[x.Source]; have == nil {
				bySource[x.Source] = &x
				order = append(order, x.Source)
			} else if x.Fixed != "" {
				*have = x
			}
		}
		kernel := false
		slices.Sort(order) // "linux" comes before its other flavours
		for _, s := range order {
			x := bySource[s]
			if x.Kernel {
				if kernel {
					continue
				}
				kernel = true
			}
			x.Summary = summary(d.Description)
			out = append(out, *x)
		}
		return nil
	})
	if err == nil && !proved {
		err = ErrFormat
	}
	return out, err
}

// leads reports whether the block is a vulnerability with every part that findings need: a
// CVE, a priority, and a criterion that names a test the file has and says which source it
// is about. Without one such block the list is not in the form that is read.
func leads(block []byte, known map[string]bool) bool {
	var d ovalDefinition
	if !bytes.Contains(block, testRefMark) || xml.Unmarshal(block, &d) != nil || d.Class != "vulnerability" || priority(d.Severity) == "" {
		return false
	}
	if !slices.ContainsFunc(d.CVE, func(c ovalCVE) bool { return c.Source == "CVE" && c.ID != "" }) {
		return false
	}
	var any func(c ovalCriteria, depth int) bool
	any = func(c ovalCriteria, depth int) bool {
		for _, k := range c.Criteri {
			if known[k.Ref] && k.Comment != "" {
				return true
			}
		}
		return depth < 8 && slices.ContainsFunc(c.Criteria, func(s ovalCriteria) bool { return any(s, depth+1) })
	}
	return any(d.Criteria, 0)
}

// named reports whether the block names a test that is in refs.
func named(block []byte, refs map[string]ovalRef) bool {
	for {
		i := bytes.Index(block, testRefMark)
		if i < 0 {
			return false
		}
		block = block[i+len(testRefMark):]
		j := bytes.IndexByte(block, '"')
		if j < 0 {
			return false
		}
		// A kernel version test alone names no flavour: the flavour's test decides.
		if r, ok := refs[string(block[:j])]; ok && r.kind != 'k' {
			return true
		}
		block = block[j:]
	}
}

// blocks gives each <definition> of the stream to fn, until </definitions>.
func blocks(r io.Reader, fn func([]byte) error) error {
	buf := make([]byte, 0, 256<<10)
	chunk := make([]byte, 64<<10)
	for {
		for {
			i := bytes.Index(buf, []byte(startDef))
			end := bytes.Index(buf, []byte(endDefinitions))
			if end >= 0 && (i < 0 || end < i) {
				return nil
			}
			if i < 0 {
				// Keep what could be the start of a marker.
				buf = append(buf[:0], buf[max(0, len(buf)-len(endDefinitions)):]...)
				break
			}
			j := bytes.Index(buf[i:], []byte(endDef))
			if j < 0 {
				buf = append(buf[:0], buf[i:]...)
				break
			}
			if err := fn(buf[i : i+j+len(endDef)]); err != nil {
				return err
			}
			buf = append(buf[:0], buf[i+j+len(endDef):]...)
		}
		if len(buf) > maxBlock {
			return ErrTooBig
		}
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if err != nil && n == 0 {
			return ErrFormat // cut: </definitions> never came
		}
	}
}

// restartOnly: a kernel at or above the fixed version is installed, of the running
// flavour, and another one runs.
func restartOnly(pkgs []Package, running, fixed string) bool {
	m := regexp.MustCompile(`^[0-9.]+-[0-9]+(-.+)$`).FindStringSubmatch(running)
	if m == nil {
		return false
	}
	flavour := m[1]
	for _, p := range pkgs {
		rel, ok := strings.CutPrefix(p.Name, "linux-image-")
		if !ok || !strings.HasSuffix(rel, flavour) {
			continue
		}
		if v := kernelVersion(rel); v != "" && !debver.Less(v, "0:"+fixed) {
			return true
		}
	}
	return false
}

func priority(s string) string {
	switch p := strings.ToLower(strings.TrimSpace(s)); p {
	case "critical", "high", "medium", "low", "negligible":
		return p
	}
	return ""
}

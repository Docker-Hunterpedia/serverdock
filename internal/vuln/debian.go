package vuln

import (
	"bufio"
	"compress/zlib"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/debver"
)

// Debian's list for one release, as its security tracker serves it to debsecan: zlib,
// plain text. A line "VERSION 1", one line "name,,description" per problem, an empty line,
// one line "package,problem number,flags,fixed in unstable,other fixed versions" per
// package and problem, an empty line, and "source,binaries". Written from that format; no
// code of debsecan is used.
//
// Flags are four characters: S or B (the package is a source or a binary), the urgency
// (L, M, H or blank), R when it can be used from a distance, F when a fix exists.

type debEntry struct {
	n                 int
	source, installed string
	binaries          []string
	fixed, priority   string
}

func debian(t Task, pkgs []Package, a *Answer) ([]Finding, error) {
	f, err := os.Open(t.List)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := zlib.NewReader(f)
	if err != nil {
		return nil, ErrFormat
	}
	bySource, byBinary := map[string][]Package{}, map[string]Package{}
	for _, p := range pkgs {
		bySource[p.Source] = append(bySource[p.Source], p)
		byBinary[p.Name] = p
	}
	// The kernel that runs counts, not the others that are only installed; its image is
	// built by a source of another name (linux-signed-…).
	image, hasImage := byBinary["linux-image-"+t.Kernel]
	delete(bySource, "linux")
	if hasImage {
		image.SourceVersion = image.Version
		bySource["linux"] = []Package{image}
	}
	newestImage := ""
	if i := strings.LastIndexByte(t.Kernel, '-'); i >= 0 {
		flavour := t.Kernel[i:]
		newestImage = newest(pkgs, func(p Package) bool {
			return strings.HasPrefix(p.Name, "linux-image-") && strings.HasSuffix(p.Name, flavour)
		})
	}
	lr := &io.LimitedReader{R: z, N: maxUnpacked}
	s := bufio.NewScanner(lr)
	s.Buffer(make([]byte, 64<<10), maxToken)
	if !s.Scan() || s.Text() != "VERSION 1" {
		return nil, ErrFormat
	}
	// The problems are only counted here; debProblems reads the few that are needed in a
	// second pass over the file.
	problems := 0
	for s.Scan() && s.Text() != "" {
		problems++
	}
	var hits []debEntry
	wanted := map[int]bool{}
	for s.Scan() && s.Text() != "" {
		a.Entries++
		f := strings.SplitN(s.Text(), ",", 5)
		if len(f) != 5 || len(f[2]) != 4 {
			return nil, ErrFormat
		}
		var have []Package
		if f[2][0] == 'B' {
			if p, ok := byBinary[f[0]]; ok {
				have = []Package{p}
			}
		} else {
			have = bySource[f[0]]
		}
		if len(have) == 0 {
			continue
		}
		e := debEntry{source: f[0]}
		if e.n, err = strconv.Atoi(f[1]); err != nil || e.n < 0 || e.n >= problems {
			return nil, ErrFormat
		}
		unstable, others := f[3], strings.Fields(f[4])
		for _, p := range have {
			v := p.SourceVersion
			if f[2][0] == 'B' {
				v = p.Version
			}
			if fixedIn(t.Number, v, unstable, others) {
				continue
			}
			e.installed = v
			e.binaries = append(e.binaries, p.Name)
		}
		if len(e.binaries) == 0 {
			continue
		}
		e.binaries = e.binaries[:min(len(e.binaries), maxBinaries)]
		e.fixed = branchFix(t.Number, e.installed, unstable, others)
		e.priority = map[byte]string{'L': "low", 'M': "medium", 'H': "high"}[f[2][1]]
		hits = append(hits, e)
		wanted[e.n] = true
		if len(hits) > 50000 {
			return nil, ErrTooBig
		}
	}
	if err := s.Err(); err != nil || lr.N <= 0 || problems == 0 || a.Entries == 0 {
		return nil, ErrFormat
	}
	// Read to the end: the checksum of the stream finds a cut file.
	if _, err := io.Copy(io.Discard, lr); err != nil {
		return nil, ErrFormat
	}
	names, err := debProblems(t.List, wanted)
	if err != nil {
		return nil, err
	}
	out := make([]Finding, 0, len(hits))
	seen := map[string]bool{}
	for _, e := range hits {
		p := names[e.n]
		if p[0] == "" {
			return nil, ErrFormat // a problem a row points at, in a form that is not read
		}
		if seen[p[0]+"\x00"+e.source] {
			continue
		}
		seen[p[0]+"\x00"+e.source] = true
		x := Finding{ID: p[0], Source: e.source, Binaries: e.binaries, Installed: e.installed, Fixed: e.fixed, Priority: e.priority, Summary: summary(p[1])}
		if x.Kernel = e.source == "linux"; x.Kernel && e.fixed != "" {
			x.Restart = newestImage != "" && !debver.Less(newestImage, e.fixed)
		}
		out = append(out, x)
	}
	return out, nil
}

// debProblems reads the names and descriptions of the wanted problems.
func debProblems(path string, wanted map[int]bool) (map[int][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := zlib.NewReader(f)
	if err != nil {
		return nil, ErrFormat
	}
	s := bufio.NewScanner(io.LimitReader(z, maxUnpacked))
	s.Buffer(make([]byte, 64<<10), maxToken)
	s.Scan()
	out := map[int][2]string{}
	for n := 0; s.Scan() && s.Text() != ""; n++ {
		if !wanted[n] {
			continue
		}
		p := strings.SplitN(s.Text(), ",", 3)
		if len(p) == 3 && len(p[0]) <= 64 && (strings.HasPrefix(p[0], "CVE-") || strings.HasPrefix(p[0], "TEMP-")) && !strings.ContainsAny(p[0], " ;\t|") {
			out[n] = [2]string{p[0], p[2]}
		}
	}
	return out, s.Err()
}

// fixedIn: at or above the version that fixes it in unstable, exactly one of the other
// fixed versions, or a later build of this release's branch than one of them.
func fixedIn(number, v, unstable string, others []string) bool {
	if unstable != "" && !debver.Less(v, unstable) {
		return true
	}
	tag := "deb" + number + "u"
	for _, o := range others {
		if c := debver.Compare(v, o); c == 0 || c > 0 && strings.Contains(o, tag) && strings.Contains(v, tag) {
			return true
		}
	}
	return false
}

// branchFix is the version that would fix it on this release: the lowest listed fix of the
// release's own branch that is newer than the installed one, else unstable's when no
// branch of its own is meant.
func branchFix(number, installed, unstable string, others []string) string {
	tag, best := "deb"+number+"u", ""
	for _, o := range others {
		if strings.Contains(o, tag) && debver.Less(installed, o) && (best == "" || debver.Less(o, best)) {
			best = o
		}
	}
	if best == "" && !strings.Contains(installed, tag) {
		best = unstable
	}
	return best
}

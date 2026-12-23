// Command netdata-gen writes the address lists that come with a release (plan 0040, section
// E): internal/netdata/hosting.bin, search.bin and sources.txt. Each source is a file or an
// https address; a source that is not given is left out of the lists.
//
//	go run ./build/netdata-gen -aws … -gcloud … -oracle … -azure … -googlebot … -bingbot …
//
// Microsoft puts the date into its file's name, so the address changes every week.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

const maxHosting = 150 << 10

type source struct {
	flag, list, from string
	// published names where the list comes from, for sources.txt.
	published string
	min       int
	parse     func(io.Reader, int) ([]netip.Prefix, error)
}

func sources() []*source {
	return []*source{
		{flag: "aws", published: "https://ip-ranges.amazonaws.com/ip-ranges.json", list: "hosting", min: 1000, parse: netdata.ParseAWS},
		{flag: "gcloud", published: "https://www.gstatic.com/ipranges/cloud.json", list: "hosting", min: 200, parse: netdata.ParsePrefixList},
		{flag: "oracle", published: "https://docs.oracle.com/en-us/iaas/tools/public_ip_ranges.json", list: "hosting", min: 100, parse: netdata.ParseOracle},
		{flag: "azure", published: "https://download.microsoft.com (ServiceTags_Public_<date>.json)", list: "hosting", min: 1000, parse: netdata.ParseAzure},
		{flag: "googlebot", published: "https://developers.google.com/static/crawling/ipranges/common-crawlers.json", list: "search", min: 50, parse: netdata.ParsePrefixList},
		{flag: "bingbot", published: "https://www.bing.com/toolbox/bingbot.json", list: "search", min: 10, parse: netdata.ParsePrefixList},
	}
}

func main() {
	out := flag.String("out", "internal/netdata", "directory of the netdata package")
	date := flag.String("date", time.Now().UTC().Format(time.DateOnly), "the day the sources were read")
	src := sources()
	for _, s := range src {
		flag.StringVar(&s.from, s.flag, "", "file or https address")
	}
	flag.Parse()
	if err := generate(src, *out, *date); err != nil {
		fmt.Fprintln(os.Stderr, "netdata-gen:", err)
		os.Exit(1)
	}
}

func generate(src []*source, out, date string) error {
	lists := map[string][]netip.Prefix{}
	note := &strings.Builder{}
	fmt.Fprintf(note, "# Written by build/netdata-gen. The sources of hosting.bin and search.bin, read on %s.\n", date)
	for _, s := range src {
		if s.from == "" {
			continue
		}
		b, err := read(s.from)
		if err != nil {
			return fmt.Errorf("%s: %w", s.flag, err)
		}
		p, err := s.parse(bytes.NewReader(b), s.min)
		if err != nil {
			return fmt.Errorf("%s: %w", s.flag, err)
		}
		lists[s.list] = append(lists[s.list], p...)
		from := s.from
		if !strings.HasPrefix(from, "https://") {
			from = s.published + ", as the file " + filepath.Base(from)
		}
		fmt.Fprintf(note, "%s %s: %d prefixes from %s, sha256 %x\n", s.list, s.flag, len(p), from, sha256.Sum256(b))
	}
	for _, name := range []string{"hosting", "search"} {
		b, err := netdata.EncodeRanges(lists[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if name == "hosting" && len(b) > maxHosting {
			return fmt.Errorf("hosting.bin would be %d bytes, more than %d", len(b), maxHosting)
		}
		if err := os.WriteFile(filepath.Join(out, name+".bin"), b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(note, "%s.bin: %d bytes\n", name, len(b))
		fmt.Printf("%s.bin: %d prefixes, %d bytes\n", name, len(lists[name]), len(b))
	}
	return os.WriteFile(filepath.Join(out, "sources.txt"), []byte(note.String()), 0o644)
}

func read(from string) ([]byte, error) {
	var r io.ReadCloser
	if strings.HasPrefix(from, "https://") {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
		if err != nil {
			return nil, err
		}
		// The developer's own machine, with its own proxy settings; no redirect.
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("answered %d", resp.StatusCode)
		}
		r = resp.Body
	} else {
		f, err := os.Open(from)
		if err != nil {
			return nil, err
		}
		r = f
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 16<<20+1))
	if len(b) > 16<<20 {
		return nil, fmt.Errorf("larger than 16 MiB")
	}
	return b, err
}

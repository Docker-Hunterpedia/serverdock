// Command netdata-gen writes the one address list that comes with a release (plan 0040,
// section E): Google's crawler ranges as internal/netdata/search.bin, and sources.txt. The
// hub downloads every other list itself.
//
//	go run ./build/netdata-gen -from https://developers.google.com/static/crawling/ipranges/common-crawlers.json
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

const published = "https://developers.google.com/static/crawling/ipranges/common-crawlers.json"

// minEntries is the smallest list that is believed.
const minEntries = 50

func main() {
	out := flag.String("out", "internal/netdata", "directory of the netdata package")
	date := flag.String("date", time.Now().UTC().Format(time.DateOnly), "the day the source was read")
	from := flag.String("from", published, "file or https address")
	flag.Parse()
	if err := generate(*from, *out, *date); err != nil {
		fmt.Fprintln(os.Stderr, "netdata-gen:", err)
		os.Exit(1)
	}
}

func generate(from, out, date string) error {
	b, err := read(from)
	if err != nil {
		return err
	}
	p, err := netdata.ParsePrefixList(bytes.NewReader(b), netdata.MaxCrawlers, minEntries)
	if err != nil {
		return err
	}
	list, err := netdata.EncodeRanges(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "search.bin"), list, 0o644); err != nil {
		return err
	}
	name := from
	if !strings.HasPrefix(from, "https://") {
		name = published + ", as the file " + filepath.Base(from)
	}
	note := fmt.Sprintf(`# Written by build/netdata-gen. The source of search.bin.
Google's common crawler IP ranges, (c) Google, licensed under CC BY 4.0
(https://creativecommons.org/licenses/by/4.0/). Changed: sorted, merged and stored as binary
ranges; IPv6 to the /64.
Licence statement: https://developers.google.com/crawling/docs/crawlers-fetchers/verify-google-requests
Read on %s from %s
%d prefixes, sha256 of the source %x
`, date, name, len(p), sha256.Sum256(b))
	fmt.Printf("search.bin: %d prefixes, %d bytes\n", len(p), len(list))
	return os.WriteFile(filepath.Join(out, "sources.txt"), []byte(note), 0o644)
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
	b, err := io.ReadAll(io.LimitReader(r, netdata.MaxCrawlers+1))
	return b, err
}

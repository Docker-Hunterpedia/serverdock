package domaincheck

import (
	"context"
	"strings"
	"testing"
)

// Plan 0041: the DNS half for another server, and what Cloudflare says.
func TestRemoteAndCloudflareFindings(t *testing.T) {
	d := &dialLog{to: "127.0.0.1:1"}
	remote := &Remote{Server: "web1", IPv4: pubA}
	run := func(v4, v6 []string, r *Remote, f *CloudflareFacts) (Result, string) {
		got, err := checker(res(v4, v6), d).Check(context.Background(), Input{Name: example, Remote: r, Cloudflare: f})
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, m := range got.Findings {
			if m.Heading == "" || strings.Contains(m.Happened+m.ToDo, "<") || strings.Contains(m.Happened+m.ToDo, "(unknown)") {
				t.Errorf("%s: %+v", m.Code, m)
			}
			codes = append(codes, m.Code)
		}
		return got, strings.Join(codes, " ")
	}
	for _, c := range []struct {
		v4, v6 []string
		r      *Remote
		want   string
	}{
		{[]string{pubA}, nil, remote, "dns_ok"},
		{[]string{pubB}, nil, remote, "dns_elsewhere"},
		{[]string{pubA}, []string{pub6A}, remote, "dns_aaaa_elsewhere"},
		{nil, nil, remote, "dns_nxdomain"},
		{[]string{pubA}, nil, &Remote{Server: "web1"}, "reach_unknown"},
	} {
		got, codes := run(c.v4, c.v6, c.r, nil)
		if !strings.HasPrefix(codes, c.want) && got.Code != c.want && !(c.want == "dns_nxdomain" && got.Code == "dns_none") {
			t.Errorf("%v %v: %s", c.v4, c.v6, codes)
		}
		if got.Served != nil {
			t.Error("served from here")
		}
	}
	if len(d.asked()) != 0 {
		t.Fatal("a remote server was probed:", d.asked())
	}
	all := &CloudflareFacts{Proxied: true, SSLMode: "flexible", DeepName: true, ChangedOutside: true, OriginVisibleBy: "other.example.com"}
	_, codes := run([]string{pubA}, nil, remote, all)
	for _, c := range []string{"cf_ssl_flexible", "cf_deep_name", "cf_origin_visible", "dns_changed_outside"} {
		if !strings.Contains(codes, c) {
			t.Error("missing", c, codes)
		}
	}
	if _, codes := run([]string{pubA}, nil, remote, &CloudflareFacts{Proxied: true, SSLMode: "full"}); !strings.Contains(codes, "cf_ssl_not_strict") {
		t.Error(codes)
	}
	if _, codes := run([]string{pubA}, nil, remote, &CloudflareFacts{SSLMode: "flexible"}); strings.Contains(codes, "cf_") {
		t.Error("a name that is not proxied:", codes)
	}
}

package domaincheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// emittedCodes parses Go source and returns the string literals passed to add(rank, "code", ...) and assigned to a
// local named code.
func emittedCodes(t *testing.T, filename string, src any) map[string]bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filename, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	lit := func(e ast.Expr) (string, bool) {
		b, ok := e.(*ast.BasicLit)
		if !ok || b.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(b.Value)
		return s, err == nil
	}
	out := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "add" && len(x.Args) >= 2 {
				if s, ok := lit(x.Args[1]); ok {
					out[s] = true
				}
			}
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Name == "code" && i < len(x.Rhs) {
					if s, ok := lit(x.Rhs[i]); ok {
						out[s] = true
					}
				}
			}
		}
		return true
	})
	return out
}

func diffCodes(emitted map[string]bool, listed []string) (missing, extra []string) {
	in := map[string]bool{}
	for _, c := range listed {
		in[c] = true
		if !emitted[c] {
			extra = append(extra, c)
		}
	}
	for c := range emitted {
		if !in[c] {
			missing = append(missing, c)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return
}

func TestCodesListsEveryEmittedCode(t *testing.T) {
	src, err := os.ReadFile("check.go")
	if err != nil {
		t.Fatal(err)
	}
	missing, extra := diffCodes(emittedCodes(t, "check.go", src), Codes)
	if len(missing) > 0 {
		t.Errorf("check.go emits codes that Codes does not list: %v", missing)
	}
	if len(extra) > 0 {
		t.Errorf("Codes lists codes that check.go never emits: %v", extra)
	}
	if !sort.StringsAreSorted(Codes) {
		t.Errorf("Codes must be sorted: %v", Codes)
	}
	if len(emittedCodes(t, "check.go", src)) < 10 {
		t.Errorf("the parser found too few emitted codes; did check.go change shape?")
	}
}

// The test above must fail when check.go emits a code that Codes does not list.
func TestCodesTestCatchesAnUnlistedCode(t *testing.T) {
	const fixture = `package x
func f() {
	add(1, "dns_none", nil)
	add(1, "brand_new_code", nil)
	code := "dns_ok"
	code = "another_new_code"
	_ = code
}`
	missing, extra := diffCodes(emittedCodes(t, "fixture.go", fixture), Codes)
	if strings.Join(missing, ",") != "another_new_code,brand_new_code" {
		t.Errorf("missing = %v", missing)
	}
	if len(extra) == 0 {
		t.Errorf("the real Codes are not all in the fixture, so extra must be non-empty")
	}
}

// webNotReady reads the DNS_NOT_READY array from the web source. It names the file and the constant on purpose: if
// either moves, this test fails (it never skips).
func webNotReady(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("web/src/lib/domains.ts must hold the DNS_NOT_READY constant: %v", err)
	}
	m := regexp.MustCompile(`export const DNS_NOT_READY = \[([^\]]*)\]`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("DNS_NOT_READY not found in %s", path)
	}
	var out []string
	for _, c := range regexp.MustCompile(`'([a-z0-9_]+)'`).FindAllSubmatch(m[1], -1) {
		out = append(out, string(c[1]))
	}
	sort.Strings(out)
	return out
}

// serverNotReady is every code domaincheck emits whose heading starts with the warning glyph.
func serverNotReady() []string {
	var out []string
	for _, c := range Codes {
		if m, ok := domains.CopyFor(c, nil); ok && strings.HasPrefix(m.Heading, "▲") {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// TestDNSNotReadyCodesMatchWeb keeps DNS_NOT_READY in web/src/lib/domains.ts equal to the codes above: the "DNS isn't
// ready" note of the Add domain page is shown for exactly these results.
func TestDNSNotReadyCodesMatchWeb(t *testing.T) {
	path := filepath.Join("..", "..", "web", "src", "lib", "domains.ts")
	web, server := webNotReady(t, path), serverNotReady()
	if strings.Join(web, ",") != strings.Join(server, ",") {
		t.Fatalf("web DNS_NOT_READY %v differs from the domaincheck codes whose heading starts with the warning glyph %v", web, server)
	}
	if len(server) == 0 {
		t.Fatal("no code has a warning heading; the filter is broken")
	}
}

func TestDNSNotReadyTestFailsWhenAWebCodeIsRemoved(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "domains.ts")
	if err := os.WriteFile(p, []byte("export const DNS_NOT_READY = ['dns_none', 'dns_nxdomain'];\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if strings.Join(webNotReady(t, p), ",") == strings.Join(serverNotReady(), ",") {
		t.Fatal("a web list missing codes must differ from the server list")
	}
}

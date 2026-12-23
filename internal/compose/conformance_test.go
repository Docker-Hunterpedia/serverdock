package compose

// The Compose suite (plan 0044, section B "The suite"). Each directory
// conformance/testdata/<key>/<case> holds a Compose file and what becomes of it:
//
//	result: "works", "ignored" (accepted without effect) or "refused", and for
//	"refused" one line per problem, "path: words".
//
// The test walks the Compose schema, kept in conformance/schema, so that no key can be
// forgotten, and docs/compose-support.md is made from the cases:
//
//	go test ./internal/compose -run Conformance -update

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the refusal words of the Compose cases and docs/compose-support.md")

const (
	casesDir   = "conformance/testdata"
	schemaFile = "conformance/schema/compose-spec.json"
	supportDoc = "../../docs/compose-support.md"
)

type suiteCase struct {
	key, name string
	kind      string // works, ignored or refused
	problems  []string
}

func readCases(t *testing.T) []suiteCase {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(casesDir, "*", "*", "compose.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatal("no cases", err)
	}
	var out []suiteCase
	for _, f := range files {
		dir := filepath.Dir(f)
		b, err := os.ReadFile(filepath.Join(dir, "result"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		out = append(out, suiteCase{key: filepath.Base(filepath.Dir(dir)), name: filepath.Base(dir), kind: lines[0], problems: lines[1:]})
	}
	slices.SortFunc(out, func(a, b suiteCase) int { return strings.Compare(a.key+"\x00"+a.name, b.key+"\x00"+b.name) })
	return out
}

// Each case does what its result says.
func TestConformanceCases(t *testing.T) {
	base := mustLoad(t, "services:\n  web:\n    image: nginx:1.27\n")
	for _, c := range readCases(t) {
		dir := filepath.Join(casesDir, c.key, c.name)
		file, err := os.ReadFile(filepath.Join(dir, "compose.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		st, err := load(t, string(file))
		var refusal *Error
		switch {
		case err != nil && !errors.As(err, &refusal):
			t.Errorf("%s/%s: %v", c.key, c.name, err)
		case c.kind == "refused":
			if refusal == nil {
				t.Errorf("%s/%s: not refused", c.key, c.name)
				continue
			}
			var got []string
			for _, p := range refusal.Problems {
				got = append(got, p.Path+": "+p.Reason)
			}
			if *update {
				if err := os.WriteFile(filepath.Join(dir, "result"), []byte("refused\n"+strings.Join(got, "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			} else if !slices.Equal(got, c.problems) {
				t.Errorf("%s/%s: refused with %q, want %q", c.key, c.name, got, c.problems)
			}
		case c.kind != "works" && c.kind != "ignored":
			t.Errorf("%s/%s: unknown result %q", c.key, c.name, c.kind)
		case refusal != nil:
			t.Errorf("%s/%s: %v", c.key, c.name, err)
		case c.kind == "ignored":
			// Without effect: the stack's first service is as without the key.
			web := st.Services[len(st.Services)-1]
			web.DependsOn = nil
			if strings.HasPrefix(c.key, "services.ports.") {
				web.ContainerPort = 0 // the case has to publish a port to hold the key
			}
			if web.Name == "web" && !reflect.DeepEqual(web, base.Services[0]) {
				t.Errorf("%s/%s: called ignored, but it changes the service: %+v", c.key, c.name, web)
			}
		}
	}
}

// schemaKeys walks the schema below a definition: the properties of the node and of
// everything it may be.
type schema struct{ defs map[string]any }

func (s schema) properties(node any, seen map[string]bool, out map[string]any) {
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		name := ref[strings.LastIndexByte(ref, '/')+1:]
		if !seen[name] {
			seen[name] = true
			s.properties(s.defs[name], seen, out)
			delete(seen, name)
		}
		return
	}
	if p, ok := m["properties"].(map[string]any); ok {
		for k, v := range p {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
	}
	for _, list := range []string{"oneOf", "anyOf", "allOf"} {
		if l, ok := m[list].([]any); ok {
			for _, n := range l {
				s.properties(n, seen, out)
			}
		}
	}
	s.properties(m["items"], seen, out)
	if p, ok := m["patternProperties"].(map[string]any); ok {
		for k, v := range p {
			if k != "^x-" {
				s.properties(v, seen, out)
			}
		}
	}
}

// Every key of the schema has a case. Below a key that is always refused nothing more
// is asked for.
func TestConformanceKnowsEveryKey(t *testing.T) {
	b, err := os.ReadFile(schemaFile)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatal(err)
	}
	defs, ok := root["$defs"].(map[string]any)
	if !ok {
		t.Fatal("the schema has no $defs")
	}
	s := schema{defs}
	accepted, has := map[string]bool{}, map[string]bool{}
	for _, c := range readCases(t) {
		has[c.key] = true
		accepted[c.key] = accepted[c.key] || c.kind != "refused"
	}
	asked := map[string]bool{"x-": true}
	var walk func(prefix string, node any, depth int)
	walk = func(prefix string, node any, depth int) {
		props := map[string]any{}
		s.properties(node, map[string]bool{}, props)
		for name, sub := range props {
			key := prefix + name
			asked[key] = true
			if !has[key] {
				t.Errorf("the key %s has no case in %s", key, casesDir)
			} else if accepted[key] && depth < 6 {
				walk(key+".", sub, depth+1)
			}
		}
	}
	walk("", root, 0)
	for key := range has {
		if !asked[key] {
			t.Errorf("%s/%s is not a key of the schema", casesDir, key)
		}
	}
	if len(asked) < 120 {
		t.Errorf("only %d keys were walked: has the walk broken?", len(asked))
	}
}

// The page is made from the cases.
func TestConformanceSupportPage(t *testing.T) {
	var b strings.Builder
	b.WriteString("# What a Compose file may hold\n\n" +
		"<!-- Made from internal/compose/conformance/testdata by `go test ./internal/compose -run Conformance -update`. Do not edit. -->\n\n" +
		"ServerDock reads an allowlist of the [Compose specification](https://github.com/compose-spec/compose-spec). " +
		"A file with a key that is refused is not deployed, and the message names the place.\n\n" +
		"- **works**: it does what the file says.\n- **ignored**: accepted, without effect.\n- **refused**: with these words.\n\n" +
		"A key below a refused one is not listed.\n\n" +
		"| Key | Case | Result | Words |\n|---|---|---|---|\n")
	for _, c := range readCases(t) {
		words := make([]string, len(c.problems))
		for i, p := range c.problems {
			words[i] = strings.NewReplacer("|", `\|`, "<", "&lt;", ">", "&gt;").Replace(p)
		}
		key := c.key
		if key == "x-" {
			key = "x-*"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", key, c.name, c.kind, strings.Join(words, "<br>"))
	}
	if *update {
		if err := os.WriteFile(supportDoc, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(supportDoc)
	if err != nil || string(got) != b.String() {
		t.Errorf("docs/compose-support.md is out of date: go test ./internal/compose -run Conformance -update (%v)", err)
	}
}

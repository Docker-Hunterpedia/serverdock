package compose

// The Compose suite (plan 0044, section B "The suite"). Each directory
// conformance/testdata/<key>/<case> holds a Compose file and what becomes of it:
//
//	result: "works", "noted" (accepted without effect) or "refused", then one line per
//	problem or note, "path: words". Every "noted" case has a note: nothing is dropped
//	silently.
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
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

var update = flag.Bool("update", false, "rewrite the refusal words of the Compose cases and docs/compose-support.md")

const (
	casesDir   = "conformance/testdata"
	schemaFile = "conformance/schema/compose-spec.json"
	supportDoc = "../../docs/compose-support.md"
)

type suiteCase struct {
	key, name string
	kind      string // works, suggested, noted or refused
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

// without loads the file with the case's key taken out, wherever it stands.
func without(t *testing.T, file []byte, key string) (*Stack, error) {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(file, &doc); err != nil {
		t.Fatal(err)
	}
	var drop func(node any, parts []string)
	drop = func(node any, parts []string) {
		switch n := node.(type) {
		case []any:
			for _, v := range n {
				drop(v, parts)
			}
		case map[string]any:
			if parts[0] == "x-" {
				maps.DeleteFunc(n, func(k string, _ any) bool { return strings.HasPrefix(k, "x-") })
				return
			}
			if v, ok := n[parts[0]]; ok {
				if len(parts) == 1 {
					delete(n, parts[0])
				} else {
					drop(v, parts[1:])
				}
				return
			}
			for _, v := range n { // a name the file chose: a service, a network
				drop(v, parts)
			}
		}
	}
	drop(doc, strings.Split(key, "."))
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return load(t, string(out))
}

// effect says whether the key changes anything: the file without it is refused or gives
// another stack.
func effect(t *testing.T, file []byte, key string) bool {
	t.Helper()
	with, err := load(t, string(file))
	if err != nil {
		t.Fatal(err)
	}
	bare, err := without(t, file, key)
	// Words about a key are not its effect, and neither is a port that is only suggested.
	with.Notes, with.Suggestions = nil, nil
	if bare != nil {
		bare.Notes, bare.Suggestions = nil, nil
		for _, st := range []*Stack{with, bare} {
			for i := range st.Services {
				st.Services[i].Ports = nil // the list the web port and the suggestions come from
			}
		}
	}
	return err != nil || !reflect.DeepEqual(with, bare)
}

// Each case does what its result says.
func TestConformanceCases(t *testing.T) {
	for _, c := range readCases(t) {
		dir := filepath.Join(casesDir, c.key, c.name)
		file, err := os.ReadFile(filepath.Join(dir, "compose.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		st, err := load(t, string(file))
		var refusal *Error
		if err == nil { // what compose.check refuses for a new project's folders
			if p := folderProblems(st.Services, func(string, Volume) bool { return true }, func(string) bool { return false }); len(p) > 0 {
				err = &Error{Problems: p}
			}
		}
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
			said(t, dir, c, got)
		case c.kind != "works" && c.kind != "noted" && c.kind != "suggested":
			t.Errorf("%s/%s: unknown result %q", c.key, c.name, c.kind)
		case refusal != nil:
			t.Errorf("%s/%s: %v", c.key, c.name, err)
		case (len(st.Suggestions) > 0) != (c.kind == "suggested"):
			t.Errorf("%s/%s: called %q, with %d ports that are only suggested", c.key, c.name, c.kind, len(st.Suggestions))
		case c.kind != "suggested" && effect(t, file, c.key) != (c.kind == "works"):
			t.Errorf("%s/%s: called %q, but taking the key out says otherwise", c.key, c.name, c.kind)
		default:
			var got []string
			for _, n := range st.Notes {
				got = append(got, n.Path+": "+n.Text)
			}
			for _, p := range st.Suggestions {
				got = append(got, fmt.Sprintf("services.%s.ports: not opened: %s %d to container port %d: %s", p.Service, strings.ToUpper(p.Protocol), p.Published, p.ContainerPort, p.Why))
			}
			if c.kind == "noted" && len(got) == 0 {
				t.Errorf("%s/%s: accepted without effect and without a word", c.key, c.name)
			}
			said(t, dir, c, got)
		}
	}
}

// said holds the case to the words the code says, or writes them with -update.
func said(t *testing.T, dir string, c suiteCase, got []string) {
	t.Helper()
	if *update {
		lines := append([]string{c.kind}, got...)
		if err := os.WriteFile(filepath.Join(dir, "result"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if !slices.Equal(got, c.problems) {
		t.Errorf("%s/%s: says %q, want %q", c.key, c.name, got, c.problems)
	}
}

// A key without effect cannot pass as one that works.
func TestConformanceSeesNoEffect(t *testing.T) {
	const file = "services:\n  web:\n    image: nginx:1.27\n    restart: always\n    ports:\n      - target: 80\n        mode: host\n"
	for key, want := range map[string]bool{"services.restart": false, "services.ports.mode": false, "services.ports.target": true, "services.image": true} {
		if got := effect(t, []byte(file), key); got != want {
			t.Errorf("%s: effect %v", key, got)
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
		"- **works**: it does what the file says; words, where there are some, say how.\n- **suggested**: accepted, and a port of it is not opened by itself: a person opens it on the Ports card, or does not.\n- **noted**: accepted, without effect; the check says so in these words.\n- **refused**: not deployed, with these words.\n\n" +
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

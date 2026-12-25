package compose

// What the text as written may show, and when it counts as the text that was applied
// (security review of ce05f350).

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// A password the view hides in a command is hidden also when the command is shown as
// written.
func TestReviewShowsNoPasswordInTextAsWritten(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	for name, lines := range map[string]string{
		"requirepass":      `command: [redis-server, --requirepass, hunter2, --port, "${P}"]`,
		"-p":               `command: [mysql, -phunter2, "${P}"]`,
		"-u":               `command: [curl, -u, "root:hunter2", "${P}"]`,
		"--token":          `command: [app, --token, hunter2, "${P}"]`,
		"entrypoint":       `entrypoint: [app, --password, hunter2, "${P}"]`,
		"healthcheck":      `healthcheck: {test: [CMD, check, --password, hunter2, "${P}"]}`,
		"a build argument": `build: {context: "${C}", args: {SEED: hunter2}}`,
		"build args":       `build: {context: ".", dockerfile: "Dockerfile.${ENV}", args: {NPM_TOKEN: hunter2, DB_PASSWORD: hunter2}}`,
	} {
		v, refused := g.review("services:\n  web:\n    image: nginx:1\n    " + lines + "\n")
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "hunter2") {
			t.Errorf("%s: %s", name, b)
		}
		if refused != nil {
			t.Errorf("%s: refused %v", name, refused)
		}
	}
}

// A changed file is never "unchanged".
func TestReviewNeverCallsAChangedFileUnchanged(t *testing.T) {
	long := strings.Repeat(strings.Repeat("a", 480)+", ", 40)
	for name, c := range map[string]struct{ applied, now, field, says string }{
		"a second key for the setting": {"mem_limit: ${M}", "mem_limit: ${M}\n    deploy: {resources: {limits: {memory: 8g}}}", sMemory, "8g"},
		"words that join alike":        {`command: [run, "a, --evil, ${X}"]`, `command: [run, a, --evil, "${X}"]`, sCommand, `"--evil"`},
		"a long text":                  {`command: [run, "${X}", ` + long + `ok]`, `command: [run, "${X}", ` + long + `evil]`, sCommand, "evil"},
		"a string for a list":          {`command: ["a", "${X}"]`, `command: '["a", "${X}"]'`, sCommand, "${X}"},
	} {
		g := newRig(t)
		file := func(lines string) string { return "services:\n  web:\n    image: nginx:1\n    " + lines + "\n" }
		vars := []any{map[string]any{"name": "M", "value": "256m"}, map[string]any{"name": "X", "value": "1"}}
		if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": file(c.applied), "variables": vars}); err != nil {
			t.Fatal(name, err)
		}
		if v, refused := g.review(file(c.applied)); refused != nil || len(v.Services) != 0 {
			t.Errorf("%s: the applied file: %+v %v", name, v, refused)
		}
		v, refused := g.review(file(c.now))
		if refused != nil {
			t.Fatal(name, refused)
		}
		if f := diffOfField(diffOfService(v, "web"), c.field, ""); f == nil || f.Change != DiffUnknown || !strings.Contains(f.New, c.says) {
			t.Errorf("%s: %+v", name, v.Services)
		}
	}
}

// A text that was not read to its end has no hash, so it is never the applied one.
func TestTextReadInPartHasNoHash(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("x: &a \""+strings.Repeat("y", 200<<10)+"\"\nl: [\"${X}\""+strings.Repeat(", *a", 40)+"]\n"), &doc); err != nil {
		t.Fatal(err)
	}
	l := &loader{parts: map[string][]writtenPart{}}
	l.keepWritten("command", doc.Content[0].Content[3], sCommand)
	shown, hashes := l.joinWritten()
	if hashes[sCommand] != "" || shown[sCommand] == "" || len(shown[sCommand]) > maxWritten+10 {
		t.Errorf("hash %q, %d characters shown", hashes[sCommand], len(shown[sCommand]))
	}
}

// A port or a mount that depends on a variable may be one of the server.
func TestReviewMarksWhatMayBeTheServers(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review("services:\n  web:\n    image: nginx:1\n    ports: [\"${P}:80\"]\n    volumes: [\"${N}:/data\"]\n")
	if refused != nil {
		t.Fatal(refused)
	}
	for _, field := range []string{"volume", sPorts} {
		if f := diffOfField(diffOfService(v, "web"), field, ""); f == nil || !f.Host {
			t.Errorf("%s: %+v", field, f)
		}
	}
}

// The rows of the code review of ce05f350: applied, then changed.
func TestReviewNamesChangesBesideAVariable(t *testing.T) {
	long := strings.Repeat("v", 20<<10)
	for name, c := range map[string]struct {
		applied, now, field, says string
	}{
		"a limit beside replicas":    {"mem_limit: 512m\n    deploy: {replicas: \"${R}\"}", "mem_limit: 4096m\n    deploy: {replicas: \"${R}\"}", sMemory, "mem_limit: 4096m"},
		"ports beside expose":        {"ports: [\"8090:8080\"]\n    expose: [\"${E}\"]", "ports: [\"8090:9999\"]\n    expose: [\"${E}\"]", sPort, "8090:9999"},
		"one word or two":            {`command: [sh, -c, "a, ${X}"]`, `command: [sh, -c, a, "${X}"]`, sCommand, `"a"`},
		"one argument or two":        {`command: [run, ab, "${X}"]`, `command: [run, a, b, "${X}"]`, sCommand, `"b"`},
		"the end of a long command":  {`command: [sh, "${X}", ` + strings.Repeat(long[:480]+", ", 40) + "ok]", `command: [sh, "${X}", ` + strings.Repeat(long[:480]+", ", 40) + "other]", sCommand, "other"},
		"the end of a long variable": {"environment: {A: \"${X}" + long + "1\"}", "environment: {A: \"${X}" + long + "2\"}", "env", ""},
	} {
		g := newRig(t)
		file := func(lines string) string { return "services:\n  web:\n    image: nginx:1\n    " + lines + "\n" }
		var vars []any
		for _, v := range [][2]string{{"R", "1"}, {"E", "8080"}, {"X", "1"}} {
			if strings.Contains(c.applied, "${"+v[0]+"}") {
				vars = append(vars, map[string]any{"name": v[0], "value": v[1]})
			}
		}
		if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": file(c.applied), "variables": vars}); err != nil {
			t.Fatal(name, err)
		}
		if v, refused := g.review(file(c.applied)); refused != nil || len(v.Services) != 0 {
			t.Errorf("%s: the applied file: %+v %v", name, v, refused)
		}
		v, refused := g.review(file(c.now))
		if refused != nil {
			t.Fatal(name, refused)
		}
		web, fieldName := diffOfService(v, "web"), ""
		if c.field == "env" {
			fieldName = "A"
		}
		if f := diffOfField(web, c.field, fieldName); f == nil || f.Change != DiffUnknown || !strings.Contains(f.New, c.says) {
			t.Errorf("%s: %+v", name, v.Services)
		}
	}
}

// Under environment a wrong entry is forgiven only when a variable went into it.
func TestReviewRefusesAWrongEntryBesideAVariable(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	for name, env := range map[string]string{
		"a mapping": `{A: "${X}", "BAD-NAME": evil}`,
		"a list":    `["A=${X}", "BAD-NAME=evil"]`,
	} {
		v, refused := g.review("services:\n  web:\n    image: nginx:1\n    environment: " + env + "\n")
		if v != nil || len(refused) != 1 || !strings.HasPrefix(refused[0], "services.web.environment") {
			t.Errorf("%s: %v %v", name, v, refused)
		}
	}
}

// The checks that run later forgive a missing variable too.
func TestReviewForgivesLaterChecks(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	for name, file := range map[string]string{
		"networks":   "services:\n  web:\n    image: nginx:1\n    networks: [\"${N}\"]\nnetworks: {n: }\n",
		"depends_on": "services:\n  web:\n    image: nginx:1\n    depends_on: [\"${D}\"]\n",
		"external":   "services:\n  web:\n    image: nginx:1\n    volumes: [\"d:/data\"]\nvolumes: {d: {external: \"${N}\", driver: local}}\n",
		"a command":  "services:\n  web:\n    image: nginx:1\n    command: [\"$$(${N})\"]\n",
		"a name":     "services:\n  web:\n    image: nginx:1\n    environment: [\"${N}=v\", \"${M}=w\"]\n",
	} {
		if v, refused := g.review(file); refused != nil || v == nil {
			t.Errorf("%s: refused %v", name, refused)
		}
	}
	// A name from a variable is answered as written, and no variable of the app as removed.
	v, _ := g.review(strings.Replace(diffBase, "      API_KEY: ${KEY}\n      MODE: canary-mode-value", "      - ${N}=v", 1))
	web := diffOfService(v, "web")
	if f := diffOfField(web, "env", "${N}"); f == nil || f.Change != DiffUnknown {
		t.Fatalf("%+v", v)
	}
	if slices.ContainsFunc(web.Fields, func(f DiffField) bool { return f.Change == DiffRemoved }) {
		t.Errorf("%+v", web.Fields)
	}
}

// depends_on is compared, what is never compared is said, an image beside a build is named
// and a long list of names says how many are left.
func TestReviewNamesWhatItDoesNotCompare(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, _ := g.review(strings.Replace(diffBase, webImage, webImage+"\n    depends_on: [worker]", 1))
	if f := diffOfField(diffOfService(v, "web"), sDepends, ""); f == nil || f.New != "worker" || f.Change != DiffAdded {
		t.Errorf("%+v", v.Services)
	}
	if !strings.Contains(v.NeverCompared, "labels") {
		t.Error("nothing says what is never compared")
	}
	var keys []string
	for i := range 15 {
		keys = append(keys, "k"+strconv.Itoa(i)+": 1")
	}
	v, _ = g.review(strings.Replace(diffBase, webImage, "image: evil.example/x\n    build: {context: ., "+strings.Join(keys, ", ")+"}", 1))
	web := diffOfService(v, "web")
	if f := diffOfField(web, sImage, ""); f == nil || f.New != "evil.example/x" || f.Change != DiffUnknown {
		t.Errorf("%+v", v.Services)
	}
	if f := diffOfField(web, "source", ""); f == nil || !strings.HasSuffix(f.New, "and 3 more") {
		t.Errorf("%+v", web)
	}
}

// The list and the mapping of environment are not one text.
func TestReviewTellsTheFormsOfEnvironmentApart(t *testing.T) {
	g := newRig(t)
	file := func(env string) string {
		return "services:\n  web:\n    image: nginx:1\n    environment: " + env + "\n"
	}
	vars := []any{map[string]any{"name": "X", "value": "1"}}
	if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": file(`["A=${X}"]`), "variables": vars}); err != nil {
		t.Fatal(err)
	}
	if v, refused := g.review(file(`["A=${X}"]`)); refused != nil || len(v.Services) != 0 {
		t.Fatalf("the applied file: %+v %v", v, refused)
	}
	v, refused := g.review(file(`{A: "A=${X}"}`))
	if refused != nil {
		t.Fatal(refused)
	}
	if f := diffOfField(diffOfService(v, "web"), "env", "A"); f == nil || f.Change != DiffUnknown {
		t.Errorf("%+v", v.Services)
	}
}

// A name that depends on a variable is shown only when it is plainly a name.
func TestReviewShowsNoTextInAnOpenName(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review("services:\n  web:\n    image: nginx:1\n    environment: [\"${K}:hunter2\", \"${K:-DB_PASSWORD=hunter2}\", \"postgres://u:hunter2@h/${DB}\", \"APP_${K}\"]\n")
	b, _ := json.Marshal(v)
	if refused != nil || strings.Contains(string(b), "hunter2") {
		t.Fatalf("%s %v", b, refused)
	}
	for _, name := range []string{openName, openName + " (2)", openName + " (3)", "APP_${K}"} {
		if diffOfField(diffOfService(v, "web"), "env", name) == nil {
			t.Errorf("no %q: %s", name, b)
		}
	}
}

// An address with a password or a token is not shown as what is built.
func TestReviewShowsNoPasswordInABuild(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	for _, build := range []string{
		`"https://user:hunter2@git.example.com/x.git"`,
		`"https://hunter2@git.example.com/x.git"`,
		`{context: "https://user:hunter2@git.example.com/x.git"}`,
		`{context: ".", dockerfile: "https://hunter2@git.example.com/Dockerfile"}`,
	} {
		v, refused := g.review("services:\n  web:\n    build: " + build + "\n")
		b, _ := json.Marshal(v)
		if refused != nil || strings.Contains(string(b), "hunter2") {
			t.Fatalf("%s: %s %v", build, b, refused)
		}
		if f := diffOfField(diffOfService(v, "web"), "source", ""); f == nil || !f.NewHidden {
			t.Errorf("%s: %s", build, b)
		}
	}
}

// external that depends on a variable is said to be unchecked, not passed in silence.
func TestReviewSaysWhatItDidNotCheck(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review("services:\n  web:\n    image: nginx:1\n    volumes: [\"data:/data\"]\nvolumes:\n  data: {external: \"${E}\"}\nnetworks:\n  default: {external: \"${E}\"}\n")
	if refused != nil {
		t.Fatal(refused)
	}
	want := []string{place("volumes.data.external"), place("networks.default.external")}
	if !slices.Equal(v.NotChecked, want) {
		t.Errorf("%q, want %q", v.NotChecked, want)
	}
}

// Keys of which nothing is compared are said to be unchecked, and a variable under one
// service's networks does not switch off the check of the others.
func TestReviewSaysUncheckedKeysAndStillChecksNetworks(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review("services:\n  web:\n    image: nginx:1\n    networks: [\"${N}\"]\n    restart: ${R}\n    volumes: [\"data:/data\"]\nvolumes:\n  data: {driver: \"${D}\"}\n")
	if refused != nil {
		t.Fatal(refused)
	}
	for _, p := range []string{"volumes.data.driver", "services.web.networks", "services.web.restart"} {
		if !slices.Contains(v.NotChecked, place(p)) {
			t.Errorf("%s not in %q", p, v.NotChecked)
		}
	}
	_, refused = g.review("services:\n  web:\n    image: nginx:1\n    networks: [\"${N}\"]\n  db:\n    image: nginx:1\n    networks: [nope]\n")
	if !slices.Contains(refused, place("services.db.networks")) {
		t.Errorf("refused %q", refused)
	}
}

// The order of the deploys is kept with what was applied.
func TestReviewKeepsDependsOnOfTheAppliedFile(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  web:\n    image: nginx:1\n    depends_on: [db]\n  db:\n    image: nginx:1\n"
	if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": file}); err != nil {
		t.Fatal(err)
	}
	if v, refused := g.review(file); refused != nil || len(v.Services) != 0 {
		t.Errorf("the applied file: %+v %v", v, refused)
	}
}

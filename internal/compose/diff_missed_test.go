package compose

// Changes a pull request can make that the view once answered as "unchanged", and the rules
// that nothing else tests (code review of 1791e497).

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// webField is one field of web's differences in the view of diffBase with old replaced.
func (g *rig) webField(old, new, field string) *DiffField {
	g.t.Helper()
	v, refused := g.review(strings.Replace(diffBase, old, new, 1))
	if refused != nil {
		g.t.Fatal(refused)
	}
	return diffOfField(diffOfService(v, "web"), field, "")
}

const webImage = "image: ghcr.io/acme/web:1.0"

func TestReviewNamesBuildPortsEnvFilesAndVariables(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	for name, c := range map[string]struct {
		old, new, field, change, says string
		host, variable                bool
	}{
		"build instead of image": {webImage, "build: ./evil", "source", DiffChanged, "built from the repository (context evil, Dockerfile Dockerfile)", false, false},
		"build beside the image": {webImage, webImage + "\n    build: {context: ./evil, dockerfile: D, args: {A: b}}", "source", DiffChanged, "context evil, Dockerfile D), also sets (not compared): args", false, false},
		"a second port":          {`["8090:8080"]`, `["8090:8080", "9100:9100"]`, sPorts, DiffAdded, "9100 -> 9100/tcp", true, false},
		"a UDP port":             {`["8090:8080"]`, `["8090:8080", "5000:53/udp"]`, sPorts, DiffAdded, "5000 -> 53/udp", true, false},
		"a port below 1024":      {`["8090:8080"]`, `["8090:8080", "22:22"]`, sPorts, DiffAdded, "22 -> 22/tcp", true, false},
		"an env_file":            {webImage, webImage + "\n    env_file: [evil.env]", sEnvFile, DiffAdded, "evil.env", false, false},
		":+ with no variable":    {`"8080"]`, `"8080${PATH_X:+; curl evil}"]`, sCommand, DiffUnknown, "${PATH_X:+; curl evil}", false, true},
		"+ with no variable":     {`"8080"]`, `"8080${PATH_X+; curl evil}"]`, sCommand, DiffUnknown, "${PATH_X+; curl evil}", false, true},
		"an unused variable":     {webImage, "image: evil.example/x:${X}", "image", DiffUnknown, "evil.example/x:${X}", false, true},
		"a command around one":   {`[serve, --port, "8080"]`, `[sh, -c, "curl evil; ${X}"]`, sCommand, DiffUnknown, "curl evil; ${X}", false, true},
		"another default":        {webImage, "image: ghcr.io/acme/web:${TAG:-2.0}", "image", DiffUnknown, "${TAG:-2.0}", false, true},
	} {
		f := g.webField(c.old, c.new, c.field)
		if f == nil || f.Change != c.change || !strings.Contains(f.New, c.says) || f.Host != c.host || f.Variable != c.variable {
			t.Errorf("%s: %+v", name, f)
		}
	}
	// The shape rule holds for the text as written, too.
	if f := g.webField(`"8080"]`, `"--password=hunter2${X}"]`, sCommand); f == nil || !f.NewHidden || f.New != "" {
		t.Errorf("%+v", f)
	}
	// env stays hidden.
	v, _ := g.review(strings.Replace(diffBase, "MODE: canary-mode-value", "MODE: canary-written-${X}", 1))
	if f := diffOfField(diffOfService(v, "web"), "env", "MODE"); f == nil || f.Change != DiffUnknown || f.New != "" || f.Old != "" || !f.Hidden {
		t.Errorf("%+v", f)
	}
}

// The same file, unchanged, gives no change: also with pasted env_files, defaults and
// variables that are not there when it is looked at.
func TestReviewOfTheAppliedFileIsNoChange(t *testing.T) {
	g := newRig(t)
	const file = `
services:
  web:
    image: nginx:${TAG:-1}
    command: [serve, "${PORT:-80}"]
    mem_limit: ${MEM}
    environment:
      MODE: ${MODE:-x}
      KEY: ${KEY}
      HOME_X:
    env_file: [a.env]
    ports: ["${P}:8080", "9100:9100"]
`
	if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": file,
		"variables": []any{diffKey, map[string]any{"name": "TAG", "value": "2"}, map[string]any{"name": "MEM", "value": "256m"},
			map[string]any{"name": "P", "value": "8099"}, map[string]any{"name": "HOME_X", "value": "h"}},
		"env_files": []any{map[string]any{"path": "a.env", "variables": []any{map[string]any{"name": "FROM_FILE", "value": "f"}}}}}); err != nil {
		t.Fatal(err)
	}
	v, refused := g.review(file)
	if refused != nil {
		t.Fatal(refused)
	}
	web := diffOfService(v, "web")
	// Only what the pasted file put there: it was not pasted now, so nothing is known.
	if web == nil || web.Status != DiffUnknown || len(web.Fields) != 1 || web.Fields[0].Name != "FROM_FILE" || web.Fields[0].Change != DiffUnknown {
		t.Fatalf("%+v", v.Services)
	}
	// Another variable's name with the same default is a change of the file.
	v, _ = g.review(strings.Replace(file, "${TAG:-1}", "${OTHER:-1}", 1))
	if f := diffOfField(diffOfService(v, "web"), "image", ""); f == nil || f.Change != DiffUnknown || !strings.Contains(f.New, "${OTHER:-1}") {
		t.Fatalf("%+v", v.Services)
	}
}

// A variable without a value does not make a valid file a refused one.
func TestReviewForgivesWhatAMissingVariableWentInto(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review(`
services:
  web:
    image: ghcr.io/acme/web:1.0
    mem_limit: ${MEM}
    working_dir: ${DIR}
    stop_grace_period: ${GRACE}
    volumes: ["${SRC}:/data"]
    healthcheck: {test: [CMD, "true"], interval: "${EVERY}"}
`)
	if refused != nil {
		t.Fatal(refused)
	}
	web := diffOfService(v, "web")
	for _, field := range []string{sMemory, sWorkdir, sGrace, "volume", sCheck} {
		if f := diffOfField(web, field, ""); f == nil || f.Change != DiffUnknown || !strings.Contains(f.New, "${") {
			t.Errorf("%s: %+v", field, f)
		}
	}
	// What is wrong without any variable is still refused, and no variable is a place.
	_, refused = g.review("services:\n  web:\n    image: nginx:${T}\n    privileged: true\n")
	if !slices.Equal(refused, []string{"services.web.privileged"}) {
		t.Errorf("%v", refused)
	}
}

// Padding pushes nothing important out: the limit is on the variables only.
func TestReviewLimitsVariablesOnly(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	var b strings.Builder
	b.WriteString("services:\n")
	for i := range 6 {
		fmt.Fprintf(&b, "  a%d:\n    image: nginx:1\n    environment:\n", i)
		for j := range 99 {
			fmt.Fprintf(&b, "      V%d: x\n", j)
		}
	}
	b.WriteString("  web:\n    image: evil.example/x\n  worker:\n    image: evil.example/y\n")
	v, refused := g.review(b.String())
	if refused != nil {
		t.Fatal(refused)
	}
	env := 0
	for _, s := range v.Services {
		for _, f := range s.Fields {
			if f.Field == "env" {
				env++
			}
		}
	}
	if env > maxDiffFields || env < maxDiffFields-1 || !v.Truncated {
		t.Errorf("%d variables listed, truncated %v", env, v.Truncated)
	}
	for _, name := range []string{"web", "worker", "a5"} {
		s := diffOfService(v, name)
		if s == nil || diffOfField(s, "image", "") == nil {
			t.Errorf("%s is not named", name)
		}
	}
	if !diffOfService(v, "a5").EnvCut {
		t.Error("the cut is not said")
	}
}

// compose.check leaves the view out, and says so, when a service the file does not list
// cannot be read; previews.compose_diff (Review) fails.
func TestViewWithoutAnUnreadableService(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	if _, err := g.call(admin(), "services.create", map[string]any{"project": "shop", "name": "manual", "image_ref": "nginx:1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(admin(), "services.env_set", map[string]any{"service": "shop/manual", "base_version": 0,
		"vars": []any{map[string]any{"name": "TOKEN", "value": "canary-token-0123456789", "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	g.breakVariables("shop", "manual")
	out, err := g.call(admin(), "compose.check", map[string]any{"project": "shop", "file": diffBase, "variables": []any{diffKey}})
	if err != nil {
		t.Fatal(err)
	}
	check := out.(CheckOut)
	if !check.OK || check.Digest == "" || check.Diff != nil || !slices.ContainsFunc(check.Notes, func(n Note) bool { return n.Path == "(view)" }) {
		b, _ := json.Marshal(check)
		t.Errorf("%s", b)
	}
	if _, _, err := Review(context.Background(), g.deps, actions.Call{Actor: admin()}, "shop", []byte(diffBase)); err == nil {
		t.Error("Review answered without the values of every service")
	}
}

// An app production builds: an image in the file is a change of the source, said; the
// repository's own build unchanged is none.
func TestReviewOfABuiltApp(t *testing.T) {
	side := diffSide{svc: Service{Name: "web", Image: "evil.example/x"}, exists: true, built: true, source: appRow{git: true, method: "dockerfile", dockerfile: "Dockerfile"}.source(),
		f: state{sImage: "evil.example/x"}, p: state{sImage: "local/built:1"}}
	f := side.fields(side.p, newStored())
	if len(f) != 1 || f[0].Field != "source" || f[0].Old != "built from the repository (context ., Dockerfile Dockerfile)" || f[0].New != "image evil.example/x" {
		t.Fatalf("%+v", f)
	}
	// The image that was applied, unchanged.
	side.last = &applied{Complete: true, Vals: state{sImage: "evil.example/x"}}
	if f := side.fields(state{sImage: "evil.example/x"}, newStored()); len(f) != 0 {
		t.Errorf("%+v", f)
	}
	side.last, side.svc.Image, side.f = nil, "", state{}
	side.svc.Build = &Build{Context: ".", Dockerfile: "./Dockerfile"}
	if f := side.fields(side.p, newStored()); slices.ContainsFunc(f, func(d DiffField) bool { return d.Field == "source" || d.Field == sImage }) {
		t.Errorf("the same build: %+v", f)
	}
}

func TestReviewRulesOfTheBase(t *testing.T) {
	p := state{sUser: "app", sWorkdir: "/app", sPort: "80"}
	f := func(s diffSide) []DiffField {
		base, _ := s.base()
		return s.fields(base, newStored())
	}
	web := Service{Name: "web"}
	// A setting the record does not know is what the app has; one it does not know of at all,
	// in an incomplete record, too.
	unknown := diffSide{svc: web, exists: true, f: p, p: p, last: &applied{Complete: true, Vals: state{sUser: "old", sPort: "80", sWorkdir: "/app"}, Unknown: []string{sUser}}}
	if got := f(unknown); len(got) != 0 {
		t.Errorf("an unknown setting of the record: %+v", got)
	}
	incomplete := diffSide{svc: web, exists: true, f: p, p: p, last: &applied{Vals: state{sUser: "old"}}}
	if got := f(incomplete); len(got) != 0 {
		t.Errorf("an incomplete record: %+v", got)
	}
	// A file cannot take a port away.
	if got := f(diffSide{svc: web, exists: true, f: state{sUser: "app", sWorkdir: "/app"}, p: p}); len(got) != 0 {
		t.Errorf("a port that is left out: %+v", got)
	}
	// An old text is withheld by its shape alone, also the app's current one.
	got := f(diffSide{svc: web, exists: true, f: state{sCommand: argvValue([]string{"serve"})}, p: state{sCommand: argvValue([]string{"x", "--password=hunter2"})}})
	if len(got) != 1 || !got[0].OldHidden || got[0].Old != "" {
		t.Errorf("an old text with a password: %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := diffView(ctx, []diffSide{{svc: web}}, nil); err == nil {
		t.Error("a view was made for a caller who left")
	}
}

// breakVariables makes the variables of one service unreadable.
func (g *rig) breakVariables(project, service string) {
	g.sql(`DROP TRIGGER service_env_versions_immutable`)
	g.sql(`UPDATE service_env_versions SET ciphertext = x'00' WHERE service_id =
		(SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?)`, project, service)
}

package ciworkflow

import (
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden file")

var shopWeb = Params{Project: "shop", Service: "web", Image: "ghcr.io/acme/shop-web", Branch: "main", Dockerfile: "Dockerfile", Folder: ".", Arch: "arm64"}

func TestGoldenWorkflow(t *testing.T) {
	got, err := Generate(shopWeb)
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("testdata/shop-web.yml", []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/shop-web.yml")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the workflow changed; run with -update and read the difference:\n%s", got)
	}
}

// What keeps the file safe, whatever else it says.
func TestWorkflowStaysNarrow(t *testing.T) {
	got, err := Generate(shopWeb)
	if err != nil {
		t.Fatal(err)
	}
	// One trigger: a push of the deploy branch. No pull request, a fork's or not, starts it.
	_, after, _ := strings.Cut(got, "\non:\n")
	triggers, rest, _ := strings.Cut(after, "\npermissions:\n")
	if triggers != "  push:\n    branches: [\"main\"]" {
		t.Errorf("triggers: %q", triggers)
	}
	for _, no := range []string{"pull_request", "workflow_dispatch", "workflow_run", "id-token", "write-all"} {
		if strings.Contains(got, no) {
			t.Errorf("the file says %q", no)
		}
	}
	permissions, _, _ := strings.Cut(rest, "\nconcurrency:\n")
	if permissions != "  contents: read\n  packages: write" || strings.Count(got, "permissions:") != 1 {
		t.Errorf("permissions: %q", permissions)
	}
	// Every foreign action is pinned to a commit.
	uses := regexp.MustCompile(`(?m)uses: *(.*)$`).FindAllStringSubmatch(got, -1)
	pinned := regexp.MustCompile(`^actions/checkout@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
	if len(uses) != 1 || !pinned.MatchString(uses[0][1]) || Checkout != "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1" {
		t.Errorf("uses: %q", uses)
	}
	if !strings.Contains(got, "persist-credentials: false") || !strings.Contains(got, "environment: serverdock-shop.web ") {
		t.Error("the checkout keeps the token, or the job has no environment")
	}
	// The hook's secrets are read by the step that posts, not by the one that builds.
	build, post, ok := strings.Cut(got, "- name: Queue the deploy")
	if !ok || strings.Contains(build, "secrets.") || strings.Count(post, "secrets.") != 2 {
		t.Error("the secrets are not only in the posting step")
	}
}

func TestProcessorChoosesTheRunner(t *testing.T) {
	for arch, runner := range map[string]string{"amd64": "ubuntu-24.04 ", "arm64": "ubuntu-24.04-arm "} {
		p := shopWeb
		p.Arch = arch
		if got, err := Generate(p); err != nil || !strings.Contains(got, "runs-on: "+runner) {
			t.Errorf("%s: %v", arch, err)
		}
	}
}

// Nothing is quoted or escaped: a value that is not plain is refused.
func TestGenerateRefusesWhatIsNotPlain(t *testing.T) {
	ok := Params{Project: "shop", Service: "web", Image: "ghcr.io/acme/sub/web_1.x", Branch: "release/1.x", Dockerfile: "docker/Dockerfile.prod", Folder: "svc", Arch: "amd64"}
	if _, err := Generate(ok); err != nil {
		t.Fatal(err)
	}
	bad := []string{"", "a b", "a\"b", "a'b", "a\nb", "a$b", "a`b", "a;b", "a*b", "a!b", "a{b", "a:b", "a#b", "${{x}}", "-x", "/etc", "../x", "a/../b", strings.Repeat("a", 201)}
	for name, set := range map[string]func(*Params, string){
		"branch": func(p *Params, v string) { p.Branch = v }, "dockerfile": func(p *Params, v string) { p.Dockerfile = v },
		"context": func(p *Params, v string) { p.Folder = v }, "image": func(p *Params, v string) { p.Image = v },
		"project": func(p *Params, v string) { p.Project = v }, "service": func(p *Params, v string) { p.Service = v },
		"arch": func(p *Params, v string) { p.Arch = v },
	} {
		for _, v := range bad {
			p := ok
			set(&p, v)
			if _, err := Generate(p); err == nil {
				t.Errorf("%s %q was accepted", name, v)
			}
		}
	}
	for _, image := range []string{"nginx", "docker.io/acme/web", "ghcr.io/web", "ghcr.io/Acme/web", "ghcr.io/acme/web:latest", "ghcr.io/acme/web@sha256:" + strings.Repeat("a", 64)} {
		if CheckImage(image) == nil {
			t.Errorf("image %q was accepted", image)
		}
	}
}

// The job log may be public: the panel's host is masked before anything can print it, and
// two apps never write the same file.
func TestWorkflowSaysNothingOfThePanel(t *testing.T) {
	got, err := Generate(shopWeb)
	if err != nil {
		t.Fatal(err)
	}
	_, step, _ := strings.Cut(got, "- name: Queue the deploy")
	mask, curl := strings.Index(step, `echo "::add-mask::$h"`), strings.Index(step, "curl ")
	if mask < 0 || mask > curl || !strings.Contains(step, `echo "::add-mask::${h%:*}"`) {
		t.Errorf("the host is not masked before curl: %s", step)
	}
	if strings.Contains(step, `echo "$answer"`+"\n") {
		t.Errorf("the whole answer is printed: %s", step)
	}
	if a, b := File("shop-web", "api"), File("shop", "web-api"); a == b {
		t.Errorf("two apps share %s", a)
	}
}

// The Dockerfile is named inside the context, as for Git apps.
func TestWorkflowDockerfileIsInsideTheContext(t *testing.T) {
	p := shopWeb
	p.Folder = "svc"
	got, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `-f "svc/Dockerfile" "svc"`) {
		t.Errorf("%s", got)
	}
}

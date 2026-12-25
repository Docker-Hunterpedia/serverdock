package templates

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
)

func TestTheCatalogLoads(t *testing.T) {
	all, err := Catalog(catalogfiles.FS)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, x := range all {
		ids = append(ids, x.ID)
		for _, i := range x.Images {
			if strings.HasSuffix(i.Image, ":latest") || !strings.Contains(i.Image, ".") {
				t.Errorf("%s: %s is not an exact version", x.ID, i.Image)
			}
		}
	}
	if strings.Join(ids, " ") != "actual listmonk umami uptime-kuma vaultwarden wordpress" {
		t.Errorf("templates: %v", ids)
	}
}

// Each mistake a contribution can make is refused.
func TestAWrongTemplateIsRefused(t *testing.T) {
	read := func(name string) string {
		b, err := fs.ReadFile(folders(t), name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	lock, meta, file := read("images.lock"), read("umami/template.toml"), read("umami/compose.yaml")
	for name, c := range map[string]struct{ file, old, new, want string }{
		"no first account":             {"meta", "kind   = \"default_password\"\n", "", "first_account"},
		"an unknown kind":              {"meta", `"default_password"`, `"none"`, "first_account"},
		"an unknown recipe":            {"meta", `recipe = "umami"`, `recipe = "other"`, "recipe"},
		"a password that is not made":  {"compose", "${ADMIN_PASSWORD}", "fixed-password-1234", ""},
		"an unknown key":               {"meta", "licence", "license", "unknown key"},
		"a tag not locked":             {"compose", "umami:3.5.1", "umami:3.5.0", "no digest"},
		"a broken digest":              {"lock", "sha256:3a7d", "sha256:XXXX", "not a digest"},
		"an open port":                 {"compose", "127.0.0.1:3000:3000", "3000:3000", "publishes a port"},
		"an undeclared value":          {"compose", "${APP_SECRET}", "${OTHER_SECRET}", ""},
		"a privileged service":         {"compose", "init: true", "privileged: true", "compose.yaml"},
		"another web port":             {"meta", "port = 3000 }", "port = 3001 }", "web is not"},
		"an older version not locked":  {"meta", `umami = "3.4.1"`, `umami = "3.0.0"`, "test.from"},
		"two sources of a value":       {"meta", "generate = 24", "generate = 24\ndefault = \"x\"", "give generate"},
		"an effect not on the list":    {"meta", "[[database]]", "[[first_account.then]]\neffect = \"open_port\"\nservice = \"umami\"\nvariable = \"APP_SECRET\"\n\n[[database]]", "not an effect"},
		"a free value":                 {"meta", "[[database]]", "[[first_account.then]]\neffect = \"close_signup\"\nvalue = \"x\"\n\n[[database]]", "unknown key"},
		"an effect with nothing to do": {"meta", "[[database]]", "[[first_account.then]]\neffect = \"close_signup\"\nservice = \"umami\"\nvariable = \"APP_SECRET\"\n\n[[database]]", "until then"},
	} {
		files := map[string]string{"meta": meta, "compose": file, "lock": lock}
		if !strings.Contains(files[c.file], c.old) {
			t.Fatalf("%s: %q is not there", name, c.old)
		}
		files[c.file] = strings.Replace(files[c.file], c.old, c.new, 1)
		_, err := Catalog(fstest.MapFS{"images.lock": {Data: []byte(files["lock"])},
			"umami/template.toml": {Data: []byte(files["meta"])}, "umami/compose.yaml": {Data: []byte(files["compose"])}})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// folders is every template of the repository, the ones that are not in the binary too: a
// digest that is not known yet stands as zeros.
func folders(t *testing.T) fstest.MapFS {
	t.Helper()
	disk, out := os.DirFS("../../templates"), fstest.MapFS{}
	if err := fs.WalkDir(disk, ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || path == "embed.go" || path == "LICENSE" {
			return err
		}
		data, err := fs.ReadFile(disk, path)
		out[path] = &fstest.MapFile{Data: data}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lock := string(out["images.lock"].Data)
	for _, image := range []string{"binwiederhier/ntfy:v2.39.0", "binwiederhier/ntfy:v2.38.0",
		"docker.gitea.com/gitea:1.27.1-rootless", "docker.gitea.com/gitea:1.27.0-rootless"} {
		if strings.Contains(lock, image) {
			t.Fatalf("%s is locked now: put its template into the binary", image)
		}
		lock += `"` + image + `" = "sha256:` + strings.Repeat("0", 64) + `"` + "\n"
	}
	out["images.lock"] = &fstest.MapFile{Data: []byte(lock)}
	return out
}

// All eight templates read as the installer reads them, ready or not.
func TestEveryTemplateOfTheRepositoryReads(t *testing.T) {
	all, err := Catalog(folders(t))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, tmpl := range all {
		ids = append(ids, tmpl.ID)
	}
	if got := strings.Join(ids, " "); got != "actual gitea listmonk ntfy umami uptime-kuma vaultwarden wordpress" {
		t.Errorf("templates: %s", got)
	}
}

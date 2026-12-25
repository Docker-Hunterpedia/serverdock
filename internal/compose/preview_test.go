package compose

import (
	"errors"
	"strings"
	"testing"
)

// Plan 0045: the reader of a preview's file takes "build", publishes no port of the server,
// mounts no folder and reads no file.
func TestLoadPreview(t *testing.T) {
	st, err := LoadPreview([]byte(`
services:
  web:
    build: {context: app, dockerfile: Dockerfile.prod}
    ports: ["8080:3000"]
    environment: {URL: "${URL}", MODE: "${MODE:-dev}"}
    volumes: ["data:/data"]
volumes: {data: {}}
`), "shop", []Var{{Name: "URL", Value: "https://example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	s := st.Services[0]
	if s.Build == nil || s.Build.Context != "app" || s.Build.Dockerfile != "Dockerfile.prod" || s.PublicPort != 0 || s.ContainerPort != 3000 || len(s.Volumes) != 1 || len(s.Env) != 2 {
		t.Fatalf("%+v %+v", s, s.Build)
	}
	if len(st.Notes) == 0 || !strings.Contains(st.Notes[len(st.Notes)-1].Path+st.Notes[0].Path, "ports[0]") {
		t.Errorf("no note on the port: %+v", st.Notes)
	}
	for what, file := range map[string]string{
		"another build key":  "services:\n  web:\n    build: {context: ., args: {A: b}}\n",
		"a folder":           "services:\n  web:\n    image: nginx\n    volumes: ['./data:/data']\n",
		"a path of the host": "services:\n  web:\n    image: nginx\n    volumes: ['/etc:/data']\n",
		"an env file":        "services:\n  web:\n    image: nginx\n    env_file: .env\n",
		"no value":           "services:\n  web:\n    image: nginx\n    environment: {A: '${MISSING?}'}\n",
		"privileged":         "services:\n  web:\n    image: nginx\n    privileged: true\n",
	} {
		_, err := LoadPreview([]byte(file), "shop", nil)
		var ce *Error
		if !errors.As(err, &ce) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// The ordinary reader still refuses build.
	if _, err := Load(Inline("services:\n  web:\n    build: .\n"), "shop", nil); err == nil {
		t.Error("build was accepted")
	}
}

package compose

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func TestReadOnlyIsNeverDroppedByItsSpelling(t *testing.T) {
	for _, word := range []string{"True", "yes", "on", "banana"} {
		file := "services:\n  a:\n    image: nginx:1\n    volumes: [{type: volume, source: d, target: /d, read_only: " + word + "}]\nvolumes: {d: }\n"
		if st, err := Load(Inline(file), "shop", nil); err == nil && !st.Services[0].Volumes[0].ReadOnly {
			t.Error(word, "is mounted writable")
		}
	}
}

func TestASecretIsNeverPartOfAVariableName(t *testing.T) {
	pw := Var{Name: "PW", Value: "hunter2hunter2", Secret: true}
	whole := Var{Name: "PAIR", Value: "TOKEN_hunter2=abcdefgh", Secret: true}
	for _, entry := range []string{"X_${PW}=longenough", "X_$PW=longenough", "${PW}", "${PAIR}", "${UNSET:-X_${PW}}=longenough"} {
		_, err := Load(Inline("services:\n  a:\n    image: nginx:1\n    environment: [\""+entry+"\"]\n"), "shop", []Var{pw, whole})
		if err == nil || !strings.Contains(err.Error(), "name") || strings.Contains(err.Error(), "hunter2") {
			t.Error(entry, err)
		}
	}
	for _, entry := range []string{"X=${PW}", "X=${UNSET:-a=${PW}}", "${UNSET:-X}=${PW}", "X=$$PW"} {
		if _, err := Load(Inline("services:\n  a:\n    image: nginx:1\n    environment: [\""+entry+"\"]\n"), "shop", []Var{pw}); err != nil {
			t.Error(entry, err)
		}
	}
}

func TestDifferentValuesNeverLookAlike(t *testing.T) {
	long := strings.Repeat("x", 500)
	for name, c := range map[string]struct{ key, p, f string }{
		"after the cut":     {sEnv + "A", "p\x00" + long + " --safe", "p\x00" + long + " --unsafe"},
		"where args end":    {sCommand, argvValue([]string{"a b"}), argvValue([]string{"a", "b"})},
		"a line break":      {sEnv + "A", "p\x00a\nb", "p\x00a b"},
		"long command tail": {sCommand, argvValue([]string{"run", long, "--safe"}), argvValue([]string{"run", long, "--unsafe"})},
		"one is the start":  {sEnv + "A", "p\x00" + long, "p\x00" + long + "y"},
	} {
		got := change(c.key, KindConflict, c.p, c.f, false)
		if got.App == got.File || len(got.App) > 300 {
			t.Errorf("%s: %q and %q", name, got.App, got.File)
		}
	}
}

// A suggested port is none of ServerDock's own, and none of a service the file leaves alone.
func TestSuggestedPortsAvoidWhatIsKnownToBeInUse(t *testing.T) {
	g := newRig(t)
	g.deps.ReservedPorts = []int{8443}
	g.must("services.create", map[string]any{"project": "shop", "name": "other", "image_ref": "nginx:1", "container_port": 80, "public_port": 8444})
	file := "services:\n  a:\n    image: nginx:1\n    ports: [\"8000:80\", \"443:443\"]\n"
	chk, err := Check(t.Context(), g.deps, actions.Call{Actor: admin()}, StackIn{Project: "shop", File: file})
	if err != nil || len(chk.Ports) != 1 || chk.Ports[0].Free != 8445 {
		t.Fatalf("%+v %v", chk.Ports, err)
	}
}

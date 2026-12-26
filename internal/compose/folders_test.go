package compose

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

const folderFile = `
services:
  web:
    image: nginx:1.27
    volumes: ["./data:/data"]
`

func webFile(mounts string) string {
	return "services:\n  web:\n    image: nginx:1.27\n    volumes: " + mounts + "\n"
}

// mountsOf are the app's volumes as "target=name".
func (g *rig) mountsOf(ref string) []string {
	g.t.Helper()
	out := []string{}
	for _, v := range g.get(ref).Volumes {
		w := v.Target + "=" + v.Name
		if v.ReadOnly {
			w += " ro"
		}
		out = append(out, w)
	}
	return out
}

func noteAt(out CheckOut, path string) string {
	var all []string
	for _, n := range out.Notes {
		if n.Path == path {
			all = append(all, n.Text)
		}
	}
	return strings.Join(all, " | ")
}

func question(out CheckOut, service, setting string) *Change {
	for _, s := range out.Services {
		for i, c := range s.Changes {
			if s.Service == "shop/"+service && c.Setting == setting {
				return &s.Changes[i]
			}
		}
	}
	return nil
}

func TestAFolderNeedsTheAnswer(t *testing.T) {
	g := newRig(t)
	in := stack(folderFile)
	chk := g.check(in)
	q := question(chk, "web", "volume:/data")
	if q == nil || q.Kind != KindConflict || !slices.Equal(q.Options, []string{UseEmpty}) || q.File != "data" || !strings.HasPrefix(q.Note, "A new volume. It starts with what the image has") || !strings.Contains(q.Note, "password files") {
		t.Fatalf("%+v", q)
	}
	// Without the answer nothing is made, also for a new project.
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "web volume:/data") {
		t.Fatal(err)
	}
	answer := []Choice{{Service: "web", Setting: "volume:/data", Use: UseEmpty}}
	in["choices"] = answer
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "check the file first") {
		t.Fatal("without the digest:", err)
	}
	in["digest"] = chk.Digest
	_, err := Apply(t.Context(), g.deps, actions.Call{Actor: admin()}, StackIn{Project: "shop", File: folderFile, Digest: chk.Digest, Choices: answer}, Origin{Source: SourceTemplate, Template: "x", Version: "1"})
	if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "a template") {
		t.Fatal("a template answered:", err)
	}
	for _, use := range []string{UseKeep, UseFile} {
		in["choices"] = []Choice{{Service: "web", Setting: "volume:/data", Use: use}}
		if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Fatal(use, err)
		}
	}
	var n int
	g.st.R.QueryRow(`SELECT count(*) FROM services`).Scan(&n)
	if n != 0 {
		t.Fatal("something was made")
	}
	in["choices"] = answer
	g.must("compose.deploy", in)
	equal(t, g.mountsOf("shop/web"), "/data=web-data")

	// The same file again asks nothing; a changed folder is said, and the volume stays.
	chk = g.check(stack(folderFile))
	equal(t, changes(chk))
	if note := noteAt(chk, "services.web.volumes[0]"); note != "the app keeps its own; the file's folder is not used" {
		t.Fatalf("%q", note)
	}
	other := stack(webFile(`["./other:/data:ro"]`))
	chk = g.check(other)
	equal(t, changes(chk))
	if note := noteAt(chk, "services.web.volumes[0]"); note != "the app keeps its volume; the new folder other is not used. The app's setting stays: it is writable" {
		t.Fatalf("%q", note)
	}
	if _, err := g.apply(other, UseFile); err != nil {
		t.Fatal(err)
	}
	equal(t, g.mountsOf("shop/web"), "/data=web-data")
}

// Removed on the service page stays removed; removed by the file and added again asks, and
// says that the kept data comes back.
func TestAFolderMountThatWentAway(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(stack(folderFile), UseFile); err != nil {
		t.Fatal(err)
	}
	g.must("services.set_volumes", map[string]any{"service": "shop/web", "volumes": []any{}})
	chk := g.check(stack(folderFile))
	equal(t, changes(chk), "web volume:/data keep")
	if note := noteAt(chk, "services.web.volumes[0]"); !strings.Contains(note, "it stays so") {
		t.Fatalf("%q", note)
	}

	g = newRig(t)
	if _, err := g.apply(stack(folderFile), UseFile); err != nil {
		t.Fatal(err)
	}
	if _, err := g.apply(stack("services:\n  web:\n    image: nginx:1.27\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	equal(t, g.mountsOf("shop/web"))
	q := question(g.check(stack(folderFile)), "web", "volume:/data")
	if q == nil || !strings.HasPrefix(q.Note, "The volume kept from before comes back, with its old data.") {
		t.Fatalf("%+v", q)
	}
}

// An adopted app and then its own file: what it has stays, whatever the file's mount looks
// like, and nothing is asked.
func TestWhatTheAppHasStays(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(stack("services:\n  web:\n    image: nginx:1.27\n    volumes: [\"a:/data\", \"b:/etc/app.conf\", \"c:/ro\"]\nvolumes:\n  a:\n  b:\n  c:\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	g.must("services.files_set", map[string]any{"service": "shop/web", "base_version": 0, "files": []any{map[string]any{"path": "/etc/caddy/Caddyfile", "content": "x", "secret": false}}})
	g.sql(`UPDATE compose_stacks SET applied = NULL`) // as after a reset: nothing of the file is known
	own := stack(webFile(`["./data:/data", "./app.conf:/etc/app.conf", "../up:/ro:ro", "./Caddyfile:/etc/caddy/Caddyfile:ro"]`))
	chk := g.check(own)
	equal(t, changes(chk))
	if note := noteAt(chk, "services.web.volumes[3]"); note != "a config file is mounted there: it stays, and the file's own copy is not used" {
		t.Fatalf("%q", note)
	}
	before := g.mountsOf("shop/web")
	if _, err := g.apply(own, UseFile); err != nil {
		t.Fatal(err)
	}
	equal(t, g.mountsOf("shop/web"), before...)

	// A second service with the folder the app has would look shared and would not be.
	in := stack(webFile(`["./data:/data"]`) + "  worker:\n    image: nginx:1.27\n    volumes: [\"./data:/data\"]\n")
	out := g.must("compose.check", in).(CheckOut)
	if out.OK || len(out.Problems) != 1 || out.Problems[0].Path != "services.worker.volumes[0]" || !strings.Contains(out.Problems[0].Reason, "also mounted in web at /data") {
		t.Fatalf("%+v", out.Problems)
	}
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatal(err)
	}
}

func TestFoldersThatAreNeverOffered(t *testing.T) {
	for _, c := range []struct{ mount, want string }{
		{"./:/app", "project folder itself"},
		{".:/app", "project folder itself"},
		{"..:/app", "outside the project"},
		{"./a/../../x:/app", "outside the project"},
		{"./data:/data:ro", "read-only folder"},
		{"./Caddyfile.json:/etc/caddy", "looks like a file"},
		{"./.htpasswd:/pw", "looks like a file"},
		{"./conf.d:/conf", "looks like a file"},
		{"./Caddyfile:/etc/x", "looks like a file"},
		{"./Dockerfile:/x", "looks like a file"},
		{"./Makefile:/x", "looks like a file"},
		{"./nginx:/etc/nginx/nginx.conf", "looks like a file"},
		{"./caddy:/etc/caddy/Caddyfile", "looks like a file"},
		{"./data:/data", ""},
		{"./a/b:/var/lib/b", ""},
	} {
		g := newRig(t)
		out := g.must("compose.check", stack(webFile(`["`+c.mount+`"]`))).(CheckOut)
		switch {
		case c.want == "" && !out.OK:
			t.Errorf("%s: %+v", c.mount, out.Problems)
		case c.want != "" && (out.OK || len(out.Problems) != 1 || !strings.Contains(out.Problems[0].Reason, c.want)):
			t.Errorf("%s: %v %+v", c.mount, out.OK, out.Problems)
		}
	}
	// Host paths stay refused by the reader itself, also after variables.
	refused(t, webFile(`["/srv/data:/data"]`), "services.web.volumes[0]", "host path")
	refused(t, webFile(`["~/data:/data"]`), "services.web.volumes[0]", "host path")
	refused(t, webFile(`["${HOME}/x:/data"]`), "services.web.volumes[0]", "", Var{Name: "HOME", Value: "/root"})
	for _, pair := range [][2]string{{"data:/a", "data:/b"}, {"data:/a", "data/in:/b"}} {
		g := newRig(t)
		out := g.must("compose.check", stack(webFile(`["./`+pair[0]+`", "./`+pair[1]+`"]`))).(CheckOut)
		if out.OK || len(out.Problems) != 2 || !strings.Contains(out.Problems[0].Reason, "belongs to one mount") {
			t.Errorf("%v: %+v", pair, out.Problems)
		}
	}
}

// Leaving a deleted service out needs no answer about its folders.
func TestAServiceLeftOutAsksNothingAboutItsFolders(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(stack(folderFile), UseFile); err != nil {
		t.Fatal(err)
	}
	g.sql(`DELETE FROM services WHERE name = 'web'`)
	in := stack(folderFile)
	chk := g.check(in)
	in["digest"], in["choices"] = chk.Digest, []Choice{{Service: "web", Setting: "service", Use: UseKeep}}
	g.must("compose.deploy", in)
	equal(t, changes(g.check(stack(folderFile))), "web service keep")
}

const oldVolume = `
services:
  web:
    image: nginx:1.27
    volumes: ["web-data:/old"]
volumes:
  web-data:
`

// The name a folder's volume gets may be the name of one the app has at another target: that
// one moves, with its data, and the question says so.
func TestAFolderTakesAVolumeFromAnotherTarget(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(stack(oldVolume), UseFile); err != nil {
		t.Fatal(err)
	}
	equal(t, g.mountsOf("shop/web"), "/old=web-data")
	q := question(g.check(stack(folderFile)), "web", "volume:/data")
	if q == nil || q.Note != "The volume web-data, now at /old, moves here with its data. Nothing from your folder is added. Settings and password files that are only in your folder will be missing, and the app may start with its defaults." {
		t.Fatalf("%+v", q)
	}
	if _, err := g.apply(stack(folderFile), UseEmpty); err != nil {
		t.Fatal(err)
	}
	equal(t, g.mountsOf("shop/web"), "/data=web-data")
}

// A volume is at one place. Where it stays at the other target, nothing can move it here.
func TestAFolderCannotTakeAVolumeThatStays(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(stack("services:\n  web:\n    image: nginx:1.27\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	g.must("services.set_volumes", map[string]any{"service": "shop/web", "volumes": []any{map[string]any{"kind": "volume", "name": "web-data", "target": "/old"}}})
	out := g.must("compose.check", stack(folderFile)).(CheckOut)
	if out.OK || len(out.Problems) != 1 || out.Problems[0].Path != "services.web.volumes[0]" || !strings.Contains(out.Problems[0].Reason, "web-data is mounted at /old and stays there") {
		t.Fatalf("%+v", out.Problems)
	}

	// Where the person chooses about the other target, both answers cannot be given.
	g.sql(`UPDATE compose_stacks SET applied = NULL`)
	chk := g.check(stack(folderFile))
	q := question(chk, "web", "volume:/data")
	if q == nil || !strings.HasPrefix(q.Note, "The volume web-data, now at /old, moves here with its data only if the file's side is taken for /old") {
		t.Fatalf("%+v", q)
	}
	in := stack(folderFile)
	in["digest"], in["choices"] = chk.Digest, []Choice{{Service: "web", Setting: "volume:/data", Use: UseEmpty}, {Service: "web", Setting: "volume:/old", Use: UseKeep}}
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "web-data cannot be at /data and at /old") {
		t.Fatal(err)
	}
	equal(t, g.mountsOf("shop/web"), "/old=web-data")
	in["choices"] = []Choice{{Service: "web", Setting: "volume:/data", Use: UseEmpty}, {Service: "web", Setting: "volume:/old", Use: UseFile}}
	g.must("compose.deploy", in)
	equal(t, g.mountsOf("shop/web"), "/data=web-data")
}

func TestAFolderAboveTheProjectIsShared(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(stack("services:\n  web:\n    image: nginx:1.27\n    volumes: [\"a:/up\"]\nvolumes:\n  a:\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	for _, above := range []string{"..", "../.."} {
		in := stack(webFile(`["`+above+`:/up"]`) + "  worker:\n    image: nginx:1.27\n    volumes: [\"./data:/data\"]\n")
		out := g.must("compose.check", in).(CheckOut)
		if out.OK || len(out.Problems) != 1 || out.Problems[0].Path != "services.worker.volumes[0]" || !strings.Contains(out.Problems[0].Reason, "also mounted in web at /up") {
			t.Fatalf("%s: %v %+v", above, out.OK, out.Problems)
		}
	}
	for _, c := range []struct{ mount, want string }{{"./htpasswd:/etc/nginx/x", "file"}, {"./x:/etc/passwd", "file"}, {"./crontab:/var/x", "file"}} {
		out := g.must("compose.check", map[string]any{"project": "other", "file": webFile(`["` + c.mount + `"]`)}).(CheckOut)
		if out.OK || !strings.Contains(out.Problems[0].Reason, "looks like a file") {
			t.Errorf("%s: %+v", c.mount, out.Problems)
		}
	}
}

// The answer is about one folder, and about the volume as it was seen: a change of either
// makes the check stale.
func TestTheDigestCoversTheFolderAndTheKeptVolume(t *testing.T) {
	g := newRig(t)
	in := stack(folderFile)
	in["digest"] = g.check(in).Digest
	in["choices"] = []Choice{{Service: "web", Setting: "volume:/data", Use: UseEmpty}}
	in["file"] = webFile(`["./other:/data"]`)
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "changed since the check") {
		t.Fatal(err)
	}

	if _, err := g.apply(stack("services:\n  web:\n    image: nginx:1.27\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	in = stack(folderFile)
	in["digest"] = g.check(in).Digest
	in["choices"] = []Choice{{Service: "web", Setting: "volume:/data", Use: UseEmpty}}
	// A volume of that name comes to be kept: the words that were read are no longer true.
	for _, vols := range [][]any{{map[string]any{"kind": "volume", "name": "web-data", "target": "/data"}}, {}} {
		g.must("services.set_volumes", map[string]any{"service": "shop/web", "volumes": vols})
	}
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "changed since the check") {
		t.Fatal(err)
	}
}

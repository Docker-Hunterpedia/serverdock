package compose

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func TestAnonymousVolumeNamesAreStableAndNeverMeet(t *testing.T) {
	load := func(body string) (*Stack, error) {
		return Load(Inline("services:\n  db:\n    image: redis:7\n    volumes: "+body), "shop", nil)
	}
	long := "/var/lib/postgresql/data/with/a/long/tail"
	for _, body := range []string{`["` + long + `"]`, `[{type: volume, target: ` + long + `}]`} {
		st, err := load(body)
		if err != nil {
			t.Fatal(err)
		}
		v := st.Services[0].Volumes[0]
		if v.Name != anonymousName("db", long) || policy.ValidateVolumeName(v.Name) != nil || len(st.Notes) == 0 {
			t.Fatal(v.Name, st.Notes)
		}
	}
	// Two long paths with one beginning stay apart.
	if a, b := anonymousName("db", long), anonymousName("db", long+"2"); a == b || a[:maxVolumeName-9] != b[:maxVolumeName-9] {
		t.Fatal(a, b)
	}
	for body, want := range map[string]string{
		`["/a/b", "/a-b"]`:                     "two volumes without a name",
		`["/data"]` + "\nvolumes: {db-data: }": "is a volume of the file",
		`["/data"]` + "\nvolumes: {db_data: }": "is a volume of the file",
	} {
		if _, err := load(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(body, err)
		}
	}
}

// A second apply of the same file finds the same volume and asks nothing.
func TestAnonymousVolumeIsTheSameAtTheSecondApply(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  db:\n    image: redis:7\n    volumes: [/data]\n"
	g.must("compose.deploy", stack(file))
	equal(t, changes(g.check(stack(file))))
	if v := g.get("shop/db").Volumes; len(v) != 1 || v[0].Name != "db-data" {
		t.Fatalf("%+v", v)
	}
}

func TestRestartRulesThatAreNoRules(t *testing.T) {
	for _, rule := range []string{"on-failure:", "on-failure:x", "on-failure:-1", "no:1", "never"} {
		if _, err := Load(Inline("services:\n  a:\n    image: nginx:1\n    restart: \""+rule+"\"\n"), "shop", nil); err == nil {
			t.Error(rule, "was accepted")
		}
	}
}

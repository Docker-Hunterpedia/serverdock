package localops

import "testing"

// The files as the pinned images write them.
func TestFileVersion(t *testing.T) {
	for _, c := range []struct{ engine, content, want string }{
		{"postgres", "18\n", "18"},
		{"mysql", `{"file_format":"1","upgrade_history":[{"date":"x","version":"8.4.6","maturity":"LTS","initialize":true}]}`, "8.4.6"},
		{"mysql", `{"upgrade_history":[{"version":"8.4.6"},{"version":"9.7.4"}]}`, "9.7.4"},
		{"mysql", `{}`, ""},
		{"redis", "REDIS0012\xfa\x09redis-ver\x057.4.5\xfa\x0aredis-bits\xc0@", "7.4.5"},
		{"redis", "REDIS0012\xfa\x09redis-ver\x7f7.4.5", ""},
		{"redis", "something else", ""},
		{"mongodb", "8", ""},
	} {
		if got := fileVersion(c.engine, []byte(c.content)); got != c.want {
			t.Errorf("%s %q: %q", c.engine, c.content, got)
		}
	}
}

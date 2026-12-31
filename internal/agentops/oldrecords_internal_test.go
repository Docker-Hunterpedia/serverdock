package agentops

import (
	"regexp"
	"strings"
	"testing"
)

// The SQL asks for named columns only: never everything, never a variable's value, a file's
// content or a database's password, and only columns that the version check looks at.
func TestTheRecordsSQLNamesWhatItReads(t *testing.T) {
	sql := recordsSQL() + checkSQL() + strings.Join(recordsHead, ";")
	if strings.Contains(sql, "*") {
		t.Error("the SQL holds *")
	}
	named := map[string]bool{}
	for _, cols := range usedColumns {
		for _, c := range strings.Fields(cols) {
			n, _, _ := strings.Cut(c, ":")
			named[n] = true
		}
	}
	for _, m := range regexp.MustCompile(`x\."(\w+)"`).FindAllStringSubmatch(recordsSQL(), -1) {
		if !named[m[1]] {
			t.Errorf("%s is read and not checked", m[1])
		}
	}
	for _, never := range []string{`"env"`, `"content"`, `"databasePassword"`, `"rootPassword"`, `"composeFile"`, `"buildArgs"`, `"buildSecrets"`, `"refreshToken"`, `"secretAccessKey"`, `"script"`} {
		if strings.Contains(sql, never) {
			t.Errorf("the SQL names %s", never)
		}
	}
	// The one password is the visitors' login, which becomes a hash in the agent.
	if n := strings.Count(sql, `x."password"`); n != 1 {
		t.Errorf("%d reads of a password", n)
	}
}

func TestAGitAddressLosesItsLogin(t *testing.T) {
	for in, want := range map[string]string{
		"https://u:invented@git.example.com/a/b.git?x=invented#f": "https://git.example.com/a/b.git",
		"git@git.example.com:a/b.git":                             "git@git.example.com:a/b.git",
		"acme/web":                                                "acme/web",
		"https://%zz":                                             "",
	} {
		if got := withoutLogin(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestOnlyAKnownSchemaIsRead(t *testing.T) {
	for _, body := range []string{"", "x", `{"migration":1798194426675,"columns":[]}`, `{"migration":1,"columns":null}`} {
		if _, ok := knownSchema([]byte(body)); ok {
			t.Errorf("%s: known", body)
		}
	}
}

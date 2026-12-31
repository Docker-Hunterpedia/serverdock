package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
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
		"oauth2:invented@git.example.com/a.git":                   "git.example.com/a.git",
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

func saidBy(err error) string {
	if oe := (*agent.OpError)(nil); errors.As(err, &oe) {
		return oe.Msg
	}
	return ""
}

// A list longer than the bound is refused, never cut: a login that was left out would be a
// lock that nobody sees.
func TestAListOfRecordsIsReadWholeOrNotAtAll(t *testing.T) {
	list := func(n int, one string) string { return "[" + strings.TrimSuffix(strings.Repeat(one+",", n), ",") + "]" }
	for key, one := range map[string]string{"apps": "{}", "redis": "{}", "domains": "{}", "mounts": "{}", "redirects": "{}", "ports": "{}",
		"logins": "{}", "schedules": "{}", "backups": "{}", "destinations": `"d"`, "registries": `"r"`} {
		_, err := decodeRecords(context.Background(), []byte(`{"`+key+`":`+list(recordsMaxRows+1, one)+`}`))
		if saidBy(err) != movein.RecordsTooLarge {
			t.Errorf("%s: %v", key, err)
		}
	}
	if _, err := decodeRecords(context.Background(), []byte(`{"domains":`+list(recordsMaxRows, "{}")+`}`)); err != nil {
		t.Error(err)
	}
	if n := strings.Count(recordsSQL(), "LIMIT 2001"); n != 16 {
		t.Errorf("%d lists ask for one row more than may be read", n)
	}
}

// Every text of the database is cleaned, and the name that ties a login to a host is
// cleaned the same way in both.
func TestEveryTextOfTheRecordsIsCleaned(t *testing.T) {
	const odd = "x\u202ey"
	o := func(keys ...string) string {
		var f []string
		for _, k := range keys {
			f = append(f, `"`+k+`":"`+odd+`"`)
		}
		return "[{" + strings.Join(f, ",") + "}]"
	}
	app := o("app_name", "kind", "engine", "name", "project", "environment", "source", "build_type", "repository", "branch", "dockerfile", "image", "database", "user")
	body := `{"cleanup":"` + odd + `","apps":` + app + `,"compose":` + app + `,"domains":` + o("app_name", "service", "host", "path", "certificate") +
		`,"mounts":` + o("app_name", "type", "volume", "folder", "target") + `,"redirects":` + o("app_name", "regex", "replacement") +
		`,"ports":` + o("app_name", "protocol") + `,"logins":` + o("app_name", "user", "password") + `,"schedules":` + o("app_name", "name", "cron", "kind") +
		`,"backups":` + o("app_name", "engine", "schedule") + `,"destinations":["` + odd + `"],"registries":["` + odd + `"]}`
	rec, err := decodeRecords(context.Background(), []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(rec)
	if strings.Contains(string(out), "\u202e") || rec.Cleanup != movein.Unknown {
		t.Errorf("%q", out)
	}
	_, hosts, _ := movein.Attach(movein.Report{}, rec)
	if len(hosts) != 1 || len(hosts[0].Locks) != 1 || hosts[0].Locks[0] != movein.LockBasicAuth {
		t.Errorf("the login is not a lock of the app's host: %+v", hosts)
	}
}

// Hashing is slow on purpose: it has an end, and it stops with its caller.
func TestHashingTheLoginsHasABound(t *testing.T) {
	was := hashLogin
	t.Cleanup(func() { hashLogin = was })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hashed, stopAt := 0, 0
	hashLogin = func(string) (string, error) {
		if hashed++; hashed == stopAt {
			cancel()
		}
		return "h", nil
	}
	var logins []string
	for i := range maxLoginHashes + 10 {
		logins = append(logins, fmt.Sprintf(`{"app_name":"a","user":"u%d","password":"invented"}`, i))
	}
	body := []byte(`{"logins":[` + strings.Join(logins, ",") + `]}`)
	rec, err := decodeRecords(ctx, body)
	if err != nil || hashed != maxLoginHashes || len(rec.Logins) != len(logins) || rec.Logins[len(logins)-1].Hash != "" || rec.Logins[0].Hash != "h" {
		t.Fatalf("%d hashed, %d logins, %v", hashed, len(rec.Logins), err)
	}
	hashed, stopAt = 0, 3
	if _, err := decodeRecords(ctx, body); saidBy(err) != movein.RecordsFailed || hashed != 3 {
		t.Errorf("after the end of the request: %d hashed, %v", hashed, err)
	}
}

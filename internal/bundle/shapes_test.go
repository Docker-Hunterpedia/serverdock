package bundle

import (
	"strings"
	"testing"
	"time"
)

// fake builds an obviously made-up token at run time, so secret scanners stay quiet.
func fake(prefix string, n int) string { return prefix + strings.Repeat("Fake0", n/5+1)[:n] }

func TestSecretShapesAreRedacted(t *testing.T) {
	up := func(prefix string) string { return prefix + strings.Repeat("Z7", 8) }
	jwt := fake("eyJ", 20) + "." + fake("eyJ", 30) + "." + fake("", 25)
	tokens := []string{
		up("AKIA"), up("ASIA"), up("ABIA"), up("ACCA"),
		fake("ghp_", 36), fake("gho_", 36), fake("ghu_", 36), fake("ghs_", 36), fake("ghr_", 36),
		fake("ghs_123456_"+jwt, 5), fake("github_pat_", 22) + "_" + fake("", 59),
		fake("glpat-", 20), fake("gldt-", 20), fake("glrt-", 20), fake("glptt-", 40),
		fake("xoxb-", 30), fake("xoxp-", 30), fake("xapp-1-", 30),
		fake("sk_"+"live_", 24), fake("rk_"+"live_", 24), fake("sk_"+"test_", 24), fake("whsec_", 32),
		jwt,
	}
	r := NewRedactor(nil)
	check := func(in, secret string) {
		t.Helper()
		got := r.Text(in)
		if strings.Contains(got, secret) || !strings.Contains(got, "[redacted]") {
			t.Errorf("%q -> %q", in, got)
		}
		if again := r.Text(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
	for _, tok := range tokens {
		check(tok, tok)
		check("using "+tok+" now", tok)
		check(`{"value":"`+tok+`"}`, tok)
		check("X-Api: "+tok, tok)
		check("first line\n"+tok+"\nlast line", tok)
	}
	v := "Zz9fakevalue"
	hook := "https://hooks." + "slack.com/services/T000FAKE/B000FAKE/" + v
	check(hook, v)
	for _, key := range []string{
		"pass", "pwd", "Pass", "DB_PASS", "db-pass", "smtp.pass", "MYSQL_PWD", "REDIS_PASS",
		"password", "DB_PASSWORD", "passwd", "passphrase", "secret", "client_secret", "token",
		"apikey", "API_KEY", "x-api-key", "SECRET_KEY", "AWS_SECRET_ACCESS_KEY", "private_key",
	} {
		check(key+"="+v, v)
		check(key+": "+v, v)
		check(`{"`+key+`":"`+v+`"}`, v)
		check(`{"`+key+`": "`+v+`"}`, v)
		check(key+"='"+v+"'", v)
		check("a\nexport "+key+"="+v+"\nb", v)
		check("GET /x?a=1&"+key+"="+v+"&b=2", v)
	}
	check(`{"PASS": "`+v+`"}`, v)
	check("PASS="+v, v)
	check("DB_PWD=/"+v, v)
	for _, in := range []string{
		"Cookie: session=" + v,
		"cookie: theme=dark; sid=" + v,
		"Set-Cookie: session=" + v + "; Path=/; HttpOnly",
		`set-cookie: __Host-s="` + v + `"; Secure`,
		`{"Cookie":"a=1; sid=` + v + `"}`,
		`{"Set-Cookie":["a=1","sid=` + v + `"]}`,
		`"cookie": "sid=\"` + v + `\""`,
		"map[Cookie:[sid=" + v + "]]",
		"> Cookie: a=1;sid=" + v + "\n> Accept: */*",
		"Cookie: auth=" + jwt,
	} {
		check(in, v[:6]+"")
		if strings.Contains(in, jwt) {
			check(in, jwt)
		}
	}
}

// Real shapes of build, test and log output, which must come through unchanged.
func TestOrdinaryOutputStaysReadable(t *testing.T) {
	sha := strings.Repeat("0a1b2c3d", 8)
	r := NewRedactor(nil)
	for _, in := range []string{
		// Go
		"=== RUN   TestLogin\n--- PASS: TestLogin (0.00s)\nPASS\nok  \texample.com/app\t0.012s",
		"PASS: TestLogin", "    --- PASS: TestAuth/wrong_pass (0.00s)", "XPASS: test_x", "PASS: test-pwd.sh",
		"go: downloading github.com/gorilla/securecookie v1.1.2",
		"go: downloading github.com/golang-jwt/jwt/v5 v5.2.1",
		"./auth/pass.go:12:5: undefined: hashPassword",
		"package example.com/app/pass: no Go files",
		"example.com/x v1.0.0 h1:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=",
		// npm
		"added 212 packages, and audited 213 packages in 4s",
		"npm warn deprecated cookie@0.4.0: please upgrade", "+ cookie-parser@1.4.6", `"cookie": "^0.6.0",`,
		"npm notice integrity: sha512-" + fake("", 60) + "==",
		"PASS src/login.test.js", "Tests:       3 passed, 3 total", "> app@1.0.0 build", "transforming (42) src/passport.js",
		// Docker
		"#1 [internal] load build definition from Dockerfile", "#2 2.411 " + sha[:40] + "\trefs/heads/main",
		"#5 [2/6] WORKDIR /app", "#6 0.210 PWD=/app", "PWD=$(pwd)", "OLDPWD=/var/www", `"PWD": "/app"`, "pwd: /srv/app",
		"#7 resolve docker.io/library/node:22-alpine@sha256:" + sha + " done",
		"#8 exporting manifest sha256:" + sha + " done", "#9 sha256:" + sha + " 3.15MB / 3.15MB 0.3s done",
		"#10 naming to docker.io/library/sd-app-12:v3 done", "pulling ghcr.io/example/high-pass:latest",
		"registry.example.com:5000/team/single-pass:1.2.3", "COPY --from=builder /out/app /app",
		// Maven
		"[INFO] --- maven-surefire-plugin:3.2.5:test (default-test) @ app ---",
		"[INFO] Tests run: 12, Failures: 0, Errors: 0, Skipped: 0",
		"[INFO] Downloaded from central: https://repo.maven.apache.org/maven2/org/passay/passay/1.6.4/passay-1.6.4.pom (9.8 kB at 80 kB/s)",
		"[INFO] BUILD SUCCESS",
		// Ordinary words and ids
		"bypass: true", "bypass=1", "bypass_cache=true", "compass=north", "surpass: 3", "first pass over the data",
		"cookie: true", "cookie banner: enabled", "secure cookies are on",
		"request 3f2b8c1e-9d4a-4e7b-a1c2-0f9e8d7c6b5a done", "commit " + sha[:40], "commit " + sha[:12],
		"container sd-12-web-3 sd-db-4 sd_net app-7 deploy 42 sdsrv_2",
		"ASIAN markets; AKIA prefix; task_test_runner_results ghost_writer_of_the_long_night_and_day_x",
		"run the disk_test_suite", "eyJ is how base64 JSON starts",
	} {
		if got := r.Text(in); got != in {
			t.Errorf("over-redacted: %q -> %q", in, got)
		}
	}
}

// A secret right after another word of its own shape, or glued to an escape, is still found,
// and text made to be slow ends quickly.
func TestShapesAtOddPlaces(t *testing.T) {
	r := NewRedactor(nil)
	jwt := fake("eyJ", 20) + "." + fake("eyJ", 30) + "." + fake("", 25)
	for _, c := range []struct{ in, secret string }{
		{`body\n` + jwt, jwt},
		{"eyJshort " + jwt, jwt},
		{"ACCA-" + "AKIA" + strings.Repeat("Z7", 8), "AKIA" + strings.Repeat("Z7", 8)},
		{"ünïcode İ DB_PASS=Zz9fakevalue", "Zz9fakevalue"},
		{"pwd=/app pass=Zz9fakevalue", "Zz9fakevalue"},
	} {
		if got := r.Text(c.in); strings.Contains(got, c.secret) {
			t.Errorf("%q -> %q", c.in, got)
		}
	}
	start := time.Now()
	for _, unit := range []string{"eyJ", "eyJ-", "eyJaaaaaaaaa.", "pwd=/", "pass-", "pass=x,", "cookie:", "cookie=a=", `cookie=a=\"`, "ghp_", "AKIA"} {
		r.Text(strings.Repeat(unit, (256<<10)/len(unit)))
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("hostile text took %s", d)
	}
}

// The spread-out forms: a secret that is not one of the known ones (security, 47-D A1).
func TestSpreadOutForms(t *testing.T) {
	r := NewRedactor(nil)
	const v = "Zz9fakevalue"
	for _, in := range []string{
		"{\n  \"name\": \"DB_PASSWORD\",\n  \"value\":\n    \"" + v + "\"\n}",
		"- name: API_TOKEN\n  value:\n    " + v,
		"Authorization:\nBearer\n" + v,
		"Authorization:\r\n  Basic \r\n\r\n  " + v,
		"password:\npassword:\n" + v,
		"DB_PASSWORD: password: " + v,
	} {
		got := r.Text(in)
		if strings.Contains(got, v) || !strings.Contains(got, "[redacted]") {
			t.Errorf("%q -> %q", in, got)
		}
		if again := r.Text(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
}

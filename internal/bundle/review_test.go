package bundle

import (
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Every input of the security review of plan 0047 step D1, kept so nobody has to find them
// again. F stands for the fake secret; hidden says it must not come through.
func TestReviewInputs(t *testing.T) {
	const f = "Zz9Qfakevalue"
	ghp := fake("ghp_", 36)
	r := NewRedactor(nil)
	hidden := []string{
		// 1: session cookies behind other patterns, and Go lists.
		"Cookie: __Host-sd_session=F",
		"Cookie: XSRF-TOKEN=a; laravel_session=F",
		"Cookie: token=a; sid=F",
		"map[Cookie:[a=1 sid=F]]",
		"map[Set-Cookie:[a=x; Path=/ sid=F]]",
		// 2: Authorization.
		"map[Authorization:[Bearer F]]",
		"Authorization: ApiKey F",
		`"Authorization":["Bearer F"]`,
		"Authorization:\n  Bearer F",
		// 3: text glued before a token.
		"\x1b[32m" + ghp, `\n` + ghp, "%3D" + ghp, "\x1b[32mpass=F", `\npass=F`, "%3Dpass=F", `\u0026pass=F`, `\nDB_PASS=F`,
		// 4: escaped JSON.
		`{\"password\":\"F\"}`, `{\"pass\":\"F\"}`, `{\\\"token\\\":\\\"F\\\"}`, `{\"Cookie\":\"a=F\"}`, `{\"Authorization\":\"Bearer F\"}`,
		// 7: other tokens.
		fake("sk-", 40), fake("sk-proj-", 40), fake("sk-ant-api03-", 40), fake("AIza", 35), fake("npm_", 36),
		fake("pypi-Ag", 50), fake("SG.", 22) + "." + fake("", 43), fake("GOCSPX-", 28), fake("dckr_pat_", 27), fake("hf_", 34),
		fake("xoxc-", 30), fake("xoxd-", 30),
		// Quoted values with spaces and commas.
		`password: "two F"`, `password='a,F'`, `{"secret":"a b;F"}`, `DB_PASS="x F"`, `password: "say \"hi\" F"`,
		// Unquoted headers are hidden to the end of the line.
		`Cookie: p={"a":"b"}; sid=F`, `Cookie: "a=1"; sid=F`,
		// Keys.
		"dbPass=F", "dbPwd: F", "SECRET_KEY_BASE=F", "ENCRYPTION_KEY=F", "ACCESS_KEY=F", "AccountKey=F;EndpointSuffix=x",
		"map[DB_PASS:F]", "map[pass:F]", `{"name":"DB_PASSWORD","value":"F"}`, `{\"name\":\"API_TOKEN\",\"value\":\"F\"}`,
		"- name: DB_PASSWORD\n  value: F", "token := F", "token:=F", `"secret" => "F"`, "DB_PASS=1234F", "pass: 12345F",
		// What the first patterns caught stays caught.
		"password:\n  F", "token =\n\"F\"", `password=")F"`,
		// URL passwords.
		"postgres://u:ab/F@db:5432/x", "redis://:ab@F@cache:6379", "mysql://u:a'F@db/x", "u:F@tcp(db:3306)/app", "dsn=root:a@F@unix(/run/x.sock)/app",
	}
	for _, c := range hidden {
		in := strings.ReplaceAll(c, "F", f)
		secret := f
		if i := strings.Index(c, "F"); i < 0 || !strings.Contains(c, "F") || strings.Contains(c, "Fake0") {
			secret = c
			if j := strings.Index(c, "Fake0"); j >= 0 {
				secret = c[j:]
			}
			in = c
		}
		got := r.Text(in)
		if strings.Contains(got, secret) {
			t.Errorf("leaks: %q -> %q", in, got)
		}
		if again := r.Text(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
	// Over-hiding.
	for _, in := range []string{
		"Pass: 5", "tests pass: 12", "tests pass: 12, fail: 0", "PASS=12 WARN=0", `"pass": true`, "pass=false", "(pass: 3)",
		"if pwd == nil {", "if pass == nil {", "if password == nil || token == x {", "PASS: TestToken",
		"BYPASS=1", "byPass", "OLDPWD=/var", "cookie: true", `"cookie": "^0.6.0",`, "enter password:", `{"msg":"enter password:","n":1}`,
		"https://registry.npmjs.org:443/@types/node/-/node-22.tgz", "http://localhost:3000/@vite/client", "http://[::1]:80/@x",
		"git+ssh://github.com:org/repo.git", "task-runner-with-a-very-long-name-indeed", "npm_config_user_agent", "hf_hub_download",
		"secretKeyRef:", `"POSTGRES_PASSWORD=" + d.Password, "POSTGRES_DB=" + d.DBName`, `{"a":"password="}`, "certificate -----BEGIN is text", "pypi-server-mirror-with-a-long-package-name",
	} {
		if got := r.Text(in); got != in {
			t.Errorf("over-redacted: %q -> %q", in, got)
		}
	}
	// A prefixed key is hidden whatever its value.
	for _, in := range []string{"DB_PASS=1234", "db_pass: true"} {
		if got := r.Text(in); !strings.Contains(got, placeholder) {
			t.Errorf("%q -> %q", in, got)
		}
	}
}

// The worst text for the redactor must stay linear. The time limit is wide on purpose: the
// half second per MB is measured by the benchmarks, not asserted on a shared machine.
func TestHostileTextIsLinear(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r := NewRedactor(nil)
	cost := func(unit string, size int) time.Duration {
		s := strings.Repeat(unit, size/len(unit))
		start := threadCPU(t)
		r.Text(s)
		return threadCPU(t) - start
	}
	for _, unit := range hostileUnits {
		// Four times the text takes about 4 times as long when the work is linear and 16
		// times when it is quadratic, on a slow machine and under the race detector too.
		small, large := cost(unit, 128<<10), cost(unit, 512<<10)
		if large > 100*time.Millisecond && large > 8*small {
			t.Errorf("%q: %s of CPU for 128 KB, %s for 512 KB", unit, small, large)
		}
		if large > 10*time.Second {
			t.Errorf("%q: %s of CPU for 512 KB", unit, large)
		}
	}
}

// threadCPU is the CPU time this thread has used: unlike the clock on the wall it does not
// grow when other programs keep the machine busy.
func threadCPU(t *testing.T) time.Duration {
	t.Helper()
	const rusageThread = 1 // RUSAGE_THREAD, Linux
	var u syscall.Rusage
	if err := syscall.Getrusage(rusageThread, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

var hostileUnits = []string{
	"eyJ", "eyJ-", "eyJaaaaaaaaa.", "pwd=/", "pass-", "pass=x,", "a-pass==", "cookie:", "cookie=a=", `cookie=a=\"`,
	"authorization:x ", `password="`, `password=\\\\`, "secret:\n", "name:", "ghp_", "AKIA", "sk-", "://a:", "a:@tcp(",
	"[1m", "api", "token=a ", "bearer ",
	"--a", "--a-", "--token ", "--token \"", "-u a:", " -u ", "_auth=", "DBPASS: ", "PASS: ", "PASS=", "://a@:", "client", "%3Dpass%3D",
	"curl -u a:b ", "basic password:", "bearer pass=\"x",
}

func BenchmarkRedactHostile(b *testing.B) {
	r := NewRedactor(nil)
	for _, unit := range hostileUnits {
		b.Run(unit, func(b *testing.B) {
			s := strings.Repeat(unit, (1<<20)/len(unit))
			b.SetBytes(int64(len(s)))
			for range b.N {
				r.Text(s)
			}
		})
	}
}

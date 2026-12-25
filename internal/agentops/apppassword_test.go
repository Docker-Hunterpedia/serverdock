package agentops

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// fakeUmami answers the two requests as Umami 3.5.1's source does. kill drops the Nth
// request without an answer: before it takes effect, or after (dieAfter).
type fakeUmami struct {
	mu        sync.Mutex
	password  string
	twoFactor bool
	requests  int
	kill      int
	dieAfter  bool
	override  func(path string, w http.ResponseWriter) bool
}

// The handler can still run when the client has given up, so the test reads and sets the
// fake's fields under its lock.
func (f *fakeUmami) state() (password string, requests int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.password, f.requests
}

func (f *fakeUmami) spare() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kill = 0
}

func (f *fakeUmami) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	dies := f.requests == f.kill
	if dies && !f.dieAfter {
		panic(http.ErrAbortHandler)
	}
	if f.override != nil && f.override(r.URL.Path, w) {
		return
	}
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	status, answer := http.StatusNotFound, any(map[string]any{})
	switch r.URL.Path {
	case "/api/auth/login":
		switch {
		case body["username"] != "admin" || body["password"] != f.password:
			status, answer = 401, map[string]any{"error": map[string]any{"code": "incorrect-username-password", "status": 401}}
		case f.twoFactor:
			status, answer = 200, map[string]any{"requiresTwoFactor": true, "partialToken": "p"}
		default:
			status, answer = 200, map[string]any{"token": "tok-" + f.password, "user": map[string]any{}}
		}
	case "/api/me/password":
		switch {
		case r.Header.Get("Authorization") != "Bearer tok-"+f.password:
			status = 401
		case body["currentPassword"] != f.password || len(body["newPassword"]) < 8:
			status = 400
		default:
			f.password = body["newPassword"]
			status = 200
		}
	}
	if dies {
		panic(http.ErrAbortHandler)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

func password(f *fakeUmami) string {
	p, _ := f.state()
	return p
}

const ourPassword = "0123456789abcdef0123456789abcdef"

func TestAppPasswordOfUmami(t *testing.T) {
	args := AppPasswordArgs{Target: "10.250.7.2:3000", Recipe: RecipeUmami, Password: ourPassword}
	run := func(t *testing.T, f *fakeUmami) AppPasswordResult {
		t.Helper()
		r, _ := healthRig(t, f)
		got, err := r.cl.AppPassword(ctx5(t), args)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Run("changed, and again", func(t *testing.T) {
		f := &fakeUmami{password: "umami"}
		for range 2 {
			if got := run(t, f); got.State != PasswordOurs || password(f) != ourPassword {
				t.Fatalf("%+v", got)
			}
		}
	})
	t.Run("killed at every request", func(t *testing.T) {
		for _, after := range []bool{false, true} {
			for kill := 1; ; kill++ {
				f := &fakeUmami{password: "umami", kill: kill, dieAfter: after}
				first := run(t, f)
				if _, requests := f.state(); requests < kill {
					break
				}
				if first.State == PasswordOurs {
					t.Errorf("request %d (after %v): proven with an answer missing", kill, after)
				}
				f.spare()
				if got := run(t, f); got.State != PasswordOurs || password(f) != ourPassword {
					t.Fatalf("request %d (after %v): the repeat says %+v", kill, after, got)
				}
			}
		}
	})
	text := func(status int, body string) func(string, http.ResponseWriter) bool {
		return func(_ string, w http.ResponseWriter) bool {
			if status == 302 {
				w.Header().Set("Location", "/elsewhere")
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return true
		}
	}
	for name, f := range map[string]*fakeUmami{
		"not found":       {override: text(404, `{}`)},
		"a limit":         {override: text(429, `{}`)},
		"an error":        {override: text(500, `{}`)},
		"a redirect":      {override: text(302, ``)},
		"another 401":     {override: text(401, `{"error":{"code":"unauthorized"}}`)},
		"a page":          {override: text(200, `<html>`)},
		"no token":        {override: text(200, `{}`)},
		"a second factor": {password: "umami", twoFactor: true},
		"the change is refused": {password: "umami", override: func(path string, w http.ResponseWriter) bool {
			return path == "/api/me/password" && text(403, `{}`)(path, w)
		}},
		"the change does nothing": {password: "umami", override: func(path string, w http.ResponseWriter) bool {
			return path == "/api/me/password" && text(200, `{}`)(path, w)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := run(t, f); got.State == PasswordOurs || got.Err == "" {
				t.Errorf("%+v", got)
			}
		})
	}
	t.Run("somebody else's password", func(t *testing.T) {
		if got := run(t, &fakeUmami{password: "another one"}); got.State != PasswordOther {
			t.Errorf("%+v", got)
		}
	})
	t.Run("only our own addresses", func(t *testing.T) {
		r, dialled := healthRig(t, &fakeUmami{password: "umami"})
		for _, target := range []string{"127.0.0.1:3000", "10.250.8.2:3000", "169.254.169.254:80", "localhost:3000"} {
			bad := args
			bad.Target = target
			if _, err := r.cl.AppPassword(ctx5(t), bad); !IsCode(err, agent.CodePolicy) && !IsCode(err, agent.CodeInvalid) {
				t.Error(target, err)
			}
		}
		for _, bad := range []AppPasswordArgs{{Target: args.Target, Recipe: "other", Password: ourPassword}, {Target: args.Target, Recipe: RecipeUmami, Password: "umami"}} {
			if _, err := r.cl.AppPassword(ctx5(t), bad); !IsCode(err, agent.CodeInvalid) {
				t.Error(err)
			}
		}
		if len(*dialled) != 0 {
			t.Error("dialled", *dialled)
		}
	})
}

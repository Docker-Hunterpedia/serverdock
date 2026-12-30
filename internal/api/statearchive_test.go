package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type oneState struct{ got []byte }

func (o *oneState) Check(_, id string) (int64, error) {
	if id != "the-id" {
		return 0, io.EOF
	}
	return 8, nil
}

func (o *oneState) Receive(_, _ string, body io.Reader) (err error) {
	o.got, err = io.ReadAll(body)
	return err
}

// Plan 0054: the upload of a state backup takes an administrator's session with its CSRF
// token, the id it was given, and no more than the announced size.
func TestTheStateArchiveRoute(t *testing.T) {
	f := newFixture(t, true)
	up := &oneState{}
	cfg := f.srv.cfg
	cfg.StateUploads = up
	srv := httptest.NewTLSServer(New(cfg).Handler())
	t.Cleanup(srv.Close)
	session := f.login()
	member := f.loginMember(f.addMember("write"))
	for _, c := range []struct {
		name, id, csrf, token string
		size, want            int
	}{
		{"a member", "the-id", CSRFToken(member), "", 8, http.StatusForbidden},
		{"no CSRF", "the-id", "", "", 8, http.StatusForbidden},
		{"an API token", "the-id", "", "Bearer " + f.tokens["admin"], 8, http.StatusBadRequest},
		{"another id", "other", CSRFToken(session), "", 8, http.StatusNotFound},
		{"too large", "the-id", CSRFToken(session), "", 9, http.StatusRequestEntityTooLarge},
		{"the file", "the-id", CSRFToken(session), "", 8, http.StatusOK},
	} {
		req, err := http.NewRequest("PUT", srv.URL+"/api/v1/state-archive/"+c.id, bytes.NewReader(make([]byte, c.size)))
		if err != nil {
			t.Fatal(err)
		}
		if c.token != "" {
			req.Header.Set("Authorization", c.token)
		} else {
			v := session
			if c.name == "a member" {
				v = member
			}
			req.AddCookie(&http.Cookie{Name: SessionCookie, Value: v})
			req.Header.Set("Origin", srv.URL)
			req.Header.Set(CSRFHeader, c.csrf)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(c.name, err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, res.StatusCode, body, c.want)
		}
	}
	if len(up.got) != 8 {
		t.Errorf("received %d bytes", len(up.got))
	}
}

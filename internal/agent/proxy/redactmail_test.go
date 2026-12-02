package proxy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// The ACME contact e-mail never reaches Caddy's log (security review L1): a field named
// email or contact, any e-mail address or mailto: URL in a message, a string or an error.
func TestRedactEncoderMasksTheACMEContact(t *testing.T) {
	e := &redactEncoder{}
	if err := e.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	const addr = "private.person@example.org"
	buf, err := e.EncodeEntry(zapcore.Entry{Message: "creating account for mailto:" + addr}, []zapcore.Field{
		zap.String("email", addr),
		zap.Strings("contact", []string{"mailto:" + addr}),
		zap.String("detail", "rejected "+addr),
		zap.Error(errors.New("invalid contact mailto:" + addr)),
		zap.Any("account", map[string]any{"email": addr, "note": addr}),
		zap.String("kept", "app.example.com"),
		zap.Strings("account_contact", []string{"mailto:" + addr}),
		zap.Strings("anything", []string{"x " + addr, "mailto:" + addr}),
		zap.ByteString("raw", []byte("contact mailto:"+addr)),
		zap.Any("problem", struct {
			Type   string `json:"type"`
			Detail string `json:"detail"`
		}{"urn:x", "invalid contact mailto:" + addr}),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "private.person") || strings.Contains(out, addr) {
		t.Errorf("the address reached the log: %s", out)
	}
	if !strings.HasPrefix(out, "{") || !strings.HasSuffix(strings.TrimSpace(out), "}") {
		t.Errorf("not a JSON line: %s", out)
	}
	var v map[string]any
	if err := json.Unmarshal(buf.Bytes(), &v); err != nil {
		t.Errorf("masking broke the JSON: %v\n%s", err, out)
	}
	if !strings.Contains(out, "app.example.com") {
		t.Errorf("ordinary text was lost: %s", out)
	}
}

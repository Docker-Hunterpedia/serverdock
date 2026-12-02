package proxy

import (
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
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "private.person") || strings.Contains(out, addr) {
		t.Errorf("the address reached the log: %s", out)
	}
	if !strings.Contains(out, "app.example.com") {
		t.Errorf("ordinary text was lost: %s", out)
	}
}

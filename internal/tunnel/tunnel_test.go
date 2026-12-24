package tunnel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func TestFiles(t *testing.T) {
	data := t.TempDir()
	c := dockerapi.New("/nonexistent")
	if New(nil, "i", data, nil) != nil || New(c, "", data, nil) != nil || New(c, "i", "", nil) != nil {
		t.Fatal("a runner without Docker, an instance or a data directory")
	}
	m := New(c, "0123456789abcdef", data, nil).(*Manager)
	w := &agentops.TunnelWanted{TunnelID: "6ff42ae2-765d-4adf-8112-31c55c1551ef", Account: "0123456789abcdef0123456789abcdef",
		Secret: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("s", 32)))}
	hash, err := m.writeFiles(w)
	if err != nil {
		t.Fatal(err)
	}
	config, _ := os.ReadFile(filepath.Join(data, "run", "tunnel", configFile))
	want := "tunnel: " + w.TunnelID + "\ncredentials-file: /etc/serverdock-tunnel/credentials.json\ningress:\n  - service: unix:/etc/serverdock-tunnel/origin.sock\n"
	if string(config) != want {
		t.Errorf("config:\n%s", config)
	}
	var creds map[string]string
	b, _ := os.ReadFile(filepath.Join(data, "run", "tunnel", credsFile))
	if err := json.Unmarshal(b, &creds); err != nil || creds["AccountTag"] != w.Account || creds["TunnelSecret"] != w.Secret || creds["TunnelID"] != w.TunnelID || len(creds) != 3 {
		t.Errorf("credentials: %s", b)
	}
	if strings.Contains(strings.Join(m.cmd, " "), w.Secret) {
		t.Error("the secret is an argument")
	}
	again, _ := m.writeFiles(w)
	other := *w
	other.Secret = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("t", 32)))
	changed, _ := m.writeFiles(&other)
	m.image = "cloudflare/cloudflared@sha256:" + strings.Repeat("0", 64)
	pinned, _ := m.writeFiles(&other)
	if again != hash || changed == hash || pinned == changed {
		t.Errorf("hashes: %s %s %s %s", hash, again, changed, pinned)
	}
	// A data directory too long for the socket is refused before anything is made.
	long := New(c, "0123456789abcdef", filepath.Join(data, strings.Repeat("d", 100)), nil)
	long.(*Manager).uid = 1000 // the test may run as root
	if err := long.Ensure(context.Background(), w); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("%v", err)
	}
}

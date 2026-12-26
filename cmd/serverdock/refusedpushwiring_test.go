package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A signed push to a held app, against the started server: the refusal is noted on the app.
func TestARefusedPushIsNotedByTheStartedServer(t *testing.T) {
	const id, secret = "0123456789abcdef01234567", "hook-secret-of-the-test"
	data := newData(t)
	// A first start makes the keys.
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t)})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(secretbox.KeyPath(data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal(webhook.ImageSecretAAD(id), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, restore_hold, created_at, updated_at)
			VALUES (1, 1, 'web', 'ghcr.io/acme/web:first', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.W.Exec(`INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES (?, 1, ?, 'x')`, id, sealed); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	addrs, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t)})
	commit := strings.Repeat("c", 40)
	body := `{"image":"ghcr.io/acme/web@sha256:` + strings.Repeat("a", 64) + `","commit":"` + commit + `"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, err := http.NewRequest("POST", "http://127.0.0.1/api/v1/hooks/"+id, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(webhook.HeaderTimestamp, ts)
	req.Header.Set(webhook.HeaderDelivery, "delivery-1")
	req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(secret), ts, "delivery-1", []byte(body)))
	resp, err := cpClient(addrs.Control).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %s", resp.StatusCode, answer)
	}
	if got := dbString(t, data, `SELECT ifnull(refused_push_commit, '-') || '/' || ifnull(refused_push_reason, '-') FROM services`); got != commit+"/held" {
		t.Fatalf("%q %s", got, answer)
	}
}

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestReadInstallID(t *testing.T) {
	if got := readInstallID(t.TempDir()); got != "" {
		t.Errorf("no database: %q", got)
	}
	data := newData(t)
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	id := strings.Repeat("0a", 16)
	for value, want := range map[string]string{id: id, "": "", "a label of somebody else": "", id + "0": "", strings.ToUpper(id): ""} {
		if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('install_id', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, value); err != nil {
			t.Fatal(err)
		}
		if got := readInstallID(data); got != want {
			t.Errorf("%q: %q", value, got)
		}
	}
}

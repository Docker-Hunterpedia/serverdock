package deploy

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Apps colour their output. The codes go before the redaction: one between a key and its
// value, or inside a value, must not hide it, and none of their letters reach the page.

const (
	colourSecret = "s3cret-value-1"
	splitSecret  = "s3cret-\x1b[36mvalue\x1b[0m-1"
)

func noColour(t *testing.T, what, got string) {
	t.Helper()
	if strings.Contains(got, "[36m") || strings.Contains(got, "[0m") || strings.Contains(got, "s3cret") || strings.Contains(got, "value") {
		t.Errorf("%s: %q", what, got)
	}
}

// cleanLogLine is what logs.live, logs.search and the request trace show a line with.
func TestLiveLineHasNoColourCodes(t *testing.T) {
	got := cleanLogLine(redact.New(colourSecret), "\x1b[36m2026-12-02T10:00:00Z\x1b[0m [\x1b[38;5;117mDB\x1b[0m] password "+splitSecret)
	noColour(t, "live", got)
	if !strings.HasPrefix(got, "2026-12-02T10:00:00Z [DB] password ") {
		t.Errorf("%q", got)
	}
}

func TestTaskOutputHasNoColourCodes(t *testing.T) {
	got, _ := taskOutput(agentops.TaskWaitResult{Output: "\x1b[36mDB\x1b[0m " + splitSecret + " done\n"}, taskSpec{Redact: redact.New(colourSecret)})
	noColour(t, "task", got)
	if !strings.HasPrefix(got, "DB ") || !strings.Contains(got, "done") {
		t.Errorf("%q", got)
	}
}

func TestDeployLogReadHasNoColourCodes(t *testing.T) {
	g := newLogRig(t)
	g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.New(colourSecret), nil }
	d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
	dir := filepath.Join(g.root, strconv.FormatInt(g.svc, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	read := func(text string) (string, bool) {
		t.Helper()
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		w.Write([]byte(text))
		w.Close()
		if err := os.WriteFile(filepath.Join(dir, strconv.FormatInt(d, 10)+".log.gz"), gz.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		got, cut, err := g.dl.ReadRedacted(context.Background(), g.svc, d)
		if err != nil {
			t.Fatal(err)
		}
		return got, cut
	}
	got, cut := read("\x1b[36mDB\x1b[0m " + splitSecret + " done\n")
	noColour(t, "deploy log", got)
	if cut || !strings.HasPrefix(got, "DB ") || !strings.Contains(got, "done") {
		t.Errorf("%q %v", got, cut)
	}
	// Longer than what is read, and shorter than the cap without the codes: still said to be
	// cut, and no start of the secret that the read cut in two is left.
	room := LogMaxBytes + 1 + redact.New(colourSecret).MaxLen()
	text := strings.Repeat("\x1b[0m", room/4-8)
	text += strings.Repeat(".", room-6-len(text)) + colourSecret + " tail"
	got, cut = read(text)
	if !cut || strings.Contains(got, "s3c") || strings.Contains(got, "[0m") {
		t.Errorf("%q %v", got, cut)
	}
	// The same without a single code: masking the secrets before the cut one shortens it too.
	text = strings.Repeat(colourSecret+"\n", room/(len(colourSecret)+1)-2)
	text += strings.Repeat(".", room-6-len(text)) + colourSecret + " tail"
	got, cut = read(text)
	if !cut || strings.Contains(got, "s3c") {
		t.Errorf("masked: %q %v", got[max(0, len(got)-80):], cut)
	}
}

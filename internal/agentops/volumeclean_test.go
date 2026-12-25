package agentops

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// hostileData is an agent that answers volume_out with one byte and whatever result it likes.
type hostileData struct {
	Caller
	result VolumeStreamResult
}

func (h hostileData) CallData(_ context.Context, _ string, _ any, read func(*bufio.Reader, func() (json.RawMessage, error)) error) error {
	var b bytes.Buffer
	w := NewFrameWriter(&b)
	_, _ = w.Write([]byte("x"))
	_ = w.Close()
	return read(bufio.NewReader(&b), func() (json.RawMessage, error) { return json.Marshal(h.result) })
}

// The names of changed files are stored and shown: they are cleaned here, whatever the agent did.
// A time the app was down that cannot be is refused.
func TestVolumeOutDoesNotTrustTheResult(t *testing.T) {
	args := VolumeOutArgs{Service: 7, Volume: "sd-01234567-s7-data", Live: true, MaxS: 60}
	drain := func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }
	res, err := NewClient(hostileData{result: VolumeStreamResult{Changed: 1, ChangedNames: []string{"x\x1b[31m\u202egnp.\n"}}}).VolumeOut(context.Background(), args, drain)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ChangedNames) != 1 || strings.ContainsAny(res.ChangedNames[0], "\x1b\n\u202e") {
		t.Errorf("names: %q", res.ChangedNames)
	}
	if _, err := NewClient(hostileData{result: VolumeStreamResult{HoldMS: 1 << 62}}).VolumeOut(context.Background(), args, drain); err == nil {
		t.Error("a hold of 2^62 ms was accepted")
	}
}

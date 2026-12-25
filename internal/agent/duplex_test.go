package agent

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// A duplex op that refuses without reading still gets its result to the hub, with what the hub
// had already sent drained.
func TestDuplexOpThatRefuses(t *testing.T) {
	ys := pipeAgent(t, Config{Mode: ModeLocal, Ops: map[string]Handler{OpExecTTY: func(context.Context, json.RawMessage, *Out) (any, error) {
		return nil, &OpError{Code: CodeConflict, Msg: "no shell"}
	}}})
	st, err := ys.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	req, err := MarshalRequest(OpExecTTY, struct{}{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(append(req, strings.Repeat("typed ahead ", 100)...)); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	got, err := io.ReadAll(st)
	if err != nil || !strings.Contains(string(got), "no shell") {
		t.Fatalf("%q %v", got, err)
	}
}

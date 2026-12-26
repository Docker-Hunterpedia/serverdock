package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

// A finished copy whose end the hub reads late, because it is still sending a part to the
// target, is not reported as failed.
func TestDataOpEndSurvivesABusyHub(t *testing.T) {
	const busy = 600 * time.Millisecond
	oldClose, oldResult := closeTimeout, resultTimeout
	closeTimeout, resultTimeout = 200*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { closeTimeout, resultTimeout = oldClose, oldResult }) // after the agent's end
	for name, left := range map[string]int{
		"the result fits the window, the close waits":     1000,
		"the result waits for the window behind the data": 10,
	} {
		t.Run(name, func(t *testing.T) {
			size := 256<<10 - left // yamux's window, which a hub that does not read never extends
			ys := pipeAgent(t, Config{Logs: blockingLogs{}, Mode: ModeEnrolled, Ops: map[string]Handler{
				OpVolumeOut: func(ctx context.Context, _ json.RawMessage, out *Out) (any, error) {
					w, release, err := out.Data(ctx)
					if err != nil {
						return nil, err
					}
					defer release()
					_, err = w.Write(make([]byte, size))
					return struct{}{}, err
				},
			}})
			st, err := ys.OpenStream()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			req, err := MarshalRequest(OpVolumeOut, struct{}{}, ProtocolVersion)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Write(req); err != nil {
				t.Fatal(err)
			}
			time.Sleep(busy)
			_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
			br := bufio.NewReader(st)
			if _, err := io.CopyN(io.Discard, br, int64(size)); err != nil {
				t.Fatalf("the data: %v", err)
			}
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("the result: %q %v", line, err)
			}
		})
	}
}

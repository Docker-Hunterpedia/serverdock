package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/yamux"
)

// proxy_apply has a larger request line than every other op. Nothing else a peer sends is read
// past MaxRequestLine, and an agent from before the larger limit says so in words the hub knows.

func bigArgs(n int) map[string]string { return map[string]string{"pad": strings.Repeat("x", n)} }

func TestRequestLineLimits(t *testing.T) {
	big := bigArgs(MaxRequestLine)
	line, err := MarshalRequest(OpProxyApply, big, 1)
	if err != nil {
		t.Fatalf("proxy_apply over 64 KiB: %v", err)
	}
	if _, err := ParseV1Request(line[:len(line)-1]); err != nil {
		t.Errorf("proxy_apply over 64 KiB is refused: %v", err)
	}
	if _, err := MarshalRequest(OpCertStatus, big, 1); err == nil {
		t.Error("another op over 64 KiB was built")
	}
	other := strings.Replace(string(line[:len(line)-1]), `"op":"proxy_apply"`, `"op":"cert_status"`, 1)
	if _, err := ParseV1Request([]byte(other)); err == nil || !strings.Contains(err.Error(), msgRequestTooLong) {
		t.Errorf("another op over 64 KiB: %v", err)
	}
	if _, err := MarshalRequest(OpProxyApply, bigArgs(MaxProxyApplyRequest), 1); err == nil {
		t.Error("proxy_apply over its own limit was built")
	}
}

// send gives one request line to an agent serving table and returns its result line, and how
// many bytes the agent had read when it answered.
func send(t *testing.T, table opTable, req []byte) (Line, int) {
	t.Helper()
	a, b := net.Pipe()
	hub, err := yamux.Client(a, YamuxConfig(0))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := yamux.Server(b, YamuxConfig(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close(); _ = srv.Close() })
	var seen atomic.Int64
	if e, ok := table[OpProxyApply]; ok {
		e.h = func(_ context.Context, raw json.RawMessage, _ *Out) (any, error) {
			seen.Store(int64(len(raw)))
			return struct{}{}, nil
		}
		table[OpProxyApply] = e
	}
	go func() {
		st, err := srv.AcceptStream()
		if err == nil {
			handleStream(context.Background(), st, Config{}, table, slog.New(slog.DiscardHandler))
		}
	}()
	st, err := hub.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(req); err != nil {
		t.Fatal(err)
	}
	raw, err := ReadLine(bufio.NewReader(st), DefaultMaxResult)
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := SpecFor(OpProxyApply)
	l, err := ParseAgentLine(raw, spec)
	if err != nil {
		t.Fatal(err)
	}
	return l, int(seen.Load())
}

func TestAgentReadsALargeProxyApplyAndAnOlderOneSaysWhy(t *testing.T) {
	req, err := MarshalRequest(OpProxyApply, bigArgs(200<<10), 1)
	if err != nil {
		t.Fatal(err)
	}
	table := func(limit int) opTable {
		spec, _ := SpecFor(OpProxyApply)
		spec.MaxRequest = limit
		return opTable{OpProxyApply: opEntry{spec: spec}}
	}
	if l, n := send(t, table(MaxProxyApplyRequest), req); l.OK == nil || !*l.OK || n < 200<<10 {
		t.Errorf("large proxy_apply: %+v, %d bytes reached the handler", l, n)
	}
	// An older agent's table has no larger limit for any op.
	l, _ := send(t, table(0), req)
	if l.Err == nil || !IsRequestTooLong(l.Err) {
		t.Errorf("an older agent answered %+v", l.Err)
	}
}

func TestOnlyALargeOpsOwnPrefixRaisesTheLimit(t *testing.T) {
	spec, _ := SpecFor(OpProxyApply)
	table := opTable{OpProxyApply: opEntry{spec: spec}}
	for start, want := range map[string]int{
		`{"v":1,"op":"proxy_apply","args":{`:  MaxProxyApplyRequest,
		`{"v":1,"op":"cert_status","args":{`:  MaxRequestLine,
		`{"v":1,"op":"proxy_apply_x","args":`: MaxRequestLine,
		`{"v":9,"op":"proxy_apply","args":{`:  MaxRequestLine,
		`{"op":"proxy_apply",`:                MaxRequestLine,
		`xxxxxxxx`:                            MaxRequestLine,
	} {
		if got := table.requestLimit([]byte(start)); got != want {
			t.Errorf("%s: %d, want %d", start, got, want)
		}
	}
	// A line that does not name such an op is given up at the common limit.
	br := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 4*MaxRequestLine)+"\n"), 4096)
	if _, err := readLine(br, MaxRequestLine, table.requestLimit); err != ErrLineTooLong {
		t.Errorf("%v", err)
	}
	if br.Buffered() > 4096 {
		t.Errorf("%d bytes held", br.Buffered())
	}
}

package netprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"testing"
	"time"
)

var here = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

func TestRun(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if r := Run(context.Background(), "127.0.0.1", port, time.Second, here); r.Result != Reached || r.Addr != "127.0.0.1" {
		t.Errorf("listening: %+v", r)
	}
	// An address outside the source's networks is never dialled, whatever answers there.
	elsewhere := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	if r := Run(context.Background(), "127.0.0.1", port, time.Second, elsewhere); r.Result != NotFound || r.Addr != "" {
		t.Errorf("outside: %+v", r)
	}
	l.Close()
	if r := Run(context.Background(), "127.0.0.1", port, time.Second, here); r.Result != Refused {
		t.Errorf("closed: %+v", r)
	}
	if r := Run(context.Background(), "nosuchname.invalid", port, 3*time.Second, here); r.Result != NotFound && r.Result != Timeout {
		t.Errorf("unknown name: %+v", r)
	}
}

func TestMainRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"db"}, {"db", "0"}, {"db", "65536"}, {"db", "x"}, {"db", "80"}, {"db", "80", "nonsense"}, {"db", "80", "0.0.0.0/0"}} {
		if Main(args, &bytes.Buffer{}) != 2 {
			t.Errorf("%v was accepted", args)
		}
	}
	var out bytes.Buffer
	var r Result
	if Main([]string{"127.0.0.1", "1", "127.0.0.0/8"}, &out) != 0 || json.Unmarshal(out.Bytes(), &r) != nil || r.Result == "" {
		t.Errorf("output %q", out.String())
	}
}

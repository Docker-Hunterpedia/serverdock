package guardops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

func TestNetdataPut(t *testing.T) {
	data := t.TempDir()
	h := (&server{data: data}).netdataOps()[agent.OpNetdataPut]
	call := func(args any) (netdata.PutResult, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > 64<<10 {
			t.Fatal("the request does not fit a request line", len(raw))
		}
		res, err := h(context.Background(), raw, nil)
		r, _ := res.(netdata.PutResult)
		return r, err
	}
	b := netdata.EncodeTor([]netip.Addr{netip.MustParseAddr("185.220.101.1")}, time.Now())
	sum := sha256.Sum256(b)
	a := netdata.PutArgs{Kind: "tor", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}
	if r, err := call(a); err != nil || r.Done || r.Have != 0 {
		t.Fatal(r, err)
	}
	a.Data = b
	if r, err := call(a); err != nil || !r.Done {
		t.Fatal(r, err)
	}
	got, err := netdata.Shared(netdata.Dir(data)).Lookup(netdata.Tor, netip.MustParseAddr("185.220.101.1"))
	if err != nil || !got.Listed {
		t.Fatal(got, err)
	}
	// A full piece fits one request line.
	if _, err := call(netdata.PutArgs{Kind: "country", SHA256: a.SHA256, Size: netdata.MaxCountryBytes, Offset: netdata.PieceBytes * 500, Data: make([]byte, netdata.PieceBytes)}); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]any{
		"unknown field": map[string]any{"kind": "tor", "path": "/etc/passwd"},
		"kind":          netdata.PutArgs{Kind: "../policy"},
		"not an object": []int{1},
	} {
		var oe *agent.OpError
		if _, err := call(args); !errors.As(err, &oe) || oe.Code != agent.CodeInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if (&server{}).netdataOps() != nil {
		t.Error("served without a data directory")
	}
}

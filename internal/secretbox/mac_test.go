package secretbox

import (
	"bytes"
	"testing"
)

func TestMACDependsOnTheKeyThePurposeAndTheData(t *testing.T) {
	box := func(k byte) *Box {
		b, err := New(bytes.Repeat([]byte{k}, keyLen))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	base := box(1).MAC("a", []byte("data"))
	if len(base) != 32 || !bytes.Equal(base, box(1).MAC("a", []byte("data"))) {
		t.Fatal("not stable")
	}
	for name, other := range map[string][]byte{
		"key": box(2).MAC("a", []byte("data")), "purpose": box(1).MAC("b", []byte("data")), "data": box(1).MAC("a", []byte("datb")),
	} {
		if bytes.Equal(base, other) {
			t.Errorf("the same with another %s", name)
		}
	}
}

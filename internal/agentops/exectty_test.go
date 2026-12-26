package agentops

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestTTYFrames(t *testing.T) {
	var b bytes.Buffer
	big := bytes.Repeat([]byte("x"), TTYMaxPayload)
	for _, p := range [][]byte{nil, []byte("ls\r"), big} {
		if err := WriteTTYFrame(&b, TTYData, p); err != nil {
			t.Fatal(err)
		}
	}
	buf := make([]byte, TTYMaxPayload)
	for _, want := range [][]byte{nil, []byte("ls\r"), big} {
		typ, p, err := ReadTTYFrame(&b, buf)
		if err != nil || typ != TTYData || !bytes.Equal(p, want) {
			t.Fatal(typ, len(p), err)
		}
	}
	if _, _, err := ReadTTYFrame(&b, buf); err != io.EOF {
		t.Error(err)
	}
	for name, err := range map[string]error{
		"a long payload":  WriteTTYFrame(&b, TTYData, append(big, 1)),
		"type 0":          WriteTTYFrame(&b, 0, nil),
		"type 8":          WriteTTYFrame(&b, 8, nil),
		"a long frame":    readFrame([]byte{TTYData, 0x40, 0x01}),
		"an unknown type": readFrame([]byte{9, 0, 0}),
	} {
		if !errors.Is(err, ErrTTYFrame) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := readFrame([]byte{TTYData, 0, 5, 'a'}); err != io.ErrUnexpectedEOF {
		t.Error("a cut frame:", err)
	}
}

func readFrame(b []byte) error {
	_, _, err := ReadTTYFrame(bytes.NewReader(b), make([]byte, TTYMaxPayload))
	return err
}

func TestTTYSize(t *testing.T) {
	s, err := ParseTTYSize(TTYSize{Cols: 80, Rows: 24}.Payload())
	if err != nil || s != (TTYSize{80, 24}) {
		t.Fatal(s, err)
	}
	for _, s := range []TTYSize{{1, 24}, {501, 24}, {80, 1}, {80, 201}, {0, 0}} {
		if _, err := ParseTTYSize(s.Payload()); err == nil {
			t.Errorf("%v is taken", s)
		}
	}
	if _, err := ParseTTYSize([]byte{0, 80}); err == nil {
		t.Error("a short payload is taken")
	}
}

// Whatever comes, the decoder returns frames of the known types and sizes or an error.
func FuzzReadTTYFrame(f *testing.F) {
	f.Add([]byte{TTYData, 0, 2, 'h', 'i', TTYEnd, 0, 0})
	f.Add([]byte{TTYResize, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, in []byte) {
		r, buf := bytes.NewReader(in), make([]byte, TTYMaxPayload)
		for {
			before := r.Len()
			typ, p, err := ReadTTYFrame(r, buf)
			if err != nil {
				return
			}
			if typ < TTYData || typ > TTYNotice || len(p) > TTYMaxPayload || before-r.Len() != 3+len(p) {
				t.Fatal(typ, len(p))
			}
		}
	})
}

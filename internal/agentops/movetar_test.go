package agentops

import (
	"archive/tar"
	"bytes"
	"errors"
	"testing"
)

// What is written again sums to what was read, and a cut stream is no end.
func TestRewriteTar(t *testing.T) {
	var in bytes.Buffer
	w := tar.NewWriter(&in)
	_ = w.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o750, Uid: 70})
	_ = w.WriteHeader(&tar.Header{Name: "./a", Typeflag: tar.TypeReg, Mode: 0o600, Size: 3})
	_, _ = w.Write([]byte("abc"))
	_ = w.WriteHeader(&tar.Header{Name: "./l", Typeflag: tar.TypeSymlink, Linkname: "a"})
	_ = w.Close()
	whole := in.Bytes()
	var out bytes.Buffer
	sum, err := RewriteTar(bytes.NewReader(whole), &out)
	if err != nil {
		t.Fatal(err)
	}
	again, err := SumTree(NewVolumeTar(&out, TarOptions{}))
	if err != nil || again != sum || sum.Entries != 3 || sum.Bytes != 3 {
		t.Fatalf("%+v %+v %v", sum, again, err)
	}
	if _, err := RewriteTar(bytes.NewReader(whole[:1024+100]), &bytes.Buffer{}); !errors.Is(err, ErrTarTruncated) {
		t.Fatalf("a cut stream: %v", err)
	}
}

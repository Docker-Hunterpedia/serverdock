package agentops

import (
	"archive/tar"
	"errors"
	"io"
)

// RewriteTar reads a volume's tar from r and writes it to w again, and answers its tree sum: a
// move (plan 0046) passes no byte of one server's stream to another that was not parsed here.
// A stream that just stops is an error, never an end.
func RewriteTar(r io.Reader, w io.Writer) (TreeSum, error) {
	vt := NewVolumeTar(r, TarOptions{})
	tw := tar.NewWriter(w)
	var t treeHasher
	for {
		h, err := vt.Next()
		if errors.Is(err, io.EOF) {
			return t.result(), tw.Close()
		}
		if err != nil {
			return t.out, err
		}
		out := *h
		out.Format = tar.FormatPAX
		if err := tw.WriteHeader(&out); err != nil {
			return t.out, err
		}
		if err := t.add(h, vt, tw); err != nil {
			return t.out, err
		}
	}
}

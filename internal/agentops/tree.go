package agentops

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
)

// What a volume holds, as one number (plan 0042): of every entry its name, kind, mode, owner,
// time, link target and contents. The order of the entries does not count, so a copy and the
// volume it was restored into compare equal.

// TreeSum is the sum over a volume's tar.
type TreeSum struct {
	Entries int64
	Bytes   int64 // of the files' contents
	SHA256  string
}

// treeHasher adds the entries of a volume's tar one by one.
type treeHasher struct {
	out     TreeSum
	sum     [sha256.Size]byte
	content hash.Hash
}

// add counts h, whose contents (of a regular file) are read from r and copied to w.
func (t *treeHasher) add(h *tar.Header, r io.Reader, w io.Writer) error {
	if t.content == nil {
		t.content = sha256.New()
	}
	t.content.Reset()
	if h.Typeflag == tar.TypeReg {
		n, err := io.Copy(io.MultiWriter(t.content, w), r)
		if err != nil {
			return err
		}
		t.out.Bytes += n
	}
	link := h.Linkname
	if h.Typeflag == tar.TypeLink {
		link = walkName(link)
	}
	var size int64
	if h.Typeflag == tar.TypeReg {
		size = h.Size
	}
	entry := sha256.Sum256(fmt.Appendf(nil, "%q %d %o %d %d %d %q %d %x", walkName(h.Name), h.Typeflag, h.Mode&0o7777, h.Uid, h.Gid, h.ModTime.Unix(), link, size, t.content.Sum(nil)))
	// Added, not XORed: two equal entries must not cancel out.
	carry := 0
	for i := len(t.sum) - 1; i >= 0; i-- {
		carry += int(t.sum[i]) + int(entry[i])
		t.sum[i], carry = byte(carry), carry>>8
	}
	t.out.Entries++
	return nil
}

func (t *treeHasher) result() TreeSum {
	t.out.SHA256 = hex.EncodeToString(t.sum[:])
	return t.out
}

// SumTree reads vt to its end mark.
func SumTree(vt *VolumeTar) (TreeSum, error) {
	var t treeHasher
	for {
		h, err := vt.Next()
		if errors.Is(err, io.EOF) {
			return t.result(), nil
		}
		if err == nil {
			err = t.add(h, vt, io.Discard)
		}
		if err != nil {
			return t.out, err
		}
	}
}

// IsDataDir reports whether a version of the engine keeps its data at target.
func IsDataDir(engine, target string) bool {
	for _, d := range dataDirs[engine] {
		if d == target {
			return true
		}
	}
	return false
}

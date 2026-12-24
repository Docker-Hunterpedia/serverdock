package agentops

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

// SumTree reads vt to its end mark.
func SumTree(vt *VolumeTar) (TreeSum, error) {
	var out TreeSum
	var sum [sha256.Size]byte
	content := sha256.New()
	for {
		h, err := vt.Next()
		if errors.Is(err, io.EOF) {
			out.SHA256 = hex.EncodeToString(sum[:])
			return out, nil
		}
		if err != nil {
			return out, err
		}
		content.Reset()
		if h.Typeflag == tar.TypeReg {
			n, err := io.Copy(content, vt)
			if err != nil {
				return out, err
			}
			out.Bytes += n
		}
		link := h.Linkname
		if h.Typeflag == tar.TypeLink {
			link = walkName(link)
		}
		var size int64
		if h.Typeflag == tar.TypeReg {
			size = h.Size
		}
		entry := sha256.Sum256(fmt.Appendf(nil, "%q %d %o %d %d %d %q %d %x", walkName(h.Name), h.Typeflag, h.Mode&0o7777, h.Uid, h.Gid, h.ModTime.Unix(), link, size, content.Sum(nil)))
		// Added, not XORed: two equal entries must not cancel out.
		carry := 0
		for i := len(sum) - 1; i >= 0; i-- {
			carry += int(sum[i]) + int(entry[i])
			sum[i], carry = byte(carry), carry>>8
		}
		out.Entries++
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

package gitrefs

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" //nolint:gosec // Git's object names
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func objectName(data []byte) string {
	h := sha1.New() //nolint:gosec // Git's object names
	fmt.Fprintf(h, "commit %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// testPack is a pack that says it holds count objects, with one object of the kind.
func testPack(count int, kind byte, data []byte) []byte {
	p := []byte("PACK")
	p = binary.BigEndian.AppendUint32(p, 2)
	p = binary.BigEndian.AppendUint32(p, uint32(count))
	n := len(data)
	c := kind<<4 | byte(n&15)
	for n >>= 4; n > 0; n >>= 7 {
		p = append(p, c|0x80)
		c = byte(n & 0x7f)
	}
	p = append(p, c)
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(data)
	w.Close()
	return append(append(p, z.Bytes()...), make([]byte, sha1.Size)...)
}

func fetchAnswer(pack []byte) []byte {
	var b bytes.Buffer
	pkt(&b, "shallow-info\n")
	pkt(&b, "shallow "+strings.Repeat("a", 40)+"\n")
	b.WriteString("0001")
	pkt(&b, "packfile\n")
	pkt(&b, "\x02counting\n")
	half := len(pack) / 2
	pkt(&b, "\x01"+string(pack[:half]))
	pkt(&b, "\x01"+string(pack[half:]))
	b.WriteString("0000")
	return b.Bytes()
}

func TestMessageReadsExactlyTheOneCommit(t *testing.T) {
	commit := []byte("tree " + strings.Repeat("0", 40) + "\ngpgsig -----BEGIN\n \n -----END\n\nfix it [skip ci]\n\nbody\n")
	name := objectName(commit)
	big := []byte("tree x\n\n" + strings.Repeat("a", maxCommit))
	good := fetchAnswer(testPack(1, 1, commit))
	withError := func() []byte {
		var b bytes.Buffer
		pkt(&b, "packfile\n")
		pkt(&b, "\x03fatal: MARKER\n")
		b.WriteString("0000")
		return b.Bytes()
	}()
	for label, c := range map[string]struct {
		answer []byte
		asked  string
		status int
		want   error
	}{
		"the commit":          {answer: good, asked: name},
		"another name":        {answer: good, asked: strings.Repeat("a", 40), want: ErrBadAnswer},
		"two objects":         {answer: fetchAnswer(testPack(2, 1, commit)), asked: name, want: ErrBadAnswer},
		"a tag":               {answer: fetchAnswer(testPack(1, 4, commit)), asked: name, want: ErrBadAnswer},
		"too large":           {answer: fetchAnswer(testPack(1, 1, big)), asked: objectName(big), want: ErrBadAnswer},
		"cut":                 {answer: good[:len(good)-20], asked: name, want: ErrBadAnswer},
		"no end mark":         {answer: good[:len(good)-4], asked: name, want: ErrBadAnswer},
		"an error channel":    {answer: withError, asked: name, want: ErrBadAnswer},
		"an ERR line":         {answer: []byte("0018ERR MARKER no filter0000"), asked: name, want: ErrBadAnswer},
		"no pack":             {answer: []byte("0000"), asked: name, want: ErrBadAnswer},
		"a redirect":          {status: http.StatusFound, asked: name, want: ErrMoved},
		"a refused token":     {status: http.StatusUnauthorized, asked: name, want: ErrRefused},
		"not a commit id":     {answer: good, asked: "main", want: ErrBadAnswer},
		"bytes after the one": {answer: fetchAnswer(append(testPack(1, 1, commit), 'x')), asked: name, want: ErrBadAnswer},
	} {
		var request []byte
		hc := host(t, func(w http.ResponseWriter, r *http.Request) {
			request, _ = io.ReadAll(r.Body)
			if c.status != 0 {
				w.Header().Set("Location", "https://elsewhere.example/MARKER")
				w.WriteHeader(c.status)
				return
			}
			w.Write(c.answer)
		})
		got, err := Message(context.Background(), hc, repo(t, "https://git.example.com/acme/app"), "u", "TOKEN", c.asked)
		if !errors.Is(err, c.want) || c.want == nil && got != "fix it [skip ci]\n\nbody\n" {
			t.Errorf("%s: %q, %v", label, got, err)
		}
		if err != nil && (strings.Contains(err.Error(), "MARKER") || strings.Contains(err.Error(), "TOKEN")) {
			t.Errorf("%s: %v", label, err)
		}
		if label == "the commit" && !(bytes.Contains(request, []byte("filter tree:0\n")) && bytes.Contains(request, []byte("deepen 1\n"))) {
			t.Errorf("request: %q", request)
		}
	}
}

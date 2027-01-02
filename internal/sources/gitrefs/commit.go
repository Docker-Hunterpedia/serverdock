package gitrefs

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" //nolint:gosec // Git names its objects with it; the name is what is checked
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// maxCommit bounds one commit, also while it is unpacked.
const maxCommit = 64 << 10

// Message asks for one commit of repo and returns its message: "fetch" with depth 1 and
// without its files (filter tree:0), so the answer is that commit object alone. Anything
// else than that one object, with the name asked for, is ErrBadAnswer: also a host that
// knows no filter. Addresses, token and redirects are as for Refs.
func Message(ctx context.Context, hc *http.Client, repo build.Repo, user, token, commit string) (string, error) {
	if build.ValidCommit(commit) != nil {
		return "", ErrBadAnswer
	}
	var body bytes.Buffer
	pkt(&body, "command=fetch\n")
	body.WriteString("0001")
	for _, line := range []string{"no-progress", "want " + commit, "deepen 1", "filter tree:0", "done"} {
		pkt(&body, line+"\n")
	}
	body.WriteString("0000")
	fetch, saved := repo.FetchURL(), strings.TrimSuffix(repo.URL, "/")
	data, err := uploadPack(ctx, hc, fetch, user, token, body.Bytes())
	if saved != fetch && (errors.Is(err, ErrNotFound) || errors.Is(err, ErrMoved)) {
		data, err = uploadPack(ctx, hc, saved, user, token, body.Bytes())
	}
	if err != nil {
		return "", err
	}
	pack, err := packData(data)
	if err != nil {
		return "", err
	}
	object, err := oneCommit(pack, commit)
	if err != nil {
		return "", err
	}
	// The headers end at the first empty line; what belongs to one is indented.
	_, message, _ := bytes.Cut(object, []byte("\n\n"))
	return string(message), nil
}

// packData takes the pack out of a fetch answer: the lines of the "packfile" section,
// each with the channel it is on. The end mark must be there.
func packData(data []byte) ([]byte, error) {
	var pack []byte
	inPack := false
	for {
		if len(data) < 4 {
			return nil, ErrBadAnswer
		}
		n, err := strconv.ParseUint(string(data[:4]), 16, 16)
		if err != nil {
			return nil, ErrBadAnswer
		}
		switch {
		case n == 0:
			return pack, nil
		case n == 1: // between two sections
			data = data[4:]
			continue
		case n < 4 || int(n) > len(data):
			return nil, ErrBadAnswer
		}
		line := data[4:n]
		data = data[n:]
		switch {
		case bytes.HasPrefix(line, []byte("ERR ")):
			return nil, ErrBadAnswer
		case !inPack:
			inPack = string(line) == "packfile\n"
		case len(line) == 0:
			return nil, ErrBadAnswer
		case line[0] == 1:
			pack = append(pack, line[1:]...)
		case line[0] != 2: // 2 is progress; 3 is an error
			return nil, ErrBadAnswer
		}
	}
}

// oneCommit reads a pack that holds exactly the commit named: one plain object of at most
// maxCommit, whose hash is its name.
func oneCommit(pack []byte, commit string) ([]byte, error) {
	const header, trailer, typeCommit = 12, sha1.Size, 1
	if len(pack) < header+trailer+1 || string(pack[:4]) != "PACK" || binary.BigEndian.Uint32(pack[8:12]) != 1 {
		return nil, ErrBadAnswer
	}
	rest := pack[header : len(pack)-trailer]
	c := rest[0]
	kind, size, shift := c>>4&7, uint64(c&15), 4
	rest = rest[1:]
	for c&0x80 != 0 {
		if len(rest) == 0 || shift > 24 {
			return nil, ErrBadAnswer
		}
		c, rest = rest[0], rest[1:]
		size |= uint64(c&0x7f) << shift
		shift += 7
	}
	if kind != typeCommit || size > maxCommit {
		return nil, ErrBadAnswer
	}
	packed := bytes.NewReader(rest)
	z, err := zlib.NewReader(packed)
	if err != nil {
		return nil, ErrBadAnswer
	}
	object, err := io.ReadAll(io.LimitReader(z, maxCommit+1))
	// Nothing may follow the object: that would be a second one.
	if err != nil || uint64(len(object)) != size || packed.Len() != 0 {
		return nil, ErrBadAnswer
	}
	h := sha1.New() //nolint:gosec // see the import
	_, _ = io.WriteString(h, "commit "+strconv.Itoa(len(object))+"\x00")
	_, _ = h.Write(object)
	if hex.EncodeToString(h.Sum(nil)) != commit {
		return nil, ErrBadAnswer
	}
	return object, nil
}

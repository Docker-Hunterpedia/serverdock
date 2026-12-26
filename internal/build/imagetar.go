package build

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The image tar buildctl writes is untrusted: a build that took over buildkitd could
// write any archive, and Docker's image load tags whatever names the archive's
// manifest.json (RepoTags) and index.json (name annotations) carry. relay copies
// the archive entry by entry into Docker's load and refuses, before the archive ends
// (so before Docker acts on it), anything but the one layout BuildKit writes: the files
// below, each once, for one image with the build's own tag. The three metadata files do not
// go on as they came: relay writes its own from what it checked. Docker resolves the whole
// path of an entry ("x/../manifest.json" is manifest.json, a link is followed), so a
// name that is only close to one of these is refused, not compared.
//
// Docker takes what an archive names but does not carry from its own store, which holds
// every app's images: a layer it has under that digest, and, when the config claims the ID
// of a layer it has unpacked, those files instead of the carried ones. So every blob is
// hashed as it passes (on the panel a layer is also unpacked, ADR 0044), and before the
// archive ends everything the manifests and the config name must have been in it.

const (
	// maxMeta bounds manifest.json, index.json and oci-layout.
	maxMeta = 1 << 20
	// maxEntries bounds the archive's entries. Docker allows 127 layers an image.
	maxEntries = 4096
	// maxDocs bounds the JSON blobs (manifest and config) kept for the check.
	maxDocs = 4 << 20
	// maxZstdWindow bounds the memory of unpacking a zstd layer. 8 MiB is what RFC 8878
	// asks every decoder to support, the most BuildKit's encoder uses at any level, and what
	// zstd itself uses up to level 19; only --long and --ultra go beyond.
	maxZstdWindow = 8 << 20
	// maxLayers is what Docker allows an image.
	maxLayers = 127
	// drainMax bounds what may follow the tar's end mark.
	drainMax = 1 << 20
	// copyBuffer is read at a time from the archive, so Docker gets large writes.
	copyBuffer = 64 << 10
)

// refusedError is a check that the archive did not pass.
type refusedError string

func (e refusedError) Error() string { return string(e) }

const (
	errForeignName = refusedError("the image archive names an image other than this build's")
	errArchive     = refusedError("the image archive has an entry that BuildKit does not write")
	errBlob        = refusedError("the image archive holds a blob that is not what its name says")
	errMissing     = refusedError("the image archive names a layer or blob that it does not hold itself, so Docker would have taken another image's")
	errLayer       = refusedError("the image archive's config says a layer holds other files than the layer carries")
	errWindow      = refusedError("the image archive has a layer compressed with a zstd window over 8 MiB (zstd --long or --ultra), which ServerDock does not unpack; use a base image compressed without them, or in gzip")
	errManifest    = refusedError("the image archive's manifests do not describe one image the same way")
	errMetaSize    = refusedError("the image archive's metadata is too large")
	errNoManifest  = refusedError("the image archive has no manifest")
	errTooLarge    = refusedError("the image needs more room than there is on the server's disk")
	errLabel       = refusedError("the image archive's image carries a serverdock.* label, which ServerDock reserves")
	errPlatform    = refusedError("the image archive's image is not for this server's processor")
	errTrailing    = refusedError("the image archive goes on after its end")
)

// unpacker opens the unpacked form of a compressed blob, told by its first bytes. A nil
// reader with no error is a blob that is not compressed.
type unpacker func(first []byte, r io.Reader) (io.ReadCloser, error)

var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// compressed tells gzip and zstd by a blob's first bytes, as Docker does it.
func compressed(first []byte) (isGzip, isZstd bool) {
	isGzip = len(first) >= 2 && first[0] == 0x1f && first[1] == 0x8b
	// The second form is a skippable frame, which zstd:chunked layers carry.
	isZstd = len(first) == 4 && (bytes.Equal(first, zstdMagic) || first[0]&0xf0 == 0x50 && bytes.Equal(first[1:], []byte{0x2a, 0x4d, 0x18}))
	return isGzip, isZstd
}

// UnpackLayer is the panel's unpacker. Nothing an agent runs refers to it, so the slim
// agent's program does not carry the zstd decoder (ADR 0044).
func UnpackLayer(first []byte, r io.Reader) (io.ReadCloser, error) {
	switch isGzip, isZstd := compressed(first); {
	case isGzip:
		zr, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		return zr, nil
	case isZstd:
		zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(maxZstdWindow))
		if err != nil {
			return nil, err
		}
		return zr.IOReadCloser(), nil
	}
	return nil, nil
}

// isBlob reports whether name is blobs/sha256/ and 64 lower-case hex characters.
func isBlob(name string) bool {
	d, ok := strings.CutPrefix(name, "blobs/sha256/")
	return ok && len(d) == 64 && strings.Trim(d, "0123456789abcdef") == ""
}

// relayOptions is what relay holds the archive against.
type relayOptions struct {
	Tag  string
	Arch string
	// Unpack is nil on an agent: compressed layers are then not compared with their diff_id.
	Unpack unpacker
	// MaxUnpacked bounds the unpacked bytes of all layers; asked once, at the first blob.
	MaxUnpacked func() int64
}

// digests are the two ids Docker may give the image: the manifest's digest (the containerd
// store) and the config's (the older one).
type digests struct{ manifest, config string }

// relay reads a tar from src and writes the same blobs to dst, then its own three metadata
// files. It returns an error (and the caller breaks the load) on a malformed archive, a
// foreign name, or anything named that the archive does not carry. It reads src to its end
// before the metadata goes on, so a source that fails late never leaves a whole image. ctx
// ends the unpacking of a layer, which reads little and can go on for long.
func relay(ctx context.Context, dst io.Writer, src io.Reader, o relayOptions) (digests, error) {
	tr := tar.NewReader(src)
	tw := tar.NewWriter(dst)
	seen := map[string]bool{}
	if o.MaxUnpacked == nil {
		return digests{}, errors.New("build: a relay needs a limit on the unpacked bytes")
	}
	got := carried{o: o, left: -1, unpacked: map[string]string{}, sizes: map[string]int64{}, docs: map[string][]byte{}, cost: map[string]int64{}}
	var meta []metaFile
	var none digests
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, tar.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF) {
			return none, errArchive
		}
		if err != nil {
			return none, err
		}
		if seen[h.Name] || len(seen) == maxEntries || sparse(h) {
			return none, errArchive
		}
		seen[h.Name] = true
		// Only these fields go on: no links, no extended headers.
		out := &tar.Header{Typeflag: h.Typeflag, Name: h.Name, Mode: h.Mode & 0o777, Size: h.Size, ModTime: h.ModTime}
		switch name := h.Name; {
		case h.Typeflag == tar.TypeDir && (name == "blobs/" || name == "blobs/sha256/"):
			out.Size = 0
			if err := tw.WriteHeader(out); err != nil {
				return none, err
			}
		case h.Typeflag == tar.TypeReg && (name == "manifest.json" || name == "index.json" || name == "oci-layout"):
			if h.Size > maxMeta {
				return none, errMetaSize
			}
			body, err := io.ReadAll(io.LimitReader(tr, maxMeta+1))
			if err != nil {
				return none, err
			}
			if err := checkNames(name, body, o.Tag); err != nil {
				return none, err
			}
			meta = append(meta, metaFile{name, body})
		case h.Typeflag == tar.TypeReg && isBlob(name):
			if err := tw.WriteHeader(out); err != nil {
				return none, err
			}
			if err := got.blob(ctx, tw, tr, strings.TrimPrefix(name, "blobs/sha256/"), h.Size); err != nil {
				return none, err
			}
		default:
			return none, errArchive
		}
	}
	// Docker reads one or the other, depending on its image store: both must be there.
	if !seen["manifest.json"] || !seen["index.json"] {
		return none, errNoManifest
	}
	image, err := got.check(meta)
	if err != nil {
		return none, err
	}
	switch n, err := io.CopyN(io.Discard, src, drainMax+1); {
	case n > drainMax:
		return none, errTrailing
	case !errors.Is(err, io.EOF):
		return none, err
	}
	for _, m := range image.metadata(o.Tag) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: m.name, Mode: 0o644, Size: int64(len(m.body))}); err != nil {
			return none, err
		}
		if _, err := tw.Write(m.body); err != nil {
			return none, err
		}
	}
	return digests{image.manifest.Digest, image.config}, tw.Close()
}

type metaFile struct {
	name string
	body []byte
}

// carried is what the archive's blobs turned out to be.
type carried struct {
	o        relayOptions
	left     int64             // unpacked bytes still allowed; -1: not asked yet
	unpacked map[string]string // a blob's digest: the digest of what it unpacks to; "" not looked at
	sizes    map[string]int64  // a blob's digest: its length
	docs     map[string][]byte // the JSON blobs
	docBytes int
	cost     map[string]int64 // a blob's digest: what unpacking it took of the limit
	room     int64            // the limit as it was first asked
}

// blob copies one blob to w and records it.
func (c *carried) blob(ctx context.Context, w *tar.Writer, r io.Reader, digest string, size int64) (err error) {
	// Docker keeps the blobs beside what they unpack to: both count.
	if err := c.take(size); err != nil {
		return err
	}
	before := c.left
	defer func() { c.cost[digest] = before - c.left }()
	sum := sha256.New()
	in := bufio.NewReaderSize(io.TeeReader(r, io.MultiWriter(w, sum)), copyBuffer)
	first, _ := in.Peek(4) // a short blob gives fewer; a read error comes again below
	isGzip, isZstd := compressed(first)
	var inner hash.Hash // of the unpacked bytes of a compressed blob
	var doc *bytes.Buffer
	whole := false
	switch {
	case (isGzip || isZstd) && c.o.Unpack != nil:
		inner = sha256.New()
		if err := c.unpack(ctx, inner, first, in, &whole); err != nil {
			return err
		}
	case !isGzip && !isZstd && len(first) > 0 && first[0] == '{' && size <= maxMeta && c.docBytes+int(size) <= maxDocs:
		doc = &bytes.Buffer{}
	case !isGzip && !isZstd:
		// An uncompressed layer is on the disk a second time, unpacked.
		if err := c.files(ctx, in, io.Discard); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The rest, or all of it. A failed copy to Docker shows in Flush.
	rest := io.Discard
	if doc != nil {
		rest = doc
		defer func() {
			// A tar may begin like a JSON document: it is counted as a layer too.
			if err == nil {
				err = c.files(ctx, bytes.NewReader(doc.Bytes()), io.Discard)
			}
		}()
	}
	if _, err := io.Copy(rest, in); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != digest {
		return errBlob
	}
	c.sizes[digest] = size
	switch {
	case !isGzip && !isZstd:
		c.unpacked[digest] = "sha256:" + digest
	case inner == nil:
		c.unpacked[digest] = "" // the agent's side does not unpack
	case whole:
		c.unpacked[digest] = "sha256:" + hex.EncodeToString(inner.Sum(nil))
	default:
		c.unpacked[digest] = "-" // matches no diff ID
	}
	if doc != nil {
		c.docs[digest], c.docBytes = doc.Bytes(), c.docBytes+doc.Len()
	}
	return nil
}

// take counts n unpacked bytes against the limit.
func (c *carried) take(n int64) error {
	if c.left < 0 {
		c.left = max(c.o.MaxUnpacked(), 0)
		c.room = c.left
	}
	if n > c.left {
		return fmt.Errorf("%w: %.1f GB were free for it above the margin a load keeps", errTooLarge, float64(c.room)/(1<<30))
	}
	c.left -= n
	return nil
}

// unpack hashes a compressed blob's unpacked form; whole is set when it unpacked to its end.
func (c *carried) unpack(ctx context.Context, into io.Writer, first []byte, in io.Reader, whole *bool) error {
	zr, err := c.o.Unpack(first, in)
	if errors.Is(err, zstd.ErrWindowSizeExceeded) {
		return errWindow
	}
	if err != nil || zr == nil {
		return nil // not whole: it matches no diff ID
	}
	defer func() { _ = zr.Close() }()
	switch err := c.files(ctx, zr, into); {
	case err == nil:
		*whole = true
	case errors.Is(err, zstd.ErrWindowSizeExceeded):
		return errWindow
	case errors.Is(err, errTooLarge), ctx.Err() != nil:
		return err
	}
	return nil
}

// files reads a layer to its end into w and counts what it takes on a disk: its bytes, a
// block for each entry, and a sparse file at its full length, since Docker writes the holes.
func (c *carried) files(ctx context.Context, r io.Reader, w io.Writer) error {
	n := &counted{ctx: ctx, r: r, c: c}
	in := io.TeeReader(n, w)
	tr := tar.NewReader(in)
	for {
		h, err := tr.Next()
		if err != nil {
			break // the end, or no tar: Docker refuses that
		}
		size := int64(4 << 10)
		if sparse(h) || h.Typeflag == tar.TypeGNUSparse {
			size = max(size, h.Size)
		}
		if err := c.take(size); err != nil {
			return err
		}
	}
	_, err := io.Copy(io.Discard, in)
	return err
}

// counted counts the bytes read of a layer. Its first error stays, so that a tar reader that
// gave up cannot be read on past the limit.
type counted struct {
	ctx context.Context
	r   io.Reader
	c   *carried
	err error
}

func (r *counted) Read(p []byte) (int, error) {
	if r.err == nil {
		r.err = r.ctx.Err()
	}
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.r.Read(p)
	if terr := r.c.take(int64(n)); terr != nil {
		r.err = terr
		return 0, terr
	}
	r.err = err
	return n, err
}

type descriptor struct {
	MediaType string   `json:"mediaType"`
	Digest    string   `json:"digest"`
	Size      int64    `json:"size"`
	URLs      []string `json:"urls,omitempty"`
}

const (
	typeIndex       = "application/vnd.oci.image.index.v1+json"
	typeManifest    = "application/vnd.oci.image.manifest.v1+json"
	typeDockerImage = "application/vnd.docker.distribution.manifest.v2+json"
)

// layerType reports one of the six layer types an image may have here. Foreign,
// non-distributable and encrypted layers are others.
func layerType(t string) bool {
	switch t {
	case "application/vnd.oci.image.layer.v1.tar", "application/vnd.oci.image.layer.v1.tar+gzip",
		"application/vnd.oci.image.layer.v1.tar+zstd", "application/vnd.docker.image.rootfs.diff.tar",
		"application/vnd.docker.image.rootfs.diff.tar.gzip", "application/vnd.docker.image.rootfs.diff.tar.zstd":
		return true
	}
	return false
}

// checked is the one image an archive describes.
type checked struct {
	manifest descriptor
	config   string
	layers   []descriptor
}

// stated reports a descriptor of a blob the archive carries, with its true size and no
// other place to take it from.
func (c *carried) stated(d descriptor) error {
	name, sha := strings.CutPrefix(d.Digest, "sha256:")
	size, have := c.sizes[name]
	switch {
	case !sha || !have:
		return errMissing
	case d.Size != size || d.URLs != nil:
		return errManifest
	}
	return nil
}

// check follows both ways Docker reads the archive (index.json with the containerd store,
// manifest.json with the older one) to one manifest, one config and the same layers, all of
// them carried, and every layer what the config says it is.
func (c *carried) check(meta []metaFile) (checked, error) {
	var index struct {
		Manifests []descriptor `json:"manifests"`
	}
	var list []struct {
		Config string   `json:"Config"`
		Layers []string `json:"Layers"`
	}
	var none checked
	for _, m := range meta {
		var into any
		switch m.name {
		case "index.json":
			into = &index
		case "manifest.json":
			into = &list
		default:
			continue
		}
		if err := json.Unmarshal(m.body, into); err != nil {
			return none, errManifest
		}
	}
	if len(index.Manifests) != 1 || len(list) != 1 {
		return none, errManifest
	}
	top := index.Manifests[0]
	// An index in the manifest's place would name further images.
	if top.MediaType != typeManifest && top.MediaType != typeDockerImage {
		return none, errManifest
	}
	body, ok := c.doc(top.Digest)
	if !ok {
		return none, errMissing
	}
	if err := c.stated(top); err != nil {
		return none, err
	}
	var man struct {
		Manifests []descriptor `json:"manifests"`
		Config    descriptor   `json:"config"`
		Layers    []descriptor `json:"layers"`
	}
	if err := json.Unmarshal(body, &man); err != nil || man.Manifests != nil || len(man.Layers) > maxLayers {
		return none, errManifest
	}
	switch man.Config.MediaType {
	case "application/vnd.oci.image.config.v1+json", "application/vnd.docker.container.image.v1+json":
	default:
		return none, errManifest
	}
	config, ok := c.doc(man.Config.Digest)
	if !ok {
		return none, errMissing
	}
	if err := c.stated(man.Config); err != nil {
		return none, err
	}
	var image struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Config       struct {
			Labels map[string]json.RawMessage `json:"Labels"`
		} `json:"config"`
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(config, &image); err != nil {
		return none, errManifest
	}
	for k := range image.Config.Labels {
		if policy.IsReservedImageLabelKey(k) {
			return none, errLabel
		}
	}
	if image.OS != "linux" || image.Architecture != c.o.Arch {
		return none, errPlatform
	}
	if list[0].Config != blobPath(man.Config.Digest) || len(list[0].Layers) != len(man.Layers) || len(image.RootFS.DiffIDs) != len(man.Layers) {
		return none, errManifest
	}
	named := map[string]bool{}
	for i, l := range man.Layers {
		// Docker unpacks a layer each time it is named.
		if named[l.Digest] {
			if err := c.take(c.cost[strings.TrimPrefix(l.Digest, "sha256:")]); err != nil {
				return none, err
			}
		}
		named[l.Digest] = true
		if !layerType(l.MediaType) {
			return none, errManifest
		}
		if err := c.stated(l); err != nil {
			return none, err
		}
		if list[0].Layers[i] != blobPath(l.Digest) {
			return none, errManifest
		}
		if unpacked := c.unpacked[strings.TrimPrefix(l.Digest, "sha256:")]; unpacked != "" && image.RootFS.DiffIDs[i] != unpacked {
			return none, errLayer
		}
	}
	return checked{top, man.Config.Digest, man.Layers}, nil
}

func blobPath(digest string) string { return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") }

// metadata writes index.json, manifest.json and oci-layout anew, from checked values only.
func (i checked) metadata(tag string) []metaFile {
	layers := make([]string, len(i.layers))
	for n, l := range i.layers {
		layers[n] = blobPath(l.Digest)
	}
	manifest := i.manifest
	index, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": typeIndex, "manifests": []any{map[string]any{
		"mediaType": manifest.MediaType, "digest": manifest.Digest, "size": manifest.Size,
		"annotations": map[string]string{"io.containerd.image.name": tag, "org.opencontainers.image.ref.name": tag[strings.LastIndex(tag, ":")+1:]},
	}}})
	list, _ := json.Marshal([]any{map[string]any{"Config": blobPath(i.config), "RepoTags": []string{tag}, "Layers": layers}})
	return []metaFile{{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {"index.json", index}, {"manifest.json", list}}
}

// doc is the carried JSON blob of a digest.
func (c *carried) doc(digest string) ([]byte, bool) {
	d, sha := strings.CutPrefix(digest, "sha256:")
	body, ok := c.docs[d]
	return body, sha && ok
}

// sparse reports a sparse file: a few bytes of archive could unpack to any size.
func sparse(h *tar.Header) bool {
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false // the old GNU form has a type of its own, which relay refuses
}

// refOK accepts an org.opencontainers.image.ref.name: the tag alone, as BuildKit writes it, or
// the whole name. Every other name must be tag itself: "docker.io/"+tag would be another image,
// since the tag's host has a dot.
func refOK(v, tag string) bool { return v == tag || v == tag[strings.LastIndex(tag, ":")+1:] }

// checkNames requires a metadata file to describe exactly one image, with the build's tag.
func checkNames(file string, body []byte, tag string) error {
	switch file {
	case "manifest.json":
		var m []struct {
			RepoTags []string `json:"RepoTags"`
		}
		if err := json.Unmarshal(body, &m); err != nil {
			return refusedError("the image archive's manifest.json cannot be read")
		}
		if len(m) != 1 || len(m[0].RepoTags) != 1 || m[0].RepoTags[0] != tag {
			return errForeignName
		}
	case "index.json":
		var ix struct {
			Annotations map[string]string `json:"annotations"`
			Manifests   []struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"manifests"`
		}
		if err := json.Unmarshal(body, &ix); err != nil {
			return refusedError("the image archive's index.json cannot be read")
		}
		const imageName, refName = "io.containerd.image.name", "org.opencontainers.image.ref.name"
		if len(ix.Manifests) != 1 || ix.Manifests[0].Annotations[imageName] != tag {
			return errForeignName
		}
		for _, a := range []map[string]string{ix.Annotations, ix.Manifests[0].Annotations} {
			if v, ok := a[imageName]; ok && v != tag {
				return errForeignName
			}
			if v, ok := a[refName]; ok && !refOK(v, tag) {
				return errForeignName
			}
		}
	}
	return nil
}

// loadedOK requires the load to report the build's tag, once, and nothing else.
func loadedOK(names []string, tag string) bool { return len(names) == 1 && names[0] == tag }

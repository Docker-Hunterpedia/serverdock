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
	"hash"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// The image tar buildctl writes is untrusted: a build that took over buildkitd could
// write any archive, and Docker's image load tags whatever names the archive's
// manifest.json (RepoTags) and index.json (name annotations) carry. relayImage copies
// the archive entry by entry into Docker's load and refuses, before the archive ends
// (so before Docker acts on it), anything but the one layout BuildKit writes: the files
// below, each once, for one image with the build's own tag. Docker resolves the whole
// path of an entry ("x/../manifest.json" is manifest.json, a link is followed), so a
// name that is only close to one of these is refused, not compared.
//
// Docker takes what an archive names but does not carry from its own store, which holds
// every app's images: a layer it has under that digest, and, when the config claims the ID
// of a layer it has unpacked, those files instead of the carried ones. So every blob is
// hashed as it passes (a layer also unpacked), and before the archive ends everything the
// manifests and the config name must have been in it.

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
)

var (
	errForeignName = errors.New("the image archive names an image other than this build's")
	errArchive     = errors.New("the image archive has an entry that BuildKit does not write")
	errBlob        = errors.New("the image archive holds a blob that is not what its name says")
	errMissing     = errors.New("the image archive names a layer or blob that it does not hold itself, so Docker would have taken another image's")
	errLayer       = errors.New("the image archive's config says a layer holds other files than the layer carries")
	errWindow      = errors.New("the image archive has a layer compressed with a zstd window over 8 MiB (zstd --long or --ultra), which ServerDock does not unpack; use a base image compressed without them, or in gzip")
	errManifest    = errors.New("the image archive's manifests do not describe one image the same way")
)

// isBlob reports whether name is blobs/sha256/ and 64 lower-case hex characters.
func isBlob(name string) bool {
	d, ok := strings.CutPrefix(name, "blobs/sha256/")
	return ok && len(d) == 64 && strings.Trim(d, "0123456789abcdef") == ""
}

// relayImage reads a tar from src and writes the same entries to dst, the three metadata
// files last. It returns an error (and the caller breaks the load) on a malformed archive,
// a foreign name, or anything named that the archive does not carry. ctx ends the unpacking
// of a layer, which reads little and can go on for long.
func relayImage(ctx context.Context, dst io.Writer, src io.Reader, tag string) error {
	tr := tar.NewReader(src)
	tw := tar.NewWriter(dst)
	seen := map[string]bool{}
	got := carried{unpacked: map[string]string{}, docs: map[string][]byte{}}
	var meta []metaFile
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if seen[h.Name] || len(seen) == maxEntries || sparse(h) {
			return errArchive
		}
		seen[h.Name] = true
		// Only these fields go on: no links, no extended headers.
		out := &tar.Header{Typeflag: h.Typeflag, Name: h.Name, Mode: h.Mode & 0o777, Size: h.Size, ModTime: h.ModTime}
		switch name := h.Name; {
		case h.Typeflag == tar.TypeDir && (name == "blobs/" || name == "blobs/sha256/"):
			out.Size = 0
			if err := tw.WriteHeader(out); err != nil {
				return err
			}
		case h.Typeflag == tar.TypeReg && (name == "manifest.json" || name == "index.json" || name == "oci-layout"):
			if h.Size > maxMeta {
				return errors.New("the image archive's metadata is too large")
			}
			body, err := io.ReadAll(io.LimitReader(tr, maxMeta+1))
			if err != nil {
				return err
			}
			if err := checkNames(name, body, tag); err != nil {
				return err
			}
			meta = append(meta, metaFile{out, body})
		case h.Typeflag == tar.TypeReg && isBlob(name):
			if err := tw.WriteHeader(out); err != nil {
				return err
			}
			if err := got.blob(ctx, tw, tr, strings.TrimPrefix(name, "blobs/sha256/"), h.Size); err != nil {
				return err
			}
		default:
			return errArchive
		}
	}
	// Docker reads one or the other, depending on its image store: both must be there.
	if !seen["manifest.json"] || !seen["index.json"] {
		return errors.New("the image archive has no manifest")
	}
	if err := got.check(meta); err != nil {
		return err
	}
	for _, m := range meta {
		if err := tw.WriteHeader(m.header); err != nil {
			return err
		}
		if _, err := tw.Write(m.body); err != nil {
			return err
		}
	}
	return tw.Close()
}

type metaFile struct {
	header *tar.Header
	body   []byte
}

// carried is what the archive's blobs turned out to be.
type carried struct {
	unpacked map[string]string // a blob's digest: the digest of what it unpacks to
	docs     map[string][]byte // the JSON blobs
	docBytes int
}

var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// blob copies one blob to w and records it. A layer's compression is read from its first
// bytes, as Docker does it.
func (c *carried) blob(ctx context.Context, w *tar.Writer, r io.Reader, digest string, size int64) error {
	sum := sha256.New()
	in := bufio.NewReader(io.TeeReader(r, io.MultiWriter(w, sum)))
	first, _ := in.Peek(4) // a short blob gives fewer; a read error comes again below
	var inner hash.Hash    // of the unpacked bytes of a compressed blob
	var doc *bytes.Buffer
	var unpack io.Reader
	switch {
	case len(first) >= 2 && first[0] == 0x1f && first[1] == 0x8b:
		inner = sha256.New()
		if zr, err := gzip.NewReader(in); err == nil {
			unpack = zr
		}
	// The second form is a skippable frame, which zstd:chunked layers carry.
	case len(first) == 4 && (bytes.Equal(first, zstdMagic) || first[0]&0xf0 == 0x50 && bytes.Equal(first[1:], []byte{0x2a, 0x4d, 0x18})):
		inner = sha256.New()
		zr, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(maxZstdWindow))
		if err != nil {
			return err
		}
		defer zr.Close()
		unpack = zr
	case len(first) > 0 && first[0] == '{' && size <= maxMeta && c.docBytes+int(size) <= maxDocs:
		doc = &bytes.Buffer{}
	}
	whole := false
	if unpack != nil {
		_, err := io.Copy(inner, ctxReader{ctx, unpack})
		whole = err == nil
		if errors.Is(err, zstd.ErrWindowSizeExceeded) {
			return errWindow
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The rest, or all of it. A failed copy to Docker shows in Flush.
	rest := io.Discard
	if doc != nil {
		rest = doc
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
	switch {
	case inner == nil:
		c.unpacked[digest] = "sha256:" + digest
	case whole:
		c.unpacked[digest] = "sha256:" + hex.EncodeToString(inner.Sum(nil))
	default:
		c.unpacked[digest] = "" // matches no diff ID
	}
	if doc != nil {
		c.docs[digest], c.docBytes = doc.Bytes(), c.docBytes+doc.Len()
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
}

// check follows both ways Docker reads the archive (index.json with the containerd store,
// manifest.json with the older one) to one manifest, one config and the same layers, all of
// them carried, and every layer what the config says it is.
func (c *carried) check(meta []metaFile) error {
	var index struct {
		Manifests []descriptor `json:"manifests"`
	}
	var list []struct {
		Config string   `json:"Config"`
		Layers []string `json:"Layers"`
	}
	for _, m := range meta {
		var into any
		switch m.header.Name {
		case "index.json":
			into = &index
		case "manifest.json":
			into = &list
		default:
			continue
		}
		if err := json.Unmarshal(m.body, into); err != nil {
			return errManifest
		}
	}
	if len(index.Manifests) != 1 || len(list) != 1 {
		return errManifest
	}
	// An index in the manifest's place would name further images.
	switch index.Manifests[0].MediaType {
	case "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json":
	default:
		return errManifest
	}
	body, ok := c.doc(index.Manifests[0].Digest)
	if !ok {
		return errMissing
	}
	var man struct {
		Manifests []descriptor `json:"manifests"`
		Config    descriptor   `json:"config"`
		Layers    []descriptor `json:"layers"`
	}
	if err := json.Unmarshal(body, &man); err != nil || man.Manifests != nil {
		return errManifest
	}
	switch man.Config.MediaType {
	case "application/vnd.oci.image.config.v1+json", "application/vnd.docker.container.image.v1+json":
	default:
		return errManifest
	}
	config, ok := c.doc(man.Config.Digest)
	if !ok {
		return errMissing
	}
	var image struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(config, &image); err != nil {
		return errManifest
	}
	blobPath := func(digest string) string { return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") }
	if list[0].Config != blobPath(man.Config.Digest) || len(list[0].Layers) != len(man.Layers) || len(image.RootFS.DiffIDs) != len(man.Layers) {
		return errManifest
	}
	for i, l := range man.Layers {
		if !strings.HasPrefix(l.MediaType, "application/vnd.oci.image.layer.") && !strings.HasPrefix(l.MediaType, "application/vnd.docker.image.rootfs.") {
			return errManifest
		}
		d, sha := strings.CutPrefix(l.Digest, "sha256:")
		unpacked, have := c.unpacked[d]
		if !sha || !have {
			return errMissing
		}
		if list[0].Layers[i] != blobPath(l.Digest) {
			return errManifest
		}
		if image.RootFS.DiffIDs[i] != unpacked {
			return errLayer
		}
	}
	return nil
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
	return false // the old GNU form has a type of its own, which relayImage refuses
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
			return errors.New("the image archive's manifest.json cannot be read")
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
			return errors.New("the image archive's index.json cannot be read")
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

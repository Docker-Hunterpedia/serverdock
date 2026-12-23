package build

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// The image tar buildctl writes is untrusted: a build that took over buildkitd could
// write any archive, and Docker's image load tags whatever names the archive's
// manifest.json (RepoTags) and index.json (name annotations) carry. relayImage copies
// the archive entry by entry into Docker's load and refuses, before the archive ends
// (so before Docker acts on it), anything but the one layout BuildKit writes: the files
// below, each once, for one image with the build's own tag. Docker resolves the whole
// path of an entry ("x/../manifest.json" is manifest.json, a link is followed), so a
// name that is only close to one of these is refused, not compared.

const (
	// maxMeta bounds manifest.json, index.json and oci-layout.
	maxMeta = 1 << 20
	// maxEntries bounds the archive's entries. Docker allows 127 layers an image.
	maxEntries = 4096
)

var (
	errForeignName = errors.New("the image archive names an image other than this build's")
	errArchive     = errors.New("the image archive has an entry that BuildKit does not write")
)

// isBlob reports whether name is blobs/sha256/ and 64 lower-case hex characters.
func isBlob(name string) bool {
	d, ok := strings.CutPrefix(name, "blobs/sha256/")
	return ok && len(d) == 64 && strings.Trim(d, "0123456789abcdef") == ""
}

// relayImage reads a tar from src and writes the same entries to dst. It returns an
// error (and the caller breaks the load) on a malformed archive or a foreign name.
func relayImage(dst io.Writer, src io.Reader, tag string) error {
	tr := tar.NewReader(src)
	tw := tar.NewWriter(dst)
	seen := map[string]bool{}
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
			if err := tw.WriteHeader(out); err != nil {
				return err
			}
			if _, err := tw.Write(body); err != nil {
				return err
			}
		case h.Typeflag == tar.TypeReg && isBlob(name):
			if err := tw.WriteHeader(out); err != nil {
				return err
			}
			if _, err := io.Copy(tw, tr); err != nil {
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
	return tw.Close()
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

// tagOK accepts the build's tag in the forms Docker and OCI write it.
func tagOK(v, tag string) bool {
	return fullTag(v, tag) || v == tag[strings.LastIndex(tag, ":")+1:] // org.opencontainers.image.ref.name holds the tag only
}

func fullTag(v, tag string) bool { return v == tag || v == "docker.io/"+tag }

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
		if len(m) != 1 || len(m[0].RepoTags) != 1 || !fullTag(m[0].RepoTags[0], tag) {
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
		if len(ix.Manifests) != 1 || !fullTag(ix.Manifests[0].Annotations[imageName], tag) {
			return errForeignName
		}
		for _, a := range []map[string]string{ix.Annotations, ix.Manifests[0].Annotations} {
			if v, ok := a[imageName]; ok && !fullTag(v, tag) {
				return errForeignName
			}
			if v, ok := a[refName]; ok && !tagOK(v, tag) {
				return errForeignName
			}
		}
	}
	return nil
}

// loadedNamesOK requires the load to report only the build's tag and image ids.
func loadedNamesOK(names []string, tag string) bool {
	for _, n := range names {
		if !tagOK(n, tag) && !strings.HasPrefix(n, "sha256:") {
			return false
		}
	}
	return true
}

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
// (so before Docker acts on it), any name other than the build's own tag.

// maxMeta bounds manifest.json and index.json.
const maxMeta = 1 << 20

var errForeignName = errors.New("the image archive names an image other than this build's")

// relayImage reads a tar from src and writes the same entries to dst. It returns an
// error (and the caller breaks the load) on a malformed archive or a foreign name.
func relayImage(dst io.Writer, src io.Reader, tag string) error {
	tr := tar.NewReader(src)
	tw := tar.NewWriter(dst)
	sawName := false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if name == "manifest.json" || name == "index.json" || name == "repositories" {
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
			sawName = sawName || name != "repositories"
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			if _, err := tw.Write(body); err != nil {
				return err
			}
			continue
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
		}
	}
	if !sawName {
		return errors.New("the image archive has no manifest")
	}
	return tw.Close()
}

// tagOK accepts the build's tag in the forms Docker and OCI write it.
func tagOK(v, tag string) bool {
	if v == tag || v == "docker.io/"+tag {
		return true
	}
	i := strings.LastIndex(tag, ":")
	return i > 0 && v == tag[i+1:] // org.opencontainers.image.ref.name holds the tag only
}

func checkNames(file string, body []byte, tag string) error {
	switch file {
	case "manifest.json":
		var m []struct {
			RepoTags []string `json:"RepoTags"`
		}
		if err := json.Unmarshal(body, &m); err != nil {
			return errors.New("the image archive's manifest.json cannot be read")
		}
		for _, e := range m {
			for _, t := range e.RepoTags {
				if t != tag && t != "docker.io/"+tag {
					return errForeignName
				}
			}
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
		check := func(a map[string]string) error {
			for _, k := range []string{"io.containerd.image.name", "org.opencontainers.image.ref.name"} {
				if v, ok := a[k]; ok && !tagOK(v, tag) {
					return errForeignName
				}
			}
			return nil
		}
		if err := check(ix.Annotations); err != nil {
			return err
		}
		for _, m := range ix.Manifests {
			if err := check(m.Annotations); err != nil {
				return err
			}
		}
	case "repositories":
		var r map[string]map[string]string
		if err := json.Unmarshal(body, &r); err != nil {
			return errors.New("the image archive's repositories file cannot be read")
		}
		for repo, tags := range r {
			for t := range tags {
				if !tagOK(repo+":"+t, tag) {
					return errForeignName
				}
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

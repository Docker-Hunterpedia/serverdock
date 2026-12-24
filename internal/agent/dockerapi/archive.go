package dockerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// The archive endpoint and the empty image of a volume copy (plan 0042). Only a plain,
// uncompressed tar is ever sent, and never to a running container: a compressed archive can
// make Docker run a program of the image as root on the host (CVE-2026-41567), and writing
// into a running container has its own escapes (CVE-2026-42306).

// ImageImportEmpty imports an image with no files under repo:tag.
func (c *Client) ImageImportEmpty(ctx context.Context, repo, tag string) error {
	if !validRef(repo+":"+tag) || strings.Contains(tag, "/") {
		return errors.New("dockerapi: invalid image reference")
	}
	ctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	// Two zero blocks are a complete, empty tar.
	q := url.Values{"fromSrc": {"-"}, "repo": {repo}, "tag": {tag}}
	resp, err := c.upload(ctx, http.MethodPost, "/images/create?"+q.Encode(), "application/x-tar", bytes.NewReader(make([]byte, 1024)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("dockerapi: %w", err)
	}
	if err := statusErr("image import", resp.StatusCode, body, http.StatusOK); err != nil {
		return err
	}
	for dec := json.NewDecoder(bytes.NewReader(body)); ; { // a failure is a line of a 200 answer
		var l struct{ Error string }
		if err := dec.Decode(&l); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil || l.Error != "" {
			return errors.New("dockerapi: image import failed")
		}
	}
}

// ArchiveGet is the tar of what is at path in the container. The caller reads it and closes it.
// Docker holds the container's lock meanwhile: nothing may inspect that container until then.
func (c *Client) ArchiveGet(ctx context.Context, id, path string) (io.ReadCloser, error) {
	if !ValidFullID(id) || !strings.HasPrefix(path, "/") {
		return nil, errors.New("dockerapi: invalid container id or path")
	}
	resp, err := c.stream(ctx, http.MethodGet, "/containers/"+id+"/archive?"+url.Values{"path": {path}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ArchivePut extracts the plain tar from r into path of the container. The caller has checked
// every entry (plan 0042); it must never pass on a compressed archive or a running container.
func (c *Client) ArchivePut(ctx context.Context, id, path string, r io.Reader) error {
	if !ValidFullID(id) {
		return errors.New("dockerapi: invalid container id")
	}
	resp, err := c.upload(ctx, http.MethodPut, "/containers/"+id+"/archive?path="+url.QueryEscape(path), "application/x-tar", r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return statusErr("archive put", resp.StatusCode, b, http.StatusOK)
	}
	return nil
}

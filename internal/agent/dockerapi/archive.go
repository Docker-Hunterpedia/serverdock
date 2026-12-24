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
	prefix, err := c.negotiate(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	// Two zero blocks are a complete, empty tar.
	q := url.Values{"fromSrc": {"-"}, "repo": {repo}, "tag": {tag}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+prefix+"/images/create?"+q.Encode(), bytes.NewReader(make([]byte, 1024)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("dockerapi: %w", err)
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

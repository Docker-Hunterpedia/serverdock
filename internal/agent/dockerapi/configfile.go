package dockerapi

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// Config files (plan 0038): one path of a container is looked at, and one small file is
// written, through the archive API. Both work on a container that was never started.

// PathStat is what is at a path inside a container. The path itself is not followed when it
// is a symlink.
type PathStat struct {
	Mode fs.FileMode
	// LinkTarget is where a symlink leads, as Docker resolved it inside the container.
	LinkTarget string
}

// StatPath looks at an absolute, clean path inside a container; ErrNotFound when nothing is
// there. Docker follows a symlink in the path's parents, so a caller that must not be led
// elsewhere looks at every parent first.
func (c *Client) StatPath(ctx context.Context, container, p string) (PathStat, error) {
	if err := checkArchivePath(container, p); err != nil {
		return PathStat{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	resp, err := c.upload(ctx, http.MethodHead, "/containers/"+container+"/archive?path="+url.QueryEscape(p), "application/json", nil)
	if err != nil {
		return PathStat{}, err
	}
	resp.Body.Close()
	if err := statusErr("container path", resp.StatusCode, nil, http.StatusOK); err != nil {
		return PathStat{}, err
	}
	raw, err := base64.StdEncoding.DecodeString(resp.Header.Get("X-Docker-Container-Path-Stat"))
	var st struct {
		Mode       *fs.FileMode `json:"mode"`
		LinkTarget string       `json:"linkTarget"`
	}
	if err != nil || json.Unmarshal(raw, &st) != nil || st.Mode == nil {
		return PathStat{}, errors.New("dockerapi: container path: Docker's answer was not understood")
	}
	return PathStat{Mode: *st.Mode, LinkTarget: st.LinkTarget}, nil
}

func checkArchivePath(container, p string) error {
	if !isHex64(container) {
		return errors.New("dockerapi: container path: a full container id is required")
	}
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.IndexByte(p, 0) >= 0 {
		return errors.New("dockerapi: container path: an absolute, clean path is required")
	}
	return nil
}

// PutSmallFile writes content as the file name below dir, a directory that exists in the
// container. newDirs are the directories between dir and the file, outermost first and
// relative to dir: they are made as root with mode 0755. No other directory is part of the
// request, so none changes its owner or mode.
func (c *Client) PutSmallFile(ctx context.Context, container, dir string, newDirs []string, f ArchiveFile, content string) error {
	if err := checkArchivePath(container, dir); err != nil {
		return err
	}
	for _, n := range append(newDirs[:len(newDirs):len(newDirs)], f.Name) {
		if n == "" || n == "." || strings.HasPrefix(n, "/") || path.Clean(n) != n || n == ".." || strings.HasPrefix(n, "../") || strings.IndexByte(n, 0) >= 0 {
			return errors.New("dockerapi: put file: bad name")
		}
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now()
	var err error
	for _, d := range newDirs {
		err = errors.Join(err, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755, ModTime: now}))
	}
	err = errors.Join(err, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.Name, Size: int64(len(content)), Mode: f.Mode, Uid: f.UID, Gid: f.GID, ModTime: now}))
	_, werr := io.WriteString(tw, content)
	if err = errors.Join(err, werr, tw.Close()); err != nil {
		return errors.New("dockerapi: put file: the archive could not be built")
	}
	ctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	// Docker refuses to swap a directory for a file or the other way round.
	resp, err := c.upload(ctx, http.MethodPut, "/containers/"+container+"/archive?noOverwriteDirNonDir=1&path="+url.QueryEscape(dir), "application/x-tar", &buf)
	if err != nil {
		return fmt.Errorf("dockerapi: put file: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return statusErr("put file", resp.StatusCode, body, http.StatusOK)
}

package dockerapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
)

// The exec of the web terminal (plan 0047): a shell on a pseudo terminal in an app's own
// container. Docker has no call that ends an exec, and closing the connection leaves the
// process running, so the caller ends it itself (localops.EndMarked).

// ExecCreateTTY is ExecCreate with a pseudo terminal and stdin attached.
func (c *Client) ExecCreateTTY(ctx context.Context, container string, argv, env []string) (string, error) {
	return c.execCreate(ctx, container, argv, env, true, true)
}

// ExecAttachTTY starts an exec made by ExecCreateTTY. Reading gives what the terminal shows
// (one stream, not multiplexed), writing is typing, and Close drops the connection.
func (c *Client) ExecAttachTTY(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	if !isHex64(id) {
		return nil, errors.New("dockerapi: exec start: a full exec id is required")
	}
	conn, br, err := c.hijackExec(ctx, id, true)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.WriteCloser
	}{br, conn}, nil
}

// ExecResize sets the size of a started exec's terminal.
func (c *Client) ExecResize(ctx context.Context, id string, cols, rows int) error {
	if !isHex64(id) || cols < 1 || cols > 0xffff || rows < 1 || rows > 0xffff {
		return errors.New("dockerapi: exec resize: bad arguments")
	}
	st, body, err := c.call(ctx, c.short, http.MethodPost, "/exec/"+id+"/resize?h="+strconv.Itoa(rows)+"&w="+strconv.Itoa(cols), nil)
	if err != nil {
		return err
	}
	if st != http.StatusOK && st != http.StatusCreated {
		return newAPIError("exec resize", st, body)
	}
	return nil
}

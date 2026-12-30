package main

import (
	"context"
	"errors"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/restore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// What the dashboard's restore takes from the server (plan 0054).

// restoreStorage is the recorded copies at the S3 target that takes state archives; nil when
// there is none. Only what this ServerDock recorded: a bucket is not searched.
func (m *maintenance) restoreStorage(ctx context.Context) (*restore.Storage, error) {
	if m.offsite == nil {
		return nil, nil
	}
	info, ok, err := m.offsite.Info(ctx)
	if err != nil || !ok {
		return nil, err
	}
	list, err := m.loadRemote(ctx)
	if err != nil {
		return nil, err
	}
	out := &restore.Storage{Label: info.Bucket + " at " + info.Endpoint, SHA256: map[string]string{}}
	keys := map[string]string{}
	for _, e := range list {
		if !e.at(info) {
			out.Copies = append(out.Copies, restore.Copy{Name: e.Name, Size: e.Size, At: e.UploadedAt, Elsewhere: true})
			continue
		}
		out.Copies = append(out.Copies, restore.Copy{Name: e.Name, Size: e.Size, At: e.UploadedAt})
		out.SHA256[e.Name], keys[e.Name] = e.SHA256, e.Key
	}
	out.Fetch = func(ctx context.Context, name string, w io.Writer) error {
		key, ok := keys[name]
		if !ok {
			return errors.New("not a recorded copy")
		}
		s3c, _, _, err := m.offsite.Open(ctx)
		if err != nil {
			return err
		}
		defer s3c.Close()
		body, _, err := s3c.GetObject(ctx, key)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		_, err = io.Copy(w, body)
		return err
	}
	return out, nil
}

// restoreAlert tells the channels of the state that is about to be replaced, and returns when
// it was sent or the time of ctx is over. A failed delivery is recorded by the engine and does
// not stop the restore.
func restoreAlert(e *alerts.Engine) func(context.Context, int64, string, string) {
	return func(ctx context.Context, job int64, title, detail string) {
		e.ServerAccess(job, title, detail)
		sent := make(chan struct{})
		go func() {
			e.Wait()
			close(sent)
		}()
		select {
		case <-sent:
		case <-ctx.Done():
		}
	}
}

// stillAdmin says whether a session still stands and its person is still an administrator.
func stillAdmin(a *auth.Store, st *store.Store) func(context.Context, string) error {
	return func(ctx context.Context, session string) error {
		sess, err := a.PeekSession(ctx, session)
		if err != nil {
			return err
		}
		var yes bool
		if err := st.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND scope = 'admin' AND removed_at IS NULL)`, sess.UserID).Scan(&yes); err != nil {
			return err
		}
		if !yes {
			return errors.New("not an administrator any more")
		}
		return nil
	}
}

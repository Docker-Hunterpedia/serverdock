package webhook

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The deploy hook of a CI job (plan 0045 E): it names an image it pushed. It is signed
// as the generic webhook is, and only a service's image_hooks secret verifies it. What
// may be deployed is judged by services.deploy_image, which the call runs.

// maxImageBody is far above a reference and a commit.
const maxImageBody = 4 << 10

// IgnoredReceived answers a delivery that was accepted before, so a retry is no error. It
// says no more: ServerDock may have stopped before the deploy was queued.
const IgnoredReceived Ignored = "already received"

// ImageHookQuota bounds the deliveries of one deploy hook in GenericReplayTTL (10 minutes):
// each may add a deploy row, and a CI job sends one per push.
const ImageHookQuota = 30

// ImageSecretAAD is the AAD of a deploy hook's sealed secret.
func ImageSecretAAD(publicID string) string { return "image_hooks/" + publicID + "/secret" }

var imageCommitRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([0-9a-f]{40})?$`) })

// ImageHook is the Resolver's lookup of deploy hooks. now may be nil.
func ImageHook(db *store.Store, box *secretbox.Box, cache Replay, now func() time.Time) Lookup {
	return func(ctx context.Context, publicID string, h http.Header, body []byte) ([]Call, bool, error) {
		var ct []byte
		var project, service string
		err := db.R.QueryRowContext(ctx, `SELECT h.secret, p.name, s.name FROM image_hooks h JOIN services s ON s.id = h.service_id JOIN projects p ON p.id = s.project_id
			WHERE h.public_id = ?`, publicID).Scan(&ct, &project, &service)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, true, err
		}
		secret, err := box.Open(ImageSecretAAD(publicID), ct)
		if err != nil {
			return nil, true, ErrUnauthorized
		}
		at := time.Now()
		if now != nil {
			at = now()
		}
		// The proof comes first: nothing of the body is read before it holds.
		delivery := h.Get(HeaderDelivery)
		if err := VerifyGeneric(secret, h.Get(HeaderTimestamp), delivery, h.Get(HeaderSignature), body, at); err != nil {
			return nil, true, err
		}
		var in struct {
			Image  string `json:"image"`
			Commit string `json:"commit"`
		}
		bad := errors.New("webhook: the body must be a JSON object with image and commit")
		if len(body) > maxImageBody {
			return nil, true, bad
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil {
			return nil, true, bad
		}
		if _, err := dec.Token(); err != io.EOF {
			return nil, true, bad
		}
		in.Commit = strings.ToLower(in.Commit)
		if in.Image == "" || !imageCommitRe().MatchString(in.Commit) {
			return nil, true, bad
		}
		source := "imagehook:" + publicID
		switch err := cache.Add(ctx, source, delivery, GenericReplayTTL, ImageHookQuota, at); {
		case errors.Is(err, ErrUnauthorized):
			return nil, true, IgnoredReceived
		case err != nil:
			return nil, true, err
		}
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE image_hooks SET last_used_at = ? WHERE public_id = ?`, at.UTC().Format(tsLayout), publicID)
			return err
		}); err != nil {
			_ = cache.Forget(context.WithoutCancel(ctx), source, []string{delivery})
			return nil, true, err
		}
		ref := project + "/" + service
		input, _ := json.Marshal(struct {
			Service string `json:"service"`
			Image   string `json:"image"`
			Commit  string `json:"commit,omitempty"`
		}{ref, in.Image, in.Commit})
		return []Call{{ActorID: source, Target: ref, Action: "services.deploy_image", Input: input,
			// A call that did not run is forgotten, so the job may send it again.
			Forget: func(ctx context.Context) error { return cache.Forget(ctx, source, []string{delivery}) }}}, true, nil
	}
}

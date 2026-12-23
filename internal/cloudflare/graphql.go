package cloudflare

import (
	"context"
	"net/http"
)

// ErrTooLarge is an answer longer than MaxAnswer. It is an ErrBadAnswer too, with its words.
var ErrTooLarge error = tooLarge{}

type tooLarge struct{}

func (tooLarge) Error() string        { return ErrBadAnswer.Error() }
func (tooLarge) Is(target error) bool { return target == ErrBadAnswer }

// GraphQL sends one query to the GraphQL Analytics API (Base + "/graphql", as on
// developers.cloudflare.com/analytics/graphql-api/tutorials/querying-firewall-events/) under
// the same rules as every other call. It only reads, so Guard and Observe are not asked.
//
// Its answers have another frame than the rest of the API and a 200 can hold errors, so the
// HTTP status and the body are given as they came, for every status but 429. The body is a
// stranger's text: the caller reads it and passes none of it on.
func (c *Client) GraphQL(ctx context.Context, query string, variables any) (status int, answer []byte, err error) {
	st, raw, rerr, err := c.exchange(ctx, call{method: http.MethodPost, path: "/graphql", body: map[string]any{"query": query, "variables": variables}})
	switch {
	case err != nil:
		return 0, nil, err
	case rerr != nil:
		return 0, nil, &Error{Status: st, kind: ErrUnreachable}
	case len(raw) > MaxAnswer:
		return 0, nil, &Error{Status: st, kind: ErrTooLarge}
	}
	return st, raw, nil
}

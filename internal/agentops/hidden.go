package agentops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"reflect"
)

// Hidden holds a secret of an op. It prints, logs and marshals as nothing, also as part of
// another value, and behind the pointer %+v cannot reach it through an unexported field.
// Marshalled it is null, so a request that skipped the client's wire type fails its Check.
type Hidden[T any] struct{ p *T }

// Hide wraps v.
func Hide[T any](v T) Hidden[T] { return Hidden[T]{&v} }

// Get returns the value.
func (h Hidden[T]) Get() (v T) {
	if h.p != nil {
		v = *h.p
	}
	return v
}

// JSONType is the type the value decodes from, for agent.DecodeArgs's key check.
func (h Hidden[T]) JSONType() reflect.Type { return reflect.TypeFor[T]() }

// IsZero reports that nothing was set (json's omitzero).
func (h Hidden[T]) IsZero() bool { return h.p == nil }

func (h Hidden[T]) String() string               { return "(hidden)" }
func (h Hidden[T]) GoString() string             { return h.String() }
func (h Hidden[T]) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, h.String()) }
func (h Hidden[T]) LogValue() slog.Value         { return slog.StringValue(h.String()) }
func (h Hidden[T]) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// UnmarshalJSON reads the value as strictly as the op's other fields.
func (h *Hidden[T]) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*h = Hidden[T]{}
		return nil
	}
	var v T
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return fmt.Errorf("%w: a secret field", errArgs)
	}
	h.p = &v
	return nil
}

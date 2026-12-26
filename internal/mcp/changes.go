package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
)

// The two tools of a token that may ask for changes (plan 0038, ADR 0006). They are not
// registry actions: a read action would be offered to every read token, and MCP is denied every
// other kind. Neither can run anything: what they reach stores and describes requests.
const (
	toolPropose  = "propose_change"
	toolDescribe = "describe_change"
)

// Changes keeps the change requests.
type Changes interface {
	CanPropose(ctx context.Context, token int64) (bool, error)
	Propose(ctx context.Context, token int64, in changes.ProposeIn) (changes.ProposeOut, error)
	Describe(ctx context.Context, token int64, in changes.DescribeIn) (changes.DescribeOut, error)
}

// mayPropose is false when it can't be told.
func (s *Server) mayPropose(ctx context.Context, token int64) bool {
	if s.cfg.Changes == nil {
		return false
	}
	ok, err := s.cfg.Changes.CanPropose(ctx, token)
	if err != nil {
		s.cfg.Log.Error("whether a token may ask for changes could not be read", "err", err.Error())
	}
	return ok && err == nil
}

func changeTools() []tool {
	schema := func(t reflect.Type) map[string]any {
		in, err := actions.SchemaOf(t)
		if err != nil {
			panic("mcp: " + err.Error()) // a fixed type: a test calls this
		}
		return in
	}
	propose := schema(reflect.TypeFor[changes.ProposeIn]())
	if p, ok := propose["properties"].(map[string]any); ok {
		p["input"] = map[string]any{"type": "object", "description": "the action's input, as describe_change shows it"}
	}
	return []tool{
		{Name: toolDescribe, Title: "changes.describe", Description: "The changes this token may ask for: the list, one action's input, or the state of a request it made.",
			InputSchema: schema(reflect.TypeFor[changes.DescribeIn]()),
			Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		{Name: toolPropose, Title: "changes.propose", Description: "Ask an admin to make a change, such as a deploy, a restart or a rollback. It changes nothing: the request waits up to an hour for a decision in the ServerDock panel.",
			InputSchema: propose,
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
	}
}

// changeTool returns the handler of one of the two tools, nil for any other name.
func (s *Server) changeTool(name string, token int64) func(context.Context, json.RawMessage, string) (any, error) {
	switch name {
	case toolPropose:
		return func(ctx context.Context, raw json.RawMessage, _ string) (any, error) {
			var in changes.ProposeIn
			if err := strict(raw, &in); err != nil {
				return nil, err
			}
			out, err := s.cfg.Changes.Propose(ctx, token, in)
			if err != nil {
				return nil, err
			}
			return out, nil
		}
	case toolDescribe:
		return func(ctx context.Context, raw json.RawMessage, _ string) (any, error) {
			var in changes.DescribeIn
			if err := strict(raw, &in); err != nil {
				return nil, err
			}
			out, err := s.cfg.Changes.Describe(ctx, token, in)
			if err != nil {
				return nil, err
			}
			return out, nil
		}
	}
	return nil
}

func strict(raw json.RawMessage, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return actions.InvalidInput("the arguments don't fit the tool: %v", err)
	}
	return nil
}

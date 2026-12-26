package api

import (
	_ "embed"
	"encoding/json"
	"sort"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// BuildOpenAPI describes the REST API as an OpenAPI 3.1 document: one path per
// action that is reachable over HTTP (console-only actions are omitted), generated
// from the registry's types, plus a hand-written fragment for the setup and
// sign-in endpoints, which are not registry actions. The result is deterministic
// (the golden file docs/api/openapi.json is compared against it).
func BuildOpenAPI(list []actions.Info) (map[string]any, error) {
	paths := map[string]any{}
	schemas := map[string]any{}
	sorted := append([]actions.Info(nil), list...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, a := range sorted {
		if a.ConsoleOnly || a.JobOnly || a.WebhookOnly {
			continue
		}
		in, err := actions.SchemaOf(a.InputType)
		if err != nil {
			return nil, err
		}
		out, err := actions.SchemaOf(a.OutputType)
		if err != nil {
			return nil, err
		}
		security := []any{map[string]any{"cookieAuth": []any{}}, map[string]any{"bearerAuth": []any{}}}
		if a.SessionOnly || a.Sensitive || a.Risk == actions.RiskDestructive {
			security = []any{map[string]any{"cookieAuth": []any{}}} // tokens are refused for these
		}
		params := []any{
			map[string]any{"name": "SD-Dry-Run", "in": "header", "required": false, "description": "1: report what the action would do, run nothing (only for actions with a dry run)", "schema": map[string]any{"type": "string", "enum": []any{"1"}}},
		}
		if a.Risk == actions.RiskDestructive {
			params = append(params, map[string]any{"name": "SD-Confirm", "in": "header", "required": true, "description": "the exact target of the action", "schema": map[string]any{"type": "string"}})
		}
		schemas[schemaName(a.Name, "Input")] = in
		schemas[schemaName(a.Name, "Output")] = out
		paths["/api/v1/actions/"+a.Name] = map[string]any{"post": map[string]any{
			"operationId": a.Name, "summary": a.Summary, "tags": []any{tagOf(a.Name)},
			"x-sd-risk": a.Risk.String(), "x-sd-scope": scopeName(a.Scope), "x-sd-sensitive": a.Sensitive, "x-sd-session-only": a.SessionOnly,
			"x-sd-removes-access": a.RemovesAccess,
			"security":            security, "parameters": params,
			"requestBody": map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{
				"schema": map[string]any{"$ref": "#/components/schemas/" + schemaName(a.Name, "Input")}}}},
			"responses": map[string]any{
				"200": map[string]any{"description": "The action ran (or, with SD-Dry-Run, its plan).", "content": map[string]any{"application/json": map[string]any{
					"schema": map[string]any{"type": "object", "required": []any{"request_id", "audit"}, "properties": map[string]any{
						"data":       map[string]any{"$ref": "#/components/schemas/" + schemaName(a.Name, "Output")},
						"plan":       map[string]any{"type": "object", "properties": map[string]any{"summary": map[string]any{"type": "string"}, "steps": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}},
						"audit":      map[string]any{"type": "string", "enum": []any{"recorded", "unrecorded", "not_audited"}},
						"request_id": map[string]any{"type": "string"},
					}}}}},
				"400": errRef("invalid_input"), "401": errRef("unauthenticated, token_expired, idle_expired, absolute_expired or revoked"),
				"403": errRef("denied, mfa_required, confirm, csrf or origin"), "404": errRef("unknown_action or not_found"), "409": errRef("conflict or needs_ack"), "421": errRef("misdirected"),
				"429": errRef("rate_limited"), "500": errRef("action_failed"), "503": errRef("audit_unavailable, busy or unavailable"),
			},
		}}
	}
	for k, v := range preSessionPaths() {
		paths[k] = v
	}
	// The live log WebSocket (plan 0011): a session only, Origin exactly https://<Host>.
	paths["/api/v1/services/{project}/{name}/logs/live"] = map[string]any{"get": map[string]any{
		"operationId": "logs.live_stream", "tags": []any{"logs"},
		"summary":  "WebSocket: a service's output, the last lines (tail, default 200, at most 1000) then new ones, as text messages of whole lines (cleaned, the app's secret values removed). A signed-in session only (no token), with Origin equal to https://<Host>; it runs the logs.live action first (policy and audit). At most 4 streams at once, each at most one hour; nothing is read when no one is watching.",
		"security": []any{map[string]any{"cookieAuth": []any{}}},
		"parameters": []any{
			map[string]any{"name": "project", "in": "path", "required": true, "schema": map[string]any{"type": "string"}},
			map[string]any{"name": "name", "in": "path", "required": true, "schema": map[string]any{"type": "string"}},
			map[string]any{"name": "tail", "in": "query", "required": false, "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000}},
			map[string]any{"name": "instance", "in": "query", "required": false, "schema": map[string]any{"type": "string"}, "description": "the container of an app that has several, like web.2 or worker.1; default: web.1"},
		},
		"responses": map[string]any{
			"101": map[string]any{"description": "Switching to the WebSocket protocol."},
			"400": errRef("invalid_input"), "401": errRef("unauthenticated"), "403": errRef("denied or origin"), "404": errRef("not_found"),
			"409": errRef("no_container"), "503": errRef("busy, unavailable or audit_unavailable"),
		},
	}}
	// The picture of a template (ADR 0051): an administrator's session only.
	paths["/api/v1/templates/{id}/logo"] = map[string]any{"get": map[string]any{
		"operationId": "templates.logo", "tags": []any{"templates"},
		"summary":    "The picture of a template of the catalog, where templates.list says it has one (logo). An administrator's session only (no token). The browser may keep it for a day.",
		"security":   []any{map[string]any{"cookieAuth": []any{}}},
		"parameters": []any{map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
		"responses": map[string]any{
			"200": map[string]any{"description": "A WebP image.", "content": map[string]any{"image/webp": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}}}},
			"401": errRef("unauthenticated"), "403": errRef("forbidden"), "404": errRef("not_found"),
		},
	}}
	paths["/api/v1/openapi.json"] = map[string]any{"get": map[string]any{
		"operationId": "openapi", "summary": "This document.", "tags": []any{"api"},
		"security":  []any{map[string]any{"cookieAuth": []any{}}, map[string]any{"bearerAuth": []any{}}},
		"responses": map[string]any{"200": map[string]any{"description": "The OpenAPI 3.1 document."}},
	}}
	schemas["Error"] = map[string]any{"type": "object", "required": []any{"error"}, "properties": map[string]any{
		"error": map[string]any{"type": "object", "required": []any{"code", "message", "request_id"}, "properties": map[string]any{
			"code": map[string]any{"type": "string"}, "message": map[string]any{"type": "string"}, "request_id": map[string]any{"type": "string"}}}}}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{"title": "ServerDock API", "version": "1",
			"description": "Generated from the action registry. Unsafe session requests need the X-SD-CSRF header and a matching Origin; API tokens are sent as Authorization: Bearer and can only run non-sensitive, non-destructive, non-session-only actions."},
		"servers": []any{map[string]any{"url": "/"}},
		"paths":   paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"cookieAuth":  map[string]any{"type": "apiKey", "in": "cookie", "name": SessionCookie, "description": "Session cookie. Unsafe methods also need the " + CSRFHeader + " header (from the sign-in response or GET /api/v1/auth/session) and an Origin equal to https://<Host>."},
				"pendingAuth": map[string]any{"type": "apiKey", "in": "cookie", "name": PendingCookie, "description": "The pending-2FA cookie set by auth.login_password (valid 5 minutes, 5 tries). It is not a session."},
				"bearerAuth":  map[string]any{"type": "http", "scheme": "bearer", "description": "API token (sd_...). Never accepted in a cookie or query string."},
			},
			"schemas": schemas,
		},
	}, nil
}

func errRef(codes string) map[string]any {
	return map[string]any{"description": "Error (" + codes + ").", "content": map[string]any{"application/json": map[string]any{
		"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}}
}

func schemaName(action, kind string) string {
	b := []byte(action)
	up := true
	out := make([]byte, 0, len(b)+len(kind))
	for _, c := range b {
		if c == '.' || c == '_' {
			up = true
			continue
		}
		if up && c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		up = false
		out = append(out, c)
	}
	return string(out) + kind
}

func tagOf(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] == '.' {
			return name[:i]
		}
	}
	return name
}

func scopeName(s actions.Scope) string {
	switch s {
	case actions.ScopeRead:
		return "read"
	case actions.ScopeWrite:
		return "write"
	}
	return "admin"
}

func obj(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		r := make([]any, len(required))
		for i, v := range required {
			r[i] = v
		}
		o["required"] = r
	}
	return o
}

func body(schema map[string]any) map[string]any {
	return map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": schema}}}
}

func okJSON(desc string, schema map[string]any) map[string]any {
	return map[string]any{"description": desc, "content": map[string]any{"application/json": map[string]any{"schema": schema}}}
}

func str() map[string]any { return map[string]any{"type": "string"} }

// preSessionPathsJSON is the hand-written fragment: the setup and sign-in endpoints
// are not registry actions (they run before any session exists). It is kept as JSON
// rather than Go map literals: the literals compiled to about 60 KB of code.
//
//go:embed openapi_presession.json
var preSessionPathsJSON []byte

func preSessionPaths() map[string]any {
	var m map[string]any
	if err := json.Unmarshal(preSessionPathsJSON, &m); err != nil {
		panic("api: openapi_presession.json: " + err.Error())
	}
	return m
}

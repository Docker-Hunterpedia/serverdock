package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The Claude Code skills (plan 0047, D4) name tools, actions and fields. Every one of them is
// compared with what the running server offers, so that a renamed tool turns this red. A span
// in backticks is one of:
//
//	tool               a tool of the MCP server
//	tool {a, b}        and fields of its input
//	tool.field         a field of its answer
//	group.verb {a}     an action that can be asked for, and fields of its input
func TestSkillsNameOnlyWhatExists(t *testing.T) {
	rpc := skillsClient(t)
	inputs := map[string]map[string]any{}
	for _, raw := range rpc("tools/list", map[string]any{})["tools"].([]any) {
		tool := raw.(map[string]any)
		props, _ := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		inputs[tool["name"].(string)] = props
	}
	// The answers of the tools whose fields the skills name.
	outputs := map[string]any{
		"investigate_overview": deploy.InvestigateOverviewOut{},
		"investigate_deploy":   deploy.InvestigateDeployOut{},
		"investigate_changes":  deploy.InvestigateChangesOut{},
		"propose_change":       changes.ProposeOut{},
		"describe_change":      changes.StateOut{},
	}
	actionInputs := map[string]map[string]any{}
	for _, name := range changes.Askable {
		content := rpc("tools/call", map[string]any{"name": "describe_change", "arguments": map[string]any{"action": name}})["content"].([]any)
		var out changes.DescribeOut
		text := content[0].(map[string]any)["text"].(string)
		if i := strings.IndexByte(text, '{'); i < 0 || json.Unmarshal([]byte(text[i:]), &out) != nil || len(out.Actions) != 1 {
			t.Fatalf("%s: %s", name, text)
		}
		actionInputs[name], _ = out.Actions[0].Input["properties"].(map[string]any)
	}
	// What is no tool, action or field.
	words := []string{".env", "serverdock", "/serverdock:change", "/serverdock:investigate", "project/service", "number", "text", "until",
		"pending_approval", changes.Pending, changes.Running, changes.Done, changes.Failed, changes.Rejected, changes.Expired}

	span := regexp.MustCompile("`([^`\n]+)`")
	call := regexp.MustCompile(`^([a-z_.]+)(?: \{([a-z_, ]+)\})?$`)
	snake := regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b`)
	for _, file := range []string{"investigate", "change"} {
		b, err := os.ReadFile("../../plugins/serverdock/skills/" + file + "/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range span.FindAllStringSubmatch(string(b), -1) {
			s := m[1]
			if slices.Contains(words, s) {
				continue
			}
			c := call.FindStringSubmatch(s)
			if c == nil {
				t.Errorf("%s: `%s` is nothing this test knows", file, s)
				continue
			}
			name, fields := c[1], strings.FieldsFunc(c[2], func(r rune) bool { return r == ',' || r == ' ' })
			props, ok := inputs[name]
			if !ok {
				props, ok = actionInputs[name]
			}
			if !ok {
				tool, field, dotted := strings.Cut(name, ".")
				if !dotted || inputs[tool] == nil || outputs[tool] == nil || !slices.Contains(jsonFields(outputs[tool]), field) {
					t.Errorf("%s: `%s` names no tool, action or field", file, s)
				}
				continue
			}
			for _, f := range fields {
				if _, ok := props[f]; !ok {
					t.Errorf("%s: `%s`: %s has no input %s", file, s, name, f)
				}
			}
		}
		// A name outside backticks would not be compared.
		for _, w := range snake.FindAllString(span.ReplaceAllString(string(b), ""), -1) {
			t.Errorf("%s: %s stands outside backticks", file, w)
		}
	}
}

func jsonFields(v any) []string {
	var out []string
	for f := range reflect.TypeOf(v).Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, name)
	}
	return out
}

// The plugin holds these four files and nothing that runs: no hook, no server, no command in a
// skill and no pre-approved tool. It holds no token and no address of a server, only the person
// starts a change, and the two manifests agree.
func TestSkillsPluginFiles(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile("../../" + path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	files := []string{".claude-plugin/marketplace.json", "plugins/serverdock/.claude-plugin/plugin.json",
		"plugins/serverdock/skills/change/SKILL.md", "plugins/serverdock/skills/investigate/SKILL.md"}
	var found []string
	for _, root := range []string{".claude-plugin", "plugins"} {
		err := fs.WalkDir(os.DirFS("../.."), root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				found = append(found, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(found, files) {
		t.Errorf("the plugin holds %q", found)
	}
	for _, skill := range files[2:] {
		text := read(skill)
		// Both forms run a command when the skill loads.
		if m := regexp.MustCompile("!`|(?m)^\\s*(?:```|~~~)!").FindString(text); m != "" {
			t.Errorf("%s holds a command: %q", skill, m)
		}
		parts := strings.SplitN(text, "---\n", 3)
		if len(parts) != 3 {
			t.Fatalf("%s has no header", skill)
		}
		for _, line := range strings.Split(strings.TrimSpace(parts[1]), "\n") {
			if key, _, _ := strings.Cut(line, ":"); !slices.Contains([]string{"name", "description", "disable-model-invocation"}, key) {
				t.Errorf("%s: header line %q", skill, line)
			}
		}
	}
	keys := func(v any, allowed ...string) {
		object, _ := v.(map[string]any)
		for key := range object {
			if !slices.Contains(allowed, key) {
				t.Errorf("manifest key %q", key)
			}
		}
	}
	var marketKeys, pluginKeys map[string]any
	if json.Unmarshal([]byte(read(files[0])), &marketKeys) != nil || json.Unmarshal([]byte(read(files[1])), &pluginKeys) != nil {
		t.Fatal("a manifest is no JSON object")
	}
	keys(marketKeys, "name", "description", "owner", "plugins")
	keys(marketKeys["owner"], "name")
	for _, entry := range marketKeys["plugins"].([]any) {
		keys(entry, "name", "source", "description")
	}
	keys(pluginKeys, "name", "description", "author")
	keys(pluginKeys["author"], "name")
	bad := regexp.MustCompile(`sd_|://|\b(?:\d{1,3}\.){3}\d{1,3}\b|(?i)authorization|bearer`)
	for _, path := range files {
		if m := bad.FindString(read(path)); m != "" {
			t.Errorf("%s holds %q", path, m)
		}
	}
	head := func(skill string) string {
		parts := strings.SplitN(read("plugins/serverdock/skills/"+skill+"/SKILL.md"), "---\n", 3)
		if len(parts) != 3 || !strings.Contains(parts[1], "name: "+skill+"\n") || !strings.Contains(parts[1], "description: ") {
			t.Fatalf("%s has no name and description", skill)
		}
		return parts[1]
	}
	if !strings.Contains(head("change"), "disable-model-invocation: true\n") || strings.Contains(head("investigate"), "disable-model-invocation") {
		t.Error("only the person starts a change")
	}
	var market struct {
		Plugins []struct{ Name, Source string } `json:"plugins"`
	}
	var plugin struct{ Name string }
	if err := json.Unmarshal([]byte(read(".claude-plugin/marketplace.json")), &market); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(read("plugins/serverdock/.claude-plugin/plugin.json")), &plugin); err != nil {
		t.Fatal(err)
	}
	if len(market.Plugins) != 1 || market.Plugins[0].Name != plugin.Name || market.Plugins[0].Source != "./plugins/serverdock" {
		t.Errorf("%+v %+v", market, plugin)
	}
}

// skillsClient starts the server and gives the MCP calls of a read token that may ask for
// changes and read logs: it sees every tool there is.
func skillsClient(t *testing.T) func(method string, params any) map[string]any {
	t.Helper()
	a := seedAdmin(t)
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	token := "sd_" + strings.Repeat("s", 43)
	hash := sha256.Sum256([]byte(token))
	for q, args := range map[string][]any{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'demo', 'x')`: nil,
		`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, can_propose, can_read_logs) VALUES (50, (SELECT min(id) FROM users), 'ai', 'p', ?, 'read', 1, 99999999999, 1, 1)`: {hash[:]},
	} {
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.W.Exec(`INSERT INTO token_log_projects(token_id, project_id) VALUES (50, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	addrs, stop := startServer(t, serverConfig{Data: a.data, ControlSocket: shortSock(t)})
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	client := &http.Client{Timeout: 30 * time.Second, Transport: xffTransport{&http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", addrs.Control)
	}}}}
	return func(method string, params any) map[string]any {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var out struct {
			Result map[string]any `json:"result"`
		}
		if err != nil || json.Unmarshal(raw, &out) != nil || out.Result == nil {
			t.Fatalf("%s: %v %s", method, err, raw)
		}
		return out.Result
	}
}

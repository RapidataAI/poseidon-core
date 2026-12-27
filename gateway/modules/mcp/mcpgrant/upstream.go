package mcpgrant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
)

// Upstream is the gateway's own MCP client to one server, as one person: it lists tools to classify
// them and sends approved write calls. It speaks Streamable HTTP and accepts JSON or SSE replies.
type Upstream struct {
	URL   string
	Token string
	HTTP  *http.Client
	// Title names the server in errors meant for the owner.
	Title string

	session  string
	protocol string
	nextID   atomic.Int64
}

const upstreamProtocol = "2025-06-18"

// Tool is one entry of an upstream tools/list.
type Tool struct {
	Name        string
	Title       string
	ReadOnly    bool
	Description string
}

// Initialize opens the MCP session every later call rides on.
func (u *Upstream) Initialize(ctx context.Context) error {
	res, err := u.call(ctx, "initialize", map[string]any{"protocolVersion": upstreamProtocol,
		"capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "poseidon-gateway", "version": "1"}})
	if err != nil {
		return err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(res, &init)
	u.protocol = init.ProtocolVersion
	_, err = u.send(ctx, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), nil)
	return err
}

// ListTools reads every page of tools/list.
func (u *Upstream) ListTools(ctx context.Context) ([]Tool, error) {
	var out []Tool
	cursor := ""
	for range 50 {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := u.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []map[string]any `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &page); err != nil {
			return nil, fmt.Errorf("mcpgrant: decode tools/list: %w", err)
		}
		for _, t := range page.Tools {
			out = append(out, ToolFromList(t))
		}
		if cursor = page.NextCursor; cursor == "" {
			return out, nil
		}
	}
	return out, nil
}

// ToolFromList reads one tools/list entry. ReadOnly is true only on an explicit readOnlyHint: true.
func ToolFromList(t map[string]any) Tool {
	tool := Tool{}
	tool.Name, _ = t["name"].(string)
	tool.Title, _ = t["title"].(string)
	tool.Description, _ = t["description"].(string)
	if ann, ok := t["annotations"].(map[string]any); ok {
		tool.ReadOnly = ann["readOnlyHint"] == true
		if title, _ := ann["title"].(string); title != "" {
			tool.Title = title
		}
	}
	return tool
}

// CallTool sends one tools/call with the arguments' bytes as given and returns its result object.
// A JSON-RPC error comes back as err; a tool-level failure is the result's isError.
func (u *Upstream) CallTool(ctx context.Context, name string, arguments json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	if !json.Valid(arguments) {
		return nil, fmt.Errorf("mcpgrant: arguments for %s are not valid JSON", name)
	}
	n, _ := json.Marshal(name)
	// Built by hand: encoding/json would compact the arguments, and the approval binds their bytes
	// (only staged image links are swapped first, by mcp.publishingSender).
	return u.callRaw(ctx, "tools/call", []byte(`{"name":`+string(n)+`,"arguments":`+string(arguments)+`}`))
}

// Close ends the upstream session, best effort.
func (u *Upstream) Close(ctx context.Context) {
	if u.session == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.URL, nil)
	if err != nil {
		return
	}
	u.headers(req)
	if resp, err := u.HTTP.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

func (u *Upstream) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return u.callRaw(ctx, method, raw)
}

func (u *Upstream) callRaw(ctx context.Context, method string, params []byte) (json.RawMessage, error) {
	id := u.nextID.Add(1)
	m, _ := json.Marshal(method)
	body := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%s,"params":%s}`, id, m, params))
	msg, err := u.send(ctx, body, &id)
	if err != nil {
		return nil, err
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(msg, &env); err != nil {
		return nil, fmt.Errorf("mcpgrant: decode %s response: %w", method, err)
	}
	if env.Error != nil {
		return nil, fmt.Errorf("mcpgrant: %s: %d %s", method, env.Error.Code, env.Error.Message)
	}
	return env.Result, nil
}

func (u *Upstream) headers(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+u.Token)
	if u.session != "" {
		req.Header.Set("Mcp-Session-Id", u.session)
	}
	if u.protocol != "" {
		req.Header.Set("Mcp-Protocol-Version", u.protocol)
	}
}

// send posts one message and, when id is set, returns the response carrying that id.
func (u *Upstream) send(ctx context.Context, body []byte, id *int64) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	u.headers(req)
	resp, err := u.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mcpgrant: upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		u.session = s
	}
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if InsufficientScope(resp.StatusCode, resp.Header, raw) {
			return nil, ScopeError(u.Title)
		}
		return nil, fmt.Errorf("mcpgrant: upstream %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	if id == nil {
		return nil, nil
	}
	want := fmt.Sprint(*id)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 16<<20)
		var data []string
		for sc.Scan() {
			line := sc.Text()
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(rest, " "))
				continue
			}
			if line == "" && len(data) > 0 {
				if m := []byte(strings.Join(data, "\n")); idOf(m) == want {
					return m, nil
				}
				data = nil
			}
		}
		if m := []byte(strings.Join(data, "\n")); len(data) > 0 && idOf(m) == want {
			return m, nil
		}
		return nil, fmt.Errorf("mcpgrant: upstream stream ended without a response to %s", want)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func idOf(msg []byte) string {
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(msg, &env) != nil {
		return ""
	}
	return strings.Trim(string(env.ID), `"`)
}

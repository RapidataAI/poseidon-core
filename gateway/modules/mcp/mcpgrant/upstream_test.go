package mcpgrant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpstreamSessionOverSSE(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req RPCRequest
		_ = json.Unmarshal(body, &req)
		seen = append(seen, r.Method+" "+req.Method+" session="+r.Header.Get("Mcp-Session-Id")+" auth="+r.Header.Get("Authorization"))
		if r.Method == http.MethodDelete || len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := `{"protocolVersion":"2025-06-18"}`
		switch req.Method {
		case "tools/list":
			result = `{"tools":[{"name":"get_doc","annotations":{"readOnlyHint":true}},{"name":"update_doc","annotations":{"title":"Update"}}]}`
		case "tools/call":
			text, _ := json.Marshal("ok " + string(req.Params))
			result = `{"content":[{"type":"text","text":` + string(text) + `}]}`
		}
		w.Header().Set("Mcp-Session-Id", "s-1")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+string(req.ID)+",\"result\":"+result+"}\n\n")
	}))
	defer srv.Close()
	ctx := context.Background()
	u := &Upstream{URL: srv.URL, Token: "at", HTTP: srv.Client()}
	if err := u.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, err := u.ListTools(ctx)
	if err != nil || len(tools) != 2 || !tools[0].ReadOnly || tools[1].ReadOnly || tools[1].Title != "Update" {
		t.Fatalf("ListTools = %+v, %v", tools, err)
	}
	res, err := u.CallTool(ctx, "update_doc", json.RawMessage(`{"id": "d1"}`))
	if err != nil || !strings.Contains(string(res), `\"id\": \"d1\"`) {
		t.Fatalf("CallTool = %s, %v; want the arguments' bytes passed through", res, err)
	}
	u.Close(ctx)
	if len(seen) != 5 || !strings.Contains(seen[0], "session= ") || !strings.Contains(seen[2], "session=s-1 auth=Bearer at") ||
		!strings.HasPrefix(seen[4], "DELETE") {
		t.Errorf("requests = %q; want initialize, then every call on the session, then DELETE", seen)
	}
}

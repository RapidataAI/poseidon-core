package mcpgrant

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
)

// RPCRequest is the subset of a JSON-RPC message the proxy inspects.
type RPCRequest struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// ToolCall is one tools/call in a request body.
type ToolCall struct {
	ID        json.RawMessage
	Name      string
	Arguments json.RawMessage
}

// Inspection is what a client POST body asks for.
type Inspection struct {
	Batch    bool
	Requests []RPCRequest
	Calls    []ToolCall
	Blocked  []ToolCall
	// ListIDs are the ids of tools/list requests, whose responses get filtered.
	ListIDs map[string]bool
}

// Inspect parses a JSON-RPC body (single message or batch), sorting each
// tools/call by tools.allow: Calls may reach the server, Blocked never can.
func Inspect(body []byte, allow func(string) bool) (Inspection, error) {
	var in Inspection
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		in.Batch = true
		if err := json.Unmarshal(trimmed, &in.Requests); err != nil {
			return in, err
		}
	} else {
		var one RPCRequest
		if err := json.Unmarshal(trimmed, &one); err != nil {
			return in, err
		}
		in.Requests = []RPCRequest{one}
	}
	raw := []json.RawMessage{trimmed}
	if in.Batch {
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return in, err
		}
	}
	for i, msg := range raw {
		if err := errors.Join(rejectFoldedDuplicateKeys(msg), rejectFoldedDuplicateKeys(in.Requests[i].Params)); err != nil {
			return in, err
		}
	}
	in.ListIDs = map[string]bool{}
	for _, r := range in.Requests {
		switch r.Method {
		case "tools/list":
			in.ListIDs[CanonicalID(r.ID)] = true
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(r.Params, &p)
			c := ToolCall{ID: r.ID, Name: p.Name, Arguments: p.Arguments}
			if allow(p.Name) {
				in.Calls = append(in.Calls, c)
			} else {
				in.Blocked = append(in.Blocked, c)
			}
		}
	}
	return in, nil
}

// CanonicalID keys a JSON-RPC id by value, not bytes: an upstream may re-serialize 1.0 as 1 or "1"
// as 1, and a missed match would forward an unfiltered tools/list. Conflating ids only filters more.
func CanonicalID(id json.RawMessage) string {
	var v any
	if json.Unmarshal(id, &v) != nil {
		return string(id)
	}
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

var errDuplicateKey = errors.New("duplicate JSON key")

// rejectFoldedDuplicateKeys fails an object holding two keys encoding/json folds together: the body
// is forwarded as sent, so a case-sensitive upstream would read a key Inspect did not.
func rejectFoldedDuplicateKeys(obj json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(obj))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		key := foldKey(t.(string))
		if seen[key] {
			return errDuplicateKey
		}
		seen[key] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return err
		}
	}
	return nil
}

// foldKey maps every rune to the smallest of its Unicode simple-fold orbit.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		m := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			m = min(m, f)
		}
		b.WriteRune(m)
	}
	return b.String()
}

// ErrorResponse is a JSON-RPC error for id.
func ErrorResponse(id json.RawMessage, code int, msg string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}}
}

// WriteNote is appended to the description of every listed tool not annotated readOnlyHint: true,
// unless tools.unheld names it.
const WriteNote = "Requires the owner's approval: the call is held and returns a change-set id; end your turn after it."

// FilterToolsList drops tools outside allow from a tools/list result whose id is in ids, adds the allowed
// extra tools the gateway serves itself, and marks every remaining tool that is neither read-only nor
// unheld with WriteNote. Any other message comes back unchanged.
func FilterToolsList(msg []byte, ids map[string]bool, allow, unheld func(string) bool, extra []map[string]any) []byte {
	var env map[string]json.RawMessage
	if json.Unmarshal(msg, &env) != nil || !ids[CanonicalID(env["id"])] {
		return msg
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(env["result"], &result) != nil {
		return msg
	}
	var tools []map[string]any
	if json.Unmarshal(result["tools"], &tools) != nil {
		return msg
	}
	kept := make([]map[string]any, 0, len(tools)+len(extra))
	for _, t := range append(tools, extra...) {
		tool := ToolFromList(t)
		if !allow(tool.Name) {
			continue
		}
		if !tool.ReadOnly && (unheld == nil || !unheld(tool.Name)) {
			t["description"] = strings.TrimSpace(tool.Description + "\n\n" + WriteNote)
		}
		kept = append(kept, t)
	}
	result["tools"], _ = json.Marshal(kept)
	env["result"], _ = json.Marshal(result)
	out, err := json.Marshal(env)
	if err != nil {
		return msg
	}
	return out
}

// FilterJSONBody applies FilterToolsList to a plain JSON response body.
func FilterJSONBody(body []byte, ids map[string]bool, allow, unheld func(string) bool, extra []map[string]any) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var msgs []json.RawMessage
		if json.Unmarshal(trimmed, &msgs) != nil {
			return body
		}
		for i, m := range msgs {
			msgs[i] = FilterToolsList(m, ids, allow, unheld, extra)
		}
		out, err := json.Marshal(msgs)
		if err != nil {
			return body
		}
		return out
	}
	return FilterToolsList(trimmed, ids, allow, unheld, extra)
}

// FilterSSE copies an event stream from r to w, applying FilterToolsList to each event's data. flush
// runs after every event so a streamed reply is not held back until the upstream closes.
func FilterSSE(r io.Reader, w io.Writer, ids map[string]bool, allow, unheld func(string) bool, extra []map[string]any,
	flush func()) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	var other []string
	var data []string
	emit := func() error {
		if len(other) == 0 && len(data) == 0 {
			return nil
		}
		var b strings.Builder
		for _, l := range other {
			b.WriteString(l + "\n")
		}
		if len(data) > 0 {
			payload := FilterToolsList([]byte(strings.Join(data, "\n")), ids, allow, unheld, extra)
			b.WriteString("data: " + string(payload) + "\n")
		}
		b.WriteString("\n")
		other, data = nil, nil
		if _, err := io.WriteString(w, b.String()); err != nil {
			return err
		}
		if flush != nil {
			flush()
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := emit(); err != nil {
				return err
			}
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		default:
			other = append(other, line)
		}
	}
	if err := emit(); err != nil {
		return err
	}
	return sc.Err()
}

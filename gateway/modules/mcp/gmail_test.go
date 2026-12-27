package mcp

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
)

const gmailMCP = "https://gmailmcp.googleapis.com/mcp/v1"

// get_attachment, which Gmail's MCP server lacks, stages the named part of a message in the owner's
// dump, picks a lone attachment without a partId, and leaves every other server's call alone.
func TestGmailGetAttachmentStagesThePart(t *testing.T) {
	pdf := "%PDF-1.7 \xff\xfe questions"
	payloads := map[string]string{
		"one": `{"payload":{"partId":"","parts":[{"partId":"0","mimeType":"text/plain","body":{"size":3}},` +
			`{"partId":"1","mimeType":"application/pdf","filename":"Liste Fragen.pdf","body":{"attachmentId":"A1","size":30}}]}}`,
		"two": `{"payload":{"parts":[{"partId":"0","parts":[{"partId":"0.1","filename":"a.png","mimeType":"image/png",` +
			`"body":{"attachmentId":"A2"}}]},{"partId":"1","filename":"b.pdf","mimeType":"application/pdf","body":{"attachmentId":"A1"}}]}}`,
		"inline": `{"payload":{"parts":[{"partId":"0","filename":"invite.ics","mimeType":"text/calendar","body":{"data":"` +
			base64.RawURLEncoding.EncodeToString([]byte(pdf)) + `"}}]}}`,
		"none": `{"payload":{"partId":"","mimeType":"text/plain","body":{"size":3}}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/gmail/v1/users/me/messages/")
		id, att, isAtt := strings.Cut(rest, "/attachments/")
		switch {
		case isAtt && att == "A1":
			_ = json.NewEncoder(w).Encode(map[string]any{"size": len(pdf), "data": base64.URLEncoding.EncodeToString([]byte(pdf))})
		case !isAtt && payloads[id] != "":
			_, _ = w.Write([]byte(payloads[id]))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	for _, tc := range []struct {
		name, mcpURL, args string
		answered           bool
		want, staged       string
	}{
		{"lone attachment", gmailMCP, `{"messageId":"one"}`, true,
			"poseidon-api '/dump/_staged/riley@example.com/gmail/one/1/Liste Fragen.pdf' -o 'Liste Fragen.pdf'", "_staged/riley@example.com/gmail/one/1/Liste Fragen.pdf"},
		{"by partId", gmailMCP, `{"messageId":"two","partId":"1"}`, true, "gmail/two/1/b.pdf", "_staged/riley@example.com/gmail/two/1/b.pdf"},
		{"inline data", gmailMCP, `{"messageId":"inline"}`, true, "gmail/inline/0/invite.ics", "_staged/riley@example.com/gmail/inline/0/invite.ics"},
		{"ambiguous", gmailMCP, `{"messageId":"two"}`, true, `partId \"0.1\" (a.png), partId \"1\" (b.pdf)`, ""},
		{"no attachments", gmailMCP, `{"messageId":"none"}`, true, "has no attachments", ""},
		{"unknown message", gmailMCP, `{"messageId":"gone"}`, true, `"isError":true`, ""},
		{"another server", driveMCP, `{"messageId":"one"}`, false, "", ""},
	} {
		pub := &fakePublisher{}
		h := &MCPGrantHandler{Provider: mcpgrant.Provider{Name: "gmail", Title: "Gmail", MCPURL: tc.mcpURL}, Stage: pub,
			GmailAPI: srv.URL, HTTP: srv.Client()}
		in, err := mcpgrant.Inspect([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"get_attachment",`+
			`"arguments":`+tc.args+`}}`), func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		got := h.serveGmailAttachment(w, httptest.NewRequest(http.MethodPost, "/agent/mcp/gmail", nil), "riley@example.com", "tok", in)
		if got != tc.answered || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: answered %t %s, want %t containing %q", tc.name, got, w.Body, tc.answered, tc.want)
		}
		if tc.staged != "" && pub.staged[tc.staged] != pdf {
			t.Errorf("%s: staged %q, not the attachment", tc.name, pub.staged)
		}
		listed := mcpgrant.FilterJSONBody([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`), map[string]bool{"1": true},
			func(string) bool { return true }, nil, h.listedExtras())
		if strings.Contains(string(listed), toolGetAttachment) != (tc.mcpURL == gmailMCP) {
			t.Errorf("%s: tools/list %s", tc.name, listed)
		}
	}
}

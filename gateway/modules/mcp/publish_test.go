package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
)

const refBase = "https://gw.example/dump/_staged/"

// fakePublisher parses refBase<owner>/<name>?publish=1&g=<n> and links to https://pub.example/s?t=<name>.
type fakePublisher struct {
	discarded []string
	staged    map[string]string
}

func (*fakePublisher) Candidate(s string) bool { return strings.Contains(s, "_staged") }

func (*fakePublisher) Parse(s string) (dumpapi.Staged, error) {
	rest, ok := strings.CutPrefix(s, refBase)
	owner, file, _ := strings.Cut(rest, "/")
	name, q, _ := strings.Cut(file, "?")
	if !ok || q != "publish=1&g=1" || name == "" {
		return dumpapi.Staged{}, errors.New("not a ref")
	}
	return dumpapi.Staged{Ref: s, Key: "_staged/" + owner + "/" + name, Owner: owner, Generation: 1}, nil
}

func (*fakePublisher) Link(st dumpapi.Staged, exp time.Time) (string, error) {
	if time.Until(exp) > dumpapi.MaxLinkTTL {
		return "", errors.New("too long")
	}
	return "https://pub.example/s?t=" + strings.TrimPrefix(st.Key, "_staged/riley@example.com/") + "&x=<>", nil
}

func (p *fakePublisher) Discard(_ context.Context, st dumpapi.Staged) error {
	p.discarded = append(p.discarded, st.Key)
	return nil
}

func (*fakePublisher) Host() string { return "pub.example" }

// StagedBy takes a person's handle to be their id, as an existing person's is their old email.
func (*fakePublisher) StagedBy(_ context.Context, st dumpapi.Staged, userID string) bool {
	return st.Owner == userID
}

func (p *fakePublisher) Open(_ context.Context, st dumpapi.Staged) (io.ReadCloser, dumpapi.File, error) {
	body, ok := p.staged[st.Key]
	if !ok {
		return nil, dumpapi.File{}, errors.New("gone")
	}
	return io.NopCloser(strings.NewReader(body)), dumpapi.File{Staged: st, Size: int64(len(body)),
		ContentType: "application/pdf"}, nil
}

func (p *fakePublisher) Stage(_ context.Context, owner, path, ct string, r io.Reader, limit int64,
) (dumpapi.File, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return dumpapi.File{}, errors.New("too large")
	}
	key := "_staged/" + owner + "/" + path
	if p.staged == nil {
		p.staged = map[string]string{}
	}
	p.staged[key] = string(b)
	return dumpapi.File{Staged: dumpapi.Staged{Ref: refBase + owner + "/" + path + "?publish=1&g=1", Key: key, Owner: owner,
		Generation: 1}, Path: "/dump/" + key, Size: int64(len(b)), ContentType: ct}, nil
}

type recordingSender struct{ sent []string }

func (r *recordingSender) Call(_ context.Context, _ string, args json.RawMessage) (json.RawMessage, error) {
	r.sent = append(r.sent, string(args))
	if strings.Contains(string(args), "fail") {
		return json.RawMessage(`{"isError":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*recordingSender) Close(context.Context) {}

// A publishRef becomes a link only as a whole string at an image-fetch field, every other byte as
// approved; anywhere else, or another person's, fails the set before anything is sent. A staged
// image is discarded after the last call naming it succeeds, never after a failure.
func TestStagedImagesBecomeLinksWhereGoogleFetches(t *testing.T) {
	ref := func(owner, name string) string { return refBase + owner + "/" + name + "?publish=1&g=1" }
	a, b := ref("riley@example.com", "a.png"), ref("riley@example.com", "b.png")
	for _, tc := range []struct {
		name      string
		calls     []string
		sent      []string
		discarded []string
		refused   string
	}{
		{name: "unmarked", calls: []string{`{"requests":[ {"insertText":{"text":"hi"}} ]}`},
			sent: []string{`{"requests":[ {"insertText":{"text":"hi"}} ]}`}},
		{name: "slides createImage", calls: []string{`{"presentationId":"p", "requests":[{"createImage":{"url": "` + a + `" ,"x":1}}]}`},
			sent:      []string{`{"presentationId":"p", "requests":[{"createImage":{"url": "https://pub.example/s?t=a.png&x=<>" ,"x":1}}]}`},
			discarded: []string{"_staged/riley@example.com/a.png"}},
		{name: "every image field", calls: []string{`{"r":[{"replaceImage":{"url":"` + a + `"}},{"replaceAllShapesWithImage":{"imageUrl":"` + b +
			`"}},{"updatePageProperties":{"pageProperties":{"pageBackgroundFill":{"stretchedPictureFill":{"contentUrl":"` + a + `"}}}}}]}`,
			`{"requests":[{"insertInlineImage":{"uri":"` + b + `"}},{"replaceImage":{"uri":"` + a + `"}}]}`},
			sent: []string{`{"r":[{"replaceImage":{"url":"https://pub.example/s?t=a.png&x=<>"}},{"replaceAllShapesWithImage":{"imageUrl":"https://pub.example/s?t=b.png&x=<>"}},` +
				`{"updatePageProperties":{"pageProperties":{"pageBackgroundFill":{"stretchedPictureFill":{"contentUrl":"https://pub.example/s?t=a.png&x=<>"}}}}}]}`,
				`{"requests":[{"insertInlineImage":{"uri":"https://pub.example/s?t=b.png&x=<>"}},{"replaceImage":{"uri":"https://pub.example/s?t=a.png&x=<>"}}]}`},
			discarded: []string{"_staged/riley@example.com/b.png", "_staged/riley@example.com/a.png"}},
		{name: "kept after a failure", calls: []string{`{"createImage":{"url":"` + a + `"},"fail":1}`},
			sent: []string{`{"createImage":{"url":"https://pub.example/s?t=a.png&x=<>"},"fail":1}`}},
		{name: "escaped in JSON", calls: []string{`{"createImage":{"url":"` + strings.Replace(a, "_staged", `_staged`, 1) + `"}}`},
			sent: []string{`{"createImage":{"url":"https://pub.example/s?t=a.png&x=<>"}}`}, discarded: []string{"_staged/riley@example.com/a.png"}},
		{name: "in text", calls: []string{`{"createImage":{"url":"` + a + `"}}`, `{"insertText":{"text":"` + a + `"}}`},
			refused: "call 2: a staged link can only be " + stagedPlaces + ", not insertText.text"},
		{name: "as a link", calls: []string{`{"updateTextStyle":{"textStyle":{"link":{"url":"` + a + `"}}}}`}, refused: "not link.url"},
		{name: "gone after its day", calls: []string{`{"insertText":{"text":"hi"}}`, `{"createImage":{"url":"` +
			ref("riley@example.com", "old.png") + `"}}`}, refused: "call 2: the staged file is gone"},
		{name: "in an array", calls: []string{`{"createImage":{"url":["` + a + `"]}}`}, refused: "not an array item"},
		{name: "inside a string", calls: []string{`{"createImage":{"url":"x ` + a + `"}}`}, refused: "is not a publishRef"},
		{name: "another owner's", calls: []string{`{"createImage":{"url":"` + ref("ana@example.com", "a.png") + `"}}`}, refused: "another person"},
	} {
		pub, up := &fakePublisher{staged: map[string]string{"_staged/riley@example.com/a.png": "a",
			"_staged/riley@example.com/b.png": "b"}}, &recordingSender{}
		set := &mcpchanges.Set{OwnerID: "riley@example.com"}
		for _, c := range tc.calls {
			set.Calls = append(set.Calls, mcpchanges.Call{Arguments: c})
		}
		last, err := checkStaged(t.Context(), pub, set)
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.refused)
			}
			if p := publishesOf(t.Context(), pub, set); p == nil || p.Error == "" {
				t.Errorf("%s: the card does not warn: %+v", tc.name, p)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		s := &publishingSender{Sender: up, pub: pub, owner: set.OwnerID, last: last}
		ctx, cancel := context.WithTimeout(context.Background(), mcpchanges.ExecuteTimeout)
		for _, c := range set.Calls {
			_, _ = s.Call(ctx, "update", json.RawMessage(c.Arguments))
		}
		cancel()
		if strings.Join(up.sent, "\n") != strings.Join(tc.sent, "\n") {
			t.Errorf("%s: sent\n%s\nwant\n%s", tc.name, strings.Join(up.sent, "\n"), strings.Join(tc.sent, "\n"))
		}
		if strings.Join(pub.discarded, ",") != strings.Join(tc.discarded, ",") {
			t.Errorf("%s: discarded %v, want %v", tc.name, pub.discarded, tc.discarded)
		}
		if p := publishesOf(t.Context(), pub, set); (p != nil) != (len(tc.discarded) > 0 || tc.name == "kept after a failure") {
			t.Errorf("%s: card shows %+v", tc.name, p)
		}
	}
}

// A Gmail create_draft's staged attachments reach Gmail as base64 bytes, unheld or approved alike;
// a staged link anywhere else in the draft, another person's, or over the size cap is refused.
func TestGmailAttachmentsCarryStagedBytes(t *testing.T) {
	const gmailMCP = "https://gmailmcp.googleapis.com/mcp/v1"
	ref := func(owner, name string) string { return refBase + owner + "/" + name + "?publish=1&g=1" }
	a, b := ref("riley@example.com", "a.pdf"), ref("riley@example.com", "b.pdf")
	att := func(content string) string {
		return `{"to":["x@example.com"],"attachments":[{"filename":"f","content":"` + content + `"}]}`
	}
	big := strings.Repeat("x", maxInlineAttachments+1)
	for _, tc := range []struct {
		name, mcpURL, args string
		sent, refused      string
		// forwards marks a refusal only approval makes: unheld, a draft naming no staged attachment goes as is.
		forwards bool
	}{
		{name: "inlined", mcpURL: gmailMCP, args: att(a), sent: att("JVBERg==")},
		{name: "two attachments", mcpURL: gmailMCP,
			args: `{"attachments":[{"content":"` + a + `"},{"content":"` + b + `","filename":"b"}]}`,
			sent: `{"attachments":[{"content":"JVBERg=="},{"content":"YmI=","filename":"b"}]}`},
		{name: "plain base64", mcpURL: gmailMCP, args: att("JVBERg=="), sent: att("JVBERg==")},
		{name: "in the body", mcpURL: gmailMCP, args: `{"body":"` + a + `"}`, refused: "not body", forwards: true},
		{name: "in the body beside one", mcpURL: gmailMCP, args: `{"body":"` + a + `","attachments":[{"content":"` + a + `"}]}`,
			refused: "not body"},
		{name: "another owner's", mcpURL: gmailMCP, args: att(ref("ana@example.com", "a.pdf")), refused: "another person",
			forwards: true},
		{name: "over the cap", mcpURL: gmailMCP, args: att(ref("riley@example.com", "big.pdf")), refused: "attachments over 25.0 MB"},
		{name: "another server", mcpURL: "https://mail.example/mcp", args: att(a), refused: "not attachments[].content"},
	} {
		pub := &fakePublisher{staged: map[string]string{"_staged/riley@example.com/a.pdf": "%PDF", "_staged/riley@example.com/b.pdf": "bb",
			"_staged/riley@example.com/big.pdf": big}}
		h := &MCPGrantHandler{Provider: mcpgrant.Provider{Name: "gmail", MCPURL: tc.mcpURL}, Stage: pub}
		in, err := mcpgrant.Inspect([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"create_draft",`+
			`"arguments":`+tc.args+`}}`), func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		body, answered := h.inlineAttachments(w, httptest.NewRequest(http.MethodPost, "/agent/mcp/gmail", nil), "riley@example.com", in)
		unheld := tc.args
		if body != nil {
			var env struct {
				Params struct{ Arguments json.RawMessage } `json:"params"`
			}
			_ = json.Unmarshal(body, &env)
			unheld = string(env.Params.Arguments)
		}

		set := &mcpchanges.Set{OwnerID: "riley@example.com", MCPURL: tc.mcpURL,
			Calls: []mcpchanges.Call{{Tool: "create_draft", Arguments: tc.args}}}
		up := &recordingSender{}
		last, herr := checkStaged(t.Context(), pub, set)
		if herr == nil {
			s := &publishingSender{Sender: up, pub: pub, owner: "riley@example.com", mcpURL: tc.mcpURL, last: last}
			_, herr = s.Call(context.Background(), "create_draft", json.RawMessage(tc.args))
		}

		if tc.refused != "" {
			if tc.forwards && (answered || body != nil) {
				t.Errorf("%s: unheld answered %t body %s, want it forwarded", tc.name, answered, body)
			}
			if tc.mcpURL == gmailMCP && !tc.forwards && (!answered || !strings.Contains(w.Body.String(), tc.refused)) {
				t.Errorf("%s: unheld answered %t %s, want %q", tc.name, answered, w.Body, tc.refused)
			}
			if herr == nil || !strings.Contains(herr.Error(), tc.refused) {
				t.Errorf("%s: held err %v, want %q", tc.name, herr, tc.refused)
			}
			continue
		}
		if answered || unheld != tc.sent || herr != nil || strings.Join(up.sent, "") != tc.sent {
			t.Errorf("%s: unheld %t %s, held %v %v, want %s", tc.name, answered, unheld, herr, up.sent, tc.sent)
		}
	}
}

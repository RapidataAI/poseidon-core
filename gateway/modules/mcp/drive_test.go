package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
)

const driveMCP = "https://drivemcp.googleapis.com/mcp/v1"

// fakeDrive serves files.get metadata and media for files, and one resumable upload it records.
func fakeDrive(t *testing.T, files map[string]driveFile, content map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var uploads []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer tok":
		case "Bearer readonly":
			http.Error(w, `{"error":{"code":403,"message":"Request had insufficient authentication scopes.",`+
				`"errors":[{"reason":"insufficientPermissions"}],"status":"PERMISSION_DENIED"}}`, http.StatusForbidden)
			return
		default:
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload/drive/v3/files":
			b, _ := io.ReadAll(r.Body)
			uploads = append(uploads, "meta "+string(b)+" "+r.Header.Get("X-Upload-Content-Length"))
			w.Header().Set("Location", srv.URL+"/upload/session/1")
		case r.Method == http.MethodPut && r.URL.Path == "/upload/session/1":
			b, _ := io.ReadAll(r.Body)
			uploads = append(uploads, "body "+string(b))
			_, _ = io.WriteString(w, `{"id":"new"}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/links/"):
			_, _ = io.WriteString(w, content[strings.TrimPrefix(r.URL.Path, "/links/")+"#"+r.URL.Query().Get("m")])
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/export"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/drive/v3/files/"), "/export")
			_, _ = io.WriteString(w, content[id+"@"+r.URL.Query().Get("mimeType")])
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/drive/v3/files/"):
			id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
			f, ok := files[id]
			switch {
			case !ok:
				http.Error(w, "not found", http.StatusNotFound)
			case r.URL.Query().Get("alt") == "media":
				_, _ = io.WriteString(w, content[id])
			default:
				_ = json.NewEncoder(w).Encode(f)
			}
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &uploads
}

// A Drive download or Google-native export whose base64, twice over, would pass the inline response
// cap lands in the owner's staged dump; a small one, a default text export or another server forwards.
func TestDriveDownloadsOverTheInlineCapGoToTheDump(t *testing.T) {
	big := strings.Repeat("v", driveInlineLimit+1)
	files := map[string]driveFile{
		"big":    {ID: "big", Name: "user/video.mp4", MimeType: "video/mp4", Size: fmt.Sprint(driveInlineLimit + 1)},
		"small":  {ID: "small", Name: "a.pdf", MimeType: "application/pdf", Size: fmt.Sprint(driveInlineLimit)},
		"doc":    {ID: "doc", Name: "Doc", MimeType: "application/vnd.google-apps.document"},
		"slides": {ID: "slides", Name: "Deck", MimeType: "application/vnd.google-apps.presentation"},
		"huge":   {ID: "huge", Name: "h.zip", MimeType: "application/zip", Size: "99999999999"},
	}
	srv, _ := fakeDrive(t, files, map[string]string{"big": big, "doc@application/pdf": "small pdf", "slides#application/pdf": big})
	slides := files["slides"]
	slides.ExportLinks = map[string]string{"application/pdf": srv.URL + "/links/slides?m=application/pdf"}
	files["slides"] = slides
	linked, _ := fakeDrive(t, nil, nil)
	for _, tc := range []struct {
		name, mcpURL, file, export string
		answered                   bool
		want, staged               string
	}{
		{"big", driveMCP, "big", "", true, "poseidon-api '/dump/_staged/riley@example.com/drive/big/user_video.mp4' -o 'user_video.mp4'",
			"_staged/riley@example.com/drive/big/user_video.mp4"},
		{"small", driveMCP, "small", "", false, "", ""},
		{"google doc as text", driveMCP, "doc", "", false, "", ""},
		{"small export", driveMCP, "doc", "application/pdf", false, "", ""},
		{"big export", driveMCP, "slides", "application/pdf", true, "/dump/_staged/riley@example.com/drive/slides/Deck.pdf", "_staged/riley@example.com/drive/slides/Deck.pdf"},
		{"over the dump cap", driveMCP, "huge", "", true, `"isError":true`, ""},
		{"missing", driveMCP, "gone", "", false, "", ""},
		{"another server", "https://mail.example/mcp", "big", "", false, "", ""},
	} {
		pub := &fakePublisher{}
		h := &MCPGrantHandler{Provider: mcpgrant.Provider{Name: "gdrive", MCPURL: tc.mcpURL}, Stage: pub,
			DriveAPI: srv.URL, HTTP: srv.Client()}
		in, err := mcpgrant.Inspect([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"download_file_content",`+
			`"arguments":{"fileId":"`+tc.file+`","exportMimeType":"`+tc.export+`"}}}`), func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		got := h.serveDriveDownload(w, httptest.NewRequest(http.MethodPost, "/agent/mcp/gdrive", nil), "riley@example.com", "tok", in)
		if got != tc.answered || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: answered %t %s, want %t containing %q", tc.name, got, w.Body, tc.answered, tc.want)
		}
		if tc.staged != "" && pub.staged[tc.staged] != big {
			t.Errorf("%s: staged %d objects, not the file", tc.name, len(pub.staged))
		}
	}
	d := driveAPI{Base: srv.URL, HTTP: srv.Client(), Token: "tok"}
	for link, owned := range map[string]bool{srv.URL + "/links/x": true, "https://docs.google.com/export?id=x": true,
		"http://docs.google.com/x": false, linked.URL + "/links/x": false, "https://evil.example/x": false, "": false} {
		if d.ownsLink(link) != owned {
			t.Errorf("ownsLink(%q) = %t, want %t", link, !owned, owned)
		}
	}
}

// Approving a Drive create_file whose base64Content is a staged file uploads that file on the
// owner's token, converting Office and CSV types unless told not to, and discards it; a staged
// file anywhere else fails the set before anything is sent.
func TestDriveCreateFileUploadsAStagedFile(t *testing.T) {
	srv, uploads := fakeDrive(t, nil, nil)
	ref := refBase + "riley@example.com/r.pdf?publish=1&g=1"
	for _, tc := range []struct {
		name, mcpURL, tool, args, refused, token, failed, meta string
	}{
		{name: "upload", mcpURL: driveMCP, tool: "create_file",
			args: `{"title":"R","parentId":"p1","base64Content":"` + ref + `"}`},
		{name: "xlsx converts", mcpURL: driveMCP, tool: "create_file", meta: `{"mimeType":"application/vnd.google-apps.spreadsheet","name":"R"}`,
			args: `{"title":"R","contentMimeType":"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet","base64Content":"` + ref + `"}`},
		{name: "csv converts", mcpURL: driveMCP, tool: "create_file", meta: `{"mimeType":"application/vnd.google-apps.spreadsheet","name":"R"}`,
			args: `{"title":"R","contentMimeType":"text/csv; charset=utf-8","base64Content":"` + ref + `"}`},
		{name: "docx converts", mcpURL: driveMCP, tool: "create_file", meta: `{"mimeType":"application/vnd.google-apps.document","name":"R"}`,
			args: `{"title":"R","contentMimeType":"application/vnd.openxmlformats-officedocument.wordprocessingml.document","base64Content":"` + ref + `"}`},
		{name: "conversion disabled", mcpURL: driveMCP, tool: "create_file", meta: `{"mimeType":"application/vnd.ms-powerpoint","name":"R"}`,
			args: `{"title":"R","contentMimeType":"application/vnd.ms-powerpoint","disableConversionToGoogleType":true,"base64Content":"` + ref + `"}`},
		{name: "pregenerated id keeps the type", mcpURL: driveMCP, tool: "create_file", meta: `{"id":"g1","mimeType":"text/csv","name":"R"}`,
			args: `{"title":"R","contentMimeType":"text/csv","pregeneratedId":"g1","base64Content":"` + ref + `"}`},
		{name: "not drive", mcpURL: "https://mail.example/mcp", tool: "create_file",
			args: `{"title":"R","base64Content":"` + ref + `"}`, refused: "not base64Content"},
		{name: "another tool", mcpURL: driveMCP, tool: "copy_file",
			args: `{"base64Content":"` + ref + `"}`, refused: "not base64Content"},
		{name: "nested", mcpURL: driveMCP, tool: "create_file",
			args: `{"x":{"base64Content":"` + ref + `"}}`, refused: "not x.base64Content"},
		{name: "two files", mcpURL: driveMCP, tool: "create_file",
			args: `{"base64Content":"` + ref + `","content":"` + ref + `"}`, refused: errOneStagedFile.Error()},
		{name: "grant without drive.file", mcpURL: driveMCP, tool: "create_file", token: "readonly",
			args:   `{"title":"R","base64Content":"` + ref + `"}`,
			failed: "Google Drive grant lacks a scope this server now needs; the owner reconnects it in Poseidon Settings"},
	} {
		*uploads = nil
		pub := &fakePublisher{staged: map[string]string{"_staged/riley@example.com/r.pdf": "%PDF"}}
		set := &mcpchanges.Set{OwnerID: "riley@example.com", MCPURL: tc.mcpURL,
			Calls: []mcpchanges.Call{{Tool: tc.tool, Arguments: tc.args}}}
		last, err := checkStaged(t.Context(), pub, set)
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.refused)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if p := publishesOf(t.Context(), pub, set); p == nil || len(p.Files) != 1 || len(p.Images) != 0 {
			t.Errorf("%s: card shows %+v", tc.name, p)
		}
		up := &recordingSender{}
		s := &publishingSender{Sender: up, pub: pub, owner: "riley@example.com", mcpURL: tc.mcpURL, last: last,
			drive: &driveAPI{Base: srv.URL, HTTP: srv.Client(), Token: cmp.Or(tc.token, "tok"), Title: "Google Drive"}}
		res, err := s.Call(context.Background(), tc.tool, json.RawMessage(tc.args))
		if tc.failed != "" {
			if err == nil || err.Error() != tc.failed {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.failed)
			}
			continue
		}
		want := "meta " + cmp.Or(tc.meta, `{"mimeType":"application/pdf","name":"R","parents":["p1"]}`) + " 4\n" + `body %PDF`
		if err != nil || !strings.Contains(string(res), `\"id\":\"new\"`) || strings.Join(*uploads, "\n") != want ||
			len(up.sent) != 0 || strings.Join(pub.discarded, ",") != "_staged/riley@example.com/r.pdf" {
			t.Errorf("%s: res %s err %v uploads %q upstream %v discarded %v", tc.name, res, err, *uploads, up.sent, pub.discarded)
		}
	}
}

// An unheld Drive create_file naming a staged file is uploaded by the gateway, not forwarded with
// the publishRef as its content; one naming none, or another server, is left to forward.
func TestUnheldDriveCreateFileUploadsAStagedFile(t *testing.T) {
	srv, uploads := fakeDrive(t, nil, nil)
	ref := refBase + "riley@example.com/r.pdf?publish=1&g=1"
	for _, tc := range []struct {
		name, mcpURL, args string
		answered           bool
		want               string
	}{
		{"upload", driveMCP, `{"title":"R","parentId":"p1","base64Content":"` + ref + `"}`, true, `\"id\":\"new\"`},
		{"inline content", driveMCP, `{"title":"R","base64Content":"JVBERg=="}`, false, ""},
		{"another owner", driveMCP, `{"base64Content":"` + refBase + `ada@example.com/r.pdf?publish=1&g=1"}`, true,
			"another person"},
		{"another server", "https://mail.example/mcp", `{"base64Content":"` + ref + `"}`, false, ""},
	} {
		*uploads = nil
		pub := &fakePublisher{staged: map[string]string{"_staged/riley@example.com/r.pdf": "%PDF"}}
		h := &MCPGrantHandler{Provider: mcpgrant.Provider{Name: "gdrive", MCPURL: tc.mcpURL}, Stage: pub,
			DriveAPI: srv.URL, HTTP: srv.Client()}
		in, err := mcpgrant.Inspect([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"create_file",`+
			`"arguments":`+tc.args+`}}`), func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		got := h.serveDriveCreate(w, httptest.NewRequest(http.MethodPost, "/agent/mcp/gdrive", nil), "riley@example.com", "tok", in)
		if got != tc.answered || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: answered %t %s, want %t containing %q", tc.name, got, w.Body, tc.answered, tc.want)
		}
		if uploaded := len(*uploads) > 0; uploaded != (tc.name == "upload") ||
			uploaded != (strings.Join(pub.discarded, ",") == "_staged/riley@example.com/r.pdf") {
			t.Errorf("%s: uploads %q discarded %v", tc.name, *uploads, pub.discarded)
		}
	}
}

// Google's MCP server answers trash_file with a confirmation nobody can give there; the approved call goes to
// the Drive API, and every other tool still goes to the MCP server.
func TestApprovedTrashGoesThroughTheDriveAPI(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(body)
		if strings.HasSuffix(r.URL.Path, "/gone") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"f1","trashed":true}`))
	}))
	defer srv.Close()
	mcp := &toolRecorder{}
	s := driveSender{Sender: mcp, drive: &driveAPI{Base: srv.URL, HTTP: srv.Client(), Token: "tok", Title: "Google Drive"}}
	res, err := s.Call(context.Background(), toolTrashFile, json.RawMessage(`{"fileId":"f1"}`))
	if want := `PATCH /drive/v3/files/f1 Bearer tok {"trashed":true}`; err != nil || got != want || !strings.Contains(string(res), "trashed") {
		t.Errorf("sent %q, answered %s, %v", got, res, err)
	}
	for _, args := range []string{`{"fileId":"gone"}`, `{}`, `{"fileId":"f1","fileId":null}`} {
		if _, err := s.Call(context.Background(), toolTrashFile, json.RawMessage(args)); err == nil {
			t.Errorf("trash %s succeeded", args)
		}
	}
	if _, err := s.Call(context.Background(), "copy_file", json.RawMessage(`{}`)); err != nil || mcp.tools != "copy_file" {
		t.Errorf("other tools = %q, %v", mcp.tools, err)
	}
}

type toolRecorder struct {
	mcpchanges.Sender
	tools string
}

func (r *toolRecorder) Call(_ context.Context, tool string, _ json.RawMessage) (json.RawMessage, error) {
	r.tools += tool
	return json.RawMessage(`{}`), nil
}

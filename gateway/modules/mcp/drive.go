package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
)

const (
	// driveMCPHost is Google's Drive MCP server, whose files travel base64 inside JSON-RPC.
	driveMCPHost = "drivemcp.googleapis.com"
	// driveInlineResponse is the largest download_file_content response left inline, under the
	// client's 16 MB MCP response cap.
	driveInlineResponse = 12 << 20
	driveAPIBase        = "https://www.googleapis.com"
	googleAppsMime      = "application/vnd.google-apps."
	toolDownload        = "download_file_content"
	toolCreateFile      = "create_file"
	toolTrashFile       = "trash_file"
	contentTypeHeader   = "Content-Type"
)

func isDrive(mcpURL string) bool { return hostIs(mcpURL, driveMCPHost) }

func hostIs(mcpURL, host string) bool {
	u, err := url.Parse(mcpURL)
	return err == nil && strings.EqualFold(u.Hostname(), host)
}

// driveAPI calls the Drive REST API on the token the owner granted the Drive MCP server.
type driveAPI struct {
	Base  string
	HTTP  *http.Client
	Token string
	Title string
}

type driveFile struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	MimeType    string            `json:"mimeType"`
	Size        string            `json:"size"`
	ExportLinks map[string]string `json:"exportLinks"`
}

// driveInlineLimit is the largest file Drive's download_file_content answers within
// driveInlineResponse: the response carries the file's base64 twice, as text and structuredContent.
const driveInlineLimit = driveInlineResponse / 2 / 4 * 3

func allowGoogleDownloadRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != "https" {
		return http.ErrUseLastResponse
	}
	host := strings.ToLower(req.URL.Hostname())
	if !strings.HasSuffix(host, ".google.com") && !strings.HasSuffix(host, ".googleusercontent.com") &&
		host != "google.com" && host != "googleusercontent.com" {
		return http.ErrUseLastResponse
	}
	if len(via) > 0 && !strings.EqualFold(via[len(via)-1].URL.Host, req.URL.Host) {
		req.Header.Del("Authorization")
	}
	return nil
}

func (d driveAPI) do(ctx context.Context, method, u string, body io.Reader, hdr http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, hdr)
	req.Header.Set("Authorization", "Bearer "+d.Token)
	if n := hdr.Get("Content-Length"); n != "" {
		req.ContentLength, _ = strconv.ParseInt(n, 10, 64)
	}
	client := d.HTTP
	if client != nil {
		cp := *client
		cp.CheckRedirect = allowGoogleDownloadRedirect
		client = &cp
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		if mcpgrant.InsufficientScope(resp.StatusCode, resp.Header, raw) {
			return nil, mcpgrant.ScopeError(d.Title)
		}
		return nil, fmt.Errorf("%s answered %d: %s", cmp.Or(d.Title, "Google Drive"), resp.StatusCode,
			strings.TrimSpace(string(raw)))
	}
	return resp, nil
}

func (d driveAPI) fileURL(id string) string {
	return d.Base + "/drive/v3/files/" + url.PathEscape(id)
}

func (d driveAPI) metadata(ctx context.Context, id string) (driveFile, error) {
	resp, err := d.do(ctx, http.MethodGet,
		d.fileURL(id)+"?fields=id,name,mimeType,size,exportLinks&supportsAllDrives=true", nil, nil)
	if err != nil {
		return driveFile{}, err
	}
	defer resp.Body.Close()
	var f driveFile
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&f)
	return f, err
}

func (d driveAPI) media(ctx context.Context, id, revision string) (io.ReadCloser, error) {
	u := d.fileURL(id)
	if revision != "" {
		u += "/revisions/" + url.PathEscape(revision)
	}
	resp, err := d.do(ctx, http.MethodGet, u+"?alt=media&supportsAllDrives=true", nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// export streams a Google-native file converted to the type as: through its export link, which has no size cap,
// else files.export, which refuses exports over 10 MB.
func (d driveAPI) export(ctx context.Context, f driveFile, as string) (io.ReadCloser, error) {
	u := d.fileURL(f.ID) + "/export?mimeType=" + url.QueryEscape(as)
	if link := f.ExportLinks[as]; d.ownsLink(link) {
		u = link
	}
	resp, err := d.do(ctx, http.MethodGet, u, nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// trash moves a file to the owner's bin, where they can restore it.
func (d driveAPI) trash(ctx context.Context, id string) (json.RawMessage, error) {
	resp, err := d.do(ctx, http.MethodPatch, d.fileURL(id)+"?supportsAllDrives=true&fields=id,name,trashed",
		strings.NewReader(`{"trashed":true}`), http.Header{contentTypeHeader: {"application/json; charset=UTF-8"}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 64<<10))
}

// driveSender sends an approved trash_file through the Drive API. Google's MCP server answers it with a
// confirmation card for the client's user, on every endpoint, and here that person approved this very call.
type driveSender struct {
	mcpchanges.Sender
	drive *driveAPI
}

func (s driveSender) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	if tool != toolTrashFile {
		return s.Sender.Call(ctx, tool, args)
	}
	var a struct {
		FileID string `json:"fileId"`
	}
	err := json.Unmarshal(args, &a)
	// Exactly this one key: a repeated or extra one could show the approver another file than Go reads here.
	var sent bytes.Buffer
	want, _ := json.Marshal(map[string]string{"fileId": a.FileID})
	if err != nil || a.FileID == "" || json.Compact(&sent, args) != nil || !bytes.Equal(sent.Bytes(), want) {
		return nil, errors.New("trash_file takes one fileId and nothing else")
	}
	file, err := s.drive.trash(ctx, a.FileID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(toolResult(string(file), false))
}

// ownsLink reports a link the owner's token may be sent to: Google Docs' export host or the API's own.
func (d driveAPI) ownsLink(link string) bool {
	u, err := url.Parse(link)
	if err != nil || link == "" {
		return false
	}
	base, _ := url.Parse(d.Base)
	return (u.Scheme == "https" && strings.EqualFold(u.Hostname(), "docs.google.com")) ||
		(base != nil && u.Scheme == base.Scheme && u.Host == base.Host)
}

// upload creates a file from r in one resumable session, returning Drive's file resource.
func (d driveAPI) upload(ctx context.Context, meta map[string]any, f dumpapi.File, r io.Reader,
) (json.RawMessage, error) {
	body, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	resp, err := d.do(ctx, http.MethodPost, d.Base+"/upload/drive/v3/files?uploadType=resumable&supportsAllDrives=true"+
		"&fields=id,name,mimeType,size,parents,webViewLink", bytes.NewReader(body), http.Header{
		contentTypeHeader:         {"application/json; charset=UTF-8"},
		"X-Upload-Content-Type":   {f.ContentType},
		"X-Upload-Content-Length": {strconv.FormatInt(f.Size, 10)},
	})
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	session := resp.Header.Get("Location")
	if !strings.HasPrefix(session, d.Base+"/") {
		return nil, fmt.Errorf("google Drive returned an unexpected upload session %q", session)
	}
	resp, err = d.do(ctx, http.MethodPut, session, r, http.Header{
		contentTypeHeader: {f.ContentType}, "Content-Length": {strconv.FormatInt(f.Size, 10)}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 64<<10))
}

// googleTargets maps an Office or CSV type to the Google type Drive converts it to on upload.
var googleTargets = map[string]string{
	"text/csv":                 googleAppsMime + "spreadsheet",
	"application/vnd.ms-excel": googleAppsMime + "spreadsheet",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": googleAppsMime + "spreadsheet",
	"application/msword": googleAppsMime + "document",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   googleAppsMime + "document",
	"application/vnd.ms-powerpoint":                                             googleAppsMime + "presentation",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": googleAppsMime + "presentation",
}

// driveTargetMime is the mimeType a staged upload asks Drive to store, converting like the Drive
// MCP's create_file unless conversion is disabled or a pregenerated id forbids it.
func driveTargetMime(contentType string, disable bool, pregeneratedID string) string {
	base, _, err := mime.ParseMediaType(contentType)
	if target, ok := googleTargets[base]; ok && err == nil && !disable && pregeneratedID == "" {
		return target
	}
	return contentType
}

// createFromStaged sends a Drive create_file whose content is a staged file through Drive's REST
// upload: Drive's MCP would need the whole file inline in the call.
func createFromStaged(ctx context.Context, d driveAPI, pub dumpapi.Publisher, st dumpapi.Staged, args json.RawMessage,
) (json.RawMessage, error) {
	var a struct {
		Title           string `json:"title"`
		ParentID        string `json:"parentId"`
		ContentMimeType string `json:"contentMimeType"`
		PregeneratedID  string `json:"pregeneratedId"`
		DisableConvert  bool   `json:"disableConversionToGoogleType"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, err
	}
	rc, f, err := pub.Open(ctx, st)
	if err != nil {
		return nil, fmt.Errorf("the staged file is gone (staged files live a day): %w", err)
	}
	defer rc.Close()
	if a.ContentMimeType != "" {
		f.ContentType = a.ContentMimeType
	}
	meta := map[string]any{"name": a.Title, "mimeType": driveTargetMime(f.ContentType, a.DisableConvert, a.PregeneratedID)}
	if a.ParentID != "" {
		meta["parents"] = []string{a.ParentID}
	}
	if a.PregeneratedID != "" {
		meta["id"] = a.PregeneratedID
	}
	file, err := d.upload(ctx, meta, f, rc)
	if err != nil {
		return nil, err
	}
	return json.Marshal(toolResult(string(file), false))
}

// serveDriveDownload answers a Drive download over the upstream's inline cap by streaming the file
// into the owner's staged dump prefix; false leaves the call to forward.
func (h *MCPGrantHandler) serveDriveDownload(w http.ResponseWriter, r *http.Request, owner, token string,
	in mcpgrant.Inspection) bool {
	if h.Stage == nil || !isDrive(h.Provider.MCPURL) || in.Batch || len(in.Calls) != 1 ||
		in.Calls[0].Name != toolDownload {
		return false
	}
	ctx, c := r.Context(), in.Calls[0]
	var args struct {
		FileID     string `json:"fileId"`
		RevisionID string `json:"revisionId"`
		ExportMime string `json:"exportMimeType"`
	}
	if json.Unmarshal(c.Arguments, &args) != nil || args.FileID == "" {
		return false
	}
	d := driveAPI{Base: h.driveBase(), HTTP: h.client(), Token: token, Title: h.Provider.Title}
	f, err := d.metadata(ctx, args.FileID)
	if err != nil {
		slog.WarnContext(ctx, "mcp grant: drive metadata failed", "file", args.FileID, "error", err)
		return false
	}
	var body io.ReadCloser
	mimeType := f.MimeType
	if strings.HasPrefix(f.MimeType, googleAppsMime) {
		if args.ExportMime == "" {
			return false
		}
		if body, err = d.export(ctx, f, args.ExportMime); err != nil {
			slog.WarnContext(ctx, "mcp grant: drive export failed", "file", args.FileID, "error", err)
			return false
		}
		head, err := io.ReadAll(io.LimitReader(body, driveInlineLimit+1))
		if err != nil || int64(len(head)) <= driveInlineLimit {
			body.Close()
			return false
		}
		body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), body), body}
		mimeType = args.ExportMime
		if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 && !strings.HasSuffix(f.Name, exts[0]) {
			f.Name += exts[0]
		}
	} else {
		size, _ := strconv.ParseInt(f.Size, 10, 64)
		if size <= driveInlineLimit {
			return false
		}
		if size > dumpapi.MaxStagedFile {
			writeToolError(w, c.ID, fmt.Sprintf("%s is %s; files up to %s download through the dump", f.Name,
				sizeText(size), sizeText(dumpapi.MaxStagedFile)))
			return true
		}
		if body, err = d.media(ctx, args.FileID, args.RevisionID); err != nil {
			writeToolError(w, c.ID, "downloading "+f.Name+" failed: "+err.Error())
			return true
		}
	}
	defer body.Close()
	name := stagedName(f.Name)
	file, err := h.Stage.Stage(ctx, owner, "drive/"+args.FileID+"/"+name, mimeType, body, dumpapi.MaxStagedFile)
	if err != nil {
		slog.ErrorContext(ctx, "mcp grant: staging a drive download failed", "file", args.FileID, "error", err)
		writeToolError(w, c.ID, "saving "+f.Name+" to the dump failed")
		return true
	}
	slog.InfoContext(ctx, "mcp grant: drive download staged", "file", args.FileID, "key", file.Key, "bytes", file.Size)
	text := fmt.Sprintf("%s is %s, over the %s Google Drive can return inline under the 16 MB MCP response cap, "+
		"so the gateway saved it to your owner's dump (owner-only, deleted after a day).\n"+
		"Fetch it: poseidon-api '%s' -o %s\n"+
		"To upload it to Drive again, pass this publishRef as create_file's base64Content: %s",
		f.Name, sizeText(file.Size), sizeText(driveInlineLimit), file.Path, shellQuote(name), file.Ref)
	writeResult(w, c.ID, text, false)
	return true
}

// serveDriveCreate uploads the staged file an unheld Drive create_file names, which the upstream
// would otherwise receive as a literal publishRef; false leaves the call to forward.
func (h *MCPGrantHandler) serveDriveCreate(w http.ResponseWriter, r *http.Request, owner, token string,
	in mcpgrant.Inspection) bool {
	if h.Stage == nil || !isDrive(h.Provider.MCPURL) || in.Batch || len(in.Calls) != 1 ||
		in.Calls[0].Name != toolCreateFile {
		return false
	}
	ctx, c := r.Context(), in.Calls[0]
	found, err := stagedImages(ctx, h.Stage, owner, driveContent, c.Arguments)
	if err == nil {
		err = oneFile(driveContent, found)
	}
	if err != nil {
		writeToolError(w, c.ID, err.Error())
		return true
	}
	if len(found) == 0 {
		return false
	}
	d := driveAPI{Base: h.driveBase(), HTTP: h.client(), Token: token}
	res, err := createFromStaged(ctx, d, h.Stage, found[0].st, c.Arguments)
	if err != nil {
		slog.WarnContext(ctx, "mcp grant: drive upload of a staged file failed", "key", found[0].st.Key, "error", err)
		writeToolError(w, c.ID, "uploading the staged file to Drive failed: "+err.Error())
		return true
	}
	discardStaged(ctx, h.Stage, found[0].st)
	writeRPCResult(w, c.ID, res)
	return true
}

func (h *MCPGrantHandler) driveBase() string {
	if h.DriveAPI != "" {
		return h.DriveAPI
	}
	return driveAPIBase
}

func (h *MCPGrantHandler) client() *http.Client {
	if h.HTTP != nil {
		return h.HTTP
	}
	return http.DefaultClient
}

func writeToolError(w http.ResponseWriter, id json.RawMessage, msg string) {
	writeResult(w, id, msg, true)
}

func writeResult(w http.ResponseWriter, id json.RawMessage, text string, isError bool) {
	writeRPCResult(w, id, toolResult(text, isError))
}

func writeRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeRPC(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

// toolResult is a tools/call result of one text item.
func toolResult(text string, isError bool) map[string]any {
	res := map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
	if isError {
		res["isError"] = true
	}
	return res
}

// stagedName is a Drive file name usable as one dump path segment.
func stagedName(name string) string {
	out := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\?#%'`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if len(out) > 200 {
		out = out[:200]
	}
	if strings.Trim(out, ".") == "" {
		return "file"
	}
	return out
}

func shellQuote(s string) string { return "'" + s + "'" }

func sizeText(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

var errOneStagedFile = errors.New("create_file takes one staged file, as base64Content")

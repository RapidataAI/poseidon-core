package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
)

// imageFetchFields are the {object, field} pairs where a Slides or Docs batchUpdate request names
// an image URL Google fetches once; a publishRef anywhere else fails its set before anything is sent.
var imageFetchFields = map[[2]string]bool{
	{"createImage", "url"}:                    true,
	{"replaceImage", "url"}:                   true,
	{"replaceAllShapesWithImage", "imageUrl"}: true,
	{"stretchedPictureFill", "contentUrl"}:    true,
	{"insertInlineImage", "uri"}:              true,
	{"replaceImage", "uri"}:                   true,
}

// fileFields are the top-level create_file arguments a Drive upload takes its content from.
var fileFields = map[string]bool{"base64Content": true, "content": true}

// stagedValue is one publishRef string in a call's arguments: its literal at args[start:end].
type stagedValue struct {
	start, end int
	st         dumpapi.Staged
	// file marks a file's content the gateway sends as bytes rather than as a link.
	file bool
}

// fileKind is where a tool takes a staged file's bytes, besides image-fetch fields.
type fileKind int

const (
	noFiles fileKind = iota
	// driveContent is Drive create_file's top-level fileFields, uploaded by the gateway.
	driveContent
	// gmailAttachments is Gmail create_draft's attachments[].content, inlined as base64.
	gmailAttachments
)

const (
	toolCreateDraft = "create_draft"
	gmailMCPHost    = "gmailmcp.googleapis.com"
	// maxInlineAttachments caps the staged bytes one Gmail call inlines: Gmail's attachment limit.
	maxInlineAttachments = 25 << 20
)

// takesFile says where tool on the server at mcpURL may name a staged file as its content.
func takesFile(mcpURL, tool string) fileKind {
	switch {
	case tool == toolCreateFile && isDrive(mcpURL):
		return driveContent
	case tool == toolCreateDraft && hostIs(mcpURL, gmailMCPHost):
		return gmailAttachments
	}
	return noFiles
}

// stagedPlaces names every field a publishRef may fill, for refusals and the 413 on large calls.
const stagedPlaces = "the image URL of a Slides or Docs request, Drive create_file's base64Content, " +
	"or Gmail create_draft's attachments[].content"

// frame is one open JSON container while stagedImages walks a call's arguments.
type frame struct {
	obj     bool
	name    string // the key this container is the value of
	item    string // for an object in an array, the key that array is the value of
	key     string
	wantKey bool
}

// stagedImages finds the owner's publishRefs in args. Every one found is returned; err names the
// first value that may not be sent: a ref outside imageFetchFields and the file fields files admits,
// malformed, or another owner's.
func stagedImages(ctx context.Context, pub dumpapi.Publisher, owner string, files fileKind,
	args []byte) ([]stagedValue, error) {
	var (
		found []stagedValue
		first error
		stack []*frame
	)
	fail := func(err error) {
		if first == nil {
			first = err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	for {
		before := dec.InputOffset()
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return found, first
		}
		if err != nil {
			return found, fmt.Errorf("arguments are not JSON: %w", err)
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				f := &frame{obj: d == '{', wantKey: d == '{'}
				if top != nil && top.obj {
					f.name, top.wantKey = top.key, true
				} else if top != nil {
					f.item = top.name
				}
				stack = append(stack, f)
			default:
				stack = stack[:len(stack)-1]
			}
			continue
		}
		s, isString := tok.(string)
		if top != nil && top.obj {
			if top.wantKey {
				top.key, top.wantKey = s, false
				if pub.Candidate(s) {
					fail(errors.New("a staged link can only be " + stagedPlaces + ", not a key"))
				}
				continue
			}
			top.wantKey = true
		}
		if !isString || !pub.Candidate(s) {
			continue
		}
		file, field, ok := stagedField(top, fileAt(files, top, len(stack)))
		if !ok {
			fail(fmt.Errorf("a staged link can only be %s, not %s", stagedPlaces, field))
			continue
		}
		st, perr := pub.Parse(s)
		if perr != nil {
			fail(fmt.Errorf("%s is not a publishRef the dump returned; paste it verbatim", field))
			continue
		}
		if !pub.StagedBy(ctx, st, owner) {
			fail(fmt.Errorf("%s names an image staged by another person", field))
			continue
		}
		start := int(before)
		for start < len(args) && bytes.IndexByte([]byte(" \t\r\n,:"), args[start]) >= 0 {
			start++
		}
		end := int(dec.InputOffset())
		if start >= end || args[start] != '"' {
			return found, errors.New("arguments could not be read for staged images")
		}
		found = append(found, stagedValue{start: start, end: end, st: st, file: file})
	}
}

// fileAt reports whether the value at key of top, depth containers deep, is a file files admits.
func fileAt(files fileKind, top *frame, depth int) bool {
	switch files {
	case driveContent:
		return depth == 1 && fileFields[top.key]
	case gmailAttachments:
		return depth == 3 && top.item == "attachments" && top.key == "content"
	}
	return false
}

// stagedField says where a publishRef value at top sits and whether it may: as an image-fetch
// field, or as a file field when file admits one.
func stagedField(top *frame, file bool) (bool, string, bool) {
	if top == nil || !top.obj {
		return false, "an array item", false
	}
	field := strings.TrimPrefix(top.name+"."+top.key, ".")
	if top.item != "" {
		field = top.item + "[]." + top.key
	}
	return file, field, file || imageFetchFields[[2]string{top.name, top.key}]
}

// publishingSender sends a set whose calls name staged images: each publishRef becomes a public link
// that expires with the run, and a staged image is deleted after the last call naming it succeeds.
// Every byte but those string values is what the owner approved; a call naming none goes unchanged.
type publishingSender struct {
	mcpchanges.Sender
	pub    dumpapi.Publisher
	owner  string
	mcpURL string
	// drive uploads a staged file a Drive create_file names; nil on any other server.
	drive *driveAPI
	// last is the index of the last call naming each staged key.
	last map[string]int
	sent int
}

// checkStaged refuses a set with any publishRef that may not be sent, before anything is.
func checkStaged(ctx context.Context, pub dumpapi.Publisher, set *mcpchanges.Set) (map[string]int, error) {
	last := map[string]int{}
	for i, c := range set.Calls {
		found, err := stagedImages(ctx, pub, set.OwnerID, takesFile(set.MCPURL, c.Tool), []byte(c.Arguments))
		if err == nil {
			err = oneFile(takesFile(set.MCPURL, c.Tool), found)
		}
		if err == nil {
			err = stillStaged(ctx, pub, found)
		}
		if err != nil {
			return nil, fmt.Errorf("call %d: %w", i+1, err)
		}
		for _, f := range found {
			last[f.st.Key] = i
		}
	}
	return last, nil
}

// stillStaged refuses values whose staged object is gone, before a set's first call is sent and on its card.
func stillStaged(ctx context.Context, pub dumpapi.Publisher, found []stagedValue) error {
	for _, f := range found {
		rc, _, err := pub.Open(ctx, f.st)
		if err != nil {
			return fmt.Errorf("the staged file is gone (staged files live a day): %w", err)
		}
		_ = rc.Close()
	}
	return nil
}

func (s *publishingSender) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	i := s.sent
	s.sent++
	files := takesFile(s.mcpURL, tool)
	found, err := stagedImages(ctx, s.pub, s.owner, files, args)
	if err == nil {
		err = oneFile(files, found)
	}
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return s.Sender.Call(ctx, tool, args)
	}
	if files == driveContent && found[0].file {
		res, err := createFromStaged(ctx, *s.drive, s.pub, found[0].st, args)
		if err == nil && s.last[found[0].st.Key] == i {
			discardStaged(ctx, s.pub, found[0].st)
		}
		return res, err
	}
	out, err := swapStaged(ctx, s.pub, found, args)
	if err != nil {
		return nil, err
	}
	res, err := s.Sender.Call(ctx, tool, out)
	if err == nil && !mcpchanges.ResultIsError(res) {
		for _, f := range found {
			if s.last[f.st.Key] == i {
				discardStaged(ctx, s.pub, f.st)
			}
		}
	}
	return res, err
}

// swapStaged replaces each publishRef in args: a file with its bytes as base64, an image with a
// public link that expires with ctx's deadline.
func swapStaged(ctx context.Context, pub dumpapi.Publisher, found []stagedValue, args []byte) ([]byte, error) {
	out := make([]byte, 0, len(args)+len(found)*512)
	at, inlined := 0, int64(0)
	for _, f := range found {
		var val string
		if f.file {
			b64, n, err := readStagedBase64(ctx, pub, f.st, maxInlineAttachments-inlined)
			if err != nil {
				return nil, err
			}
			val, inlined = b64, inlined+n
		} else {
			exp, ok := ctx.Deadline()
			if !ok {
				return nil, errors.New("a staged image is published only for a run with a deadline")
			}
			link, err := pub.Link(f.st, exp)
			if err != nil {
				return nil, err
			}
			val = link
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(val); err != nil {
			return nil, err
		}
		out = append(append(out, args[at:f.start]...), bytes.TrimRight(b.Bytes(), "\n")...)
		at = f.end
	}
	return append(out, args[at:]...), nil
}

// readStagedBase64 reads a staged file of at most limit bytes, returning it as base64 and its size.
func readStagedBase64(ctx context.Context, pub dumpapi.Publisher, st dumpapi.Staged, limit int64,
) (string, int64, error) {
	rc, _, err := pub.Open(ctx, st)
	if err != nil {
		return "", 0, fmt.Errorf("the staged file is gone (staged files live a day): %w", err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return "", 0, fmt.Errorf("reading the staged file failed: %w", err)
	}
	if int64(len(raw)) > limit {
		return "", 0, fmt.Errorf("attachments over %s in one call; Gmail refuses larger mail, so share a link instead",
			sizeText(maxInlineAttachments))
	}
	return base64.StdEncoding.EncodeToString(raw), int64(len(raw)), nil
}

// oneFile refuses a Drive create_file naming more than its one staged file.
func oneFile(files fileKind, found []stagedValue) error {
	if files == driveContent && len(found) > 1 && slices.ContainsFunc(found, func(v stagedValue) bool { return v.file }) {
		return errOneStagedFile
	}
	return nil
}

func discardStaged(ctx context.Context, pub dumpapi.Publisher, st dumpapi.Staged) {
	if err := pub.Discard(ctx, st); err != nil {
		slog.WarnContext(ctx, "mcp change set: discarding a staged image failed", "key", st.Key, "error", err)
	}
}

// discardSet deletes the owner's staged images a set names, once it will never be sent.
func discardSet(pub dumpapi.Publisher) func(ctx context.Context, set *mcpchanges.Set) {
	return func(ctx context.Context, set *mcpchanges.Set) {
		seen := map[string]bool{}
		for _, c := range set.Calls {
			found, _ := stagedImages(ctx, pub, set.OwnerID, takesFile(set.MCPURL, c.Tool), []byte(c.Arguments))
			for _, f := range found {
				if !seen[f.st.Key] {
					seen[f.st.Key] = true
					discardStaged(ctx, pub, f.st)
				}
			}
		}
	}
}

// mcpPublishes is what approving a set makes public, derived by the gateway, never the agent.
type mcpPublishes struct {
	Host    string `json:"host"`
	Minutes int    `json:"minutes"`
	// Images are the staged images' owner-only dump URLs, for thumbnails.
	Images []string `json:"images"`
	// Files are staged files the gateway uploads itself; approving makes none of them public.
	Files []string `json:"files,omitempty"`
	// Error is why approving would fail the set before anything is sent.
	Error string `json:"error,omitempty"`
}

func publishesOf(ctx context.Context, pub dumpapi.Publisher, set *mcpchanges.Set) *mcpPublishes {
	if pub == nil {
		return nil
	}
	out := &mcpPublishes{Host: pub.Host(), Minutes: int(mcpchanges.ExecuteTimeout.Minutes())}
	seen := map[string]bool{}
	for i, c := range set.Calls {
		files := takesFile(set.MCPURL, c.Tool)
		found, err := stagedImages(ctx, pub, set.OwnerID, files, []byte(c.Arguments))
		if err == nil {
			err = oneFile(files, found)
		}
		if err == nil {
			err = stillStaged(ctx, pub, found)
		}
		if err != nil && out.Error == "" {
			out.Error = fmt.Sprintf("call %d: %s", i+1, err)
		}
		for _, f := range found {
			switch {
			case seen[f.st.Ref]:
			case f.file:
				out.Files = append(out.Files, f.st.Ref)
			default:
				out.Images = append(out.Images, f.st.Ref)
			}
			seen[f.st.Ref] = true
		}
	}
	if len(out.Images) == 0 && len(out.Files) == 0 && out.Error == "" {
		return nil
	}
	return out
}

// inlineAttachments rebuilds an unheld Gmail create_draft naming staged files with their bytes, which
// the upstream would otherwise receive as a literal publishRef; nil, false leaves the body as it is,
// so a draft naming no staged attachment goes out unchanged, "_staged" in its text included.
func (h *MCPGrantHandler) inlineAttachments(w http.ResponseWriter, r *http.Request, owner string,
	in mcpgrant.Inspection) (body []byte, answered bool) {
	if h.Stage == nil || in.Batch || len(in.Calls) != 1 || len(in.Calls[0].ID) == 0 ||
		takesFile(h.Provider.MCPURL, in.Calls[0].Name) != gmailAttachments {
		return nil, false
	}
	c := in.Calls[0]
	found, err := stagedImages(r.Context(), h.Stage, owner, gmailAttachments, c.Arguments)
	if !slices.ContainsFunc(found, func(v stagedValue) bool { return v.file }) {
		return nil, false
	}
	var args []byte
	if err == nil {
		args, err = swapStaged(r.Context(), h.Stage, found, c.Arguments)
	}
	if err != nil {
		writeToolError(w, c.ID, err.Error())
		return nil, true
	}
	name, _ := json.Marshal(c.Name)
	return []byte(`{"jsonrpc":"2.0","id":` + string(c.ID) + `,"method":"tools/call","params":{"name":` + string(name) +
		`,"arguments":` + string(args) + `}}`), false
}

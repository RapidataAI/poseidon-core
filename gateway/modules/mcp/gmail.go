package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
)

const (
	gmailAPIBase      = "https://gmail.googleapis.com"
	toolGetAttachment = "get_attachment"
	// maxGmailAttachment is Gmail's own cap on a received message.
	maxGmailAttachment = 50 << 20
)

// gmailAttachmentTool is listed beside Gmail's own tools, whose get_message names attachments but
// never returns their bytes.
var gmailAttachmentTool = map[string]any{
	"name":  toolGetAttachment,
	"title": "Get attachment",
	"description": "Downloads one attachment of a Gmail message into the owner's dump (owner-only, deleted after a " +
		"day) and returns the command that fetches it. Take messageId and the attachment's partId from " +
		"get_message's `attachments`; partId may be left out when the message has one attachment.",
	"inputSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"messageId": map[string]any{"type": "string", "description": "Required. The message carrying the attachment."},
			"partId":    map[string]any{"type": "string", "description": "Optional. The attachment's partId from get_message."},
		},
		"required": []string{"messageId"},
	},
	"annotations": map[string]any{"readOnlyHint": true},
}

// listedExtras are the tools the gateway serves itself on this provider, added to its tools/list.
func (h *MCPGrantHandler) listedExtras() []map[string]any {
	if h.Stage != nil && hostIs(h.Provider.MCPURL, gmailMCPHost) {
		return []map[string]any{gmailAttachmentTool}
	}
	return nil
}

// gmailPart is one node of a Gmail REST message's MIME tree.
type gmailPart struct {
	PartID   string `json:"partId"`
	MimeType string `json:"mimeType"`
	Filename string `json:"filename"`
	Body     struct {
		AttachmentID string `json:"attachmentId"`
		Data         string `json:"data"`
		Size         int64  `json:"size"`
	} `json:"body"`
	Parts []gmailPart `json:"parts"`
}

// collectAttachments lists every part of p's tree that Gmail stores as a separate attachment.
func collectAttachments(p gmailPart, out []gmailPart) []gmailPart {
	if p.Filename != "" && (p.Body.AttachmentID != "" || p.Body.Data != "") {
		out = append(out, p)
	}
	for _, c := range p.Parts {
		out = collectAttachments(c, out)
	}
	return out
}

// pickAttachment finds partID among atts, or the only attachment when partID is empty.
func pickAttachment(atts []gmailPart, partID string) (gmailPart, error) {
	for _, a := range atts {
		if a.PartID == partID {
			return a, nil
		}
	}
	if partID == "" && len(atts) == 1 {
		return atts[0], nil
	}
	if len(atts) == 0 {
		return gmailPart{}, errors.New("the message has no attachments")
	}
	names := make([]string, len(atts))
	for i, a := range atts {
		names[i] = fmt.Sprintf("partId %q (%s)", a.PartID, stagedName(a.Filename))
	}
	return gmailPart{}, errors.New("name the attachment: " + strings.Join(names, ", "))
}

// fetchGmailAttachment downloads one attachment of message id on the owner's token.
func fetchGmailAttachment(ctx context.Context, d driveAPI, id, partID string) (gmailPart, []byte, error) {
	msgURL := d.Base + "/gmail/v1/users/me/messages/" + url.PathEscape(id)
	resp, err := d.do(ctx, http.MethodGet, msgURL+"?format=full&fields=payload", nil, nil)
	if err != nil {
		return gmailPart{}, nil, err
	}
	var msg struct {
		Payload gmailPart `json:"payload"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&msg)
	resp.Body.Close()
	if err != nil {
		return gmailPart{}, nil, fmt.Errorf("reading the message: %w", err)
	}
	att, err := pickAttachment(collectAttachments(msg.Payload, nil), partID)
	if err != nil {
		return gmailPart{}, nil, err
	}
	if att.Body.Size > maxGmailAttachment {
		return att, nil, fmt.Errorf("%s is %s, over the %s an attachment may be", stagedName(att.Filename),
			sizeText(att.Body.Size), sizeText(maxGmailAttachment))
	}
	encoded := att.Body.Data
	if encoded == "" {
		resp, err = d.do(ctx, http.MethodGet, msgURL+"/attachments/"+url.PathEscape(att.Body.AttachmentID), nil, nil)
		if err != nil {
			return att, nil, err
		}
		defer resp.Body.Close()
		var body struct {
			Data string `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxGmailAttachment/3*4+(1<<20))).Decode(&body); err != nil {
			return att, nil, fmt.Errorf("reading the attachment: %w", err)
		}
		encoded = body.Data
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return att, nil, fmt.Errorf("decoding the attachment: %w", err)
	}
	return att, data, nil
}

// serveGmailAttachment answers get_attachment, which Gmail's MCP server lacks, by staging the file
// in the owner's dump; false leaves the call to the upstream.
func (h *MCPGrantHandler) serveGmailAttachment(w http.ResponseWriter, r *http.Request, owner, token string,
	in mcpgrant.Inspection) bool {
	if h.listedExtras() == nil || in.Batch || len(in.Calls) != 1 || in.Calls[0].Name != toolGetAttachment {
		return false
	}
	ctx, c := r.Context(), in.Calls[0]
	var args struct {
		MessageID string `json:"messageId"`
		PartID    string `json:"partId"`
	}
	if json.Unmarshal(c.Arguments, &args) != nil || args.MessageID == "" {
		writeToolError(w, c.ID, "messageId is required")
		return true
	}
	d := driveAPI{Base: cmp.Or(h.GmailAPI, gmailAPIBase), HTTP: h.client(), Token: token, Title: h.Provider.Title}
	att, data, err := fetchGmailAttachment(ctx, d, args.MessageID, args.PartID)
	if err != nil {
		writeToolError(w, c.ID, "getting the attachment failed: "+err.Error())
		return true
	}
	name := stagedName(att.Filename)
	key := "gmail/" + args.MessageID + "/" + cmp.Or(att.PartID, "root") + "/" + name
	file, err := h.Stage.Stage(ctx, owner, key, att.MimeType, bytes.NewReader(data), maxGmailAttachment)
	if err != nil {
		slog.ErrorContext(ctx, "mcp grant: staging a gmail attachment failed", "message", args.MessageID, "error", err)
		writeToolError(w, c.ID, "saving "+name+" to the dump failed")
		return true
	}
	writeResult(w, c.ID, fmt.Sprintf("%s (%s) is in your owner's dump (owner-only, deleted after a day).\n"+
		"Fetch it: poseidon-api '%s' -o %s\n"+
		"To attach it to a draft, pass this publishRef as create_draft's attachments[].content: %s",
		name, sizeText(file.Size), file.Path, shellQuote(name), file.Ref), false)
	return true
}

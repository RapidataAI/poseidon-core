// Package promptimg holds the small, surface-shared rules for delivering files
// attached to an agent prompt: the in-pod directory the operator fetches them
// into, the per-file filename derivation, and the "read these files" note that
// turns a set of uploaded attachment references into the text actually pasted
// into the agent's session. Every front door attaches files to a prompt the same
// way, so the path/extension/note logic lives here once. Any file type is accepted
// (images, PDFs, CSVs, archives, …); the "img" naming is retained on the wire
// types and endpoints only to avoid a breaking rename of the CR API.
package promptimg

import (
	"fmt"
	"path"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// PodPasteDir is the absolute in-pod directory the operator fetches prompt-pasted
// files into. It sits under the agent's HOME (/home/agent) so the agent can read
// the files with the Read tool. Must match the per-file Path the operator writes
// to and the paths baked into the delivered prompt by Delivery.
const PodPasteDir = "/home/agent/.poseidon/pastes"

// MaxBytes caps one attachment. Its bytes are one bytea row in Postgres, whose backend
// holds several copies while inserting: a 165 MiB upload OOM-kills a 2 GiB pod.
const MaxBytes = 32 << 20

// Ref is one image reference a front door sends alongside a prompt: the
// attachment id it got back from the upload, plus the original filename/mime for
// a nicer in-pod filename and transcript label. It is also the upload response.
type Ref struct {
	ID       string `json:"id"`
	Filename string `json:"filename,omitempty"`
	Mime     string `json:"mime,omitempty"`
}

// ValidID reports whether id is a non-empty [A-Za-z0-9-] token (max 128 bytes).
func ValidID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
	}
	return true
}

func safeExt(ext string) bool {
	if ext == "" || len(ext) > 8 {
		return false
	}
	for i := range len(ext) {
		switch c := ext[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
	}
	return true
}

// Ext picks a file extension for an in-pod paste path, falling back to "bin".
func Ext(mime, filename string) string {
	if ext := strings.ToLower(strings.TrimPrefix(path.Ext(filename), ".")); safeExt(ext) {
		return ext
	}
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	case "image/svg+xml":
		return "svg"
	case "image/bmp":
		return "bmp"
	default:
		if sub := strings.TrimPrefix(strings.ToLower(mime), "image/"); sub != "" && sub != mime && safeExt(sub) {
			return sub
		}
		return "bin"
	}
}

// Delivery turns the user's text plus a set of uploaded attachment references
// into (1) the prompt actually delivered into the agent's session — the user's
// text followed by a note naming each file's in-pod path so the agent reads the
// files — and (2) the QueuedImage refs the operator fetches the bytes for. A
// file-only message (no text) still produces a delivered prompt: just the
// read-these-files note. With no files the text is returned unchanged.
func Delivery(userText string, imgs []Ref) (string, []poseidonv1alpha1.QueuedImage) {
	if len(imgs) == 0 {
		return userText, nil
	}
	queued := make([]poseidonv1alpha1.QueuedImage, 0, len(imgs))
	var paths strings.Builder
	for _, img := range imgs {
		if !ValidID(img.ID) {
			continue
		}
		p := PodPasteDir + "/" + img.ID + "." + Ext(img.Mime, img.Filename)
		queued = append(queued, poseidonv1alpha1.QueuedImage{ID: img.ID, Path: p})
		fmt.Fprintf(&paths, "\n- %s", p)
	}
	if len(queued) == 0 {
		return userText, nil
	}
	noun := "file"
	if len(queued) > 1 {
		noun = "files"
	}
	note := fmt.Sprintf("[The user attached %d %s. Read them with the Read tool:%s]", len(queued), noun, paths.String())
	delivered := note
	if t := strings.TrimSpace(userText); t != "" {
		delivered = userText + "\n\n" + note
	}
	return delivered, queued
}

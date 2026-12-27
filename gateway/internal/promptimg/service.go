package promptimg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// parseMemory bounds how much of a multipart upload ParseMultipartForm keeps in
// RAM; the file part beyond it spills to a temp file on disk.
const parseMemory = 16 << 20 // 16 MiB

// Store is the chat-store surface the image service needs. Satisfied by
// *chatstore.Store; every signature mirrors it.
type Store interface {
	SaveAttachment(ctx context.Context, authorID, mime, filename string, data []byte) (string, error)
	EnsureChatBySourceKey(ctx context.Context, authorID, source, externalKey, title string) (string, error)
	Append(ctx context.Context, chatID string, in chatstore.AppendInput) (int64, error)
	BindAttachments(ctx context.Context, chatID, vessel, authorID string, ids []string) error
	AcceptsAttachments() bool
}

// Enqueuer queues a prompt (carrying image references) for delivery into a vessel's
// agent session. Satisfied by *vessel.Router.
type Enqueuer interface {
	EnqueuePromptWithImages(ctx context.Context, name, prompt, source string, images []poseidonv1alpha1.QueuedImage) error
}

// Service is the gateway-side image pipeline shared by every front door (the
// dashboard chat feature and chat-channel attachments): store an uploaded image,
// and deliver an image-bearing opening prompt to a freshly created session. Both
// callers route through here so the storage + record + bind + enqueue logic has a
// single implementation.
type Service struct {
	store   Store
	prompts Enqueuer
}

// NewService builds a Service over store. A nil prompts is allowed (Enabled
// reports false), so callers can wire it unconditionally and gate on Enabled.
func NewService(store Store, prompts Enqueuer) *Service {
	return &Service{store: store, prompts: prompts}
}

// Enabled reports whether image delivery is wired: the operator fetches image bytes
// only while draining the prompt queue, so an enqueuer is mandatory.
func (s *Service) Enabled() bool {
	return s != nil && s.prompts != nil
}

// StoresFiles reports whether StoreImage can keep a file: delivery is wired and the store has
// somewhere to put the bytes.
func (s *Service) StoresFiles() bool {
	return s.Enabled() && s.store.AcceptsAttachments()
}

// UploadError carries an HTTP status, a stable machine code, and a human message
// for a failed UploadFromRequest, so each front door can render it in its own
// envelope.
type UploadError struct {
	Status  int
	Code    string
	Message string
}

func (e *UploadError) Error() string { return e.Message }

var errAttachmentsOff = &UploadError{http.StatusServiceUnavailable, "attachments_unconfigured",
	"Attachments are off: this deployment has no blob store for them (an admin sets storage.bucket)."}

// UploadFromRequest reads the multipart "file" field, enforces the size cap, and
// stores it via StoreImage — the dashboard chat-image endpoint's whole upload path. Any file type
// is accepted. Callers own only auth (the author's users.id) and how an *UploadError is rendered.
func (s *Service) UploadFromRequest(w http.ResponseWriter, r *http.Request, authorID string) (Ref, *UploadError) {
	if !s.store.AcceptsAttachments() {
		return Ref{}, errAttachmentsOff
	}
	tooLarge := &UploadError{http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("file exceeds the %d MiB limit", MaxBytes>>20)}

	r.Body = http.MaxBytesReader(w, r.Body, MaxBytes+1024)
	if err := r.ParseMultipartForm(parseMemory); err != nil {
		return Ref{}, tooLarge
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		return Ref{}, &UploadError{http.StatusBadRequest, "bad_request", "expected a multipart 'file' field"}
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil {
		return Ref{}, &UploadError{http.StatusInternalServerError, "store_failed", "failed to read upload"}
	}
	if len(data) == 0 {
		return Ref{}, &UploadError{http.StatusBadRequest, "empty_file", "the uploaded file is empty"}
	}
	if len(data) > MaxBytes {
		return Ref{}, tooLarge
	}
	filename, clientMime := "", ""
	if header != nil {
		filename = path.Base(header.Filename)
		clientMime = header.Header.Get("Content-Type")
	}

	ref, err := s.StoreImage(r.Context(), authorID, filename, clientMime, data)
	if errors.Is(err, chatstore.ErrAttachmentsOff) {
		return Ref{}, errAttachmentsOff
	}
	if err != nil {
		return Ref{}, &UploadError{http.StatusInternalServerError, "store_failed", "failed to store file"}
	}
	return ref, nil
}

// StoreImage resolves the attachment's content type (client-declared, else
// sniffed), ensures the author's user row, and stores the attachment unbound to
// any chat. Every file type is accepted — the agent reads the bytes by path, so
// the mime is only a transcript/extension hint. It returns the reference the
// front door carries on the eventual prompt.
func (s *Service) StoreImage(ctx context.Context, authorID, filename, clientMime string, data []byte) (Ref, error) {
	mime := resolveMime(clientMime, data)
	id, err := s.store.SaveAttachment(ctx, authorID, mime, filename, data)
	if err != nil {
		return Ref{}, err
	}
	return Ref{ID: id, Filename: filename, Mime: mime}, nil
}

// resolveMime picks the stored content type: the client-declared multipart
// Content-Type when present and specific, else a sniff of the leading bytes,
// else application/octet-stream. Any "; charset=…" parameter is dropped.
func resolveMime(clientMime string, data []byte) string {
	m := strings.TrimSpace(clientMime)
	if (m == "" || m == "application/octet-stream") && len(data) > 0 {
		m = http.DetectContentType(data)
	}
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = strings.TrimSpace(m[:i])
	}
	if m == "" {
		return "application/octet-stream"
	}
	return m
}

// Record persists an image-bearing opening prompt without enqueueing it: the
// dashboard chat row keyed on the vessel name (so the session shows up in the
// chat list and the transcript can re-render the images), the user message with
// its image refs, and the attachment binding that authorizes the pod-side fetch
// (GET /agent/image/{id}). It backs the boot-seed path, where the delivered
// prompt travels Spec.Prompt and the entrypoint — not the operator's queue
// drain — fetches the image bytes (Spec.PromptImages → POSEIDON_INITIAL_IMAGES)
// before launching the agent, so the first message is handed to the agent as a CLI
// argument instead of a tmux paste into a cold-booting TUI.
//
// Errors are joined and returned so the caller can log them, but every step is
// attempted regardless: a transcript-record failure must not stop the
// attachment binding the in-pod image fetch depends on.
func (s *Service) Record(ctx context.Context, vessel, authorID, prompt string, refs []Ref) error {
	if authorID == "" {
		return errors.New("promptimg: a prompt needs its author's users.id")
	}
	var errs []error
	chatID, err := s.store.EnsureChatBySourceKey(ctx, authorID, chatstore.SourceDashboard, vessel, "")
	if err != nil {
		errs = append(errs, err)
	}
	if chatID != "" {
		stored := make([]chatstore.MsgImage, 0, len(refs))
		ids := make([]string, 0, len(refs))
		for _, r := range refs {
			if !ValidID(r.ID) {
				continue
			}
			stored = append(stored, chatstore.MsgImage{ID: r.ID, Filename: r.Filename, Mime: r.Mime})
			ids = append(ids, r.ID)
		}
		if _, err := s.store.Append(ctx, chatID, chatstore.AppendInput{
			Role: chatstore.RoleUser, AuthorID: authorID, Text: strings.TrimSpace(prompt), Images: stored,
		}); err != nil {
			errs = append(errs, err)
		}
		if err := s.store.BindAttachments(ctx, chatID, vessel, authorID, ids); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Deliver is Record plus the queue delivery: it enqueues the delivered prompt +
// image refs for the operator to drain into a running session. Used for
// image-bearing prompts targeting an *existing* session (chat follow-ups); a
// freshly-spawned vessel's opening prompt uses Record + the boot-seed path
// instead. source is the operator's delivery-log tag ("web", "cli").
func (s *Service) Deliver(ctx context.Context, vessel, authorID, source, prompt string, refs []Ref) error {
	delivered, queued := Delivery(prompt, refs)

	var errs []error
	if err := s.Record(ctx, vessel, authorID, prompt, refs); err != nil {
		errs = append(errs, err)
	}
	if err := s.prompts.EnqueuePromptWithImages(ctx, vessel, delivered, source, queued); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

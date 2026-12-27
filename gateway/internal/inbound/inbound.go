// Package inbound is the seam a channel brings people's turns in through: it opens or finds
// the channel's chat, records each turn under its author, binds its files and delivers the prompt.
package inbound

import (
	"context"
	"errors"
	"fmt"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Users resolves a turn's author to their users row.
type Users interface {
	ByID(ctx context.Context, ids []string) (map[string]moduleapi.User, error)
}

// Chats is the slice of *chatstore.Store the seam needs.
type Chats interface {
	OpenChat(ctx context.Context, authorID, source, externalKey string) (id, host string, err error)
	ChatVessel(ctx context.Context, source, externalKey string) (host string, ok bool, err error)
	ClaimChatVessel(ctx context.Context, chatID, old, name string) (string, error)
	Append(ctx context.Context, chatID string, in chatstore.AppendInput) (int64, error)
	BindAttachments(ctx context.Context, chatID, host, authorID string, ids []string) error
}

// Vessels is the slice of *vessel.Router the seam needs.
type Vessels interface {
	VesselGone(ctx context.Context, name string) bool
	VesselActive(ctx context.Context, name string) bool
	EnsureForChat(ctx context.Context, name string, origin chatsession.Origin, prompt string,
		images []poseidonv1alpha1.QueuedImage, mode poseidonv1alpha1.VesselAgentMode, owner moduleapi.Person,
	) (*poseidonv1alpha1.Vessel, bool, error)
	EnqueuePromptWithImages(ctx context.Context, name, prompt, source string, images []poseidonv1alpha1.QueuedImage) error
}

// Files keeps the files people post with a turn (promptimg.Service).
type Files interface {
	StoresFiles() bool
	StoreImage(ctx context.Context, authorID, filename, clientMime string, data []byte) (promptimg.Ref, error)
}

// Seam opens channel chats and delivers the turns people post in them (moduleapi.InboundPoint).
type Seam struct {
	Users   Users
	Chats   Chats
	Vessels Vessels
	// Files keeps posted files; nil keeps none.
	Files Files
}

var _ moduleapi.InboundPoint = (*Seam)(nil)

// ErrNoAuthor is a turn whose author is no person: a channel resolves its sender's linked account
// to a users.id first, and never by email.
var ErrNoAuthor = errors.New("inbound: the turn's author is not a known person")

// Open finds or opens origin's chat for author's turn; author.ID must name a person.
func (s *Seam) Open(ctx context.Context, origin chatsession.Origin, author moduleapi.Person) (moduleapi.InboundChat, error) {
	chat := moduleapi.InboundChat{Origin: origin, Author: author}
	if _, err := origin.Annotations(); err != nil {
		return chat, fmt.Errorf("invalid origin: %w", err)
	}
	person, err := s.person(ctx, author.ID)
	if err != nil {
		return chat, err
	}
	chat.Author = person
	authorID := person.ID
	id, current, err := s.Chats.OpenChat(ctx, authorID, origin.Source, origin.Key)
	if err != nil {
		return chat, fmt.Errorf("ensure chat: %w", err)
	}
	chat.ID, chat.AuthorID, chat.Vessel = id, authorID, current
	return chat, nil
}

// Host opens origin's chat and names the vessel it runs on, claiming a fresh name for a chat
// that names none or whose vessel is gone: a name is never created twice.
func (s *Seam) Host(ctx context.Context, origin chatsession.Origin, author moduleapi.Person) (moduleapi.InboundChat, error) {
	chat, err := s.Open(ctx, origin, author)
	if err != nil {
		return chat, err
	}
	if chat.Vessel != "" && !s.Vessels.VesselGone(ctx, chat.Vessel) {
		chat.Live = s.Vessels.VesselActive(ctx, chat.Vessel)
		return chat, nil
	}
	if chat.Vessel, err = s.Chats.ClaimChatVessel(ctx, chat.ID, chat.Vessel, vessel.NewName()); err != nil {
		return chat, err
	}
	chat.Live = s.Vessels.VesselActive(ctx, chat.Vessel)
	return chat, nil
}

// Running reports whether origin's chat runs on a live vessel; a failed lookup reports false.
func (s *Seam) Running(ctx context.Context, origin chatsession.Origin) (bool, error) {
	name, ok, err := s.Chats.ChatVessel(ctx, origin.Source, origin.Key)
	if err != nil || !ok || name == "" {
		return false, err
	}
	return s.Vessels.VesselActive(ctx, name), nil
}

// person is the users row id names, as the turn's author.
func (s *Seam) person(ctx context.Context, id string) (moduleapi.Person, error) {
	if strings.TrimSpace(id) == "" || s.Users == nil {
		return moduleapi.Person{}, ErrNoAuthor
	}
	found, err := s.Users.ByID(ctx, []string{id})
	if err != nil {
		return moduleapi.Person{}, fmt.Errorf("inbound: look up author: %w", err)
	}
	u, ok := found[id]
	if !ok {
		return moduleapi.Person{}, ErrNoAuthor
	}
	return moduleapi.Person{ID: u.ID, Email: u.Email, Name: u.Name}, nil
}

func (s *Seam) resolveAuthorID(ctx context.Context, chat moduleapi.InboundChat) (string, error) {
	if chat.Author.ID == "" {
		if chat.AuthorID == "" {
			return "", ErrNoAuthor
		}
		return chat.AuthorID, nil
	}
	if chat.AuthorID != "" && chat.AuthorID != chat.Author.ID {
		return "", errors.New("inbound: chat author id does not match the turn's author")
	}
	person, err := s.person(ctx, chat.Author.ID)
	if err != nil {
		return "", err
	}
	return person.ID, nil
}

// Record appends the author's words to the chat with files, and binds the files to the chat's
// vessel, which authorizes the pod's fetch of their bytes; a chat without an ID records nothing.
// Both writes are attempted, and their failures come back joined.
func (s *Seam) Record(ctx context.Context, chat moduleapi.InboundChat, text string, files []moduleapi.PromptFile) error {
	if chat.ID == "" {
		return nil
	}
	if _, err := chat.Origin.Annotations(); err != nil {
		return fmt.Errorf("inbound: invalid origin: %w", err)
	}
	authorID, err := s.resolveAuthorID(ctx, chat)
	if err != nil {
		return err
	}
	chat.AuthorID = authorID
	if byID, ok := s.Chats.(interface {
		ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
	}); ok {
		if resolvedID, err := byID.ChatIDBySourceKey(ctx, chat.Origin.Source, chat.Origin.Key); err != nil {
			return fmt.Errorf("inbound: verify origin chat id: %w", err)
		} else if resolvedID == "" || resolvedID != chat.ID {
			return errors.New("inbound: chat id does not match origin chat")
		}
	}
	if host, ok, err := s.Chats.ChatVessel(ctx, chat.Origin.Source, chat.Origin.Key); err != nil {
		return fmt.Errorf("inbound: verify origin chat: %w", err)
	} else if !ok {
		return errors.New("inbound: chat does not exist for origin")
	} else if host != "" && chat.Vessel != "" && host != chat.Vessel {
		if s.Vessels != nil && s.Vessels.VesselGone(ctx, chat.Vessel) {
			chat.Vessel = host
		} else {
			return errors.New("inbound: chat vessel does not match origin chat")
		}
	}
	images := make([]chatstore.MsgImage, 0, len(files))
	ids := make([]string, 0, len(files))
	for _, f := range files {
		images = append(images, chatstore.MsgImage{ID: f.ID, Filename: f.Filename, Mime: f.Mime})
		ids = append(ids, f.ID)
	}
	var errs []error
	if _, err := s.Chats.Append(ctx, chat.ID, chatstore.AppendInput{
		Role: chatstore.RoleUser, AuthorID: chat.AuthorID, Text: text, Images: images,
	}); err != nil {
		errs = append(errs, err)
	}
	if err := s.Chats.BindAttachments(ctx, chat.ID, chat.Vessel, chat.AuthorID, ids); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// FilesEnabled reports whether StoreFile can keep files.
func (s *Seam) FilesEnabled() bool {
	return s.Files != nil && s.Files.StoresFiles()
}

// StoreFile keeps data as a file author posted, bound to no chat until Record.
func (s *Seam) StoreFile(ctx context.Context, author moduleapi.Person, filename, mime string, data []byte) (moduleapi.PromptFile, error) {
	if !s.FilesEnabled() {
		return moduleapi.PromptFile{}, errors.New("inbound: no file store")
	}
	ref, err := s.Files.StoreImage(ctx, author.ID, filename, mime, data)
	return moduleapi.PromptFile(ref), err
}

// WithFiles is text followed by the note naming each file's path in the vessel.
func (s *Seam) WithFiles(text string, files []moduleapi.PromptFile) string {
	prompt, _ := promptimg.Delivery(text, refs(files))
	return prompt
}

func refs(files []moduleapi.PromptFile) []promptimg.Ref {
	out := make([]promptimg.Ref, 0, len(files))
	for _, f := range files {
		out = append(out, promptimg.Ref(f))
	}
	return out
}

// Deliver hands prompt and files to the chat's vessel and names it ("" when it could not start
// or wake one): a new vessel, owned by the chat's author, starts with them; a running or sleeping
// one queues them for its own session.
func (s *Seam) Deliver(ctx context.Context, chat moduleapi.InboundChat, prompt string, files []moduleapi.PromptFile) (string, error) {
	if _, err := chat.Origin.Annotations(); err != nil {
		return "", fmt.Errorf("inbound: invalid origin: %w", err)
	}
	vesselName := strings.TrimSpace(chat.Vessel)
	if vesselName == "" {
		return "", errors.New("inbound: vessel name is required (call Host first)")
	}
	existingHost, hasExistingHost, err := s.verifyChatOrigin(ctx, chat)
	if err != nil {
		return "", err
	}
	vesselName, err = s.resolveDeliveryVessel(ctx, chat, vesselName, existingHost, hasExistingHost, files)
	if err != nil {
		return "", err
	}
	_, images := promptimg.Delivery("", refs(files))
	v, isNew, err := s.Vessels.EnsureForChat(ctx, vesselName, chat.Origin, prompt, images,
		poseidonv1alpha1.VesselAgentModeBuild, chat.Author)
	if err != nil {
		return "", fmt.Errorf("ensure vessel: %w", err)
	}
	if isNew {
		return v.Name, nil
	}
	if err := s.Vessels.EnqueuePromptWithImages(ctx, v.Name, prompt, "chat", images); err != nil {
		return v.Name, fmt.Errorf("enqueue prompt for cli session %s: %w", v.Name, err)
	}
	return v.Name, nil
}

func (s *Seam) verifyChatOrigin(ctx context.Context, chat moduleapi.InboundChat) (string, bool, error) {
	if s.Chats == nil {
		return "", false, nil
	}
	if chat.ID != "" {
		if byID, ok := s.Chats.(interface {
			ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
		}); ok {
			if resolvedID, err := byID.ChatIDBySourceKey(ctx, chat.Origin.Source, chat.Origin.Key); err != nil {
				return "", false, fmt.Errorf("inbound: verify origin chat id: %w", err)
			} else if resolvedID == "" || resolvedID != chat.ID {
				return "", false, errors.New("inbound: chat id does not match origin chat")
			}
		}
	}
	existingHost, hasExistingHost, err := s.Chats.ChatVessel(ctx, chat.Origin.Source, chat.Origin.Key)
	if err != nil {
		return "", false, fmt.Errorf("inbound: verify origin chat: %w", err)
	}
	if !hasExistingHost || existingHost == "" {
		return "", false, errors.New("inbound: chat does not exist for origin")
	}
	return existingHost, hasExistingHost, nil
}

func (s *Seam) resolveDeliveryVessel(
	ctx context.Context, chat moduleapi.InboundChat, vesselName, existingHost string,
	hasExistingHost bool, files []moduleapi.PromptFile,
) (string, error) {
	gone := s.Vessels.VesselGone(ctx, vesselName)
	var fresh string
	if hasExistingHost && existingHost != "" && existingHost != vesselName {
		if !gone {
			return "", errors.New("inbound: chat vessel does not match origin chat")
		}
		if chat.ID == "" {
			return "", fmt.Errorf("inbound: vessel %s is gone and cannot be reused", vesselName)
		}
		if s.Vessels.VesselGone(ctx, existingHost) {
			var err error
			fresh, err = s.Chats.ClaimChatVessel(ctx, chat.ID, existingHost, vessel.NewName())
			if err != nil {
				return "", fmt.Errorf("inbound: claim fresh vessel for gone %s: %w", existingHost, err)
			}
		} else {
			fresh = existingHost
		}
	} else if gone {
		if chat.ID == "" || s.Chats == nil || !hasExistingHost {
			return "", fmt.Errorf("inbound: vessel %s is gone and cannot be reused", vesselName)
		}
		var err error
		fresh, err = s.Chats.ClaimChatVessel(ctx, chat.ID, vesselName, vessel.NewName())
		if err != nil {
			return "", fmt.Errorf("inbound: claim fresh vessel for gone %s: %w", vesselName, err)
		}
	}
	if fresh != "" && fresh != vesselName {
		if err := s.rebindDeliveryFiles(ctx, chat, vesselName, fresh, files); err != nil {
			return "", err
		}
		return fresh, nil
	}
	return vesselName, nil
}

func (s *Seam) rebindDeliveryFiles(
	ctx context.Context, chat moduleapi.InboundChat, oldVessel, newVessel string, files []moduleapi.PromptFile,
) error {
	if len(files) == 0 || s.Chats == nil {
		return nil
	}
	ids := make([]string, 0, len(files))
	for _, f := range files {
		ids = append(ids, f.ID)
	}
	authorID, err := s.resolveAuthorID(ctx, chat)
	if err != nil {
		return err
	}
	if rebinder, ok := s.Chats.(interface {
		RebindAttachments(ctx context.Context, chatID, oldVessel, newVessel, authorID string, ids []string) error
	}); ok {
		if err := rebinder.RebindAttachments(ctx, chat.ID, oldVessel, newVessel, authorID, ids); err != nil {
			return fmt.Errorf("inbound: rebind attachments to replacement vessel %s: %w", newVessel, err)
		}
	}
	if err := s.Chats.BindAttachments(ctx, chat.ID, newVessel, authorID, ids); err != nil {
		return fmt.Errorf("inbound: bind attachments to replacement vessel %s: %w", newVessel, err)
	}
	return nil
}

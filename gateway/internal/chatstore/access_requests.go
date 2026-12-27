package chatstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// AccessRequest is one teammate's open ask to be shared on a chat.
type AccessRequest struct {
	ChatID    string
	ChatTitle string
	// VesselName is the chat's dashboard vessel, "" for a channel thread.
	VesselName string
	Requester  UserSummary
	At         time.Time
}

// RequestChatAccess records that requesterID asks the author of rec to share it. created
// is false when they already asked; the requester must already be a user.
func (s *Store) RequestChatAccess(ctx context.Context, rec ChatRecord, requesterID string) (created bool, err error) {
	cid, err := parseChatID(rec.ID)
	if err != nil {
		return false, err
	}
	u, ok, err := s.userByID(ctx, requesterID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, pgx.ErrNoRows
	}
	n, err := s.q.InsertChatAccessRequest(ctx, sqlc.InsertChatAccessRequestParams{ChatID: cid, RequesterID: u.ID})
	return n > 0, err
}

// DeclineChatAccess drops requesterID's ask on the chat. Author-gated like ShareChatWith:
// ok is false when the chat is unknown or the caller isn't its author.
func (s *Store) DeclineChatAccess(ctx context.Context, routeID, ownerID, requesterID string) (ok bool, err error) {
	rec, ok, err := s.resolveOwnedChat(ctx, routeID, ownerID)
	if err != nil || !ok {
		return false, err
	}
	return true, s.clearAccessRequest(ctx, rec.ID, requesterID)
}

func (s *Store) clearAccessRequest(ctx context.Context, chatUUID, requesterID string) error {
	cid, err := parseChatID(chatUUID)
	if err != nil {
		return nil
	}
	u, ok, err := s.userByID(ctx, requesterID)
	if err != nil || !ok {
		return err
	}
	_, err = s.q.DeleteChatAccessRequest(ctx, sqlc.DeleteChatAccessRequestParams{ChatID: cid, RequesterID: u.ID})
	return err
}

// AccessRequestsForAuthor lists the open asks on authorID's chats, newest first.
func (s *Store) AccessRequestsForAuthor(ctx context.Context, authorID string) ([]AccessRequest, error) {
	uid, err := db.ParseUUID(authorID)
	if err != nil {
		return nil, nil
	}
	rows, err := s.q.ListChatAccessRequestsForAuthor(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]AccessRequest, 0, len(rows))
	for _, r := range rows {
		ar := AccessRequest{
			ChatID:    r.ChatID,
			Requester: UserSummary{ID: r.RequesterID, Email: r.RequesterEmail, Name: r.RequesterName},
			At:        r.CreatedAt.Time,
		}
		if r.Title != nil {
			ar.ChatTitle = *r.Title
		}
		if r.Source == SourceDashboard && r.ExternalKey != nil {
			ar.VesselName = *r.ExternalKey
		}
		out = append(out, ar)
	}
	return out, nil
}

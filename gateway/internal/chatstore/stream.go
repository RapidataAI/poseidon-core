package chatstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// StreamFacts is what a long-lived chat stream re-checks each minute, read in one round trip.
type StreamFacts struct {
	// Session is the session the stream's cookie names; nil when none holds its token.
	Session *StreamSession
	// Viewer is the viewer's email and stored groups; zero without a row.
	Viewer authz.Subject
	// MaintenanceOn is the maintenance switch.
	MaintenanceOn bool
	// Chat carries what access needs (ID, AuthorID, Vessel, ParentChatID, Unlisted); ChatFound is
	// false once the chat is gone.
	Chat      ChatRecord
	ChatFound bool
	// Role is the viewer's role on the chat, as UserChatRole answers.
	Role string
}

// StreamSession is the stored session a stream's cookie names.
type StreamSession struct {
	UserID                            string
	ExpiresAt, ValidatedAt, RotatedAt time.Time
	Current                           bool
}

// StreamRecheck reads StreamFacts for userID's stream of chatID, whose cookie's token hashes to
// tokenHash; a previous token counts when it was rotated after prevValidSince.
func (s *Store) StreamRecheck(ctx context.Context, tokenHash []byte, prevValidSince time.Time, userID, chatID string) (StreamFacts, error) {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return StreamFacts{}, err
	}
	row, err := s.q.StreamRecheck(ctx, sqlc.StreamRecheckParams{
		UserID: uid, TokenHash: tokenHash, PrevValidSince: pgtype.Timestamptz{Time: prevValidSince, Valid: true}, ChatID: chatID,
	})
	if err != nil {
		return StreamFacts{}, err
	}
	f := StreamFacts{
		Viewer: authz.Subject{Email: strVal(row.ViewerEmail), Groups: row.ViewerIdpGroups,
			GroupsAt: row.ViewerIdpGroupsAt.Time},
		MaintenanceOn: row.MaintenanceEnabled,
		ChatFound:     row.ChatAuthorID != "",
		Role:          row.ChatRole,
	}
	if row.SessionUserID != "" {
		f.Session = &StreamSession{UserID: row.SessionUserID, ExpiresAt: row.SessionExpiresAt.Time,
			ValidatedAt: row.SessionValidatedAt.Time, RotatedAt: row.SessionRotatedAt.Time, Current: row.SessionCurrent}
	}
	if f.ChatFound {
		f.Chat = ChatRecord{ID: chatID, AuthorID: row.ChatAuthorID, Vessel: strVal(row.ChatVessel),
			ParentChatID: strVal(row.ChatParentChatID), Unlisted: row.ChatUnlisted}
	}
	return f, nil
}

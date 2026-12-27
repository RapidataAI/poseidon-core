package chatstore

import (
	"context"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// maxSearchResults caps one search page. Deep paging has no use here — a query
// that returns more than this wants refining, not scrolling.
const maxSearchResults = 60

// SearchResult is one chat matched by SearchChats: the same summary the sidebar
// renders, plus where the match came from.
type SearchResult struct {
	ChatSummary
	// Mine reports the caller authored this chat, which is what separates the
	// sidebar's own rows from the team-wide ones the search reaches.
	Mine bool
	// Snippet is the best-matching passage of the transcript with the matched
	// terms wrapped in << >>, empty when the chat matched on its title alone.
	Snippet string
}

// SearchScope is how far SearchChats reaches.
type SearchScope int

const (
	// SearchMine is the caller's own feed: their chats plus the ones shared with them.
	SearchMine SearchScope = iota
	// SearchTeam adds every other chat the caller may open, such as a thread they posted in.
	SearchTeam
	// SearchAll is every active chat in the deployment; only for an admin.
	SearchAll
)

// SearchChats finds active chats whose transcript or title matches query. The caller's own
// sort first and OwnerEmail is set on a foreign row so the dashboard can say whose a result is.
func (s *Store) SearchChats(ctx context.Context, userID, query string, scope SearchScope, limit int32) ([]SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	u, ok, err := s.userByID(ctx, userID)
	if err != nil || !ok {
		return nil, err
	}
	if limit <= 0 || limit > maxSearchResults {
		limit = maxSearchResults
	}

	// Two plans, picked by scope rather than one query with a flag: the own-feed
	// search probes each of the caller's chats and the team search scans the
	// full-text index once, and a planner handed both as one statement cannot
	// choose per call.
	title := "%" + escapeLike(query) + "%"
	var rows []sqlc.SearchMyChatsRow
	if scope != SearchMine {
		teamRows, err := s.q.SearchTeamChats(ctx, sqlc.SearchTeamChatsParams{
			UserID: u.ID, Query: query, TitleLike: title, AllChats: scope == SearchAll, Lim: limit,
		})
		if err != nil {
			return nil, err
		}
		rows = make([]sqlc.SearchMyChatsRow, len(teamRows))
		for i, r := range teamRows {
			rows[i] = sqlc.SearchMyChatsRow(r)
		}
	} else {
		var err error
		rows, err = s.q.SearchMyChats(ctx, sqlc.SearchMyChatsParams{
			UserID: u.ID, Query: query, TitleLike: title, Lim: limit,
		})
		if err != nil {
			return nil, err
		}
	}

	out := make([]SearchResult, len(rows))
	for i, r := range rows {
		out[i] = SearchResult{
			ChatSummary: ChatSummary{
				ID:            r.ID,
				Source:        r.Source,
				ExternalKey:   strVal(r.ExternalKey),
				Title:         strVal(r.Title),
				Status:        r.Status,
				ParentChatID:  strVal(r.ParentChatID),
				Vessel:        strVal(r.Vessel),
				OwnerEmail:    r.OwnerEmail,
				Completed:     r.CompletedAt.Valid,
				CreatedAt:     r.CreatedAt.Time,
				LastMessageAt: r.LastMessageAt.Time,
			},
			Mine:    r.Mine,
			Snippet: r.Snippet,
		}
	}
	return out, nil
}

// escapeLike neutralizes the wildcards in a user's query so a title containing
// "100%" is searchable and a lone "%" doesn't match every chat.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

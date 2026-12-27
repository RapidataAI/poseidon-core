// Package chatstore provides Postgres persistence for users, chats, and messages.
package chatstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ErrBadChatID marks a caller-supplied id that is not a valid chats.id (renders as 400).
var ErrBadChatID = errors.New("chatstore: malformed chat id")

const SourceDashboard = db.ChatSourceDashboard

const (
	StatusActive   = "active"
	StatusArchived = db.ChatStatusArchived
)

const (
	VisibilityPrivate = "private"
	VisibilityOrg     = "org"

	ShareViewer       = "viewer"
	ShareCollaborator = "collaborator"
)

const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	RoleSystem    = "system"
)

// Origin tags non-standard user/system turns; non-empty origin suppresses ReopenChat on append.
const (
	OriginParent   = "parent"
	OriginChild    = "child"
	OriginPeer     = "peer"
	OriginVCS      = "vcs"
	OriginExternal = moduleapi.OriginExternal
	OriginTerminal = "terminal"
	OriginMCP      = "mcp"
	OriginAction   = "action"
)

// CompactionNotePrefix opens every system note that records a context compaction.
const CompactionNotePrefix = "Context compacted"

type Store struct {
	db *db.DB
	q  *sqlc.Queries
	// SpecChat reads the live spec.chat of a vessel, so the row of its own chat, created after the
	// vessel, takes that id; nil, or a vessel without one, lets Postgres mint it.
	SpecChat func(ctx context.Context, vessel string) (string, error)
	// Attachments keeps attachment bytes under each row's id; nil refuses uploads (ErrAttachmentsOff).
	Attachments blobstore.Store
}

func New(database *db.DB) *Store {
	return &Store{db: database, q: sqlc.New(database.Pool)}
}

type Msg struct {
	Role           string
	Text           string
	Images         []MsgImage
	Usage          *MsgUsage
	Origin         string
	Sender         string
	SenderEmail    string
	SenderID       string
	Action         *MsgAction
	AuthorID       string
	AuthorEmail    string
	AuthorName     string
	TranscriptUUID string
	Seq            int64
	CreatedAt      time.Time
}

// Turn is m as a module reads it.
func (m Msg) Turn() moduleapi.ChatTurn {
	return moduleapi.ChatTurn{Seq: m.Seq, Role: m.Role, Origin: m.Origin, AuthorID: m.AuthorID, AuthorEmail: m.AuthorEmail,
		SenderEmail: m.SenderEmail, SenderID: m.SenderID, Sender: m.Sender, Text: m.Text}
}

type MsgAction struct {
	Kind  string `json:"kind"`
	Pack  string `json:"pack,omitempty"`
	Rev   int64  `json:"rev,omitempty"`
	URL   string `json:"url,omitempty"`
	Label string `json:"label,omitempty"`
	Ref   string `json:"ref,omitempty"`
}

func (a MsgAction) Target() string {
	return a.Pack + "|" + a.Ref + "|" + a.URL
}

const (
	ActionPackPublish         = "pack.publish"
	ActionPackPropose         = "pack.propose"
	ActionPackApproved        = "pack.approved"
	ActionPackRejected        = "pack.rejected"
	ActionPackOutdated        = "pack.outdated"
	ActionPackWithdrawn       = "pack.withdrawn"
	ActionDiskResize          = "disk.resize"
	ActionPortExpose          = "port.expose"
	ActionPortUnexpose        = "port.unexpose"
	ActionSecretSet           = "secret.set"
	ActionSecretDelete        = "secret.delete"
	ActionPROpen              = "pr.open"
	ActionPRWatch             = "pr.watch"
	ActionPRUnwatch           = "pr.unwatch"
	ActionPlatformRepin       = "platform.repin"
	ActionSidebarRules        = "sidebar.rules"
	ActionPlatformLimitResume = "platform.limit-resume"
)

type MsgUsage struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
}

type MsgImage struct {
	ID       string `json:"id"`
	Filename string `json:"filename,omitempty"`
	Mime     string `json:"mime,omitempty"`
}

type ChatSummary struct {
	ID            string
	Source        string
	ExternalKey   string
	Title         string
	Preview       string
	Status        string
	ParentChatID  string
	Vessel        string
	OwnerID       string
	OwnerEmail    string
	ViewOnly      bool
	Unread        bool
	Completed     bool
	CreatedAt     time.Time
	LastMessageAt time.Time
	Taint         string
	// PRs are the pull requests the chat's vessel opened; only OwnChatsBetween reads them.
	PRs []VesselPR
}

// VesselPR is one pull request a vessel opened, as core last saw it (state "" until an event confirms it).
type VesselPR struct {
	Provider string `json:"provider,omitempty"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	State    string `json:"state"`
	Draft    bool   `json:"draft"`
	URL      string `json:"url,omitempty"`
}

type UserSummary struct {
	ID    string
	Email string
	Name  string
}

type ShareRecipient struct {
	UserSummary
	Role string
	// Via is ShareViaShare for a share row, ShareViaPosted for a channel-thread poster without one.
	Via      string
	SharedBy UserSummary
	SharedAt time.Time
}

const (
	ShareViaShare  = "share"
	ShareViaPosted = "posted"
)

// AppendInput carries all fields for Append and AppendBySourceKey.
type AppendInput struct {
	Role           string
	AuthorID       string
	Text           string
	Images         []MsgImage
	Usage          *MsgUsage
	Origin         string
	Sender         string
	SenderEmail    string
	SenderID       string
	SharedRelay    bool
	Action         *MsgAction
	TranscriptUUID string
}

type ChatRecord struct {
	ID            string
	AuthorID      string
	AuthorEmail   string
	Source        string
	ExternalKey   string
	Title         string
	Preview       string
	ParentChatID  string
	Vessel        string
	Completed     bool
	Archived      bool
	Visibility    string
	CreatedAt     time.Time
	LastMessageAt time.Time
	Unlisted      bool
	Taint         string
}

type ChatHost struct {
	Source      string
	ExternalKey string
	Vessel      string
}

// userByID is the users row with id; ok is false for an unknown or malformed id.
func (s *Store) userByID(ctx context.Context, id string) (sqlc.GetUserByIDRow, bool, error) {
	uid, err := db.ParseUUID(strings.TrimSpace(id))
	if err != nil {
		return sqlc.GetUserByIDRow{}, false, nil
	}
	u, err := s.q.GetUserByID(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.GetUserByIDRow{}, false, nil
	}
	if err != nil {
		return sqlc.GetUserByIDRow{}, false, err
	}
	return u, true, nil
}

// EnsureUser is Users.Ensure's id: the person with email, created as a never-signed-in placeholder
// when missing (an existing one keeps their name).
func (s *Store) EnsureUser(ctx context.Context, email, displayName string) (string, error) {
	u, err := Users{Store: s}.Ensure(ctx, email, displayName)
	return u.ID, err
}

// UserByID is the person with id, as a moduleapi.Person; ok is false for an unknown or malformed id.
func (s *Store) UserByID(ctx context.Context, id string) (moduleapi.Person, bool, error) {
	u, ok, err := s.userByID(ctx, id)
	if err != nil || !ok {
		return moduleapi.Person{}, false, err
	}
	return moduleapi.Person{ID: db.FormatUUID(u.ID), Email: u.Email, Name: cmp.Or(u.DisplayName, u.Email)}, true, nil
}

// SubjectByID implements authz.SubjectSource: an unknown or malformed id is the zero Subject.
func (s *Store) SubjectByID(ctx context.Context, userID string) (authz.Subject, error) {
	uid, err := db.ParseUUID(strings.TrimSpace(userID))
	if err != nil {
		return authz.Subject{}, nil
	}
	row, err := s.q.GetUserSubjectByID(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return authz.Subject{}, nil
	}
	if err != nil {
		return authz.Subject{}, err
	}
	return authz.Subject{Email: row.Email, Groups: row.IdpGroups, GroupsAt: row.IdpGroupsAt.Time}, nil
}

// Subjects lists every person's Subject keyed by users.id, ordered by email.
func (s *Store) Subjects(ctx context.Context) ([]authz.Subject, error) {
	rows, err := s.q.ListUserSubjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]authz.Subject, 0, len(rows))
	for _, r := range rows {
		out = append(out, authz.Subject{Email: r.Email, Groups: r.IdpGroups, GroupsAt: r.IdpGroupsAt.Time})
	}
	return out, nil
}

func (s *Store) ListUsers(ctx context.Context) ([]UserSummary, error) {
	rows, err := s.q.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	users := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		users = append(users, UserSummary{ID: db.FormatUUID(r.ID), Email: r.Email, Name: r.DisplayName})
	}
	return users, nil
}

func (s *Store) EnsureChatBySourceKey(ctx context.Context, authorID, source, externalKey, title string) (string, error) {
	return s.EnsureChatOnVessel(ctx, authorID, source, externalKey, "", title)
}

func (s *Store) EnsureChatOnVessel(ctx context.Context, authorID, source, externalKey, vessel, title string) (string, error) {
	c, err := s.upsertChat(ctx, authorID, source, externalKey, vessel, title)
	return c.ID, err
}

func (s *Store) OpenChat(ctx context.Context, authorID, source, externalKey string) (id, vessel string, err error) {
	c, err := s.upsertChat(ctx, authorID, source, externalKey, "", "")
	return c.ID, strVal(c.Vessel), err
}

func (s *Store) ChatVessel(ctx context.Context, source, externalKey string) (vessel string, ok bool, err error) {
	c, err := s.q.GetChatBySourceKey(ctx, sqlc.GetChatBySourceKeyParams{Source: source, ExternalKey: nullStr(externalKey)})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strVal(c.Vessel), true, nil
}

func (s *Store) upsertChat(ctx context.Context, authorID, source, externalKey, vessel, title string) (sqlc.UpsertChatBySourceKeyRow, error) {
	var none sqlc.UpsertChatBySourceKeyRow
	if vessel == "" {
		vessel = keyVessel(source, externalKey)
	}
	aid, err := db.ParseUUID(authorID)
	if err != nil {
		return none, err
	}
	in := sqlc.UpsertChatBySourceKeyParams{
		AuthorID:    aid,
		Source:      source,
		ExternalKey: nullStr(externalKey),
		Title:       nullStr(title),
		Vessel:      nullStr(vessel),
	}
	if id, ok := chatsession.ChatIDOfKey(externalKey); ok {
		in.ID = &id
	} else if ids.IsChat(externalKey) {
		in.ID = &externalKey
	} else if own, err := s.ownRowID(ctx, keyVessel(source, externalKey)); err != nil {
		return none, err
	} else if own != "" {
		in.ID = &own
	}
	c, err := s.q.UpsertChatBySourceKey(ctx, in)
	if err != nil {
		return none, err
	}
	return c, nil
}

// ownRowID is the id the row of vessel's own chat must take: its spec.chat, unless a row has it
// already (its own chat is outside the dashboard); "" for none.
func (s *Store) ownRowID(ctx context.Context, vessel string) (string, error) {
	if vessel == "" || s.SpecChat == nil {
		return "", nil
	}
	if _, err := s.q.GetChatBySourceKey(ctx, sqlc.GetChatBySourceKeyParams{Source: SourceDashboard, ExternalKey: nullStr(vessel)}); !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	id, err := s.SpecChat(ctx, vessel)
	if err != nil || id == "" {
		return "", err
	}
	if _, err := s.q.GetChatByID(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	return id, nil
}

// OwnChatID is the row a vessel about to be created already has: its chat outside the dashboard,
// or a dashboard chat keyed by its name (a resumed vessel); "" for none.
func (s *Store) OwnChatID(ctx context.Context, vessel string, origin chatsession.Origin) (string, error) {
	if origin.Source != "" && origin.Key != "" {
		return s.ChatIDBySourceKey(ctx, origin.Source, origin.Key)
	}
	return s.ChatIDBySourceKey(ctx, SourceDashboard, vessel)
}

// keyVessel returns the vessel named by a primary dashboard key, or "" for extra/channel chats.
func keyVessel(source, key string) string {
	if source == SourceDashboard && !ids.IsChat(key) {
		return key
	}
	return ""
}

// OpenVesselChat ensures a vessel's primary dashboard chat, authored by owner, and optionally
// appends its opening prompt.
func (s *Store) OpenVesselChat(ctx context.Context, vesselName string, owner moduleapi.Person, prompt string) error {
	authorID := strings.TrimSpace(owner.ID)
	if authorID == "" {
		return nil
	}
	chatID, err := s.EnsureChatBySourceKey(ctx, authorID, SourceDashboard, vesselName, "")
	if err != nil || strings.TrimSpace(prompt) == "" {
		return err
	}
	_, err = s.Append(ctx, chatID, AppendInput{Role: RoleUser, AuthorID: authorID, Text: strings.TrimSpace(prompt)})
	return err
}

func (s *Store) ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error) {
	c, err := s.q.GetChatBySourceKey(ctx, sqlc.GetChatBySourceKeyParams{
		Source:      source,
		ExternalKey: nullStr(externalKey),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return c.ID, nil
}

// ChatAuthorBySourceKey is the users.id of the chat's author; ok is false without such a chat.
func (s *Store) ChatAuthorBySourceKey(ctx context.Context, source, externalKey string) (userID string, ok bool, err error) {
	source, externalKey = strings.TrimSpace(source), strings.TrimSpace(externalKey)
	if source == "" || externalKey == "" {
		return "", false, nil
	}
	userID, _, ok, err = s.ChatPROpenerBySourceKey(ctx, source, externalKey)
	return userID, ok, err
}

func (s *Store) ChatPROpenerBySourceKey(ctx context.Context, source, externalKey string) (userID string, openReady, ok bool, err error) {
	row, err := s.q.GetChatAuthorBySourceKey(ctx, sqlc.GetChatAuthorBySourceKeyParams{
		Source:      source,
		ExternalKey: &externalKey,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, err
	}
	return row.AuthorID, row.PrsOpenReady, true, nil
}

// SetChatParent links childID under parentID and copies the parent's explicit shares.
func (s *Store) SetChatParent(ctx context.Context, childID, parentID string) error {
	cid, err := parseChatID(childID)
	if err != nil {
		return err
	}
	pid, err := parseChatID(parentID)
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(q *sqlc.Queries) error {
		if err := q.SetChatParent(ctx, sqlc.SetChatParentParams{ID: cid, ParentChatID: &pid}); err != nil {
			return err
		}
		if err := q.InheritParentChatShares(ctx, cid); err != nil {
			return err
		}
		return q.MarkSharedTreeVessels(ctx, cid)
	})
}

func (s *Store) SetChatUnlisted(ctx context.Context, chatID string, unlisted bool) error {
	cid, err := parseChatID(chatID)
	if err != nil {
		return err
	}
	return s.q.SetChatUnlisted(ctx, sqlc.SetChatUnlistedParams{ID: cid, Unlisted: unlisted})
}

// CreateForkChat creates a forked chat row, marks it unlisted when requested, links parentID
// and copies parent shares in one transaction so readers never see a half-wired fork.
func (s *Store) CreateForkChat(ctx context.Context, authorID, source, externalKey, vessel, title, parentID string, unlisted bool) (string, error) {
	if vessel == "" {
		vessel = keyVessel(source, externalKey)
	}
	aid, err := db.ParseUUID(authorID)
	if err != nil {
		return "", err
	}
	var pid string
	if parentID != "" {
		pid, err = parseChatID(parentID)
		if err != nil {
			return "", err
		}
	}
	in := sqlc.UpsertChatBySourceKeyParams{
		AuthorID:    aid,
		Source:      source,
		ExternalKey: nullStr(externalKey),
		Title:       nullStr(title),
		Vessel:      nullStr(vessel),
	}
	if id, ok := chatsession.ChatIDOfKey(externalKey); ok {
		in.ID = &id
	} else if ids.IsChat(externalKey) {
		in.ID = &externalKey
	}
	var id string
	err = pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)
		c, err := qtx.UpsertChatBySourceKey(ctx, in)
		if err != nil {
			return err
		}
		if unlisted {
			if err := qtx.SetChatUnlisted(ctx, sqlc.SetChatUnlistedParams{ID: c.ID, Unlisted: true}); err != nil {
				return err
			}
		}
		if pid != "" {
			if err := qtx.SetChatParent(ctx, sqlc.SetChatParentParams{ID: c.ID, ParentChatID: &pid}); err != nil {
				return err
			}
			if err := qtx.InheritParentChatShares(ctx, c.ID); err != nil {
				return err
			}
			if err := qtx.MarkSharedTreeVessels(ctx, c.ID); err != nil {
				return err
			}
		}
		id = c.ID
		return nil
	})
	return id, err
}

// CopyHistory copies non-rewound messages and tool events through throughSeq (0 = all) into destChatID.
func (s *Store) CopyHistory(ctx context.Context, sourceChatID, destChatID string, throughSeq int64) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var err error
		n, err = s.copyHistory(ctx, s.q.WithTx(tx), sourceChatID, destChatID, throughSeq)
		return err
	})
	return n, err
}

// CopyHistoryTx copies full history inside tx and appends an action system note.
func (s *Store) CopyHistoryTx(ctx context.Context, tx pgx.Tx, fromChatID, toChatID, note string, action MsgAction) error {
	q := s.q.WithTx(tx)
	if _, err := s.copyHistory(ctx, q, fromChatID, toChatID, 0); err != nil {
		return err
	}
	dst, err := parseChatID(toChatID)
	if err != nil {
		return err
	}
	_, err = s.appendTx(ctx, q, dst, AppendInput{Role: RoleSystem, Text: note, Origin: OriginAction, Action: &action})
	return err
}

func (s *Store) copyHistory(ctx context.Context, q *sqlc.Queries, sourceChatID, destChatID string, throughSeq int64) (int64, error) {
	src, err := parseChatID(sourceChatID)
	if err != nil {
		return 0, err
	}
	dst, err := parseChatID(destChatID)
	if err != nil {
		return 0, err
	}
	through := max(throughSeq, 0)
	if err := q.LockChatSeq(ctx, dst); err != nil {
		return 0, fmt.Errorf("lock chat seq: %w", err)
	}
	n, err := q.CopyMessages(ctx, sqlc.CopyMessagesParams{SourceChatID: src, DestChatID: dst, ThroughSeq: through})
	if err != nil {
		return 0, fmt.Errorf("copy messages: %w", err)
	}
	if _, err := q.CopyChatToolEvents(ctx, sqlc.CopyChatToolEventsParams{SourceChatID: src, DestChatID: dst, ThroughSeq: through}); err != nil {
		return 0, fmt.Errorf("copy tool events: %w", err)
	}
	return n, nil
}

// RewindTarget returns the role at seq and the newest transcript anchor before it.
func (s *Store) RewindTarget(ctx context.Context, chatID string, seq int64) (role, anchor string, ok bool, err error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return "", "", false, err
	}
	row, err := s.q.RewindTarget(ctx, sqlc.RewindTargetParams{ChatID: cid, Seq: seq})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return row.Role, row.Anchor, true, nil
}

// RewindMessages marks messages at and after fromSeq rewound.
func (s *Store) RewindMessages(ctx context.Context, chatID string, fromSeq int64) (int64, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return 0, err
	}
	return s.q.RewindMessages(ctx, sqlc.RewindMessagesParams{ChatID: cid, FromSeq: fromSeq})
}

func (s *Store) MessageAnchor(ctx context.Context, chatID string, seq int64) (anchor string, ok bool, err error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return "", false, err
	}
	anchor, err = s.q.MessageAnchor(ctx, sqlc.MessageAnchorParams{ChatID: cid, Seq: seq})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return anchor, true, nil
}

// SetMessageTranscriptUUID backfills a NULL transcript anchor onto (chatID, seq).
func (s *Store) SetMessageTranscriptUUID(ctx context.Context, chatID string, seq int64, transcriptUUID string) error {
	if strings.TrimSpace(transcriptUUID) == "" {
		return nil
	}
	cid, err := parseChatID(chatID)
	if err != nil {
		return err
	}
	return s.q.SetMessageTranscriptUUID(ctx, sqlc.SetMessageTranscriptUUIDParams{
		ChatID: cid, Seq: seq, TranscriptUuid: nullStr(transcriptUUID),
	})
}

// LinkGraduatedChildChatTx opens the vessel's dashboard chat inside tx; leave parentChatID empty on cross-user hand-off.
func (s *Store) LinkGraduatedChildChatTx(ctx context.Context, tx pgx.Tx, authorID, vesselName, title, seed, parentChatID string) (string, error) {
	aid, err := db.ParseUUID(authorID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(vesselName) == "" {
		return "", errors.New("chatstore: a vessel chat needs a vessel name")
	}
	q := s.q.WithTx(tx)
	in := sqlc.UpsertChatBySourceKeyParams{
		AuthorID: aid, Source: SourceDashboard, ExternalKey: nullStr(vesselName), Title: nullStr(title),
		Vessel: nullStr(vesselName),
	}
	c, err := q.UpsertChatBySourceKey(ctx, in)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(parentChatID) != "" {
		pid, err := parseChatID(parentChatID)
		if err != nil {
			return "", err
		}
		if err := q.SetChatParent(ctx, sqlc.SetChatParentParams{ID: c.ID, ParentChatID: &pid}); err != nil {
			return "", err
		}
		if err := q.InheritParentChatShares(ctx, c.ID); err != nil {
			return "", err
		}
		if err := q.MarkSharedTreeVessels(ctx, c.ID); err != nil {
			return "", err
		}
	}
	if seed = strings.TrimSpace(seed); seed != "" {
		if _, err := s.appendTx(ctx, q, c.ID, AppendInput{Role: RoleUser, AuthorID: authorID, Text: seed}); err != nil {
			return "", err
		}
	}
	return c.ID, nil
}

func (s *Store) withTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		return fn(s.q.WithTx(tx))
	})
}

// Append records one message in chatID, bumps last_message_at, reopens on direct user turns, and links attachments.
func (s *Store) Append(ctx context.Context, chatID string, in AppendInput) (int64, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return 0, err
	}
	var m sqlc.AppendMessageRow
	err = s.withTx(ctx, func(q *sqlc.Queries) error {
		var txErr error
		m, txErr = s.appendTx(ctx, q, cid, in)
		return txErr
	})
	return m.Seq, err
}

// AppendBySourceKey appends to (source, externalKey); returns (false, nil) when no matching chat exists.
func (s *Store) AppendBySourceKey(ctx context.Context, source, externalKey string, in AppendInput) (bool, error) {
	chatID, err := s.ChatIDBySourceKey(ctx, source, externalKey)
	if err != nil {
		return false, fmt.Errorf("resolve chat for %s: %w", externalKey, err)
	}
	if chatID == "" {
		return false, nil
	}
	err = s.withTx(ctx, func(q *sqlc.Queries) error {
		_, txErr := s.appendTx(ctx, q, chatID, in)
		return txErr
	})
	return true, err
}

// AppendText records a plain text message.
func (s *Store) AppendText(ctx context.Context, chatID, role, authorID, text string) (int64, error) {
	return s.Append(ctx, chatID, AppendInput{Role: role, AuthorID: authorID, Text: text})
}

// AppendAction records a system action note on (source, externalKey), no-oping if absent.
func (s *Store) AppendAction(ctx context.Context, source, externalKey, text string, action MsgAction) error {
	_, err := s.AppendBySourceKey(ctx, source, externalKey, AppendInput{
		Role: RoleSystem, Text: text, Origin: OriginAction, Action: &action,
	})
	return err
}

func (s *Store) appendTx(ctx context.Context, q *sqlc.Queries, cid string, in AppendInput) (sqlc.AppendMessageRow, error) {
	content, err := json.Marshal(msgContent{
		Text: in.Text, Images: in.Images, Usage: in.Usage,
		Origin: in.Origin, Sender: in.Sender, SenderEmail: in.SenderEmail, SenderID: in.SenderID,
		SharedRelay: in.SharedRelay, Action: in.Action,
	})
	if err != nil {
		return sqlc.AppendMessageRow{}, err
	}
	// A person's own turn reopens the chat, sent from the dashboard or through their MCP client.
	own := in.Origin == "" || in.Origin == OriginMCP && in.AuthorID != ""
	m, err := s.appendEncoded(ctx, q, cid, in.Role, in.AuthorID, content, in.TranscriptUUID, in.Role == RoleUser && own)
	if err != nil || len(in.Images) == 0 || in.AuthorID == "" {
		return m, err
	}
	link := sqlc.LinkAttachmentsToMessageParams{
		MessageID: m.ID, MessageCreatedAt: m.CreatedAt, AuthorID: optionalUUID(in.AuthorID),
	}
	for _, img := range in.Images {
		if id, err := db.ParseUUID(img.ID); err == nil {
			link.Ids = append(link.Ids, id)
		}
	}
	return m, q.LinkAttachmentsToMessage(ctx, link)
}

func (s *Store) appendEncoded(ctx context.Context, q *sqlc.Queries, cid, role, authorID string, content []byte, transcriptUUID string, reopen bool) (sqlc.AppendMessageRow, error) {
	// Separate statement before AppendMessage so READ COMMITTED acquires a fresh snapshot after locking.
	if err := q.LockChatSeq(ctx, cid); err != nil {
		return sqlc.AppendMessageRow{}, err
	}
	params := sqlc.AppendMessageParams{
		ChatID:         cid,
		Role:           role,
		AuthorID:       optionalUUID(authorID),
		Content:        content,
		TranscriptUuid: nullStr(transcriptUUID),
	}
	m, err := q.AppendMessage(ctx, params)
	if err != nil {
		return m, err
	}
	if err := q.TouchChat(ctx, sqlc.TouchChatParams{ID: cid}); err != nil {
		return m, err
	}
	if reopen {
		if err := q.ReopenChat(ctx, cid); err != nil {
			return m, err
		}
	}
	return m, nil
}

func (s *Store) SetTitle(ctx context.Context, chatID, title string) error {
	if strings.TrimSpace(title) == "" {
		return nil
	}
	cid, err := parseChatID(chatID)
	if err != nil {
		return err
	}
	return s.q.TouchChat(ctx, sqlc.TouchChatParams{ID: cid, Title: nullStr(title)})
}

// ReplaceTitle overwrites title without advancing last_message_at.
func (s *Store) ReplaceTitle(ctx context.Context, chatID, title string) error {
	if strings.TrimSpace(title) == "" {
		return nil
	}
	cid, err := parseChatID(chatID)
	if err != nil {
		return err
	}
	return s.q.SetChatTitle(ctx, sqlc.SetChatTitleParams{ID: cid, Title: &title})
}

func (s *Store) SetTitleIfUnset(ctx context.Context, source, externalKey, title string) (updated bool, err error) {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(externalKey) == "" {
		return false, nil
	}
	n, err := s.q.SetChatTitleIfUnsetBySourceKey(ctx, sqlc.SetChatTitleIfUnsetBySourceKeyParams{
		Title:       &title,
		Source:      source,
		ExternalKey: &externalKey,
	})
	return n > 0, err
}

func (s *Store) RenameChatForOwner(ctx context.Context, routeID, ownerID, title string) (bool, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return false, errors.New("chatstore: RenameChatForOwner requires a title")
	}
	rec, ok, err := s.resolveOwnedChat(ctx, routeID, ownerID)
	if err != nil || !ok {
		return false, err
	}
	if err := s.q.SetChatTitle(ctx, sqlc.SetChatTitleParams{ID: rec.ID, Title: &title}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) resolveOwnedChat(ctx context.Context, routeID, ownerID string) (ChatRecord, bool, error) {
	if strings.TrimSpace(ownerID) == "" {
		return ChatRecord{}, false, nil
	}
	rec, found, err := s.ChatByRouteID(ctx, routeID)
	if err != nil || !found {
		return ChatRecord{}, false, err
	}
	if rec.AuthorID != ownerID {
		return ChatRecord{}, false, nil
	}
	return rec, true, nil
}

func buildMsg(role string, content []byte, seq int64, createdAt time.Time, authorEmail, authorName, transcriptUUID string) Msg {
	c := decodeMsg(content)
	return Msg{
		Role: role, Text: c.Text, Images: c.Images, Usage: c.Usage,
		Origin: c.Origin, Sender: c.Sender, SenderEmail: c.SenderEmail, SenderID: c.SenderID, Action: c.Action,
		AuthorEmail: authorEmail, AuthorName: authorName, TranscriptUUID: transcriptUUID,
		Seq: seq, CreatedAt: createdAt,
	}
}

func (s *Store) RecentMessages(ctx context.Context, chatID string, limit int32) ([]Msg, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.q.RecentMessages(ctx, sqlc.RecentMessagesParams{ChatID: cid, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]Msg, len(rows))
	for i, r := range rows {
		out[len(rows)-1-i] = buildMsg(r.Role, r.Content, r.Seq, r.CreatedAt.Time, "", "", "")
	}
	return out, nil
}

// ChatsForUser returns a user's active owned and shared chats newest-first.
func (s *Store) ChatsForUser(ctx context.Context, userID string, limit, offset int32) ([]ChatSummary, error) {
	uid, err := db.ParseUUID(strings.TrimSpace(userID))
	if err != nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.q.ListChatsForUser(ctx, sqlc.ListChatsForUserParams{UserID: uid, Lim: limit, Off: offset})
	if err != nil {
		return nil, err
	}
	out := make([]ChatSummary, len(rows))
	for i, r := range rows {
		out[i] = ChatSummary{
			ID:            r.ID,
			Source:        r.Source,
			ExternalKey:   strVal(r.ExternalKey),
			Title:         strVal(r.Title),
			Preview:       r.Preview,
			Status:        r.Status,
			ParentChatID:  strVal(r.ParentChatID),
			Vessel:        strVal(r.Vessel),
			OwnerID:       r.OwnerID,
			OwnerEmail:    r.OwnerEmail,
			ViewOnly:      r.ViewOnly,
			Unread:        r.Unread,
			Completed:     r.CompletedAt.Valid,
			CreatedAt:     r.CreatedAt.Time,
			LastMessageAt: r.LastMessageAt.Time,
			Taint:         strVal(r.Taint),
		}
	}
	return out, nil
}

// OwnChatsBetween lists the listed chats userID authored, archived ones included, newest activity first:
// created in [since, until), or with byActivity active in it (a zero bound is open).
func (s *Store) OwnChatsBetween(ctx context.Context, userID string, since, until time.Time, byActivity bool,
	limit, offset int32) ([]ChatSummary, error) {
	uid, err := db.ParseUUID(strings.TrimSpace(userID))
	if err != nil {
		return nil, nil
	}
	rows, err := s.q.ListOwnChatsBetween(ctx, sqlc.ListOwnChatsBetweenParams{
		UserID: uid, ByActivity: byActivity, Lim: limit, Off: offset,
		Since: pgtype.Timestamptz{Time: since, Valid: !since.IsZero()},
		Until: pgtype.Timestamptz{Time: until, Valid: !until.IsZero()},
	})
	if err != nil {
		return nil, err
	}
	out := make([]ChatSummary, len(rows))
	for i, r := range rows {
		out[i] = ChatSummary{ID: r.ID, Title: strVal(r.Title), Preview: r.Preview, Status: r.Status,
			Vessel: strVal(r.Vessel), CreatedAt: r.CreatedAt.Time, LastMessageAt: r.LastMessageAt.Time}
		if err := json.Unmarshal(r.Prs, &out[i].PRs); err != nil {
			return nil, fmt.Errorf("chat %s prs: %w", r.ID, err)
		}
	}
	return out, nil
}

// MarkAgentTurn stamps last_agent_turn_at on (source, externalKey); no-op when absent.
func (s *Store) MarkAgentTurn(ctx context.Context, source, externalKey string) error {
	key := strings.TrimSpace(externalKey)
	if key == "" {
		return nil
	}
	return s.q.MarkChatAgentTurnBySourceKey(ctx, sqlc.MarkChatAgentTurnBySourceKeyParams{
		Source:      source,
		ExternalKey: &key,
	})
}

// SetChatRead sets or clears userID's per-user read marker on routeID.
func (s *Store) SetChatRead(ctx context.Context, routeID, userID string, read bool) (ok bool, err error) {
	rec, found, err := s.ChatByRouteID(ctx, routeID)
	if err != nil || !found {
		return false, err
	}
	u, found, err := s.userByID(ctx, userID)
	if err != nil || !found {
		return false, err
	}
	if read {
		return true, s.q.MarkChatRead(ctx, sqlc.MarkChatReadParams{ChatID: rec.ID, UserID: u.ID})
	}
	return true, s.q.MarkChatUnread(ctx, sqlc.MarkChatUnreadParams{ChatID: rec.ID, UserID: u.ID})
}

// SetChatCompletedForOwner closes or reopens routeID when owned by ownerID.
func (s *Store) SetChatCompletedForOwner(ctx context.Context, routeID, ownerID string, completed bool) (ok bool, err error) {
	rec, ok, err := s.resolveOwnedChat(ctx, routeID, ownerID)
	if err != nil || !ok {
		return false, err
	}
	if completed {
		return true, s.q.CompleteChat(ctx, rec.ID)
	}
	return true, s.q.ReopenChat(ctx, rec.ID)
}

const selectChat = `
	SELECT c.id, c.author_id::text, u.email, c.source, c.external_key, c.title, c.parent_chat_id,
	       c.vessel, c.status, c.completed_at,
	       c.visibility, c.created_at, c.last_message_at, c.unlisted,
	       c.preview::text AS preview, c.taint
	FROM chats c JOIN users u ON u.id = c.author_id
	WHERE `

// ChatByRouteID resolves a chat by id, dashboard external_key, or vessel name (un-gated).
func (s *Store) ChatByRouteID(ctx context.Context, routeID string) (ChatRecord, bool, error) {
	routeID = strings.TrimSpace(routeID)
	if routeID == "" {
		return ChatRecord{}, false, nil
	}
	if cid, ok := ids.ParseChat(routeID); ok {
		return scanChatRecord(s.db.Pool.QueryRow(ctx, selectChat+"c.id = $1", cid))
	}
	rec, found, err := scanChatRecord(s.db.Pool.QueryRow(ctx, selectChat+"c.source = $1 AND c.external_key = $2", SourceDashboard, routeID))
	if err != nil || found {
		return rec, found, err
	}
	return scanChatRecord(s.db.Pool.QueryRow(ctx, selectChat+"c.vessel = $1 ORDER BY c.created_at, c.id LIMIT 1", routeID))
}

// AccessAncestors yields, nearest first, the same-author parents an unlisted rec inherits shares
// from, ending at the first listed one; each is read only when the caller asks for it.
func (s *Store) AccessAncestors(ctx context.Context, rec ChatRecord) iter.Seq2[ChatRecord, error] {
	return func(yield func(ChatRecord, error) bool) {
		cur := rec
		for depth := 0; depth < 16 && cur.Unlisted && cur.ParentChatID != ""; depth++ {
			parent, ok, err := s.ChatByRouteID(ctx, cur.ParentChatID)
			if err != nil {
				yield(ChatRecord{}, err)
				return
			}
			if !ok || parent.AuthorID != rec.AuthorID || !yield(parent, nil) {
				return
			}
			cur = parent
		}
	}
}

// ListedAccessAncestor is the listed chat whose shares an unlisted rec inherits: the last of
// AccessAncestors when it is listed; found is false when rec is listed or the walk ends unlisted.
func (s *Store) ListedAccessAncestor(ctx context.Context, rec ChatRecord) (ancestor ChatRecord, found bool, err error) {
	for parent, err := range s.AccessAncestors(ctx, rec) {
		if err != nil {
			return ChatRecord{}, false, err
		}
		if !parent.Unlisted {
			return parent, true, nil
		}
	}
	return ChatRecord{}, false, nil
}

// ShareTarget is the chat whose share rows and visibility govern rec: its listed access ancestor,
// else rec itself. Shares and visibility written there cascade down to rec.
func (s *Store) ShareTarget(ctx context.Context, rec ChatRecord) (ChatRecord, error) {
	ancestor, found, err := s.ListedAccessAncestor(ctx, rec)
	if err != nil || !found {
		return rec, err
	}
	return ancestor, nil
}

// resolveOwnedShareTarget is resolveOwnedChat's chat, moved to its ShareTarget.
func (s *Store) resolveOwnedShareTarget(ctx context.Context, routeID, ownerID string) (ChatRecord, bool, error) {
	rec, ok, err := s.resolveOwnedChat(ctx, routeID, ownerID)
	if err != nil || !ok {
		return ChatRecord{}, false, err
	}
	target, err := s.ShareTarget(ctx, rec)
	if err != nil {
		return ChatRecord{}, false, err
	}
	return target, true, nil
}

// ChatsOnVessel are the active chats whose sessions vessel hosts, oldest first.
func (s *Store) ChatsOnVessel(ctx context.Context, vessel string) ([]ChatRecord, error) {
	rows, err := s.db.Pool.Query(ctx, selectChat+"c.vessel = $1 AND c.status = 'active' ORDER BY c.created_at, c.id", vessel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRecord
	for rows.Next() {
		rec, _, err := scanChatRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) ChatIDsOnVessel(ctx context.Context, vessel string) ([]string, error) {
	return s.q.ListChatIDsOnVessel(ctx, &vessel)
}

func (s *Store) ChatBySourceKey(ctx context.Context, source, externalKey string) (ChatRecord, bool, error) {
	return scanChatRecord(s.db.Pool.QueryRow(ctx, selectChat+"c.source = $1 AND c.external_key = $2", source, externalKey))
}

func scanChatRecord(row pgx.Row) (ChatRecord, bool, error) {
	var (
		id, authorID, email    string
		source                 string
		parent                 *string
		externalKey, title     *string
		hostVessel             *string
		status                 string
		completedAt            pgtype.Timestamptz
		visibility             string
		createdAt, lastMessage pgtype.Timestamptz
		unlisted               bool
		preview                string
		taint                  *string
	)
	err := row.Scan(&id, &authorID, &email, &source, &externalKey, &title, &parent, &hostVessel, &status, &completedAt,
		&visibility, &createdAt, &lastMessage, &unlisted, &preview, &taint)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRecord{}, false, nil
	}
	if err != nil {
		return ChatRecord{}, false, err
	}
	return ChatRecord{
		ID:            id,
		AuthorID:      authorID,
		AuthorEmail:   email,
		Source:        source,
		ExternalKey:   strVal(externalKey),
		Title:         strVal(title),
		Preview:       preview,
		ParentChatID:  strVal(parent),
		Vessel:        strVal(hostVessel),
		Completed:     completedAt.Valid,
		Archived:      status == StatusArchived,
		Visibility:    visibility,
		CreatedAt:     createdAt.Time,
		LastMessageAt: lastMessage.Time,
		Unlisted:      unlisted,
		Taint:         strVal(taint),
	}, true, nil
}

// DashboardChatVessels returns the subset of names with an active primary dashboard chat.
func (s *Store) DashboardChatVessels(ctx context.Context, names []string) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	keys, err := s.q.ListDashboardChatVessels(ctx, sqlc.ListDashboardChatVesselsParams{
		Source: SourceDashboard, Status: StatusActive, Names: names,
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		if v := strVal(k); v != "" {
			out[v] = true
		}
	}
	return out, nil
}

// Messages returns a chat's full chronological transcript (un-gated); malformed ids return nil.
func (s *Store) Messages(ctx context.Context, chatID string) ([]Msg, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, nil
	}
	rows, err := s.q.ListMessages(ctx, cid)
	if err != nil {
		return nil, err
	}
	out := make([]Msg, len(rows))
	for i, r := range rows {
		out[i] = buildMsg(r.Role, r.Content, r.Seq, r.CreatedAt.Time, r.AuthorEmail, r.AuthorName, r.TranscriptUuid)
		out[i].AuthorID = db.FormatUUID(r.AuthorID)
	}
	return out, nil
}

func (s *Store) ContextBaseline(ctx context.Context, chatID string) (tokens int64, ok bool, err error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return 0, false, nil
	}
	content, err := s.q.ContextBaselineUsage(ctx, sqlc.ContextBaselineUsageParams{ChatID: cid, CompactionPrefix: CompactionNotePrefix})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	u := decodeMsg(content).Usage
	if u == nil {
		return 0, false, nil
	}
	return u.Input + u.CacheRead + u.CacheCreation, true, nil
}

// MessagePage returns up to limit chronological messages older than before (0 = tail) and whether more exist.
func (s *Store) MessagePage(ctx context.Context, chatID string, before int64, limit int32) (msgs []Msg, more bool, err error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, false, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if before < 0 {
		before = 0
	}
	rows, err := s.q.ListMessagePage(ctx, sqlc.ListMessagePageParams{ChatID: cid, Before: before, PageSize: limit + 1})
	if err != nil {
		return nil, false, err
	}
	more = int32(len(rows)) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]Msg, len(rows))
	for i, r := range rows {
		out[len(rows)-1-i] = buildMsg(r.Role, r.Content, r.Seq, r.CreatedAt.Time, r.AuthorEmail, r.AuthorName, r.TranscriptUuid)
		out[len(rows)-1-i].AuthorID = db.FormatUUID(r.AuthorID)
	}
	return out, more, nil
}

// MessagesAfter returns up to limit chronological messages with a seq above after; malformed ids return nil.
func (s *Store) MessagesAfter(ctx context.Context, chatID string, after int64, limit int32) ([]Msg, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, nil
	}
	rows, err := s.q.ListMessagesAfter(ctx, sqlc.ListMessagesAfterParams{ChatID: cid, After: max(after, 0), PageSize: max(limit, 1)})
	if err != nil {
		return nil, err
	}
	out := make([]Msg, len(rows))
	for i, r := range rows {
		out[i] = buildMsg(r.Role, r.Content, r.Seq, r.CreatedAt.Time, r.AuthorEmail, r.AuthorName, r.TranscriptUuid)
		out[i].AuthorID = db.FormatUUID(r.AuthorID)
	}
	return out, nil
}

// ArchiveChatTreeForOwner archives chatID and its same-author active descendants atomically, returning their hosts.
func (s *Store) ArchiveChatTreeForOwner(ctx context.Context, chatID, ownerID string) (hosts []ChatHost, ok bool, err error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, false, nil
	}
	u, found, err := s.userByID(ctx, ownerID)
	if err != nil || !found {
		return nil, false, err
	}
	root, err := s.q.GetChatByID(ctx, cid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || root.AuthorID != u.ID {
		return nil, false, err
	}
	descendants, err := s.q.ListChatDescendants(ctx, sqlc.ListChatDescendantsParams{ParentChatID: &cid, AuthorID: u.ID})
	if err != nil {
		return nil, false, err
	}

	err = pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)
		if err := qtx.SetChatStatus(ctx, sqlc.SetChatStatusParams{ID: cid, Status: StatusArchived}); err != nil {
			return err
		}
		hosts = append(hosts, ChatHost{Source: root.Source, ExternalKey: strVal(root.ExternalKey), Vessel: strVal(root.Vessel)})
		for _, d := range descendants {
			if d.Status != StatusActive {
				continue
			}
			if err := qtx.SetChatStatus(ctx, sqlc.SetChatStatusParams{ID: d.ID, Status: StatusArchived}); err != nil {
				return err
			}
			hosts = append(hosts, ChatHost{Source: d.Source, ExternalKey: strVal(d.ExternalKey), Vessel: strVal(d.Vessel)})
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return hosts, true, nil
}

// ShareChatWith shares routeID and its same-author subtree with targetID (author-only).
func (s *Store) ShareChatWith(ctx context.Context, routeID, ownerID, targetID, role string) (ok bool, err error) {
	rec, ok, err := s.resolveOwnedShareTarget(ctx, routeID, ownerID)
	if err != nil || !ok {
		return false, err
	}
	if strings.TrimSpace(targetID) == strings.TrimSpace(ownerID) {
		return true, nil
	}
	sharer, found, err := s.userByID(ctx, ownerID)
	if err != nil || !found {
		return false, err
	}
	target, found, err := s.userByID(ctx, targetID)
	if err != nil || !found {
		return false, err
	}
	if err := s.withTx(ctx, func(q *sqlc.Queries) error {
		if role != ShareCollaborator {
			if err := q.MarkSharedTreeVessels(ctx, rec.ID); err != nil {
				return err
			}
		}
		if err := q.UpsertChatShareTree(ctx, sqlc.UpsertChatShareTreeParams{
			ChatID: rec.ID, SharedWithID: target.ID, SharedByID: sharer.ID, Role: role,
		}); err != nil {
			return err
		}
		if role == ShareCollaborator {
			return q.MarkSharedTreeVessels(ctx, rec.ID)
		}
		return nil
	}); err != nil {
		return false, err
	}
	return true, nil
}

// DescendantVessels returns distinct vessel names hosting same-author chats below vesselName.
func (s *Store) DescendantVessels(ctx context.Context, vesselName string) ([]string, error) {
	key := strings.TrimSpace(vesselName)
	if key == "" {
		return nil, nil
	}
	root, err := s.q.GetChatBySourceKey(ctx, sqlc.GetChatBySourceKeyParams{Source: SourceDashboard, ExternalKey: &key})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.listVesselsBelow(ctx, root.ID, root.AuthorID, key)
}

// ChildVessels lists the vessels, other than rec's own, hosting same-author chats below rec, archived
// ones included: the ones a share of rec reaches too.
func (s *Store) ChildVessels(ctx context.Context, rec ChatRecord) ([]string, error) {
	cid, err := parseChatID(rec.ID)
	if err != nil {
		return nil, ErrBadChatID
	}
	aid, err := db.ParseUUID(rec.AuthorID)
	if err != nil {
		return nil, err
	}
	return s.listVesselsBelow(ctx, cid, aid, rec.Vessel)
}

func (s *Store) listVesselsBelow(ctx context.Context, chatID string, authorID pgtype.UUID, ownVessel string) ([]string, error) {
	rows, err := s.q.ListChatDescendants(ctx, sqlc.ListChatDescendantsParams{ParentChatID: &chatID, AuthorID: authorID})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if v := strVal(r.Vessel); v != "" && v != ownVessel && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, nil
}

// ReassignChatByVessel transfers vesselName's primary dashboard chat to newOwnerID.
func (s *Store) ReassignChatByVessel(ctx context.Context, vesselName, newOwnerID string) (moved bool, err error) {
	key := strings.TrimSpace(vesselName)
	if key == "" {
		return false, nil
	}
	owner, found, err := s.userByID(ctx, newOwnerID)
	if err != nil || !found {
		return false, err
	}
	err = s.withTx(ctx, func(q *sqlc.Queries) error {
		chat, err := q.LockChatAuthorBySourceKey(ctx, sqlc.LockChatAuthorBySourceKeyParams{Source: SourceDashboard, ExternalKey: &key})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || chat.AuthorID == owner.ID {
			return err
		}
		n, err := q.ReassignChatByVessel(ctx, sqlc.ReassignChatByVesselParams{ExternalKey: &key, AuthorID: owner.ID})
		if err != nil || n == 0 {
			return err
		}
		moved = true
		return q.ShareChatWithPreviousAuthor(ctx, sqlc.ShareChatWithPreviousAuthorParams{
			ChatID: chat.ID, PreviousAuthorID: chat.AuthorID, NewAuthorID: owner.ID,
		})
	})
	return moved && err == nil, err
}

func (s *Store) UnshareChatWith(ctx context.Context, routeID, ownerID, targetID string) (ok, removed bool, err error) {
	rec, ok, err := s.resolveOwnedShareTarget(ctx, routeID, ownerID)
	if err != nil || !ok {
		return false, false, err
	}
	u, found, err := s.userByID(ctx, targetID)
	if err != nil {
		return false, false, err
	}
	if !found {
		return true, false, nil
	}
	removed, err = s.removeShareTree(ctx, rec.ID, u.ID)
	return true, removed, err
}

// removeShareTree drops userID's share of chatID and of every same-author chat below it.
func (s *Store) removeShareTree(ctx context.Context, chatID string, userID pgtype.UUID) (bool, error) {
	var n int64
	err := s.withTx(ctx, func(q *sqlc.Queries) error {
		if err := q.MarkSharedTreeVessels(ctx, chatID); err != nil {
			return err
		}
		var derr error
		n, derr = q.DeleteChatShareTree(ctx, sqlc.DeleteChatShareTreeParams{ChatID: chatID, SharedWithID: userID})
		return derr
	})
	return n > 0, err
}

func (s *Store) RemoveChatShareForRecipient(ctx context.Context, routeID, recipientID string) (bool, error) {
	rec, found, err := s.ChatByRouteID(ctx, routeID)
	if err != nil || !found {
		return false, err
	}
	return s.removeShare(ctx, rec.ID, recipientID)
}

func (s *Store) removeShare(ctx context.Context, chatID, userID string) (bool, error) {
	u, found, err := s.userByID(ctx, userID)
	if err != nil || !found {
		return false, err
	}
	var n int64
	err = s.withTx(ctx, func(q *sqlc.Queries) error {
		if err := q.MarkSharedTreeVessels(ctx, chatID); err != nil {
			return err
		}
		var derr error
		n, derr = q.DeleteChatShare(ctx, sqlc.DeleteChatShareParams{ChatID: chatID, SharedWithID: u.ID})
		return derr
	})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ListShareRecipients lists who chatID is shared with, as the Share dialog shows them.
func (s *Store) ListShareRecipients(ctx context.Context, chatID string) ([]ShareRecipient, error) {
	rows, err := s.q.ListChatShareRecipients(ctx, chatID)
	if err != nil {
		return nil, err
	}
	out := make([]ShareRecipient, 0, len(rows))
	for _, r := range rows {
		out = append(out, ShareRecipient{
			UserSummary: UserSummary{ID: r.UserID, Email: r.Email, Name: r.DisplayName},
			Role:        r.Role,
			Via:         r.Via,
			SharedBy:    UserSummary{ID: r.SharedByID, Email: r.SharedByEmail, Name: r.SharedByName},
			SharedAt:    r.SharedAt.Time,
		})
	}
	return out, nil
}

func (s *Store) SetChatVisibility(ctx context.Context, chatID, visibility string) error {
	cid, err := parseChatID(chatID)
	if err != nil {
		return ErrBadChatID
	}
	return s.withTx(ctx, func(q *sqlc.Queries) error {
		if _, err := q.SetChatVisibility(ctx, sqlc.SetChatVisibilityParams{ID: cid, Visibility: visibility}); err != nil {
			return err
		}
		if visibility != VisibilityPrivate {
			return nil
		}
		return q.DeleteSelfChatShares(ctx, cid)
	})
}

// AddChatToOwnList adds a viewer self-share on routeID for callerID, only while the chat still has
// seenVisibility: the visibility its access check saw.
func (s *Store) AddChatToOwnList(ctx context.Context, routeID, seenVisibility, callerID string) (ok bool, err error) {
	rec, found, err := s.ChatByRouteID(ctx, routeID)
	if err != nil || !found {
		return false, err
	}
	if rec.AuthorID == callerID {
		return true, nil
	}
	caller, known, err := s.userByID(ctx, callerID)
	if err != nil || !known {
		return false, err
	}
	if err := s.q.InsertSelfChatShare(ctx, sqlc.InsertSelfChatShareParams{ChatID: rec.ID, UserID: caller.ID, SeenVisibility: seenVisibility}); err != nil {
		return false, err
	}
	return true, nil
}

// ChatRecordInUserList reports whether rec sits in userID's sidebar feed.
func (s *Store) ChatRecordInUserList(ctx context.Context, rec ChatRecord, userID string) (bool, error) {
	if rec.AuthorID == userID {
		return true, nil
	}
	cid, err := parseChatID(rec.ID)
	if err != nil {
		return false, nil
	}
	u, found, err := s.userByID(ctx, userID)
	if err != nil || !found {
		return false, err
	}
	return s.q.ChatShareExists(ctx, sqlc.ChatShareExistsParams{ChatID: cid, SharedWithID: u.ID})
}

// RemoveChatFromOwnList drops callerID's share of routeID and of the author's chats below it, which would
// otherwise surface as top-level rows; isAuthor is true for the chat's owner.
func (s *Store) RemoveChatFromOwnList(ctx context.Context, routeID, callerID string) (found, isAuthor bool, err error) {
	rec, ok, err := s.ChatByRouteID(ctx, routeID)
	if err != nil || !ok {
		return false, false, err
	}
	if rec.AuthorID == callerID {
		return true, true, nil
	}
	caller, known, err := s.userByID(ctx, callerID)
	if err != nil || !known {
		return true, false, err
	}
	_, err = s.removeShareTree(ctx, rec.ID, caller.ID)
	return true, false, err
}

type msgContent struct {
	Text        string     `json:"text"`
	Images      []MsgImage `json:"images,omitempty"`
	Usage       *MsgUsage  `json:"usage,omitempty"`
	Origin      string     `json:"origin,omitempty"`
	Sender      string     `json:"sender,omitempty"`
	SenderEmail string     `json:"senderEmail,omitempty"`
	SenderID    string     `json:"senderId,omitempty"`
	SharedRelay bool       `json:"sharedRelay,omitempty"`
	Action      *MsgAction `json:"action,omitempty"`
}

func decodeMsg(content []byte) msgContent {
	var c msgContent
	if len(content) == 0 || json.Unmarshal(content, &c) != nil {
		return msgContent{}
	}
	return c
}

func strVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nullStr(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func optionalUUID(s string) pgtype.UUID {
	if strings.TrimSpace(s) == "" {
		return pgtype.UUID{}
	}
	u, err := db.ParseUUID(s)
	if err != nil {
		return pgtype.UUID{}
	}
	return u
}

func parseChatID(id string) (string, error) {
	if s, ok := ids.ParseChat(id); ok {
		return s, nil
	}
	return "", fmt.Errorf("%w: %q", ErrBadChatID, id)
}

// ClaimChatVessel CAS-updates chatID's vessel from old to vessel and returns the winning vessel.
func (s *Store) ClaimChatVessel(ctx context.Context, chatID, old, vessel string) (string, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return "", err
	}
	got, err := s.q.ClaimChatVessel(ctx, sqlc.ClaimChatVesselParams{Vessel: vessel, ID: cid, Old: nullStr(old)})
	if errors.Is(err, pgx.ErrNoRows) {
		c, err := s.q.GetChatByID(ctx, cid)
		if err != nil {
			return "", err
		}
		return strVal(c.Vessel), nil
	}
	if err != nil {
		return "", err
	}
	return strVal(got), nil
}

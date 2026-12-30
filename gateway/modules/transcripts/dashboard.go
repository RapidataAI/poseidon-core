package transcripts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type dashboardAPI struct {
	store   Store
	chats   moduleapi.ChatAuthors
	cluster moduleapi.Cluster
	spawner moduleapi.Spawner
	agents  moduleapi.AgentPoint
	authz   moduleapi.Authz
}

// SnapshotInfo is a chat's archived conversation as the dashboard shows it.
type SnapshotInfo struct {
	UpdatedAt time.Time `json:"updatedAt"`
	Size      int64     `json:"size"`
	Harness   string    `json:"harness"`
}

// StatusResponse is GET /api/transcripts/chats/{chat}. Restorable needs a snapshot that resumes or forks, or else
// a recorded message (FromMessages); its author also waits (Pending) for its vessel to go or its session's deletion.
type StatusResponse struct {
	Snapshot     *SnapshotInfo `json:"snapshot"`
	Agent        *ChatAgent    `json:"agent,omitempty"`
	Restorable   bool          `json:"restorable"`
	Pending      bool          `json:"pending"`
	FromMessages bool          `json:"fromMessages,omitempty"`
}

// salvage is what a restore of the chat would start, beside the status it reports.
type salvage struct {
	StatusResponse
	agent agentRecord
	// recorded is an agent read from its record, not only the snapshot's harness.
	recorded, resumable, forkable, whole, fromMessages bool
}

const (
	notRestorable = "this chat can't be restored: it holds no message to salvage it from"
	stillThere    = "this chat's vessel is still there, so there is nothing to restore; " +
		"if it is shutting down, try again in a minute"
)

// RestoreResponse is POST /api/transcripts/chats/{chat}/restore: the new vessel and its chat.
type RestoreResponse struct {
	Vessel string `json:"vessel"`
	ChatID string `json:"chatId"`
}

// history opens the new chat on the old one's messages, then a note whose bold title links back.
func history(chat moduleapi.ChatInfo, fork, fromMessages bool) *moduleapi.SpawnHistory {
	title := strings.Map(func(r rune) rune {
		if strings.ContainsRune("*`[]\n", r) {
			return -1
		}
		return r
	}, chat.Title)
	if strings.TrimSpace(title) == "" {
		title = "the original chat"
	}
	verb := "Restored"
	if fork {
		verb = "Forked"
	}
	note := verb + " from **" + title + "**. The agent remembers this conversation; its workspace starts empty."
	if fromMessages {
		note = verb + " from **" + title + "**. Its agent's own record was lost. " + readMessagesNote
	}
	return &moduleapi.SpawnHistory{FromChatID: chat.ID, Note: note,
		Action: moduleapi.ChatAction{Kind: actionRestored, URL: "/chat/" + chat.ID, Label: "Open the original chat"}}
}

func authored(viewer moduleapi.Viewer, chat moduleapi.ChatInfo) bool {
	return viewer.UserID != "" && viewer.UserID == chat.AuthorID
}

// chat resolves {chat} for anyone who may open it, viewers included, writing the refusal itself.
// A restore runs on the viewer's own account, so reading the chat is all it needs.
func (d *dashboardAPI) chat(w http.ResponseWriter, r *http.Request) (moduleapi.ChatInfo, moduleapi.Viewer, bool) {
	viewer, _ := moduleapi.ViewerFromContext(r.Context())
	chat, err := d.chats.Chat(r.Context(), r.PathValue("chat"))
	switch {
	case errors.Is(err, moduleapi.ErrNoChat):
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "no such chat")
	case err != nil:
		slog.ErrorContext(r.Context(), "transcripts: read the chat", "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the chat")
	case chat.Vessel == "":
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "no session hosts this chat")
	default:
		ok, err := d.chats.CanOpen(r.Context(), viewer.UserID, chat.ID)
		switch {
		case err != nil:
			slog.ErrorContext(r.Context(), "transcripts: check access", "chat", chat.ID, "err", err)
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to check access")
		case !ok:
			moduleapi.WriteError(w, http.StatusForbidden, "forbidden", "you don't have access to this chat")
		default:
			return chat, viewer, true
		}
	}
	return chat, viewer, false
}

// state reads the chat's snapshot and agent, and whether its vessel still exists. A harness with ChatFiles takes
// one chat out of any snapshot; another forks only a vessel's single chat, whose snapshot then goes whole. A chat
// no snapshot restores falls back to its recorded messages.
func (d *dashboardAPI) state(ctx context.Context, viewer moduleapi.Viewer, chat moduleapi.ChatInfo) (salvage, error) {
	obj, err := d.store.Attrs(ctx, snapshotKey(chat.Vessel))
	snapped := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return salvage{}, err
	}
	_, live, err := d.cluster.Vessel(ctx, chat.Vessel)
	if err != nil {
		return salvage{}, err
	}
	rec, recorded, err := readAgent(ctx, d.store, chat.Vessel)
	if err != nil {
		return salvage{}, err
	}
	if !recorded {
		rec = agentRecord{Harness: snapshotHarness(obj)}
	}
	s := salvage{agent: rec, recorded: recorded}
	mine := authored(viewer, chat)
	if snapped {
		harness, _ := d.agents.Harness(rec.Harness)
		s.forkable = harness.ChatFiles != nil
		if !s.forkable {
			ids, err := d.chats.VesselChats(ctx, chat.Vessel)
			if err != nil {
				return salvage{}, err
			}
			s.forkable = chat.SessionKey == "" && slices.Equal(ids, []string{chat.ID})
			s.whole = s.forkable
		}
		// Core resumes only its owner's vessel, whose own chat a reassign moves to the new owner with it.
		owner := chat.SessionKey == "" || viewer.UserID == obj.Metadata[metaOwner]
		s.resumable = mine && !chat.Archived && owner
	}
	if !s.forkable && !s.resumable {
		if s.fromMessages, err = hasMessages(ctx, d.chats, chat.ID); err != nil {
			return salvage{}, err
		}
	}
	can := s.forkable || s.resumable || s.fromMessages
	// Deleting a chat beside others ends only its session, so its vessel may stay up for good.
	ended := chat.Archived && chat.SessionKey != ""
	waits := live && mine && !ended
	s.StatusResponse = StatusResponse{
		Restorable:   !waits && can,
		Pending:      waits && can,
		FromMessages: s.fromMessages,
	}
	if snapped || recorded {
		agent := rec.forChat(chat.SessionKey)
		s.Agent = &agent
	}
	if snapped {
		s.Snapshot = &SnapshotInfo{UpdatedAt: obj.Updated, Size: obj.Size, Harness: rec.Harness}
	}
	return s, nil
}

func (d *dashboardAPI) status(w http.ResponseWriter, r *http.Request) {
	chat, viewer, ok := d.chat(w, r)
	if !ok {
		return
	}
	st, err := d.state(r.Context(), viewer, chat)
	if err != nil {
		slog.ErrorContext(r.Context(), "transcripts: read the snapshot", "vessel", chat.Vessel, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the snapshot")
		return
	}
	moduleapi.WriteJSON(w, st.StatusResponse)
}

// restore brings the author's own gone vessel back under its name, every chat in place; anyone else,
// or a vessel core won't resume, gets a new vessel resuming a fork of the chat. No workspace returns.
func (d *dashboardAPI) restore(w http.ResponseWriter, r *http.Request) {
	chat, viewer, ok := d.chat(w, r)
	if !ok {
		return
	}
	if d.authz == nil || !d.authz.Can(r.Context(), viewer.UserID, moduleapi.CapSpawnVessel) {
		moduleapi.WriteError(w, http.StatusForbidden, "forbidden", "your account is not permitted to start a session")
		return
	}
	st, err := d.state(r.Context(), viewer, chat)
	switch {
	case err != nil:
		slog.ErrorContext(r.Context(), "transcripts: read the snapshot", "vessel", chat.Vessel, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the snapshot")
		return
	case st.Pending:
		moduleapi.WriteError(w, http.StatusConflict, "not_restorable", stillThere)
		return
	case !st.Restorable:
		moduleapi.WriteError(w, http.StatusConflict, "not_restorable", notRestorable)
		return
	}
	if st.resumable {
		req := moduleapi.SpawnRequest{OwnerID: viewer.UserID, Resume: chat.Vessel}
		if st.recorded {
			// Each chat's own switch comes back at the vessel's first restore download (seedOverrides).
			req.Harness, req.Provider, req.Model, req.Effort, req.AgentMode =
				st.agent.Harness, st.agent.provider(d.agents), st.agent.Model, st.agent.Effort, st.agent.AgentMode
		} else {
			req.ResumeHarness = st.agent.Harness
		}
		_, err := d.spawner.Spawn(r.Context(), req, nil)
		if se, ok := errors.AsType[*moduleapi.SpawnError](err); !ok || se.Code != moduleapi.CodeNotResumable {
			if err != nil {
				if !moduleapi.WriteSpawnError(w, err) {
					slog.ErrorContext(r.Context(), "transcripts: resume the vessel", "vessel", chat.Vessel, "err", err)
					moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to resume the vessel")
				}
				return
			}
			slog.InfoContext(r.Context(), "transcripts: vessel resumed", "vessel", chat.Vessel)
			moduleapi.WriteJSONStatus(w, http.StatusCreated, RestoreResponse{Vessel: chat.Vessel, ChatID: chat.ID})
			return
		}
	}
	if !st.forkable && !st.fromMessages {
		// A resume core refused leaves the messages, which state did not ask for beside a resumable snapshot.
		st.fromMessages, err = hasMessages(r.Context(), d.chats, chat.ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "transcripts: read the chat's messages", "chat", chat.ID, "err", err)
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the chat's messages")
			return
		}
		if !st.fromMessages {
			moduleapi.WriteError(w, http.StatusConflict, "not_restorable", notRestorable)
			return
		}
	}
	mark, err := json.Marshal(restoreMark{SourceVessel: chat.Vessel, SessionKey: chat.SessionKey, Whole: st.whole,
		ChatID: chat.ID, Messages: !st.forkable})
	if err != nil {
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	title := chat.Title
	if !authored(viewer, chat) {
		title = "Fork: " + title
	}
	agent := st.agent.forChat(chat.SessionKey)
	spawned, err := d.spawner.Spawn(r.Context(), moduleapi.SpawnRequest{
		OwnerID: viewer.UserID, Title: title, Harness: agent.Harness, Model: agent.Model,
		Effort: agent.Effort, Provider: st.agent.provider(d.agents),
		Chat: &moduleapi.SpawnChat{Required: true, History: history(chat, !authored(viewer, chat), !st.forkable)},
	}, func(ctx context.Context, _ pgx.Tx, s moduleapi.Spawned) error {
		_, err := d.store.Put(ctx, restoreKey(s.VesselName), bytes.NewReader(mark), nil)
		return err
	})
	if err != nil {
		if !moduleapi.WriteSpawnError(w, err) {
			slog.ErrorContext(r.Context(), "transcripts: start the restore", "vessel", chat.Vessel, "err", err)
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to start the restored chat")
		}
		return
	}
	slog.InfoContext(r.Context(), "transcripts: chat restored", "from", chat.Vessel, "to", spawned.VesselName)
	moduleapi.WriteJSONStatus(w, http.StatusCreated, RestoreResponse{Vessel: spawned.VesselName, ChatID: spawned.ChatID})
}

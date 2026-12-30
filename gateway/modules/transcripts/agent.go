package transcripts

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// maxSnapshotBytes caps one upload; a larger body is refused before it is read.
const maxSnapshotBytes = 256 << 20

// RestoreSessionHeader names the source chat's session key on a restore download.
const RestoreSessionHeader = "X-Poseidon-Restore-Session-Key"

// RestoreScopeHeader is RestoreScopeVessel on a download of a whole snapshot, the caller's own or a one-chat
// vessel's it forks, which it puts back in place; a download without it is one chat to fork.
// RestoreScopeMessages is a text body instead: the agent's first prompt, built from the chat's recorded messages.
const (
	RestoreScopeHeader   = "X-Poseidon-Restore-Scope"
	RestoreScopeVessel   = "vessel"
	RestoreScopeMessages = "messages"
)

const (
	metaOwner   = "poseidon-owner"
	metaHarness = "poseidon-harness"
)

// restoreMark is what a restored vessel unpacks: the session of a vessel that is gone, or with Whole its
// entire snapshot, which a harness that cannot fork one chat forks, from a vessel hosting just that chat.
type restoreMark struct {
	SourceVessel string `json:"sourceVessel"`
	SessionKey   string `json:"sessionKey"`
	Whole        bool   `json:"whole,omitempty"`
	// ChatID is the forked chat, which a Whole fork's source must still host alone when it is downloaded.
	ChatID string `json:"chatId,omitempty"`
	// Messages restores ChatID from its recorded messages alone, where no snapshot holds its conversation.
	Messages bool `json:"messages,omitempty"`
	// late is a fall back to Messages the spawn did not expect, so the chat's note still promises the whole memory.
	late bool
}

type agentAPI struct {
	store   Store
	cluster moduleapi.Cluster
	chats   moduleapi.ChatAuthors
	agents  moduleapi.AgentPoint
	notes   moduleapi.ChatPoint
}

// callerVessel is the authenticated vessel; every key below derives from it, so a vessel reads
// and writes only what is its own.
func callerVessel(w http.ResponseWriter, r *http.Request) (moduleapi.Viewer, bool) {
	v, ok := moduleapi.ViewerFromContext(r.Context())
	if !ok || v.Vessel == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "a vessel token is required")
		return v, false
	}
	return v, true
}

// put replaces the calling vessel's snapshot with the request body, a tar.gz of its transcript dirs.
func (a *agentAPI) put(w http.ResponseWriter, r *http.Request) {
	caller, ok := callerVessel(w, r)
	if !ok {
		return
	}
	if r.ContentLength > maxSnapshotBytes {
		moduleapi.WriteError(w, http.StatusRequestEntityTooLarge, "too_large", "the snapshot exceeds 256 MiB")
		return
	}
	harness, err := vesselspec.ParseHarness(r.URL.Query().Get("harness"))
	if err != nil {
		moduleapi.WriteError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	n, err := a.store.Put(r.Context(), snapshotKey(caller.Vessel), http.MaxBytesReader(w, r.Body, maxSnapshotBytes),
		map[string]string{metaOwner: caller.VesselOwnerID, metaHarness: string(harness)})
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		moduleapi.WriteError(w, http.StatusRequestEntityTooLarge, "too_large", "the snapshot exceeds 256 MiB")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "transcripts: store the snapshot", "vessel", caller.Vessel, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to store the snapshot")
		return
	}
	if err := saveAgent(r.Context(), a.store, a.cluster, caller.Vessel); err != nil {
		slog.WarnContext(r.Context(), "transcripts: record the agent", "vessel", caller.Vessel, "err", err)
	}
	slog.InfoContext(r.Context(), "transcripts: snapshot stored", "vessel", caller.Vessel, "bytes", n)
	w.WriteHeader(http.StatusNoContent)
}

// restore streams what the calling vessel unpacks on its first boot: its own snapshot whole, or else the
// chat it was started to restore, cut down to that chat unless its mark is Whole; 204 when there is neither.
// A chat whose snapshot is gone, or ?from=messages after the vessel failed to unpack it, comes as its messages.
func (a *agentAPI) restore(w http.ResponseWriter, r *http.Request) {
	caller, ok := callerVessel(w, r)
	if !ok {
		return
	}
	src, whole, err := a.restoreSource(r, caller.Vessel)
	own := src.SourceVessel == caller.Vessel
	fromMessages := r.URL.Query().Get("from") == "messages"
	if fromMessages && !own && src.ChatID != "" && !src.Messages {
		src.Messages, src.late = true, true
	}
	switch {
	case err != nil:
		slog.ErrorContext(r.Context(), "transcripts: read the restore", "vessel", caller.Vessel, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the restore")
	case src.Messages:
		a.serveMessages(w, r, caller.Vessel, src.ChatID, src.late)
	case fromMessages && own:
		a.serveOwnMessages(w, r, caller.Vessel)
	case src.SourceVessel == "" || fromMessages:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Content-Type", "application/gzip")
		open := func() (io.ReadCloser, error) { return a.store.Open(r.Context(), snapshotKey(src.SourceVessel)) }
		switch {
		case whole && src.SourceVessel == caller.Vessel:
			if err := seedOverrides(r.Context(), a.store, a.cluster, caller.Vessel); err != nil {
				slog.WarnContext(r.Context(), "transcripts: restore per-chat models", "vessel", caller.Vessel, "err", err)
			}
			w.Header().Set(RestoreScopeHeader, RestoreScopeVessel)
			var readable bool
			if readable, err = copySnapshot(open, w); err == nil && readable {
				a.noteBack(r.Context(), caller.Vessel)
			}
		case whole:
			w.Header().Set(RestoreScopeHeader, RestoreScopeVessel)
			err = filterFork(open, a.agents.TranscriptStores(), w)
		default:
			w.Header().Set(RestoreSessionHeader, src.SessionKey)
			err = filterSnapshot(open, src.SessionKey, a.chatFiles(r.Context(), src.SourceVessel), w)
		}
		if err != nil {
			slog.WarnContext(r.Context(), "transcripts: stream the restore", "vessel", caller.Vessel, "err", err)
		}
		slog.InfoContext(r.Context(), "transcripts: restore served", "vessel", caller.Vessel,
			"from", src.SourceVessel, "whole", whole)
	}
}

// restoreSource prefers the caller's own snapshot: only the same vessel comes back under its name, so a
// first boot that finds it lost its disk or was resumed, and a restore mark names only the chat it forked.
func (a *agentAPI) restoreSource(r *http.Request, vessel string) (restoreMark, bool, error) {
	if _, err := a.store.Attrs(r.Context(), snapshotKey(vessel)); err == nil {
		return restoreMark{SourceVessel: vessel}, true, nil
	} else if !errors.Is(err, ErrNotFound) {
		return restoreMark{}, false, err
	}
	mark, found, err := readMark(r, a.store, vessel)
	if err != nil || !found || mark.Messages {
		return mark, false, err
	}
	// Without the snapshot it names, the chat can still come back from its messages.
	asMessages := restoreMark{SourceVessel: mark.SourceVessel, ChatID: mark.ChatID,
		Messages: mark.ChatID != "", late: true}
	if _, err := a.store.Attrs(r.Context(), snapshotKey(mark.SourceVessel)); errors.Is(err, ErrNotFound) {
		return asMessages, false, nil
	} else if err != nil {
		return restoreMark{}, false, err
	}
	if mark.Whole {
		ids, err := a.chats.VesselChats(r.Context(), mark.SourceVessel)
		if err != nil {
			return restoreMark{}, false, err
		}
		if !slices.Equal(ids, []string{mark.ChatID}) {
			slog.WarnContext(r.Context(), "transcripts: a whole fork's source hosts another chat now",
				"vessel", vessel, "from", mark.SourceVessel)
			return asMessages, false, nil
		}
	}
	return mark, mark.Whole, nil
}

// noteTimeout bounds the notes a restore posts, which outlive the download's request.
const noteTimeout = 30 * time.Second

// noteBack tells every open chat of a vessel that unpacks its own snapshot that it is back; nothing else shows it.
func (a *agentAPI) noteBack(ctx context.Context, vessel string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noteTimeout)
	defer cancel()
	chats, err := a.openChats(ctx, vessel)
	if err != nil {
		slog.WarnContext(ctx, "transcripts: list the restored chats", "vessel", vessel, "err", err)
	}
	for _, c := range chats {
		a.notes.Note(ctx, moduleapi.ChatRef{Vessel: vessel, SessionKey: c.SessionKey}, backNote,
			moduleapi.ChatAction{Kind: actionRestored})
	}
}

// openChats is every chat vessel hosts that is not deleted.
func (a *agentAPI) openChats(ctx context.Context, vessel string) ([]moduleapi.ChatInfo, error) {
	ids, err := a.chats.VesselChats(ctx, vessel)
	if err != nil {
		return nil, err
	}
	var open []moduleapi.ChatInfo
	for _, id := range ids {
		c, err := a.chats.Chat(ctx, id)
		if errors.Is(err, moduleapi.ErrNoChat) {
			continue
		}
		if err != nil {
			return open, err
		}
		if !c.Archived {
			open = append(open, c)
		}
	}
	return open, nil
}

// serveMessages answers with the salvage prompt of chat id, or 204 when it holds no message. late corrects the
// chat's note, which promised the whole memory.
func (a *agentAPI) serveMessages(w http.ResponseWriter, r *http.Request, vessel, chatID string, late bool) {
	turns, err := readMessages(r.Context(), a.chats, chatID)
	if err != nil {
		slog.ErrorContext(r.Context(), "transcripts: read the chat's messages", "vessel", vessel, "chat", chatID, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the chat's messages")
		return
	}
	if len(turns) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	title := ""
	if chat, err := a.chats.Chat(r.Context(), chatID); err == nil {
		title = chat.Title
	}
	if late {
		a.notes.Note(r.Context(), moduleapi.ChatRef{Vessel: vessel}, backFromMessagesNote,
			moduleapi.ChatAction{Kind: actionRestored})
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set(RestoreScopeHeader, RestoreScopeMessages)
	_, _ = io.WriteString(w, salvagePrompt(title, turns, maxSalvageBytes))
	slog.InfoContext(r.Context(), "transcripts: restore served as the chat's messages", "vessel", vessel, "chat", chatID,
		"messages", len(turns))
}

// serveOwnMessages salvages every open chat of a vessel that could not unpack its own snapshot: the vessel's own
// chat as the response, which boots its agent, and each other chat as a prompt queued into its session.
func (a *agentAPI) serveOwnMessages(w http.ResponseWriter, r *http.Request, vessel string) {
	chats, err := a.openChats(r.Context(), vessel)
	if err != nil {
		slog.ErrorContext(r.Context(), "transcripts: list the vessel's chats", "vessel", vessel, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to list the vessel's chats")
		return
	}
	base := ""
	var others []moduleapi.ChatInfo
	for _, c := range chats {
		if c.SessionKey == "" {
			base = c.ID
		} else {
			others = append(others, c)
		}
	}
	for _, c := range others {
		turns, err := readMessages(r.Context(), a.chats, c.ID)
		if err == nil && len(turns) > 0 {
			// They all wait in the one Vessel object, so they share a prompt's budget.
			prompt := salvagePrompt(c.Title, turns, max(maxSalvageBytes/len(others), minSalvageBytes))
			err = a.notes.Inject(r.Context(), moduleapi.ChatRef{Vessel: vessel, SessionKey: c.SessionKey}, salvageRelay, prompt,
				moduleapi.ShowNote(backFromMessagesNote, moduleapi.ChatAction{Kind: actionRestored}))
		}
		if err != nil {
			slog.WarnContext(r.Context(), "transcripts: salvage a chat from its messages", "vessel", vessel,
				"chat", c.ID, "err", err)
		}
	}
	if base == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	a.serveMessages(w, r, vessel, base, true)
}

// copySnapshot streams the snapshot as it is stored; readable is whether it unpacks to its end.
func copySnapshot(open func() (io.ReadCloser, error), w io.Writer) (readable bool, err error) {
	rc, err := open()
	if err != nil {
		return false, err
	}
	defer func() { _ = rc.Close() }()
	tee := io.TeeReader(rc, w)
	readable = unpacks(tee)
	_, err = io.Copy(io.Discard, tee)
	return readable, err
}

func unpacks(r io.Reader) bool {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return false
	}
	tr := tar.NewReader(gz)
	for {
		if _, err := tr.Next(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return false
		}
	}
	_, err = io.Copy(io.Discard, gz)
	return err == nil
}

func readMark(r *http.Request, store Store, vessel string) (restoreMark, bool, error) {
	rc, err := openIfExists(r.Context(), store, restoreKey(vessel))
	if errors.Is(err, ErrNotFound) {
		return restoreMark{}, false, nil
	}
	if err != nil {
		return restoreMark{}, false, err
	}
	defer func() { _ = rc.Close() }()
	var m restoreMark
	if err := json.NewDecoder(io.LimitReader(rc, 4096)).Decode(&m); err != nil {
		return restoreMark{}, false, err
	}
	return m, m.SourceVessel != "", nil
}

// chatFiles is what the harness the source vessel ran keeps of one of its chats; nil keeps only its pane entry.
func (a *agentAPI) chatFiles(ctx context.Context, vessel string) func(sessionKey, transcript string) func(string) bool {
	rec, recorded, err := readAgent(ctx, a.store, vessel)
	if err == nil && !recorded {
		var obj Object
		if obj, err = a.store.Attrs(ctx, snapshotKey(vessel)); err == nil {
			rec.Harness = snapshotHarness(obj)
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "transcripts: read the forked vessel's agent", "vessel", vessel, "err", err)
		return nil
	}
	h, _ := a.agents.Harness(rec.Harness)
	return h.ChatFiles
}

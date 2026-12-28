package moduletest

import (
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ChatNote is a note a module posted through Chats().Note or with an Inject.
type ChatNote struct {
	To     moduleapi.ChatRef
	Text   string
	Action moduleapi.ChatAction
}

// Injection is a prompt a module queued through Chats().Inject; Turns are what its Said showed
// (a ShowNote lands in ChatNotes).
type Injection struct {
	To     moduleapi.ChatRef
	Relay  string
	Prompt string
	Turns  []moduleapi.Turn
}

// Chats implements moduleapi.Host: it records kinds, relays, notes and injected prompts, and
// panics where the gateway refuses (a taken kind, an unclaimed note kind, a relay twice).
func (h *Host) Chats() moduleapi.ChatPoint { return testChats{h} }

type testChats struct{ h *Host }

func (c testChats) Kinds(prefixes ...string) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	for _, p := range prefixes {
		if strings.TrimSpace(p) == "" || strings.Contains(p, ".") || slices.Contains(moduleapi.CoreChatKinds(), p) {
			panic(fmt.Sprintf("moduletest: chat kind prefix %q is blank, dotted or core's", p))
		}
		c.h.kinds = append(c.h.kinds, p)
	}
}

func (c testChats) Relay(name string, isEcho func(string) bool) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if strings.TrimSpace(name) == "" || isEcho == nil {
		panic("moduletest: a relay needs a name and an echo matcher")
	}
	if _, dup := c.h.relays[name]; dup {
		panic("moduletest: relay " + name + " declared twice")
	}
	c.h.relays[name] = isEcho
}

func (c testChats) Note(_ context.Context, to moduleapi.ChatRef, text string, a moduleapi.ChatAction) {
	c.h.mustClaim(a.Kind)
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	c.h.chatNotes = append(c.h.chatNotes, ChatNote{To: to, Text: text, Action: a})
}

func (c testChats) Inject(ctx context.Context, to moduleapi.ChatRef, relay, prompt string, shown moduleapi.Shown) error {
	if err := shown.Validate(); err != nil {
		return fmt.Errorf("moduletest: %w", err)
	}
	c.h.mu.Lock()
	isEcho := c.h.relays[relay]
	c.h.mu.Unlock()
	if isEcho == nil {
		return fmt.Errorf("moduletest: no relay %q declared", relay)
	}
	if !isEcho(strings.TrimSpace(prompt)) {
		return fmt.Errorf("moduletest: relay %q does not recognise the prompt %q", relay, prompt)
	}
	if note, a := shown.Note(); note != "" {
		c.Note(ctx, to, note, a)
	}
	c.h.mu.Lock()
	c.h.injected = append(c.h.injected, Injection{To: to, Relay: relay, Prompt: prompt, Turns: slices.Clone(shown.Turns())})
	c.h.mu.Unlock()
	return nil
}

// ChatShare is a chat a module shared with a person.
type ChatShare struct {
	To     moduleapi.ChatRef
	UserID string
}

// Share records the share.
func (c testChats) Share(_ context.Context, to moduleapi.ChatRef, userID string) error {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	c.h.shares = append(c.h.shares, ChatShare{To: to, UserID: userID})
	return nil
}

// ChatShares returns the chats the module shared, in order.
func (h *Host) ChatShares() []ChatShare {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.shares)
}

// ArchiveQuiet records quiet less what the module's keepers keep; under WithDB it archives the
// test database's chats as core does.
func (c testChats) ArchiveQuiet(ctx context.Context, quiet map[string]time.Duration) (int64, error) {
	kept, err := c.h.Kept(ctx, slices.Sorted(maps.Keys(quiet)))
	if err != nil {
		return 0, err
	}
	quiet = maps.Clone(quiet)
	for _, id := range kept {
		delete(quiet, id)
	}
	c.h.mu.Lock()
	c.h.archived = append(c.h.archived, maps.Clone(quiet))
	c.h.mu.Unlock()
	if c.h.pool == nil {
		return int64(len(quiet)), nil
	}
	ids, secs := make([]string, 0, len(quiet)), make([]float64, 0, len(quiet))
	for id, d := range quiet {
		ids, secs = append(ids, id), append(secs, max(d, 0).Seconds())
	}
	tag, err := c.h.pool.Exec(ctx, `UPDATE public.chats c SET status = 'archived'
		FROM (SELECT unnest($1::text[]) AS id, unnest($2::float8[]) AS secs) q
		WHERE c.id = q.id AND c.status = 'active'
		AND (q.secs <= 0 OR COALESCE(c.last_message_at, c.created_at) < now() - make_interval(secs => q.secs))`,
		ids, secs)
	return tag.RowsAffected(), err
}

// Surface records id; under WithDB it surfaces the test database's chat as core does.
func (c testChats) Surface(ctx context.Context, id string) error {
	c.h.mu.Lock()
	c.h.surfaced = append(c.h.surfaced, id)
	c.h.mu.Unlock()
	if c.h.pool == nil {
		return nil
	}
	tag, err := c.h.pool.Exec(ctx, `UPDATE public.chats SET status = 'active', last_agent_turn_at = now()
		WHERE id::text = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return moduleapi.ErrNoChat
	}
	return err
}

// ArchivedChats returns each ArchiveQuiet call's argument, in order.
func (h *Host) ArchivedChats() []map[string]time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.archived)
}

// SurfacedChats returns the chat ids passed to Surface, in order.
func (h *Host) SurfacedChats() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.surfaced)
}

// mustClaim panics on a note whose kind's prefix the module never claimed.
func (h *Host) mustClaim(kind string) {
	prefix, _, _ := strings.Cut(kind, ".")
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.kinds, prefix) {
		panic(fmt.Sprintf("moduletest: chat note kind %q: claim %q with Chats().Kinds first", kind, prefix))
	}
}

// ChatNotes returns the notes posted through Chats().Note and Inject.
func (h *Host) ChatNotes() []ChatNote {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.chatNotes)
}

// Injected returns the prompts queued through Chats().Inject.
func (h *Host) Injected() []Injection {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.injected)
}

// RelayEcho reports whether a declared relay recognises text, as the chat tailer asks.
func (h *Host) RelayEcho(text string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, isEcho := range h.relays {
		if isEcho(strings.TrimSpace(text)) {
			return true
		}
	}
	return false
}

// UnreadMark is one MarkUnreadSince call.
type UnreadMark struct {
	ChatID, UserID string
	Since          time.Time
}

type chatRecorder struct {
	overlays []moduleapi.ChatOverlay
	keepers  []moduleapi.ChatKeeper
	settled  []moduleapi.SettledLine
	images   []moduleapi.ChatImageLink
	turnEnds []moduleapi.TurnEndHook
	actions  map[string]moduleapi.ChatHandler
	uploads  map[string]upload
}

type upload struct {
	userID string
	file   moduleapi.Image
}

// AddUpload stores file as an upload userID made, as the dashboard composer does, and returns its id.
func (h *Host) AddUpload(userID string, file moduleapi.Image) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.chatList.uploads == nil {
		h.chatList.uploads = map[string]upload{}
	}
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(h.chatList.uploads)+1)
	h.chatList.uploads[id] = upload{userID: userID, file: file}
	return id
}

var _ moduleapi.ChatUploads = testChats{}

// Upload is the file AddUpload stored for userID as id.
func (c testChats) Upload(_ context.Context, userID, id string) (moduleapi.Image, error) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	u, ok := c.h.chatList.uploads[id]
	if !ok || u.userID != userID {
		return moduleapi.Image{}, moduleapi.ErrNoUpload
	}
	return u.file, nil
}

// DoneMark is one MarkDone call.
type DoneMark struct {
	ChatID string
	Done   bool
}

// MarkDone records the call; under WithDB it sets or clears the test database's completed_at as core does.
func (c testChats) MarkDone(ctx context.Context, id string, done bool) error {
	c.h.mu.Lock()
	c.h.done = append(c.h.done, DoneMark{ChatID: id, Done: done})
	c.h.mu.Unlock()
	if c.h.pool == nil {
		return nil
	}
	_, err := c.h.pool.Exec(ctx, `UPDATE public.chats SET completed_at = CASE WHEN $2 THEN now() END WHERE id::text = $1`, id, done)
	return err
}

// DoneMarks returns each MarkDone call, in order.
func (h *Host) DoneMarks() []DoneMark {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.done)
}

func (c testChats) OnSettled(fn moduleapi.SettledLine) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if fn == nil {
		panic("moduletest: a nil settled line")
	}
	c.h.chatList.settled = append(c.h.chatList.settled, fn)
}

func (c testChats) SettledLines(ctx context.Context, to moduleapi.ChatRef) []string {
	return c.h.SettledLines(ctx, to)
}

// SettledLines returns the lines the module's OnSettled hooks add to to's settled prompt.
func (h *Host) SettledLines(ctx context.Context, to moduleapi.ChatRef) []string {
	h.mu.Lock()
	settled := slices.Clone(h.chatList.settled)
	h.mu.Unlock()
	var lines []string
	for _, fn := range settled {
		if l := strings.TrimSpace(fn(ctx, to)); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// MarkUnreadSince records the call; under WithDB it forgets the reader's older read marker as core does.
func (c testChats) MarkUnreadSince(ctx context.Context, id, userID string, since time.Time) error {
	c.h.mu.Lock()
	c.h.unread = append(c.h.unread, UnreadMark{ChatID: id, UserID: userID, Since: since})
	c.h.mu.Unlock()
	if c.h.pool == nil {
		return nil
	}
	_, err := c.h.pool.Exec(ctx, `UPDATE public.chat_members m SET read_at = NULL
		WHERE m.chat_id::text = $1 AND m.user_id::text = $2 AND m.read_at < $3`, id, userID, since)
	return err
}

func (c testChats) Overlay(o moduleapi.ChatOverlay) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if o.Read == nil || len(o.Keys) == 0 && len(o.Facts) == 0 {
		panic("moduletest: a chat overlay needs a Read and keys or facts")
	}
	c.h.chatList.overlays = append(c.h.chatList.overlays, o)
}

func (c testChats) Keep(k moduleapi.ChatKeeper) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if k == nil {
		panic("moduletest: a nil chat keeper")
	}
	c.h.chatList.keepers = append(c.h.chatList.keepers, k)
}

func (c testChats) ImageLinks(fn moduleapi.ChatImageLink) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if fn == nil {
		panic("moduletest: a nil chat image linker")
	}
	c.h.chatList.images = append(c.h.chatList.images, fn)
}

// ImageLink links image for ref's vessel owner as Cluster().Vessel names it.
func (c testChats) ImageLink(ctx context.Context, ref moduleapi.ChatRef, image string) (string, bool) {
	info, ok, err := c.h.Cluster().Vessel(ctx, ref.Vessel)
	if err != nil || !ok || info.OwnerID == "" {
		return "", false
	}
	return c.h.ImageLink(ctx, info.OwnerID, image)
}

// ImageLink is the link the module's ImageLinks give ref for owner, as core asks before a Chat reply.
func (h *Host) ImageLink(ctx context.Context, owner, ref string) (string, bool) {
	h.mu.Lock()
	images := slices.Clone(h.chatList.images)
	h.mu.Unlock()
	for _, fn := range images {
		if link, ok := fn(ctx, owner, ref); ok {
			return link, true
		}
	}
	return "", false
}

func (c testChats) OnTurnEnd(hook moduleapi.TurnEndHook) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if hook == nil {
		panic("moduletest: a nil turn-end hook")
	}
	c.h.chatList.turnEnds = append(c.h.chatList.turnEnds, hook)
}

// EndTurn runs the module's turn-end hooks on ev, as core does when an agent stops in a chat.
func (h *Host) EndTurn(ctx context.Context, ev moduleapi.TurnEnd) {
	h.mu.Lock()
	hooks := slices.Clone(h.chatList.turnEnds)
	h.mu.Unlock()
	for _, hook := range hooks {
		hook(ctx, ev)
	}
}

func (c testChats) Action(verb string, a moduleapi.ChatHandler) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	switch {
	case a == nil:
		panic("moduletest: chat action " + verb + " without a handler")
	case !slices.Contains(c.h.manifest.Paths.ChatActions, verb):
		panic(fmt.Sprintf("moduletest: chat action %q is not in Paths.ChatActions %v", verb, c.h.manifest.Paths.ChatActions))
	case c.h.chatList.actions[verb] != nil:
		panic("moduletest: chat action " + verb + " registered twice")
	}
	if c.h.chatList.actions == nil {
		c.h.chatList.actions = map[string]moduleapi.ChatHandler{}
	}
	c.h.chatList.actions[verb] = a
}

// UnreadMarks returns each MarkUnreadSince call, in order.
func (h *Host) UnreadMarks() []UnreadMark {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.unread)
}

// ChatOverlay reads every chat overlay the module registered for rows as v, merged per row: the
// wire keys GET /api/chats shows.
func (h *Host) ChatOverlay(ctx context.Context, v moduleapi.Viewer, rows []moduleapi.ChatOverlayRow) ([]map[string]any, error) {
	out := make([]map[string]any, len(rows))
	err := h.readChatOverlays(ctx, v, rows, func(o moduleapi.ChatOverlay, i int, row map[string]any) {
		for k, val := range row {
			if val == nil || !slices.Contains(o.Keys, k) {
				continue
			}
			if out[i] == nil {
				out[i] = map[string]any{}
			}
			out[i][k] = val
		}
	})
	return out, err
}

// ChatFacts reads every chat overlay the module registered for rows as v and returns each row's
// rule facts at now, as the sidebar sees them (a nil fact is left out), plus "touched" when the
// module contributes one.
func (h *Host) ChatFacts(ctx context.Context, v moduleapi.Viewer, rows []moduleapi.ChatOverlayRow, now time.Time) ([]map[string]any, error) {
	out := make([]map[string]any, len(rows))
	err := h.readChatOverlays(ctx, v, rows, func(o moduleapi.ChatOverlay, i int, row map[string]any) {
		if out[i] == nil {
			out[i] = map[string]any{}
		}
		for _, f := range o.Facts {
			if val := f.From(row, now); val != nil {
				out[i][f.Name] = val
			}
		}
		if o.Touched != nil {
			if t := o.Touched(row); !t.IsZero() {
				out[i]["touched"] = t
			}
		}
	})
	return out, err
}

func (h *Host) readChatOverlays(ctx context.Context, v moduleapi.Viewer, rows []moduleapi.ChatOverlayRow, each func(o moduleapi.ChatOverlay, i int, row map[string]any)) error {
	h.mu.Lock()
	overlays := slices.Clone(h.chatList.overlays)
	h.mu.Unlock()
	for _, o := range overlays {
		res, err := o.Read(moduleapi.WithViewer(ctx, v), v, slices.Clone(rows))
		if err != nil {
			return err
		}
		if len(res) != len(rows) {
			return fmt.Errorf("moduletest: chat overlay returned %d rows for %d", len(res), len(rows))
		}
		for i, m := range res {
			each(o, i, m)
		}
	}
	return nil
}

// Kept returns the ids among ids that the module's keepers keep.
func (h *Host) Kept(ctx context.Context, ids []string) ([]string, error) {
	h.mu.Lock()
	keepers := slices.Clone(h.chatList.keepers)
	h.mu.Unlock()
	var out []string
	for _, k := range keepers {
		kept, err := k(ctx, ids)
		if err != nil {
			return nil, err
		}
		out = append(out, kept...)
	}
	return out, nil
}

// DoChatAction serves method /api/chats/{chat.ID}/{verb} as v the way core dispatches it.
func (h *Host) DoChatAction(v *moduleapi.Viewer, method, verb string, chat moduleapi.ChatTarget, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	h.mu.Lock()
	action := h.chatList.actions[verb]
	h.mu.Unlock()
	if action == nil {
		h.t.Fatalf("module registered no chat action %q", verb)
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/api/chats/"+chat.ID+"/"+verb, strings.NewReader(body))
	if v != nil {
		r = r.WithContext(moduleapi.WithViewer(r.Context(), *v))
	}
	action(rec, r, chat)
	return rec
}

// Fork is one chat a module opened through Chats().Fork.
type Fork struct {
	From moduleapi.ChatRef
	Opts moduleapi.ForkOptions
	moduleapi.Forked
}

type forkRecorder struct {
	refuse error
	forks  []Fork
}

// WithForkRefusal makes every Chats().Fork fail with err (moduleapi.ErrNotForkable, say).
func WithForkRefusal(err error) Option { return func(h *Host) { h.forks.refuse = err } }

// Fork opens nothing: it hands back a chat cht_fork<n> keyed like a dashboard extra chat, whose
// source chat id is "src:" plus the source's vessel and session key.
func (c testChats) Fork(_ context.Context, from moduleapi.ChatRef, opts moduleapi.ForkOptions) (moduleapi.Forked, error) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if c.h.forks.refuse != nil {
		return moduleapi.Forked{}, c.h.forks.refuse
	}
	id := fmt.Sprintf("cht_fork%d", len(c.h.forks.forks)+1)
	f := moduleapi.Forked{ChatRef: moduleapi.ChatRef{Vessel: from.Vessel, SessionKey: id}, ChatID: id,
		SourceChatID: "src:" + from.Vessel + "/" + from.SessionKey}
	c.h.forks.forks = append(c.h.forks.forks, Fork{From: from, Opts: opts, Forked: f})
	return f, nil
}

// Forks are the chats the module opened through Chats().Fork, in order.
func (h *Host) Forks() []Fork {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.forks.forks)
}

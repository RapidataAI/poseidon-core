package agentapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

var initCoreChatKinds = moduleapi.CoreChatKinds()

// reservedRelayNames are core prompt sources that no module relay may reuse.
// "chat" is omitted because external chat channel modules register it for listened-thread relays.
var reservedRelayNames = map[string]bool{
	"web":           true,
	"mcp":           true,
	"answer":        true,
	"resume":        true,
	"limit-resume":  true,
	"autofix":       true,
	"approve-plan":  true,
	"answer-dialog": true,
	"review":        true,
}

const (
	relayCanaryText   = "poseidon-relay-canary-probe-non-relay-turn"
	injectReceiptTTL  = 15 * time.Minute
	maxInjectReceipts = 4096
)

// OwnerCore holds core's own chat kinds (moduleapi.CoreChatKinds), beside the module ids.
const OwnerCore = "core"

// SessionPrompter queues a prompt for the chat in one of a vessel's panes; *vessel.Router is one.
type SessionPrompter interface {
	EnqueuePanePrompt(ctx context.Context, name, pane, prompt, source string) error
}

// errUnwired answers a chat call on a ChatPoint or ChatAuthors a test harness left without a store.
var errUnwired = errors.New("agentapi: no chat store wired")

// ChatRows archives, surfaces and marks chats unread for a module; *chatstore.Store is one.
type ChatRows interface {
	ArchiveQuiet(ctx context.Context, quiet map[string]time.Duration) (int64, error)
	Surface(ctx context.Context, id string) error
	MarkUnreadSince(ctx context.Context, id, userID string, since time.Time) error
	MarkDone(ctx context.Context, id string, done bool) error
	AppendBySourceKey(ctx context.Context, source, externalKey string, in chatstore.AppendInput) (bool, error)
}

// ImageLinker gives the public link a chat channel fetches for an image ref the owner's agent wrote.
type ImageLinker interface {
	ImageLink(ctx context.Context, owner, ref string) (string, bool)
}

// ChatShares finds a chat and shares it; *chatstore.Store is one.
type ChatShares interface {
	ChatBySourceKey(ctx context.Context, source, externalKey string) (chatstore.ChatRecord, bool, error)
	ShareChatWith(ctx context.Context, routeID, ownerID, targetID, role string) (bool, error)
}

// ChatUploads reads a composer's uploaded file; *chatstore.Store is one.
type ChatUploads interface {
	GetAttachment(ctx context.Context, id string) (chatstore.Attachment, bool, error)
	OpenAttachment(ctx context.Context, att chatstore.Attachment) (io.ReadCloser, bool, error)
}

// Upload is the file userID uploaded as id; moduleapi.ErrNoUpload when someone else did or none exists.
func (c *ChatPoint) Upload(ctx context.Context, userID, id string) (moduleapi.Image, error) {
	if c == nil || c.Uploads == nil {
		return moduleapi.Image{}, errUnwired
	}
	att, found, err := c.Uploads.GetAttachment(ctx, id)
	if err != nil {
		return moduleapi.Image{}, err
	}
	if !found || userID == "" || att.AuthorID != userID {
		return moduleapi.Image{}, moduleapi.ErrNoUpload
	}
	body, ok, err := c.Uploads.OpenAttachment(ctx, att)
	if err != nil {
		return moduleapi.Image{}, err
	}
	if !ok {
		return moduleapi.Image{}, moduleapi.ErrNoUpload
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, promptimg.MaxBytes+1))
	if err != nil {
		return moduleapi.Image{}, err
	}
	if len(data) > promptimg.MaxBytes {
		return moduleapi.Image{}, fmt.Errorf("agentapi: upload %s is over %d bytes", id, promptimg.MaxBytes)
	}
	return moduleapi.Image{Filename: att.Filename, Mime: att.Mime, Data: data}, nil
}

// ChatForks opens the session and chat row of a fork; *vessel.Router and *chatstore.Store are its halves.
type ChatForks struct {
	Sessions interface {
		NewForkChat(ctx context.Context, vesselName, sourcePane, anchor string) (string, error)
		SetChatModel(ctx context.Context, name, chatID, model string) error
		SetChatEffort(ctx context.Context, name, chatID string, effort poseidonv1alpha1.VesselEffort) error
	}
	Rows interface {
		ChatBySourceKey(ctx context.Context, source, externalKey string) (chatstore.ChatRecord, bool, error)
		EnsureChatOnVessel(ctx context.Context, authorID, source, externalKey, vessel, title string) (string, error)
		SetChatParent(ctx context.Context, childID, parentID string) error
		SetChatUnlisted(ctx context.Context, chatID string, unlisted bool) error
	}
}

// ChatPoint is core's side of moduleapi.ChatPoint: claimed note-kind prefixes, the relays
// whose echo the chat tailer drops, and notes and prompts sent outside an agent request.
type ChatPoint struct {
	// Vessel looks up the vessel hosting a chat; Rec records notes; Prompts injects.
	Vessel  func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
	Rec     actionRecorder
	Prompts SessionPrompter
	// Rows archives and surfaces chats; nil (a test harness) answers errUnwired.
	Rows ChatRows
	// Forks opens forked chats; nil answers errUnwired.
	Forks *ChatForks
	// Images are the running modules' image linkers; nil links nothing.
	Images ImageLinker
	// Shares shares a chat with a person; nil answers errUnwired.
	Shares ChatShares
	// Uploads reads the files dashboard composers uploaded; nil answers errUnwired.
	Uploads ChatUploads

	once     sync.Once
	mu       sync.RWMutex
	kinds    map[string]string
	relays   []relay
	receipts map[string]time.Time
}

type relay struct {
	owner, name string
	isEcho      func(string) bool
}

func kindPrefix(kind string) string {
	p, _, _ := strings.Cut(strings.TrimSpace(kind), ".")
	return p
}

func (c *ChatPoint) claims() map[string]string {
	c.once.Do(func() {
		c.kinds = map[string]string{}
		for _, p := range initCoreChatKinds {
			c.kinds[p] = OwnerCore
		}
	})
	return c.kinds
}

// CheckKinds reports why owner cannot claim prefixes: a blank or dotted one, or one
// core or another module holds.
func (c *ChatPoint) CheckKinds(owner string, prefixes ...string) error {
	claims := c.claims()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return checkKindsLocked(claims, owner, prefixes)
}

func checkKindsLocked(claims map[string]string, owner string, prefixes []string) error {
	for _, p := range prefixes {
		if strings.TrimSpace(p) == "" || strings.Contains(p, ".") || p != strings.TrimSpace(p) {
			return fmt.Errorf("chat action kind prefix %q: want one word without dots", p)
		}
		if held, ok := claims[p]; ok && held != owner {
			return fmt.Errorf("chat action kind prefix %q is %s's", p, held)
		}
	}
	return nil
}

// ClaimKinds gives owner prefixes, refusing as CheckKinds does.
func (c *ChatPoint) ClaimKinds(owner string, prefixes ...string) error {
	claims := c.claims()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := checkKindsLocked(claims, owner, prefixes); err != nil {
		return err
	}
	for _, p := range prefixes {
		claims[p] = owner
	}
	return nil
}

// Claims reports whether kind's prefix is owner's.
func (c *ChatPoint) Claims(owner, kind string) bool {
	claims := c.claims()
	c.mu.RLock()
	defer c.mu.RUnlock()
	held, ok := claims[kindPrefix(kind)]
	return ok && held == owner
}

// CheckRelay reports why a relay named name cannot be declared: a blank name, no
// matcher, or a name already taken.
func (c *ChatPoint) CheckRelay(name string, isEcho func(string) bool) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.checkRelayLocked(name, isEcho)
}

func (c *ChatPoint) checkRelayLocked(name string, isEcho func(string) bool) error {
	if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) || isEcho == nil {
		return fmt.Errorf("relay %q needs a trimmed name and an echo matcher", name)
	}
	if reservedRelayNames[name] {
		return fmt.Errorf("relay %q is a reserved core prompt source", name)
	}
	if probeMatcher(isEcho, "") || probeMatcher(isEcho, relayCanaryText) {
		return fmt.Errorf("relay %q echo matcher is too broad (matches empty or arbitrary text)", name)
	}
	if i := slices.IndexFunc(c.relays, func(r relay) bool { return r.name == name }); i >= 0 {
		return fmt.Errorf("relay %q is %s's", name, c.relays[i].owner)
	}
	return nil
}

func probeMatcher(fn func(string) bool, sample string) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	return fn(sample)
}

func injectReceiptKey(vesselName, sessionKey, prompt string) string {
	sk := strings.TrimSpace(sessionKey)
	if sk == vesselName {
		sk = ""
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(prompt)))
	return vesselName + "|" + sk + "|" + hex.EncodeToString(sum[:16])
}

func (c *ChatPoint) recordInjectReceipt(vesselName, sessionKey, prompt string) {
	now := time.Now()
	key := injectReceiptKey(vesselName, sessionKey, prompt)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.receipts == nil {
		c.receipts = map[string]time.Time{}
	}
	if len(c.receipts) >= maxInjectReceipts {
		for k, exp := range c.receipts {
			if now.After(exp) {
				delete(c.receipts, k)
			}
		}
		if len(c.receipts) >= maxInjectReceipts {
			clear(c.receipts)
		}
	}
	c.receipts[key] = now.Add(injectReceiptTTL)
}

// IsRecordedRelayEcho reports whether prompt matches a recently injected relay prompt for the
// given vessel/session, even if the injecting module has since been withdrawn.
func (c *ChatPoint) IsRecordedRelayEcho(vesselName, sessionKey, text string) bool {
	if c == nil {
		return false
	}
	key := injectReceiptKey(vesselName, sessionKey, text)
	now := time.Now()
	c.mu.RLock()
	exp, ok := c.receipts[key]
	c.mu.RUnlock()
	return ok && now.Before(exp)
}

// AddRelay declares owner's relay, refusing as CheckRelay does.
func (c *ChatPoint) AddRelay(owner, name string, isEcho func(string) bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.checkRelayLocked(name, isEcho); err != nil {
		return err
	}
	c.relays = append(c.relays, relay{owner: owner, name: name, isEcho: isEcho})
	return nil
}

// Withdraw drops owner's kind claims and relays, as for a module that failed after
// committing them; nil-safe.
func (c *ChatPoint) Withdraw(owner string) {
	if c == nil {
		return
	}
	claims := c.claims()
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(claims, func(_, held string) bool { return held == owner })
	c.relays = slices.DeleteFunc(c.relays, func(r relay) bool { return r.owner == owner })
}

// IsRelayEcho reports whether a transcript user turn is the echo of a declared relay's
// prompt; a matcher that panics counts as no match.
func (c *ChatPoint) IsRelayEcho(text string) bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	relays := slices.Clone(c.relays)
	c.mu.RUnlock()
	t := strings.TrimSpace(text)
	return slices.ContainsFunc(relays, func(r relay) bool { return matches(r, t) })
}

func matches(r relay, text string) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("chat relay: echo matcher panicked", "module", r.owner, "relay", r.name, "panic", p)
			ok = false
		}
	}()
	return r.isEcho(text)
}

// Note posts text with action into to's chat. Best-effort: a vessel that cannot be
// found, or a chat it does not host, costs only the note.
func (c *ChatPoint) Note(ctx context.Context, to moduleapi.ChatRef, text string, action moduleapi.ChatAction) {
	if c == nil || c.Vessel == nil || strings.TrimSpace(text) == "" {
		return
	}
	v, err := c.Vessel(ctx, to.Vessel)
	if err != nil || v == nil {
		slog.WarnContext(ctx, "chat note: vessel not found", "vessel", to.Vessel, "kind", action.Kind, "err", err)
		return
	}
	recordAction(ctx, c.Rec, v, to.SessionKey, text, chatstore.MsgAction{
		Kind: action.Kind, URL: action.URL, Label: action.Label, Ref: action.Ref})
}

// injectTimeout bounds an Inject once it no longer follows its caller's cancellation.
const injectTimeout = 30 * time.Second

// ErrUnrecognisedPrompt is an Inject whose relay does not match the prompt, which
// would otherwise render in the chat as a user turn.
var ErrUnrecognisedPrompt = errors.New("chat relay: the relay does not recognise this prompt")

// Inject records shown's turns in to's chat, queues prompt into its session through owner's relay,
// then posts shown's note. A turn that cannot be recorded queues nothing; a note stays best-effort.
func (c *ChatPoint) Inject(ctx context.Context, owner string, to moduleapi.ChatRef, relayName, prompt string,
	shown moduleapi.Shown,
) error {
	if err := shown.Validate(); err != nil {
		return err
	}
	c.mu.RLock()
	i := slices.IndexFunc(c.relays, func(r relay) bool { return r.name == relayName && r.owner == owner })
	var r relay
	if i >= 0 {
		r = c.relays[i]
	}
	c.mu.RUnlock()
	switch {
	case i < 0:
		return fmt.Errorf("chat relay %q is not one %s declared", relayName, owner)
	case !matches(r, strings.TrimSpace(prompt)):
		return fmt.Errorf("%w: relay %q", ErrUnrecognisedPrompt, relayName)
	case c.Prompts == nil:
		return errors.New("chat relay: no prompt router")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Detached once started: a caller that goes away between recording and queueing must not leave
	// a turn the agent never got.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), injectTimeout)
	defer cancel()
	if err := c.recordTurns(ctx, to, shown.Turns()); err != nil {
		return fmt.Errorf("chat relay %q: record the turns the chat shows: %w", relayName, err)
	}
	if err := c.Prompts.EnqueuePanePrompt(ctx, to.Vessel, to.SessionKey, prompt, relayName); err != nil {
		return err
	}
	c.recordInjectReceipt(to.Vessel, to.SessionKey, prompt)
	if note, action := shown.Note(); note != "" {
		c.Note(ctx, to, note, action)
	}
	return nil
}

// recordTurns appends turns to to's chat, whatever channel the chat came from; moduleapi.ErrNoChat
// when to names no chat, so the prompt is not queued where nobody would see what it says.
func (c *ChatPoint) recordTurns(ctx context.Context, to moduleapi.ChatRef, turns []moduleapi.Turn) error {
	if len(turns) == 0 {
		return nil
	}
	if c.Rows == nil {
		return errUnwired
	}
	src, key, ok, err := c.chatOf(ctx, to)
	if err != nil {
		return err
	}
	if !ok {
		return moduleapi.ErrNoChat
	}
	for _, t := range turns {
		found, err := c.Rows.AppendBySourceKey(ctx, src, key, chatstore.AppendInput{Role: chatstore.RoleUser,
			Text: t.Text, Origin: t.Origin, Sender: t.From.Name, SenderEmail: t.From.Email, SenderID: t.From.ID,
			SharedRelay: t.SharedRelay})
		if err != nil {
			return err
		}
		if !found {
			return moduleapi.ErrNoChat
		}
	}
	return nil
}

// chatOf is the (source, key) of to's chat row; ok is false when to names a vessel that is gone or
// a session it does not host.
func (c *ChatPoint) chatOf(ctx context.Context, to moduleapi.ChatRef) (src, key string, ok bool, err error) {
	sk := strings.TrimSpace(to.SessionKey)
	if c.Vessel == nil {
		return chatstore.SourceDashboard, cmp.Or(sk, to.Vessel), true, nil
	}
	v, err := c.Vessel(ctx, to.Vessel)
	if err != nil || v == nil {
		return "", "", false, err
	}
	src, key, ok = chatSourceKey(v, sk)
	return src, key, ok, nil
}

// Share lets userID view to's chat as its author would share it; an existing share keeps its role.
func (c *ChatPoint) Share(ctx context.Context, to moduleapi.ChatRef, userID string) error {
	if c == nil || c.Shares == nil || c.Vessel == nil {
		return errUnwired
	}
	v, err := VesselOf(c.Vessel)(ctx, to.Vessel)
	if err != nil {
		return err
	}
	if v == nil {
		return moduleapi.ErrNoChat
	}
	sk := strings.TrimSpace(to.SessionKey)
	source, key, ok := chatSourceKey(v, sk)
	if !ok && sk != "" {
		v, err = c.Vessel(ctx, to.Vessel)
		if err != nil {
			return err
		}
		if v == nil {
			return moduleapi.ErrNoChat
		}
		source, key, ok = chatSourceKey(v, sk)
	}
	if !ok {
		return moduleapi.ErrNoChat
	}
	rec, ok, err := c.Shares.ChatBySourceKey(ctx, source, key)
	if err != nil {
		return err
	}
	if !ok {
		return moduleapi.ErrNoChat
	}
	shared, err := c.Shares.ShareChatWith(ctx, rec.ID, rec.AuthorID, userID, "")
	if err != nil {
		return err
	}
	if !shared {
		return fmt.Errorf("chat share: recipient %q not found", userID)
	}
	return nil
}

// ArchiveQuiet archives the quiet chats in quiet through Rows.
func (c *ChatPoint) ArchiveQuiet(ctx context.Context, quiet map[string]time.Duration) (int64, error) {
	if c == nil || c.Rows == nil {
		return 0, errUnwired
	}
	return c.Rows.ArchiveQuiet(ctx, quiet)
}

// Surface puts chat id back in its author's sidebar through Rows.
func (c *ChatPoint) Surface(ctx context.Context, id string) error {
	if c == nil || c.Rows == nil {
		return errUnwired
	}
	return c.Rows.Surface(ctx, id)
}

// MarkUnreadSince makes chat id unread for userID through Rows unless they read it after since.
func (c *ChatPoint) MarkUnreadSince(ctx context.Context, id, userID string, since time.Time) error {
	if c == nil || c.Rows == nil {
		return errUnwired
	}
	return c.Rows.MarkUnreadSince(ctx, id, userID, since)
}

// MarkDone sets or clears chat id's own done flag through Rows.
func (c *ChatPoint) MarkDone(ctx context.Context, id string, done bool) error {
	if c == nil || c.Rows == nil {
		return errUnwired
	}
	return c.Rows.MarkDone(ctx, id, done)
}

// Fork opens a chat that continues from's conversation on from's vessel, nested under it.
func (c *ChatPoint) Fork(ctx context.Context, from moduleapi.ChatRef, opts moduleapi.ForkOptions) (moduleapi.Forked, error) {
	if c == nil || c.Forks == nil || c.Forks.Rows == nil || c.Forks.Sessions == nil || c.Vessel == nil {
		return moduleapi.Forked{}, errUnwired
	}
	v, err := c.Vessel(ctx, from.Vessel)
	if err != nil {
		return moduleapi.Forked{}, err
	}
	if v == nil || !agents.Forks(string(v.Spec.Harness)) {
		return moduleapi.Forked{}, moduleapi.ErrNotForkable
	}
	source, key, ok := chatSourceKey(v, from.SessionKey)
	if !ok {
		return moduleapi.Forked{}, moduleapi.ErrNotForkable
	}
	src, ok, err := c.Forks.Rows.ChatBySourceKey(ctx, source, key)
	if err != nil {
		return moduleapi.Forked{}, err
	}
	if !ok || src.Archived {
		return moduleapi.Forked{}, moduleapi.ErrNotForkable
	}
	authorID := src.AuthorID
	session, err := c.Forks.Sessions.NewForkChat(ctx, from.Vessel, from.SessionKey, "")
	if err != nil {
		return moduleapi.Forked{}, err
	}
	cleanupSession := func() {
		if ender, ok := c.Forks.Sessions.(interface {
			EndChat(ctx context.Context, vesselName, chatID string) error
		}); ok {
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if cleanErr := ender.EndChat(cleanCtx, from.Vessel, session); cleanErr != nil {
				slog.WarnContext(ctx, "chat fork: cleanup session failed", "vessel", from.Vessel, "session", session, "err", cleanErr)
			}
		}
	}
	// The fork must run the source's model and effort, or it neither matches it nor reads its cache.
	srcChat, _ := v.ChatOfSession(from.SessionKey)
	srcState, _ := v.Chat(srcChat)
	if m := srcState.Model; m != nil {
		if err := c.Forks.Sessions.SetChatModel(ctx, from.Vessel, session, *m); err != nil {
			cleanupSession()
			return moduleapi.Forked{}, err
		}
	}
	if e := srcState.Effort; e != nil {
		if err := c.Forks.Sessions.SetChatEffort(ctx, from.Vessel, session, *e); err != nil {
			cleanupSession()
			return moduleapi.Forked{}, err
		}
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = src.Title
	}
	var id string
	if atomic, ok := c.Forks.Rows.(interface {
		CreateForkChat(ctx context.Context, authorID, source, externalKey, vessel, title, parentID string, unlisted bool) (string, error)
	}); ok {
		id, err = atomic.CreateForkChat(ctx, authorID, chatstore.SourceDashboard, session, from.Vessel, title, src.ID, opts.Unlisted)
		if err != nil {
			cleanupSession()
			return moduleapi.Forked{}, err
		}
	} else {
		id, err = c.Forks.Rows.EnsureChatOnVessel(ctx, authorID, chatstore.SourceDashboard, session, from.Vessel, title)
		if err != nil {
			cleanupSession()
			return moduleapi.Forked{}, err
		}
		if opts.Unlisted {
			if err := c.Forks.Rows.SetChatUnlisted(ctx, id, true); err != nil {
				cleanupSession()
				return moduleapi.Forked{}, err
			}
		}
		if err := c.Forks.Rows.SetChatParent(ctx, id, src.ID); err != nil {
			cleanupSession()
			return moduleapi.Forked{}, err
		}
	}
	return moduleapi.Forked{ChatRef: moduleapi.ChatRef{Vessel: from.Vessel, SessionKey: session}, ChatID: id, SourceChatID: src.ID}, nil
}

// ImageLink links image for the owner of ref's vessel; during an agent request only the caller's own.
func (c *ChatPoint) ImageLink(ctx context.Context, ref moduleapi.ChatRef, image string) (string, bool) {
	if c == nil || c.Images == nil {
		return "", false
	}
	if caller := VesselFromContext(ctx); caller != nil && caller.Name != ref.Vessel {
		return "", false
	}
	v, err := VesselOf(c.Vessel)(ctx, ref.Vessel)
	if err != nil || v == nil || v.Spec.OwnerID == "" {
		slog.WarnContext(ctx, "chat image: no vessel owner to publish for", "vessel", ref.Vessel, "error", err)
		return "", false
	}
	return c.Images.ImageLink(ctx, v.Spec.OwnerID, image)
}

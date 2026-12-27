// Package spawn is core's moduleapi.Spawner: one transaction writes a vessel's spawn request
// with its chat and card; the vesselbridge reconciler turns the committed request into a CR.
package spawn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// codeInvalid is the SpawnError code of a request core refuses as malformed.
const codeInvalid = "invalid_request"

// SourceLabel is the vessel label Source sets.
const SourceLabel = "poseidon.codes/source"

// Creds resolves an owner's credentials; *usercreds.Store implements it.
type Creds = agents.Store

// Service is core's moduleapi.Spawner.
type Service struct {
	// Agents says who serves a provider, harness or model and what a vessel on it mounts; nil is core's.
	Agents *agents.Registry
	// Profile finds a vessel profile an enabled module declares; nil refuses every profile.
	Profile func(name string) (moduleapi.Profile, bool)
	// Vessel reads a live vessel for SpawnRequest.From; nil refuses every From.
	Vessel func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
	// Paused refuses an owner while maintenance is on (maintenance.Store.Check); nil never does.
	Paused func(ctx context.Context, ownerID string) error
	// Machines are the machine profiles a spawn may name; the zero value admits only standard.
	Machines machineprofile.Set
	// DefaultHarness runs a fresh spawn whose caller named no harness; "" refuses it (agents.ErrNoHarness).
	DefaultHarness poseidonv1alpha1.VesselHarness

	db    *db.DB
	creds Creds
	chats *chatstore.Store
	items *productitems.Store
}

var _ moduleapi.Spawner = (*Service)(nil)

// New builds the spawner. A nil creds store mounts no owner credentials, which a harness module may refuse.
func New(database *db.DB, creds *usercreds.Store, chats *chatstore.Store, items *productitems.Store) *Service {
	s := &Service{db: database, chats: chats, items: items}
	if creds != nil {
		s.creds = creds
	}
	return s
}

// Prepare implements moduleapi.Spawner.
func (s *Service) Prepare(ctx context.Context, req moduleapi.SpawnRequest) (moduleapi.SpawnPlan, error) {
	var annotations map[string]string
	if req.Resume != "" {
		var err error
		if req, annotations, err = s.resume(ctx, req); err != nil {
			return nil, err
		}
	} else if req.From == nil {
		provider, model := req.Provider, req.Model
		var err error
		if req.Harness, req.Provider, req.Model, err = agents.ApplyDefaultHarness(
			string(s.DefaultHarness), req.Harness, req.Provider, req.Model); err != nil {
			return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: "invalid_harness", Message: err.Error()}
		}
		if req.Profile != "" {
			req.Provider, req.Model = provider, model // a profile's pack pins its own model
		}
	}
	if _, _, err := validate(req, req.From == nil); err != nil {
		return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid, Message: err.Error()}
	}
	if !s.Machines.Known(req.Machine) {
		return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: fmt.Sprintf("unknown or disabled machine %q", req.Machine)}
	}
	name, via := vessel.NewName(), moduleapi.ViaSpawner
	if req.Resume != "" {
		name = req.Resume
	}
	var parentSnapshot *poseidonv1alpha1.Snapshot
	keepName := strings.TrimSpace(req.OwnerName) == "" || req.Resume != ""
	if req.From != nil {
		var err error
		if req, parentSnapshot, err = s.descend(ctx, req); err != nil {
			return nil, err
		}
		via = moduleapi.ViaDecomposition
		keepName = true
	}
	if err := s.checkProfile(req); err != nil {
		return nil, err
	}
	h, resolvedProvider, err := validate(req, true)
	if err != nil {
		return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid, Message: err.Error()}
	}
	if explicit := strings.TrimSpace(req.Provider); explicit != "" {
		req.Provider = string(vesselspec.CanonicalProvider(poseidonv1alpha1.VesselProvider(explicit)))
	} else if resolvedProvider != "" && !moduleapi.IsNativeProvider(string(resolvedProvider)) {
		req.Provider = string(resolvedProvider)
	}
	owner := strings.TrimSpace(req.OwnerID)
	sel := selection(req)
	if se := s.Agents.Check(sel); se != nil {
		return nil, se
	}
	if model := strings.TrimSpace(req.Model); req.From == nil && model != "" {
		if err := agents.ValidateModel(string(h), string(resolvedProvider), model); err != nil {
			return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid, Message: err.Error()}
		}
	}
	if s.Paused != nil {
		if err := s.Paused(ctx, owner); err != nil {
			return nil, &moduleapi.SpawnError{Status: http.StatusServiceUnavailable, Code: "maintenance", Message: err.Error(), Err: err}
		}
	}
	if req.Profile != "" && len(s.Agents.Keys(sel, via)) > 0 {
		return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "a profiled vessel mounts only its owner's own credentials"}
	}
	refs, err := s.credRefs(ctx, sel, owner, via, req.Profile == "")
	if err != nil {
		return nil, err
	}
	if owner == "" {
		return nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "an owner is required"}
	}
	return &plan{
		s: s, req: req, vesselName: name, refs: refs,
		annotations: annotations, snapshot: parentSnapshot, keepName: keepName,
	}, nil
}

// resume fills req from the gone vessel it recreates: the agent req names, else its last spawn request's,
// and the reply routing of every chat it hosted. A channel chat's thread may belong to a newer vessel.
func (s *Service) resume(ctx context.Context, req moduleapi.SpawnRequest) (moduleapi.SpawnRequest, map[string]string, error) {
	name := strings.TrimSpace(req.Resume)
	req.Resume = name
	if req.From != nil || req.Chat != nil || req.Tracked != nil || strings.TrimSpace(req.Prompt) != "" {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "a resume takes no prompt, chat, card or parent"}
	}
	refuse := func(msg string) (moduleapi.SpawnRequest, map[string]string, error) {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusConflict, Code: moduleapi.CodeNotResumable, Message: msg}
	}
	failed := func(err error) (moduleapi.SpawnRequest, map[string]string, error) {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusInternalServerError, Code: "internal",
			Message: "failed to read the vessel to resume", Err: err}
	}
	q := sqlc.New(s.db.Pool)
	row, err := q.ResumableVessel(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return refuse("the vessel is not gone")
	} else if err != nil {
		return failed(err)
	}
	if row.OwnerID != strings.TrimSpace(req.OwnerID) {
		return refuse("only the vessel's owner can resume it")
	}
	if s.Vessel != nil {
		if v, err := s.Vessel(ctx, name); err != nil {
			return failed(err)
		} else if v != nil {
			return refuse("the vessel still exists")
		}
	}
	chats, err := q.VesselChatKeys(ctx, &name)
	if err != nil {
		return failed(err)
	}
	annotations := map[string]string{}
	for _, c := range chats {
		if c.Source != chatstore.SourceDashboard {
			return refuse("only a vessel that hosts dashboard chats alone can resume")
		}
		if k := ptrString(c.ExternalKey); k != "" && k != name {
			annotations[vessel.ChatSessionAnnotationPrefix+k] = chatsession.DashboardChatSpace + "|" + k
		}
	}
	var prev vessel.IntentSpec
	requested := len(row.SpawnSpec) > 0 && string(row.SpawnSpec) != "null"
	if requested {
		if err := json.Unmarshal(row.SpawnSpec, &prev); err != nil {
			return failed(err)
		}
	}
	switch {
	case req.Harness != "":
	case requested || req.ResumeHarness == "":
		req.Model, req.Provider, req.Harness, req.Effort, req.AgentMode = prev.Model, prev.Provider, prev.Harness, prev.Effort, prev.AgentMode
	default:
		p, err := agents.ResolveProvider(req.ResumeHarness, "", false)
		if err != nil {
			return req, nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid, Message: err.Error()}
		}
		req.Harness, req.Provider = req.ResumeHarness, p
	}
	req.Profile, req.Source = prev.Profile, prev.Labels[SourceLabel]
	if s.Machines.Known(prev.Machine) {
		req.Machine = prev.Machine
	}
	return req, annotations, nil
}

func ptrString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// descend fills req as a child of req.From: the parent's owner, profile confinement, pack snapshot,
// and each agent field req leaves empty settled as vessel.ResolveChildAgent settles a split's child.
func (s *Service) descend(ctx context.Context, req moduleapi.SpawnRequest) (moduleapi.SpawnRequest, *poseidonv1alpha1.Snapshot, error) {
	from := strings.TrimSpace(req.From.Vessel)
	if s.Vessel == nil || from == "" {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "no vessel to spawn from"}
	}
	parent, err := s.Vessel(ctx, from)
	if err != nil {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusInternalServerError, Code: "internal",
			Message: "failed to read the parent vessel", Err: err}
	}
	if parent == nil {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusNotFound, Code: "not_found", Message: "session not found"}
	}
	if parent.Spec.Profile != "" {
		if req.Profile == "" {
			req.Profile = parent.Spec.Profile
		} else if req.Profile != parent.Spec.Profile {
			return req, nil, &moduleapi.SpawnError{Status: http.StatusForbidden, Code: "forbidden",
				Message: "a child of a profiled vessel cannot change its profile"}
		}
	}
	sub := vessel.ChildPins{
		Model: strings.TrimSpace(req.Model), Effort: poseidonv1alpha1.VesselEffort(strings.TrimSpace(req.Effort)),
		Provider: poseidonv1alpha1.VesselProvider(strings.TrimSpace(req.Provider)),
		Harness:  poseidonv1alpha1.VesselHarness(strings.TrimSpace(req.Harness)),
	}
	agent, err := vessel.ResolveChildAgent(parent, sub)
	if err != nil {
		return req, nil, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: "bad_subtask", Message: err.Error(), Err: err}
	}
	req.OwnerID, req.OwnerName = parent.Spec.OwnerID, parent.Spec.OwnerName
	req.Model, req.Provider, req.Harness = agent.Model, string(agent.Provider), string(agent.Harness)
	req.Effort = string(vessel.ChildEffort(parent, sub))
	var snap *poseidonv1alpha1.Snapshot
	if parent.Spec.Snapshot != nil {
		snap = parent.Spec.Snapshot.DeepCopy()
	}
	return req, snap, nil
}

// Spawn implements moduleapi.Spawner.
func (s *Service) Spawn(ctx context.Context, req moduleapi.SpawnRequest,
	within func(ctx context.Context, tx pgx.Tx, sp moduleapi.Spawned) error,
) (moduleapi.Spawned, error) {
	p, err := s.Prepare(ctx, req)
	if err != nil {
		return moduleapi.Spawned{}, err
	}
	var out moduleapi.Spawned
	err = pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		spawned, err := p.Enqueue(ctx, tx)
		if err != nil {
			return err
		}
		if within != nil {
			if err := within(ctx, tx, spawned); err != nil {
				return err
			}
		}
		out = spawned
		return nil
	})
	if err != nil {
		return moduleapi.Spawned{}, err
	}
	return out, nil
}

// checkProfile refuses a profile no running module declares, and repos a profiled vessel never clones.
func (s *Service) checkProfile(req moduleapi.SpawnRequest) error {
	if req.Profile == "" {
		return nil
	}
	if s.Profile == nil {
		return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "unknown vessel profile " + req.Profile}
	}
	if _, ok := s.Profile(req.Profile); !ok {
		return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "unknown vessel profile " + req.Profile}
	}
	if len(req.Repos) > 0 {
		return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: codeInvalid,
			Message: "a profiled vessel clones no repos"}
	}
	return nil
}

// validate refuses a field the vessel would fail on after the intent committed.
func validate(req moduleapi.SpawnRequest, resolvePair bool) (poseidonv1alpha1.VesselHarness, poseidonv1alpha1.VesselProvider, error) {
	p, err := vesselspec.ParseProvider(req.Provider)
	if err != nil {
		return "", "", err
	}
	h, err := vesselspec.ParseHarness(req.Harness)
	if err != nil {
		return "", "", err
	}
	var resolved poseidonv1alpha1.VesselProvider
	if resolvePair {
		r, err := agents.ResolveProvider(string(h), string(p), strings.TrimSpace(req.Provider) != "")
		if err != nil {
			return "", "", err
		}
		resolved = poseidonv1alpha1.VesselProvider(r)
	}
	if _, err := vesselspec.ParseEffort(req.Effort); err != nil {
		return "", "", err
	}
	if _, err := vesselspec.ParseAgentMode(req.AgentMode); err != nil {
		return "", "", err
	}
	if c := req.Chat; c != nil && c.Taint != "" && (c.ParentChatID != "" || c.ParentVessel != "") {
		return "", "", errors.New("a tainted chat is top-level") // nested, it would raise its asks in its parent
	}
	return h, resolved, nil
}

// selection is the agent req names, parsed as the vessel will run it.
func selection(req moduleapi.SpawnRequest) moduleapi.AgentSelection {
	p, _ := vesselspec.ParseProvider(req.Provider)
	h, _ := vesselspec.ParseHarness(req.Harness)
	return moduleapi.AgentSelection{Provider: string(p), Harness: string(h), Model: strings.TrimSpace(req.Model)}
}

// credRefs resolves what a vessel on sel mounts from its owner: the credentials their agent's module
// picks and, withKeys, the keys it bills against.
func (s *Service) credRefs(ctx context.Context, sel moduleapi.AgentSelection, owner string, via moduleapi.SpawnVia,
	withKeys bool,
) ([]vessel.IntentCredentialRef, error) {
	var store agents.Store
	if s.creds != nil {
		store = s.creds
	}
	var refs []poseidonv1alpha1.CredentialRef
	var refuse *moduleapi.SpawnError
	var err error
	if withKeys {
		refs, refuse, err = s.Agents.MountAll(ctx, store, sel, via, owner, agents.Pick{}, nil)
	} else {
		refs, refuse, err = s.Agents.MountOwner(ctx, store, sel, via, owner, agents.Pick{}, nil)
	}
	if err != nil {
		label := "model key"
		if le, ok := errors.AsType[*agents.LookupError](err); ok {
			label, err = le.Label, le.Err
		}
		slog.ErrorContext(ctx, "spawn: resolve the owner's credentials failed", "to", owner, "err", err)
		return nil, &moduleapi.SpawnError{Status: http.StatusInternalServerError, Code: "internal",
			Message: "failed to check " + label + " credential", Err: err}
	}
	if refuse != nil {
		return nil, refuse
	}
	var out []vessel.IntentCredentialRef
	for _, r := range refs {
		out = append(out, vessel.IntentCredentialRef{SecretRef: r.SecretRef, EnvMapping: r.EnvMapping})
	}
	return out, nil
}

type plan struct {
	s           *Service
	req         moduleapi.SpawnRequest
	vesselName  string
	refs        []vessel.IntentCredentialRef
	annotations map[string]string
	snapshot    *poseidonv1alpha1.Snapshot
	keepName    bool

	mu   sync.Mutex
	used bool
}

func (p *plan) VesselName() string { return p.vesselName }

// Enqueue implements moduleapi.SpawnPlan.
func (p *plan) Enqueue(ctx context.Context, tx pgx.Tx) (moduleapi.Spawned, error) {
	p.mu.Lock()
	if p.used {
		p.mu.Unlock()
		return moduleapi.Spawned{}, errors.New("spawn: SpawnPlan.Enqueue may only be called once")
	}
	p.used = true
	p.mu.Unlock()
	req, q := p.req, sqlc.New(tx)
	ownerName := strings.TrimSpace(req.OwnerName)
	userID, err := db.ParseUUID(strings.TrimSpace(req.OwnerID))
	if err != nil {
		return moduleapi.Spawned{}, fmt.Errorf("spawn: owner %q is no users.id: %w", req.OwnerID, err)
	}
	u, err := q.GetUserByID(ctx, userID)
	if err != nil {
		return moduleapi.Spawned{}, fmt.Errorf("read the owner: %w", err)
	}
	if !p.keepName && ownerName != "" && ownerName != u.DisplayName {
		renamed, err := q.UpdateUserContact(ctx, sqlc.UpdateUserContactParams{ID: u.ID, Email: u.Email, DisplayName: ownerName})
		if err != nil {
			return moduleapi.Spawned{}, fmt.Errorf("rename the owner: %w", err)
		}
		u.DisplayName = renamed.DisplayName
	}
	owner := moduleapi.Person{ID: db.FormatUUID(u.ID), Email: u.Email, Name: cmp.Or(u.DisplayName, u.Email)}
	prompt := strings.TrimSpace(req.Prompt)
	title := firstNonEmpty(strings.TrimSpace(req.Title), prompt, p.vesselName)
	out := moduleapi.Spawned{VesselName: p.vesselName}
	if req.Chat != nil {
		var err error
		if out.ChatID, err = p.openChat(ctx, tx, db.FormatUUID(userID), title, prompt); err != nil {
			if req.Chat.Required {
				return moduleapi.Spawned{}, fmt.Errorf("open the vessel's chat: %w", err)
			}
			slog.WarnContext(ctx, "spawn: opening the vessel's chat failed", "vessel", p.vesselName, "err", err)
		}
	}
	if req.Tracked != nil {
		cardID, err := p.s.items.TrackSpawnedTx(ctx, tx, productitems.SpawnedWork{
			VesselName: p.vesselName, Title: title, Brief: prompt, OwnerID: userID, Owner: owner,
		})
		if err != nil {
			return moduleapi.Spawned{}, fmt.Errorf("track the vessel's work: %w", err)
		}
		out.CardID = db.FormatUUID(cardID)
	}
	sharedEver := false
	if req.From != nil {
		st, err := q.VesselSharedPolicyState(ctx, sqlc.VesselSharedPolicyStateParams{
			VesselName: strings.TrimSpace(req.From.Vessel),
			OwnerID:    userID,
		})
		if err != nil {
			return moduleapi.Spawned{}, fmt.Errorf("resolve parent shared state: %w", err)
		}
		sharedEver = st.Shared
	}
	if p.s.Paused != nil {
		if maintErr := p.s.Paused(ctx, ""); maintErr != nil {
			blocked := sharedEver
			if !blocked && strings.TrimSpace(req.Resume) != "" {
				st, err := q.VesselSharedPolicyState(ctx, sqlc.VesselSharedPolicyStateParams{
					VesselName: strings.TrimSpace(req.Resume),
					OwnerID:    userID,
				})
				if err != nil {
					return moduleapi.Spawned{}, fmt.Errorf("resolve resumed vessel shared state: %w", err)
				}
				blocked = st.Shared
			}
			if blocked {
				return moduleapi.Spawned{}, &moduleapi.SpawnError{
					Status:  http.StatusServiceUnavailable,
					Code:    "maintenance",
					Message: maintErr.Error(),
					Err:     maintErr,
				}
			}
		}
	}
	spec, err := json.Marshal(p.intentSpec(prompt, owner))
	if err != nil {
		return moduleapi.Spawned{}, err
	}
	if err := q.EnqueueSpawn(ctx, sqlc.EnqueueSpawnParams{
		Name: p.vesselName, OwnerID: userID, SpawnSpec: spec, SharedEver: sharedEver,
	}); err != nil {
		return moduleapi.Spawned{}, fmt.Errorf("enqueue the vessel's spawn: %w", err)
	}
	return out, nil
}

func (p *plan) intentSpec(prompt string, owner moduleapi.Person) vessel.IntentSpec {
	req := p.req
	spec := vessel.IntentSpec{
		Model:          strings.TrimSpace(req.Model),
		Provider:       strings.TrimSpace(req.Provider),
		Harness:        strings.TrimSpace(req.Harness),
		Effort:         strings.TrimSpace(req.Effort),
		AgentMode:      strings.TrimSpace(req.AgentMode),
		Prompt:         prompt,
		OwnerID:        owner.ID,
		OwnerName:      owner.Name,
		OwnerEmail:     owner.Email,
		CredentialRefs: p.refs,
		Profile:        req.Profile,
		Snapshot:       p.snapshot,
		Annotations:    p.annotations,
	}
	if !machineprofile.IsStandard(req.Machine) {
		spec.Machine = strings.TrimSpace(req.Machine)
	}
	for _, r := range req.Repos {
		spec.Repos = append(spec.Repos, vessel.IntentRepo{URL: r.URL, Branch: r.Branch})
	}
	if src := strings.TrimSpace(req.Source); src != "" {
		spec.Labels = map[string]string{SourceLabel: src}
	}
	return spec
}

// openChat opens the vessel's chat in a savepoint, so a chat that fails to open is rolled
// back on its own and an optional one leaves the spawn going.
func (p *plan) openChat(ctx context.Context, tx pgx.Tx, authorID, title, prompt string) (string, error) {
	c := p.req.Chat
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	parentChat := c.ParentChatID
	if parentChat == "" && c.ParentVessel != "" {
		pv := c.ParentVessel
		row, lookupErr := sqlc.New(sp).GetChatBySourceKey(ctx, sqlc.GetChatBySourceKeyParams{
			Source: chatstore.SourceDashboard, ExternalKey: &pv,
		})
		if lookupErr != nil && !errors.Is(lookupErr, pgx.ErrNoRows) {
			_ = sp.Rollback(ctx)
			return "", lookupErr
		}
		if lookupErr == nil {
			parentChat = row.ID
		}
	}
	id, err := p.s.chats.LinkGraduatedChildChatTx(ctx, sp, authorID, p.vesselName, title,
		firstNonEmpty(strings.TrimSpace(c.Seed), prompt), parentChat)
	if h := c.History; err == nil && h != nil {
		err = p.s.chats.CopyHistoryTx(ctx, sp, h.FromChatID, id, h.Note, chatstore.MsgAction{
			Kind: h.Action.Kind, URL: h.Action.URL, Label: h.Action.Label, Ref: h.Action.Ref,
		})
	}
	if err == nil && (c.Archived || c.Completed) {
		err = closeChat(ctx, sqlc.New(sp), id, c)
	}
	if err == nil && c.Unlisted {
		err = sqlc.New(sp).SetChatUnlisted(ctx, sqlc.SetChatUnlistedParams{ID: id, Unlisted: true})
	}
	if err == nil && c.Taint != "" {
		err = sqlc.New(sp).SetChatTaint(ctx, sqlc.SetChatTaintParams{ID: id, Taint: c.Taint})
	}
	if err == nil && (c.PRsOpenReady || parentChat != "") {
		err = sqlc.New(sp).SetChatPRsOpenReady(ctx, sqlc.SetChatPRsOpenReadyParams{ID: id, Forced: c.PRsOpenReady, ParentID: parentChat})
	}
	if err == nil {
		err = sp.Commit(ctx)
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		return "", err
	}
	return id, nil
}

func closeChat(ctx context.Context, q *sqlc.Queries, cid string, c *moduleapi.SpawnChat) error {
	if c.Archived {
		if err := q.SetChatStatus(ctx, sqlc.SetChatStatusParams{ID: cid, Status: chatstore.StatusArchived}); err != nil {
			return err
		}
	}
	if c.Completed {
		return q.CompleteChat(ctx, cid)
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

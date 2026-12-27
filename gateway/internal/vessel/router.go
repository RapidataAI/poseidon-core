// Package vessel routes chats to long-lived Vessel CRs.
//
// Each chat outside the dashboard runs on one Vessel, named when the chat claims
// it (chatstore.ClaimChatVessel). The first message in the chat creates
// the Vessel with `Spec.Prompt` set; follow-up messages append to the Vessel's
// delivery queue (`Status.PendingPrompts`) and stamp `LastActivityTime` (see
// EnqueuePrompt). The operator drains the queue into the agent's tmux session
// once the pod is up — waking a Sleeping vessel by recreating the pod against
// the retained PVC first. The gateway never execs into pods; only the operator
// holds pods/exec.
//
// All Router-created Vessels run in `cli` mode, the only Vessel mode.
package vessel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// ErrNoUserCredentials means a vessel's owner lacks a credential its agent needs. Callers match it with
// errors.Is; the refusing module's *moduleapi.SpawnError carries the words.
var ErrNoUserCredentials = moduleapi.ErrNoCredentials

// NoUserCredsMessage is the human-facing instruction for ErrNoUserCredentials,
// worded once here so Chat and the dashboard say the same thing.
const NoUserCredsMessage = moduleapi.NoCredentialsMessage

// ErrCredentialsRequired means a reassigned vessel awaits its new owner's credentials
// (or its previous pod has not exited yet) and must not be woken or queued.
var ErrCredentialsRequired = errors.New("session awaits the new owner's credentials before waking")

// CredResolver is the per-user credential store a spawned vessel mounts from: the owner's own
// credentials their agent's module picks, and the model keys it bills against (*usercreds.Store).
type CredResolver = agents.Store

// Router creates and wakes Vessels for chats.
type Router struct {
	K8s           client.Client
	Namespace     string
	VesselImage   string
	PlatformImage string
	// ExposedPorts go on every vessel it creates (vesselspec.Exposures).
	ExposedPorts []poseidonv1alpha1.ExposedPort
	// Modules are the running modules' vessel images and the ports they expose (ModuleVessels); nil adds none.
	Modules        func() ([]poseidonv1alpha1.ModuleImage, []poseidonv1alpha1.ExposedPort)
	CredentialRefs []poseidonv1alpha1.CredentialRef
	StorageSize    string
	TimeoutMinutes int32
	// Creds resolves the vessel owner's credentials by users.id; nil mounts none of them.
	Creds CredResolver
	// Items dual-writes the lineage and work-state the Router sets on the Vessel CR into the
	// product-item board; nil only on a test Router, where the CR is the sole record.
	Items *productitems.Store
	// Metrics carries the gateway's custom instruments (pkg/obs). Nil-safe:
	// unset (tests, local dev) means every recording is a no-op.
	Metrics *obs.GatewayMetrics
	// Packs pins each new vessel's pack snapshot. Nil-safe: nil leaves the pin to first boot.
	Packs *packs.Resolver
	// CreateHooks shape every vessel this router builds (the write-run runner); nil runs none.
	CreateHooks *vesselhooks.Hooks
	// Agents says who serves a provider, harness or model and what a vessel on it mounts; nil is core's.
	Agents *agents.Registry
	// DefaultHarness runs every vessel this router creates; "" refuses them (agents.ErrNoHarness).
	DefaultHarness poseidonv1alpha1.VesselHarness
	// Profile finds the vessel profile a running module declares; nil pins every profile without web.
	Profile func(name string) (moduleapi.Profile, bool)
	// Paused refuses work for an owner while maintenance is on (maintenance.Store.Check); nil never does.
	Paused func(ctx context.Context, ownerID string) error
	// SharedVessel reports whether a vessel is shared beyond its owner (drops admin maintenance exemption).
	SharedVessel func(ctx context.Context, vessel, ownerID string) (bool, error)
	// OwnChats finds the chat row a vessel about to be created already has (chatstore.Store.OwnChatID);
	// nil, or no row, mints the id the row takes later.
	OwnChats func(ctx context.Context, vessel string, origin chatsession.Origin) (string, error)
}

func (r *Router) paused(ctx context.Context, ownerID string) error {
	if r.Paused == nil {
		return nil
	}
	return r.Paused(ctx, ownerID)
}

// PausedVessel checks maintenance for a vessel, dropping admin exemption when the vessel is shared.
func (r *Router) PausedVessel(ctx context.Context, vesselName, ownerID string) error {
	if err := r.paused(ctx, ownerID); err != nil {
		return err
	}
	if maintErr := r.paused(ctx, ""); maintErr != nil && r.SharedVessel != nil {
		if shared, err := r.SharedVessel(ctx, vesselName, ownerID); err != nil || shared {
			return maintErr
		}
	}
	return nil
}

// NewName mints a fresh vessel name; no name is ever minted twice.
func NewName() string {
	return ids.NewVessel(time.Now())
}

// EnsureForChat gets, wakes, or creates the Vessel for origin's chat; isNew=true means the
// opening prompt is staged in Spec.Prompt and must not also be enqueued.
func (r *Router) EnsureForChat(
	ctx context.Context,
	name string, origin chatsession.Origin, prompt string,
	promptImages []poseidonv1alpha1.QueuedImage,
	agentMode poseidonv1alpha1.VesselAgentMode,
	owner moduleapi.Person,
) (*poseidonv1alpha1.Vessel, bool, error) {
	key := client.ObjectKey{Namespace: r.Namespace, Name: name}

	var existing poseidonv1alpha1.Vessel
	err := r.K8s.Get(ctx, key, &existing)
	switch {
	case err == nil:
		if vesselspec.ReassignBlocked(&existing) {
			return nil, false, ErrCredentialsRequired
		}
		if existing.Status.Phase != poseidonv1alpha1.VesselPhaseRunning {
			if err := r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
				if vesselspec.ReassignBlocked(v) {
					return false, ErrCredentialsRequired
				}
				if v.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
					existing = *v
					return false, nil
				}
				now := metav1.Now()
				v.Status.LastActivityTime = &now
				existing = *v
				return true, nil
			}); err != nil {
				if errors.Is(err, ErrCredentialsRequired) {
					return nil, false, err
				}
				slog.WarnContext(ctx, "touch activity failed", "name", name, "error", err)
			}
		}
		return &existing, false, nil

	case kerrors.IsNotFound(err):
		v, created, cerr := r.create(ctx, name, origin, prompt, promptImages, agentMode, owner)
		if kerrors.IsAlreadyExists(cerr) {
			if err := r.K8s.Get(ctx, key, &existing); err != nil {
				return nil, false, fmt.Errorf("get existing vessel %s after race: %w", name, err)
			}
			return &existing, false, nil
		}
		return v, created, cerr

	default:
		return nil, false, fmt.Errorf("get vessel %s: %w", name, err)
	}
}

func (r *Router) defaults() vesselspec.Defaults {
	d := vesselspec.Defaults{
		Namespace:      r.Namespace,
		Image:          r.VesselImage,
		PlatformImage:  r.PlatformImage,
		ExposedPorts:   r.ExposedPorts,
		CredentialRefs: r.CredentialRefs,
		StorageSize:    r.StorageSize,
		TimeoutMinutes: r.TimeoutMinutes,
	}
	if r.Modules != nil {
		images, ports := r.Modules()
		d.ModuleImages = images
		d.ExposedPorts = slices.Clone(d.ExposedPorts)
		for _, p := range ports {
			// The deployment's own port of the same name or number wins; the module's server goes unexposed.
			taken := slices.ContainsFunc(d.ExposedPorts, func(q poseidonv1alpha1.ExposedPort) bool {
				return q.Name == p.Name || q.Port == p.Port
			})
			if !taken && len(d.ExposedPorts) < vesselspec.MaxExposedPorts {
				d.ExposedPorts = append(d.ExposedPorts, p)
			}
		}
	}
	return d
}

// ErrNoOwner is a vessel asked for without the users.id it works for.
var ErrNoOwner = errors.New("vessel: no owner id")

// CreateVessel builds a Vessel CR from r's defaults and opts, then creates it in Kubernetes.
// Profiled vessels never inherit shared CredentialRefs.
func (r *Router) CreateVessel(ctx context.Context, opts vesselspec.Options, keepWarm bool) (*poseidonv1alpha1.Vessel, error) {
	if opts.Harness == "" {
		return nil, fmt.Errorf("create vessel %s: %w", opts.Name, agents.ErrNoHarness)
	}
	if strings.TrimSpace(opts.OwnerID) == "" {
		return nil, fmt.Errorf("create vessel %s: %w", opts.Name, ErrNoOwner)
	}
	defaults := r.defaults()
	if opts.Profile != "" {
		defaults.CredentialRefs = nil
		if opts.CredentialRefs == nil {
			opts.CredentialRefs = []poseidonv1alpha1.CredentialRef{}
		}
	}
	annotations := map[string]string{chatsession.ChatSpaceAnnotation: chatsession.DashboardChatSpace}
	maps.Copy(annotations, opts.Annotations)
	opts.Annotations = annotations
	if opts.Chat == "" {
		id, err := r.ownChatID(ctx, opts.Name, annotations)
		if err != nil {
			return nil, fmt.Errorf("create vessel %s: %w", opts.Name, err)
		}
		opts.Chat = id
	}
	if opts.Traceparent == "" {
		opts.Traceparent = obs.Traceparent(ctx)
	}
	v := r.CreateHooks.New(ctx, defaults, opts)
	v.Spec.KeepWarm = keepWarm
	if err := r.K8s.Create(ctx, v); err != nil {
		return nil, err
	}
	return v, nil
}

// ownChatID is the id of the chat a new vessel is created for: the row it already has, else a fresh one.
func (r *Router) ownChatID(ctx context.Context, name string, ann map[string]string) (string, error) {
	if r.OwnChats != nil {
		origin := chatsession.Origin{Source: ann[chatsession.SourceAnnotation], Key: ann[chatsession.KeyAnnotation]}
		id, err := r.OwnChats(ctx, name, origin)
		if err != nil || id != "" {
			return id, err
		}
	}
	return ids.NewChat(time.Now()), nil
}

func (r *Router) create(
	ctx context.Context,
	name string, origin chatsession.Origin, prompt string,
	promptImages []poseidonv1alpha1.QueuedImage,
	agentMode poseidonv1alpha1.VesselAgentMode,
	owner moduleapi.Person,
) (*poseidonv1alpha1.Vessel, bool, error) {
	return r.createWithVCS(ctx, name, origin, "", prompt, promptImages, agentMode, owner)
}

func (r *Router) createWithVCS(
	ctx context.Context,
	name string, origin chatsession.Origin, vcsProvider, prompt string,
	promptImages []poseidonv1alpha1.QueuedImage,
	agentMode poseidonv1alpha1.VesselAgentMode,
	owner moduleapi.Person,
) (*poseidonv1alpha1.Vessel, bool, error) {
	labels := map[string]string{}
	isChat := origin != chatsession.Origin{}
	var annotations map[string]string
	if isChat {
		var err error
		if annotations, err = origin.Annotations(); err != nil {
			return nil, false, fmt.Errorf("create vessel %s: %w", name, err)
		}
		labels[obs.SourceLabel] = "chat"
	} else {
		labels[obs.SourceLabel] = "vcs"
		if p := strings.TrimSpace(vcsProvider); p != "" {
			annotations = map[string]string{"poseidon.codes/vcs-provider": p}
		}
	}

	if err := r.paused(ctx, owner.ID); err != nil {
		return nil, false, err
	}
	defHarness, provider, model := agents.DefaultAgent(string(r.DefaultHarness))
	sel := moduleapi.AgentSelection{Provider: provider, Harness: defHarness, Model: model}
	credRefs, err := r.credRefsFor(ctx, owner.ID, sel, moduleapi.ViaSpawner)
	if err != nil {
		return nil, false, fmt.Errorf("create vessel %s: %w", name, err)
	}

	vessel, err := r.CreateVessel(ctx, vesselspec.Options{
		Name:           name,
		AgentMode:      agentMode,
		Model:          model,
		Provider:       poseidonv1alpha1.VesselProvider(provider),
		Harness:        poseidonv1alpha1.VesselHarness(defHarness),
		Prompt:         prompt,
		PromptImages:   promptImages,
		OwnerID:        owner.ID,
		OwnerName:      owner.Name,
		OwnerEmail:     owner.Email,
		CredentialRefs: credRefs,
		Labels:         labels,
		Annotations:    annotations,
		Snapshot:       r.Packs.ResolveOrUnpinned(ctx, owner.ID),
	}, false)
	if err != nil {
		return nil, false, fmt.Errorf("create vessel %s: %w", name, err)
	}
	// Chat vessels mirror onto the board lazily; GitHub summons are tracked work immediately.
	if !isChat {
		r.mirrorVessel(ctx, vessel)
	}
	slog.InfoContext(ctx, "created vessel", "name", name, "source", origin.Source, "key", origin.Key)
	return vessel, true, nil
}

// SpawnCliVessel mints a fresh dashboard-owned cli-mode Vessel without mirroring it to the board.
func (r *Router) SpawnCliVessel(ctx context.Context, owner moduleapi.Person) (*poseidonv1alpha1.Vessel, error) {
	if err := r.paused(ctx, owner.ID); err != nil {
		return nil, err
	}
	name := NewName()
	defHarness, provider, model := agents.DefaultAgent(string(r.DefaultHarness))
	sel := moduleapi.AgentSelection{Provider: provider, Harness: defHarness, Model: model}
	credRefs, err := r.credRefsFor(ctx, owner.ID, sel, moduleapi.ViaDashboard)
	if err != nil {
		return nil, fmt.Errorf("spawn cli vessel %s: %w", name, err)
	}
	vessel, err := r.CreateVessel(ctx, vesselspec.Options{
		Name:           name,
		AgentMode:      poseidonv1alpha1.VesselAgentModeBuild,
		Model:          model,
		Provider:       poseidonv1alpha1.VesselProvider(provider),
		Harness:        poseidonv1alpha1.VesselHarness(defHarness),
		OwnerID:        owner.ID,
		OwnerName:      owner.Name,
		OwnerEmail:     owner.Email,
		CredentialRefs: credRefs,
		Snapshot:       r.Packs.ResolveOrUnpinned(ctx, owner.ID),
	}, false)
	if err != nil {
		return nil, fmt.Errorf("spawn cli vessel %s: %w", name, err)
	}
	slog.InfoContext(ctx, "spawned dashboard cli vessel", "name", name, "owner", owner.ID)
	return vessel, nil
}

// credRefsFor returns the credential refs a vessel on sel owned by ownerID mounts: the shared
// defaults, what its agent's module takes from the owner's credentials, and the keys sel bills. A
// lookup failure returns its own error so the caller says "try again" rather than send the owner to Settings.
func (r *Router) credRefsFor(ctx context.Context, ownerID string, sel moduleapi.AgentSelection,
	via moduleapi.SpawnVia,
) ([]poseidonv1alpha1.CredentialRef, error) {
	if se := r.Agents.Check(sel); se != nil {
		return nil, se
	}
	if ownerID == "" {
		return nil, ErrNoUserCredentials
	}
	var store agents.Store
	if r.Creds != nil {
		store = r.Creds
	}
	out, refuse, err := r.Agents.MountAll(ctx, store, sel, via, ownerID, agents.Pick{},
		slices.Clone(r.CredentialRefs))
	if err != nil {
		return nil, fmt.Errorf("look up credentials for user %s: %w", ownerID, err)
	}
	if refuse != nil {
		return nil, refuse
	}
	return out, nil
}

// SameOwner reports whether caller and target belong to the same owner: the same users.id.
func SameOwner(callerID, targetID string) bool {
	return callerID != "" && callerID == targetID
}

// CreateForVCS creates a cli-mode Vessel tagged source=vcs and, when non-empty, its provider annotation.
func (r *Router) CreateForVCS(
	ctx context.Context,
	provider, prompt string, owner moduleapi.Person,
) (*poseidonv1alpha1.Vessel, error) {
	name := NewName()
	v, _, err := r.createWithVCS(ctx, name, chatsession.Origin{}, provider, prompt, nil,
		poseidonv1alpha1.VesselAgentModeBuild, owner)
	return v, err
}

// BlockedDismissAnnotation records that the owner acknowledged the session's
// current blocked state from the inbox. Its value is the block signature that
// was dismissed (see attention.BlockState); the inbox suppresses the blocked item
// only while the live signature still matches, so a new closed PR or a crash
// re-surfaces it. It's gateway-owned board metadata (the operator only writes
// status), so a plain merge-patch is durable across sleep/wake.
const BlockedDismissAnnotation = "poseidon.codes/blocked-dismissed"

// DismissBlock records sig as the owner's acknowledged block, only when ownerID owns the vessel.
func (r *Router) DismissBlock(ctx context.Context, name, ownerID, sig string) error {
	v, err := r.vesselByName(ctx, name)
	if err != nil || v == nil || v.Spec.OwnerID != ownerID {
		return err
	}
	patched := v.DeepCopy()
	if patched.Annotations == nil {
		patched.Annotations = map[string]string{}
	}
	patched.Annotations[BlockedDismissAnnotation] = sig
	return r.K8s.Patch(ctx, patched, client.MergeFrom(v))
}

// QuestionDismissAnnotation records the attention.QuestionSignature the owner last
// dismissed: every question ID pending at that moment stays hidden, a new ID re-surfaces
// (attention.Waiting). Like the blocked dismissal it's gateway-owned board metadata,
// durable across sleep/wake.
const QuestionDismissAnnotation = "poseidon.codes/question-dismissed"

// DraftPRDismissAnnotationPrefix marks one of the session's open draft pull
// requests (identified by the DraftPRHash suffix) as cleared from the owner's
// inbox. Unlike the blocked/question dismissals this is keyed per PR rather than
// on a signature, because a vessel can carry one draft per repo it touched and
// the owner clears them one at a time.
//
// It is also the only way a draft card can leave the inbox without the PR
// itself moving: the bucket reads a per-vessel mirror written by the
// `pull_request` webhook, and a PR that no longer exists on GitHub (a bad
// creation-time link) emits no event that could ever clear it — while a 404 is
// not usable as the clearing signal either, since GitHub answers the same 404
// for a PR that exists but the token cannot see. The dismissal is permanent for
// that PR number; a later PR gets its own card.
const DraftPRDismissAnnotationPrefix = "poseidon.codes/draft-pr-dismissed-"

// DraftPRHash produces the short hash identifying one (repo, number) pull
// request in the draft-dismissal annotation key. A repo slug carries a "/" and
// blows the key's 63-char budget, so it is hashed; the annotation's *value*
// carries the readable "repo#number" for
// `kubectl describe`.
func DraftPRHash(repo string, number int) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d", repo, number))
	return hex.EncodeToString(h[:7])
}

// VesselGone reports whether the named Vessel was deleted (vessels.gone_at); a name claimed
// but not created yet is not gone, and neither is one an error leaves unknown.
func (r *Router) VesselGone(ctx context.Context, name string) bool {
	if !r.hasItems() {
		return false
	}
	gone, err := r.Items.GoneVessels(ctx, []string{name})
	return err == nil && gone[name]
}

// VesselActive reports whether the named Vessel exists and has not failed, so a channel
// thread's next message is a follow-up its agent already has the context for.
func (r *Router) VesselActive(ctx context.Context, name string) bool {
	var v poseidonv1alpha1.Vessel
	key := client.ObjectKey{Namespace: r.Namespace, Name: name}
	if err := r.K8s.Get(ctx, key, &v); err != nil {
		return false
	}
	return v.Status.Phase != poseidonv1alpha1.VesselPhaseFailed
}

func (r *Router) updateStatus(ctx context.Context, name string, mutate func(*poseidonv1alpha1.Vessel) (bool, error)) error {
	key := client.ObjectKey{Namespace: r.Namespace, Name: name}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var v poseidonv1alpha1.Vessel
		if err := r.K8s.Get(ctx, key, &v); err != nil {
			return fmt.Errorf("get vessel %s: %w", name, err)
		}
		changed, err := mutate(&v)
		if err != nil || !changed {
			return err
		}
		return r.K8s.Status().Update(ctx, &v)
	})
}

// ErrNoChat is a chat id the vessel does not host.
var ErrNoChat = errors.New("the vessel hosts no such chat")

// target names where a queued item goes: a chat id, resolved to its pane on the live CR, or a pane.
type target struct {
	chat, pane string
	byChat     bool
}

// toChat targets chat id; toPane targets a pane a hook or a stored row named.
func toChat(id string) target   { return target{chat: id, byChat: true} }
func toPane(pane string) target { return target{pane: pane} }

func (t target) paneOn(v *poseidonv1alpha1.Vessel) (string, error) {
	if !t.byChat {
		if t.pane != "" {
			if err := harness.ValidateSessionKey(t.pane); err != nil {
				return "", err
			}
		}
		return t.pane, nil
	}
	c, ok := v.Chat(t.chat)
	if !ok {
		return "", ErrNoChat
	}
	return c.Session, nil
}

func (r *Router) enqueuePrompt(ctx context.Context, name string, to target, qp poseidonv1alpha1.QueuedPrompt, checkPaused bool) error {
	return r.enqueueTaken(ctx, name, to, checkPaused, func(*poseidonv1alpha1.Vessel) (poseidonv1alpha1.QueuedPrompt, error) {
		return qp, nil
	})
}

// enqueueTaken queues the prompt take reads off the live vessel, in the same status write. An item that
// starts a turn cancels its chat's scheduled limit resume.
func (r *Router) enqueueTaken(ctx context.Context, name string, to target, checkPaused bool,
	take func(*poseidonv1alpha1.Vessel) (poseidonv1alpha1.QueuedPrompt, error)) error {
	return r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if checkPaused {
			if err := r.PausedVessel(ctx, v.Name, v.Spec.OwnerID); err != nil {
				return false, err
			}
		}
		if vesselspec.ReassignBlocked(v) {
			return false, ErrCredentialsRequired
		}
		pane, err := to.paneOn(v)
		if err != nil {
			return false, err
		}
		item, err := take(v)
		if err != nil {
			return false, err
		}
		if item.Prompt != "" || item.Approve || item.SelectOption != nil {
			if chat, ok := v.ChatOfSession(pane); ok {
				v.UpdateChat(chat, func(c *poseidonv1alpha1.VesselChat) bool {
					c.LimitResumeAt = nil
					return true
				})
			}
		}
		now := metav1.Now()
		item.SessionKey = pane
		item.ID = string(uuid.NewUUID())
		item.QueuedAt = now
		v.Status.PendingPrompts = append(v.Status.PendingPrompts, item)
		v.Status.LastActivityTime = &now
		return true, nil
	})
}

// TouchActivity stamps Status.LastActivityTime via an optimistic-locked patch, skipping reassign-blocked vessels.
func (r *Router) TouchActivity(ctx context.Context, name string) {
	r.touchActivity(ctx, name, nil)
}

// TouchActivityChecked is TouchActivity returning true iff the live status patch succeeded.
func (r *Router) TouchActivityChecked(ctx context.Context, name string) bool {
	return r.touchActivity(ctx, name, nil)
}

// TouchActivityForOwner stamps Status.LastActivityTime only when the live vessel is not
// reassign-blocked and matches the caller's owner; returns true iff the patch succeeded.
func (r *Router) TouchActivityForOwner(ctx context.Context, name, callerID string) bool {
	return r.touchActivity(ctx, name, func(v *poseidonv1alpha1.Vessel) bool {
		return SameOwner(callerID, v.Spec.OwnerID)
	})
}

func (r *Router) touchActivity(ctx context.Context, name string, allow func(*poseidonv1alpha1.Vessel) bool) bool {
	key := client.ObjectKey{Namespace: r.Namespace, Name: name}
	var touched bool
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		touched = false
		var v poseidonv1alpha1.Vessel
		if err := r.K8s.Get(ctx, key, &v); err != nil {
			return err
		}
		if vesselspec.ReassignBlocked(&v) || (allow != nil && !allow(&v)) {
			return nil
		}
		base := v.DeepCopy()
		now := metav1.Now()
		v.Status.LastActivityTime = &now
		if err := r.K8s.Status().Patch(ctx, &v, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		touched = true
		return nil
	}); err != nil {
		if kerrors.IsNotFound(err) {
			slog.DebugContext(ctx, "touch activity: vessel not found", "name", name)
		} else {
			slog.WarnContext(ctx, "touch activity: patch failed", "name", name, "error", err)
		}
		return false
	}
	return touched
}

// SetRunHeartbeat stamps Status.RunHeartbeat to prevent idle-sleep under a running write-run.
func (r *Router) SetRunHeartbeat(ctx context.Context, name string, at *metav1.Time) error {
	return r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if at == nil && v.Status.RunHeartbeat == nil {
			return false, nil
		}
		v.Status.RunHeartbeat = at
		return true, nil
	})
}

// RequestRestart forces the vessel through the operator's sleep→wake path to recreate its pod
// against its retained PVC. Returns nil for a vessel that is already gone.
func (r *Router) RequestRestart(ctx context.Context, name string) error {
	err := r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if vesselspec.NeedsOwnerCredential(v) {
			return false, ErrCredentialsRequired
		}
		MarkRestart(v, metav1.Now())
		return true, nil
	})
	if kerrors.IsNotFound(err) {
		return nil
	}
	if errors.Is(err, ErrCredentialsRequired) {
		return err
	}
	if err != nil {
		return fmt.Errorf("request restart %s: %w", name, err)
	}
	return nil
}

// MarkRestart sets the status that makes the operator tear down v's pod and
// rebuild it off the PVC (see RequestRestart); the caller writes the status.
func MarkRestart(v *poseidonv1alpha1.Vessel, now metav1.Time) {
	v.Status.Phase = poseidonv1alpha1.VesselPhaseSleeping
	v.Status.LastActivityTime = &now
	v.Status.ClearBusyActivity(now)
}

// EnqueuePrompt queues a prompt for the vessel's own chat.
func (r *Router) EnqueuePrompt(ctx context.Context, name, prompt, source string) error {
	return r.enqueueUserPrompt(ctx, name, toPane(""), prompt, source, nil)
}

// EnqueuePromptWithImages queues a prompt carrying image references for the vessel's own chat.
func (r *Router) EnqueuePromptWithImages(ctx context.Context, name, prompt, source string, images []poseidonv1alpha1.QueuedImage) error {
	return r.enqueueUserPrompt(ctx, name, toPane(""), prompt, source, images)
}

// EnqueueChatPrompt queues a prompt, with optional image refs, for chat id.
func (r *Router) EnqueueChatPrompt(ctx context.Context, name, chatID, prompt, source string, images []poseidonv1alpha1.QueuedImage) error {
	return r.enqueueUserPrompt(ctx, name, toChat(chatID), prompt, source, images)
}

// EnqueuePanePrompt queues a prompt for whichever chat runs in pane, as a hook or a stored row names it.
func (r *Router) EnqueuePanePrompt(ctx context.Context, name, pane, prompt, source string) error {
	return r.enqueueUserPrompt(ctx, name, toPane(pane), prompt, source, nil)
}

// enqueueUserPrompt stamps LastActivityTime and reactivates finished work on a human follow-up.
func (r *Router) enqueueUserPrompt(ctx context.Context, name string, to target, prompt, source string,
	images []poseidonv1alpha1.QueuedImage) error {
	err := r.enqueuePrompt(ctx, name, to, poseidonv1alpha1.QueuedPrompt{
		Prompt: prompt,
		Source: source,
		Images: images,
	}, true)
	return r.queuedUserPrompt(ctx, name, source, err)
}

// queuedUserPrompt counts a person's prompt as queued or dropped by err, and on success pulls
// finished work back out of done.
func (r *Router) queuedUserPrompt(ctx context.Context, name, source string, err error) error {
	if err != nil {
		r.Metrics.RecordPromptDelivered(ctx, source, "dropped")
		return err
	}
	r.Metrics.RecordPromptDelivered(ctx, source, "queued")
	r.ReactivateOnUserPrompt(ctx, name, source)
	return nil
}

// ErrQuestionGone: the question was answered, dismissed or replaced before this answer.
var ErrQuestionGone = errors.New("the question is no longer open")

// EnqueueAnswer takes open question id off chat and queues prompt as its answer in one status
// write, so a refused enqueue keeps the question and two answers cannot both land.
func (r *Router) EnqueueAnswer(ctx context.Context, name, chatID, id, prompt string) error {
	err := r.enqueueTaken(ctx, name, toChat(chatID), true, func(v *poseidonv1alpha1.Vessel) (poseidonv1alpha1.QueuedPrompt, error) {
		c, _ := v.Chat(chatID)
		open := slices.ContainsFunc(attention.OpenQuestions(v, v.Annotations[QuestionDismissAnnotation]),
			func(q poseidonv1alpha1.VesselPendingQuestion) bool { return q.ID == id && q.SessionKey == c.Session })
		at := slices.IndexFunc(v.Status.PendingQuestions, func(q poseidonv1alpha1.VesselPendingQuestion) bool {
			return q.ID == id
		})
		if !open || at < 0 {
			return poseidonv1alpha1.QueuedPrompt{}, ErrQuestionGone
		}
		v.Status.PendingQuestions = slices.Delete(v.Status.PendingQuestions, at, at+1)
		v.UpdateChat(chatID, func(c *poseidonv1alpha1.VesselChat) bool {
			c.WaitingReason = ""
			return true
		})
		return poseidonv1alpha1.QueuedPrompt{Prompt: prompt, Source: "answer"}, nil
	})
	return r.queuedUserPrompt(ctx, name, "answer", err)
}

// ErrNothingUndelivered: the chat holds no prompt its delivery gave up on.
var ErrNothingUndelivered = errors.New("the chat holds no undelivered prompt")

// ResendUndelivered requeues the prompt chat id's delivery gave up on, as it was first queued.
func (r *Router) ResendUndelivered(ctx context.Context, name, chatID string) error {
	var source string
	err := r.enqueueTaken(ctx, name, toChat(chatID), true, func(v *poseidonv1alpha1.Vessel) (poseidonv1alpha1.QueuedPrompt, error) {
		c, _ := v.Chat(chatID)
		if c.Undelivered == nil {
			return poseidonv1alpha1.QueuedPrompt{}, ErrNothingUndelivered
		}
		qp := *c.Undelivered
		source = qp.Source
		v.UpdateChat(chatID, func(c *poseidonv1alpha1.VesselChat) bool {
			c.Undelivered = nil
			if c.WaitingKind == poseidonv1alpha1.WaitKindDeliveryFailed {
				now := metav1.Now()
				c.Activity, c.ActivitySince = poseidonv1alpha1.VesselActivityIdle, &now
				c.WaitingReason, c.WaitingKind = "", ""
			}
			return true
		})
		return qp, nil
	})
	if err != nil {
		return err
	}
	r.Metrics.RecordPromptDelivered(ctx, source, "queued")
	r.ReactivateOnUserPrompt(ctx, name, source)
	return nil
}

// InterruptChat queues an abort for chat id.
func (r *Router) InterruptChat(ctx context.Context, name, chatID string) error {
	return r.enqueuePrompt(ctx, name, toChat(chatID), poseidonv1alpha1.QueuedPrompt{Interrupt: true}, false)
}

// ApproveChatPlan queues the plan-review approval for chat id.
func (r *Router) ApproveChatPlan(ctx context.Context, name, chatID string) error {
	return r.enqueuePrompt(ctx, name, toChat(chatID), poseidonv1alpha1.QueuedPrompt{Approve: true, Source: "approve-plan"}, false)
}

// SelectChatOption queues a dialog answer for chat id.
func (r *Router) SelectChatOption(ctx context.Context, name, chatID string, index int32) error {
	idx := index
	return r.enqueuePrompt(ctx, name, toChat(chatID), poseidonv1alpha1.QueuedPrompt{SelectOption: &idx, Source: "answer-dialog"}, false)
}

// CompactChat queues a context compaction for chat id.
func (r *Router) CompactChat(ctx context.Context, name, chatID string) error {
	return r.enqueuePrompt(ctx, name, toChat(chatID), poseidonv1alpha1.QueuedPrompt{Compact: true, Source: "compact"}, false)
}

// RetitleChat queues a retitle of chat id, keeping only its newest digest.
func (r *Router) RetitleChat(ctx context.Context, name, chatID, digest string) error {
	return r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if vesselspec.ReassignBlocked(v) {
			return false, ErrCredentialsRequired
		}
		pane, err := toChat(chatID).paneOn(v)
		if err != nil {
			return false, err
		}
		now := metav1.Now()
		queue := slices.DeleteFunc(v.Status.PendingRetitles, func(q poseidonv1alpha1.QueuedRetitle) bool {
			return q.SessionKey == pane
		})
		v.Status.PendingRetitles = append(queue, poseidonv1alpha1.QueuedRetitle{
			SessionKey: pane,
			Digest:     digest,
			QueuedAt:   now,
		})
		v.Status.LastActivityTime = &now
		return true, nil
	})
}

// EnqueueRunDispatch appends a write-run execution to Status.PendingRuns and stamps LastActivityTime.
func (r *Router) EnqueueRunDispatch(ctx context.Context, name string, runID int64) error {
	return r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if vesselspec.ReassignBlocked(v) {
			return false, ErrCredentialsRequired
		}
		now := metav1.Now()
		v.Status.PendingRuns = append(v.Status.PendingRuns, poseidonv1alpha1.QueuedRun{
			RunID:    runID,
			QueuedAt: now,
		})
		v.Status.LastActivityTime = &now
		return true, nil
	})
}

// SetChatModel records chat id's model override without waking the pod.
func (r *Router) SetChatModel(ctx context.Context, name, chatID, model string) error {
	return r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if _, ok := v.Chat(chatID); !ok {
			return false, ErrNoChat
		}
		v.SetModel(chatID, model)
		return true, nil
	})
}

// SetChatEffort records chat id's effort override without waking the pod.
func (r *Router) SetChatEffort(ctx context.Context, name, chatID string, effort poseidonv1alpha1.VesselEffort) error {
	return r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if _, ok := v.Chat(chatID); !ok {
			return false, ErrNoChat
		}
		v.SetEffort(chatID, effort)
		return true, nil
	})
}

// SpecChat reads the live spec.chat of vessel name through reader, which must not serve Get from
// a cache (vesselcache only caches List): a vessel created a moment ago is the one asked about. "" for a vessel that does not exist.
func SpecChat(reader client.Reader, namespace string) func(ctx context.Context, name string) (string, error) {
	return func(ctx context.Context, name string) (string, error) {
		var v poseidonv1alpha1.Vessel
		if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &v); err != nil {
			return "", client.IgnoreNotFound(err)
		}
		return v.Spec.Chat, nil
	}
}

package agentapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// PodKeys caches each vessel's agent token for /auth/verify and HotMiddleware.
// When Vessels is wired to the informer cache, steady-state hot reads avoid kube-apiserver GETs.
type PodKeys struct {
	K8s       client.Reader
	Vessels   client.Reader
	Namespace string

	mu             sync.Mutex
	cache          map[string]podKey
	misses         map[string]missEntry
	tokenMisses    map[string]tokenMissEntry
	gen            map[string]uint64
	epoch          uint64
	forceLiveUntil map[string]forceLive
	forceLiveAll   bool
	sessionMisses  map[string]map[string]string
	vesselFlight   singleflight.Group
	tokenFlight    singleflight.Group
}

type podKey struct {
	uid           types.UID
	secretName    string
	ownerID       string
	credChangedAt string
	key           []byte
	until         time.Time
	reloadAfter   time.Time
}

type missEntry struct {
	err   error
	until time.Time
}

type tokenMissEntry struct {
	uid        types.UID
	secretName string
	err        error
	until      time.Time
}

type forceLive struct {
	until     time.Time
	minRV     string
	minUID    types.UID
	minSecret string
	minOwner  string
	minCred   string
	deleted   bool
}

const (
	podKeyTTL        = time.Minute
	podKeyMissTTL    = 5 * time.Second
	maxPodKeyEntries = 10_000
)

// maxForceLiveEntries bounds forceLiveUntil before falling back to persistent live reads; variable for tests.
var maxForceLiveEntries = maxPodKeyEntries

var (
	errAuthInvalidated = errors.New("vessel auth invalidated mid-flight")
	errReassignBlocked = errors.New("vessel awaits new owner's credentials")
	errUnknownVessel   = errors.New("unknown vessel")
)

// Invalidate evicts vessel's cached token, fences informer reads until catch-up, and aborts in-flight loads.
func (p *PodKeys) Invalidate(vessel string) {
	if p == nil || vessel == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	if p.gen == nil || len(p.gen) >= maxPodKeyEntries {
		p.epoch++
		p.gen = map[string]uint64{}
	}
	p.gen[vessel]++
	delete(p.cache, vessel)
	delete(p.misses, vessel)
	delete(p.tokenMisses, vessel)
	delete(p.sessionMisses, vessel)
	warnOverflow := false
	if !p.forceLiveAll {
		if p.forceLiveUntil == nil {
			p.forceLiveUntil = map[string]forceLive{}
		}
		// Install the fence atomically with gen++ and cache eviction before any unlocked pruning.
		p.forceLiveUntil[vessel] = forceLive{until: now.Add(podKeyMissTTL)}
		if len(p.forceLiveUntil) > maxForceLiveEntries {
			if p.Vessels != nil {
				snap := make(map[string]forceLive, len(p.forceLiveUntil)-1)
				for k, fl := range p.forceLiveUntil {
					if k != vessel {
						snap[k] = fl
					}
				}
				p.mu.Unlock()
				var stale []string
				for k := range snap {
					var iv poseidonv1alpha1.Vessel
					if err := p.Vessels.Get(context.Background(), client.ObjectKey{Namespace: p.Namespace, Name: k}, &iv); kerrors.IsNotFound(err) {
						stale = append(stale, k)
					}
				}
				p.mu.Lock()
				for _, k := range stale {
					if cur, ok := p.forceLiveUntil[k]; ok && cur == snap[k] {
						delete(p.forceLiveUntil, k)
					}
				}
			}
			if !p.forceLiveAll && len(p.forceLiveUntil) > maxForceLiveEntries {
				p.forceLiveUntil = nil
				p.forceLiveAll = true
				warnOverflow = true
			}
		}
	}
	p.mu.Unlock()
	if warnOverflow {
		slog.Warn("podkeys: fence map exceeded cap; switching to persistent live Vessel reads", "cap", maxForceLiveEntries)
	}
}

func (p *PodKeys) currentGen(vessel string) (uint64, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.epoch, p.gen[vessel]
}

func (p *PodKeys) genMatchesLocked(vessel string, epoch, gen uint64) bool {
	return p.epoch == epoch && p.gen[vessel] == gen
}

func authIdentityMatches(a, b *poseidonv1alpha1.Vessel) bool {
	return a.UID == b.UID &&
		a.Status.AuthTokenSecret == b.Status.AuthTokenSecret &&
		a.Spec.OwnerID == b.Spec.OwnerID &&
		a.Annotations[vesselspec.CredentialChangedAtAnnotation] == b.Annotations[vesselspec.CredentialChangedAtAnnotation]
}

func (p *PodKeys) tokenMatchesVessel(e podKey, v *poseidonv1alpha1.Vessel) bool {
	return e.uid == v.UID &&
		e.secretName == v.Status.AuthTokenSecret &&
		e.ownerID == v.Spec.OwnerID &&
		e.credChangedAt == v.Annotations[vesselspec.CredentialChangedAtAnnotation]
}

func tokenFlightKey(v *poseidonv1alpha1.Vessel, epoch, gen uint64) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%d",
		v.Name, v.UID, v.Status.AuthTokenSecret,
		v.Spec.OwnerID,
		v.Annotations[vesselspec.CredentialChangedAtAnnotation],
		epoch, gen)
}

func rvAtLeast(got, want string) (atLeast, strictlyNewer bool) {
	if got == "" || want == "" {
		return false, false
	}
	if got == want {
		return true, false
	}
	g, err1 := strconv.ParseUint(got, 10, 64)
	w, err2 := strconv.ParseUint(want, 10, 64)
	if err1 != nil || err2 != nil {
		return false, false
	}
	return g >= w, g > w
}

func informerCaughtUp(v *poseidonv1alpha1.Vessel, fl forceLive) bool {
	atLeast, newer := rvAtLeast(v.ResourceVersion, fl.minRV)
	if !atLeast {
		return false
	}
	if newer {
		return true
	}
	return v.UID == fl.minUID &&
		v.Status.AuthTokenSecret == fl.minSecret &&
		v.Spec.OwnerID == fl.minOwner &&
		v.Annotations[vesselspec.CredentialChangedAtAnnotation] == fl.minCred
}

// Key returns a copy of the named vessel's token, or nil when no such vessel has one.
func (p *PodKeys) Key(ctx context.Context, vessel string) ([]byte, error) {
	if p.Vessels != nil {
		_, key, _, _, _, err := p.resolveHot(ctx, vessel)
		if errors.Is(err, errUnknownVessel) || errors.Is(err, errReassignBlocked) ||
			errors.Is(err, errNoToken) || errors.Is(err, errAuthInvalidated) {
			return nil, nil
		}
		return slices.Clone(key), err
	}
	p.mu.Lock()
	e, ok := p.cache[vessel]
	p.mu.Unlock()
	if ok && time.Now().Before(e.until) {
		return slices.Clone(e.key), nil
	}
	startEpoch, startGen := p.currentGen(vessel)
	key, err, _ := p.tokenFlight.Do(fmt.Sprintf("direct\x00%s\x00%d\x00%d", vessel, startEpoch, startGen), func() (any, error) {
		return p.loadDirect(ctx, vessel, startEpoch, startGen)
	})
	if err != nil {
		return nil, err
	}
	return slices.Clone(key.([]byte)), nil
}

func (p *PodKeys) loadDirect(ctx context.Context, vessel string, startEpoch, startGen uint64) ([]byte, error) {
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var v poseidonv1alpha1.Vessel
	var key []byte
	err := p.K8s.Get(loadCtx, client.ObjectKey{Namespace: p.Namespace, Name: vessel}, &v)
	if err == nil && !vesselspec.ReassignBlocked(&v) {
		key, err = vesselToken(loadCtx, p.K8s, &v)
	}
	if err != nil && !kerrors.IsNotFound(err) && !errors.Is(err, errNoToken) {
		return nil, err
	}
	ttl := podKeyTTL
	if key == nil {
		ttl = podKeyMissTTL
	}
	p.mu.Lock()
	if !p.genMatchesLocked(vessel, startEpoch, startGen) {
		p.mu.Unlock()
		return nil, nil
	}
	if p.cache == nil || len(p.cache) > maxPodKeyEntries {
		p.cache = map[string]podKey{}
	}
	p.cache[vessel] = podKey{
		uid:           v.UID,
		secretName:    v.Status.AuthTokenSecret,
		ownerID:       v.Spec.OwnerID,
		credChangedAt: v.Annotations[vesselspec.CredentialChangedAtAnnotation],
		key:           slices.Clone(key),
		until:         time.Now().Add(ttl),
	}
	p.mu.Unlock()
	return key, nil
}

// resolveHot snapshots generation up front, reads the Vessel (informer unless fenced),
// and returns its validated token, whether it came from cache, and the generation snapshot.
func (p *PodKeys) resolveHot(ctx context.Context, vessel string) (*poseidonv1alpha1.Vessel, []byte, bool, uint64, uint64, error) {
	startEpoch, startGen := p.currentGen(vessel)
	v, err := p.readVessel(ctx, vessel, startEpoch, startGen)
	if err != nil {
		return nil, nil, false, startEpoch, startGen, err
	}
	if vesselspec.ReassignBlocked(v) {
		return nil, nil, false, startEpoch, startGen, errReassignBlocked
	}
	key, fromCache, err := p.tokenFor(ctx, v, startEpoch, startGen)
	if err != nil {
		return nil, nil, false, startEpoch, startGen, err
	}
	return v, key, fromCache, startEpoch, startGen, nil
}

func (p *PodKeys) readVessel(ctx context.Context, vessel string, startEpoch, startGen uint64) (*poseidonv1alpha1.Vessel, error) {
	now := time.Now()
	p.mu.Lock()
	globalForced := p.forceLiveAll
	fl, forced := p.forceLiveUntil[vessel]
	p.mu.Unlock()

	if p.Vessels == nil || globalForced || (forced && (now.Before(fl.until) || (!fl.deleted && fl.minRV == ""))) {
		return p.getLiveVessel(ctx, vessel, forced && !globalForced, startEpoch, startGen)
	}

	var v poseidonv1alpha1.Vessel
	err := p.Vessels.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: vessel}, &v)
	if forced {
		if fl.deleted {
			if kerrors.IsNotFound(err) {
				p.clearForceLiveIfMatching(vessel, startEpoch, startGen)
				return nil, errUnknownVessel
			}
			return p.getLiveVessel(ctx, vessel, true, startEpoch, startGen)
		}
		if err != nil || !informerCaughtUp(&v, fl) {
			return p.getLiveVessel(ctx, vessel, true, startEpoch, startGen)
		}
		p.clearForceLiveIfMatching(vessel, startEpoch, startGen)
	}
	if err == nil && v.Status.AuthTokenSecret != "" {
		return &v, nil
	}
	if err != nil && !kerrors.IsNotFound(err) {
		return nil, errors.New("vessel lookup failed")
	}

	// Informer returned NotFound or empty AuthTokenSecret: check bounded miss cache before probing live.
	p.mu.Lock()
	if m, ok := p.misses[vessel]; ok && now.Before(m.until) {
		p.mu.Unlock()
		return nil, m.err
	}
	p.mu.Unlock()

	flightKey := fmt.Sprintf("%s\x00%d\x00%d", vessel, startEpoch, startGen)
	res, err, _ := p.vesselFlight.Do(flightKey, func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var live poseidonv1alpha1.Vessel
		getErr := p.K8s.Get(loadCtx, client.ObjectKey{Namespace: p.Namespace, Name: vessel}, &live)
		if kerrors.IsNotFound(getErr) {
			p.recordMiss(vessel, startEpoch, startGen, errUnknownVessel)
			return nil, errUnknownVessel
		}
		if getErr != nil {
			return nil, errors.New("vessel lookup failed")
		}
		p.mu.Lock()
		valid := p.genMatchesLocked(vessel, startEpoch, startGen)
		p.mu.Unlock()
		if !valid {
			return nil, errAuthInvalidated
		}
		if live.Status.AuthTokenSecret == "" {
			p.recordMiss(vessel, startEpoch, startGen, errNoToken)
			return nil, errNoToken
		}
		return &live, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*poseidonv1alpha1.Vessel).DeepCopy(), nil
}

func (p *PodKeys) clearForceLiveIfMatching(vessel string, startEpoch, startGen uint64) {
	p.mu.Lock()
	if p.genMatchesLocked(vessel, startEpoch, startGen) {
		delete(p.forceLiveUntil, vessel)
	}
	p.mu.Unlock()
}

func (p *PodKeys) getLiveVessel(ctx context.Context, vessel string, updateFence bool, startEpoch, startGen uint64) (*poseidonv1alpha1.Vessel, error) {
	var v poseidonv1alpha1.Vessel
	if err := p.K8s.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: vessel}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			if updateFence {
				p.mu.Lock()
				if p.genMatchesLocked(vessel, startEpoch, startGen) {
					if fl, ok := p.forceLiveUntil[vessel]; ok {
						fl.deleted = true
						fl.minRV = ""
						p.forceLiveUntil[vessel] = fl
					}
				}
				p.mu.Unlock()
			}
			return nil, errUnknownVessel
		}
		return nil, errors.New("vessel lookup failed")
	}
	p.mu.Lock()
	valid := p.genMatchesLocked(vessel, startEpoch, startGen)
	if valid && updateFence {
		if fl, ok := p.forceLiveUntil[vessel]; ok {
			fl.deleted = false
			if !vesselspec.ReassignBlocked(&v) && v.ResourceVersion != "" {
				fl.minRV = v.ResourceVersion
				fl.minUID = v.UID
				fl.minSecret = v.Status.AuthTokenSecret
				fl.minOwner = v.Spec.OwnerID
				fl.minCred = v.Annotations[vesselspec.CredentialChangedAtAnnotation]
			} else {
				fl.minRV = ""
			}
			p.forceLiveUntil[vessel] = fl
		}
	}
	p.mu.Unlock()
	if !valid {
		return nil, errAuthInvalidated
	}
	return &v, nil
}

func (p *PodKeys) recordMiss(vessel string, startEpoch, startGen uint64, missErr error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.genMatchesLocked(vessel, startEpoch, startGen) {
		return
	}
	if p.misses == nil || len(p.misses) >= maxPodKeyEntries {
		p.misses = map[string]missEntry{}
	}
	p.misses[vessel] = missEntry{err: missErr, until: time.Now().Add(podKeyMissTTL)}
}

func (p *PodKeys) recordTokenMissLocked(v *poseidonv1alpha1.Vessel, missErr error) {
	if p.tokenMisses == nil || len(p.tokenMisses) >= maxPodKeyEntries {
		p.tokenMisses = map[string]tokenMissEntry{}
	}
	p.tokenMisses[v.Name] = tokenMissEntry{
		uid: v.UID, secretName: v.Status.AuthTokenSecret, err: missErr, until: time.Now().Add(podKeyMissTTL),
	}
}

func (p *PodKeys) tokenFor(ctx context.Context, v *poseidonv1alpha1.Vessel, startEpoch, startGen uint64) ([]byte, bool, error) {
	now := time.Now()
	p.mu.Lock()
	if !p.genMatchesLocked(v.Name, startEpoch, startGen) {
		p.mu.Unlock()
		return nil, false, errAuthInvalidated
	}
	e, ok := p.cache[v.Name]
	if ok && now.Before(e.until) && len(e.key) > 0 && p.tokenMatchesVessel(e, v) {
		key := e.key
		p.mu.Unlock()
		return key, true, nil
	}
	if tm, mok := p.tokenMisses[v.Name]; mok && now.Before(tm.until) &&
		tm.uid == v.UID && tm.secretName == v.Status.AuthTokenSecret {
		p.mu.Unlock()
		return nil, false, tm.err
	}
	p.mu.Unlock()

	res, err, _ := p.tokenFlight.Do(tokenFlightKey(v, startEpoch, startGen), func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		tok, err := vesselToken(loadCtx, p.K8s, v)
		if err != nil {
			p.mu.Lock()
			valid := p.genMatchesLocked(v.Name, startEpoch, startGen)
			if valid && errors.Is(err, errNoToken) {
				p.recordTokenMissLocked(v, err)
			}
			p.mu.Unlock()
			if !valid {
				return nil, errAuthInvalidated
			}
			return nil, err
		}
		p.mu.Lock()
		if !p.genMatchesLocked(v.Name, startEpoch, startGen) {
			p.mu.Unlock()
			return nil, errAuthInvalidated
		}
		if p.cache == nil || len(p.cache) > maxPodKeyEntries {
			p.cache = map[string]podKey{}
		}
		cloned := slices.Clone(tok)
		p.cache[v.Name] = podKey{
			uid:           v.UID,
			secretName:    v.Status.AuthTokenSecret,
			ownerID:       v.Spec.OwnerID,
			credChangedAt: v.Annotations[vesselspec.CredentialChangedAtAnnotation],
			key:           cloned,
			until:         time.Now().Add(podKeyTTL),
		}
		delete(p.tokenMisses, v.Name)
		p.mu.Unlock()
		return cloned, nil
	})
	if err != nil {
		return nil, false, err
	}
	return res.([]byte), false, nil
}

// reloadToken performs at most one direct Secret reload per podKeyMissTTL per vessel
// when a cached token fails comparison (covers Secret rotation under the same name).
func (p *PodKeys) reloadToken(ctx context.Context, v *poseidonv1alpha1.Vessel, startEpoch, startGen uint64) ([]byte, bool, error) {
	flightKey := "reload\x00" + tokenFlightKey(v, startEpoch, startGen)
	res, err, _ := p.tokenFlight.Do(flightKey, func() (any, error) {
		now := time.Now()
		p.mu.Lock()
		if !p.genMatchesLocked(v.Name, startEpoch, startGen) {
			p.mu.Unlock()
			return nil, errAuthInvalidated
		}
		e, ok := p.cache[v.Name]
		if !ok {
			p.mu.Unlock()
			return ([]byte)(nil), nil
		}
		if now.Before(e.reloadAfter) {
			var cached []byte
			if now.Before(e.until) && len(e.key) > 0 && p.tokenMatchesVessel(e, v) {
				cached = e.key
			}
			p.mu.Unlock()
			return cached, nil
		}
		reloadUntil := now.Add(podKeyMissTTL)
		e.reloadAfter = reloadUntil
		p.cache[v.Name] = e
		p.mu.Unlock()

		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		tok, err := vesselToken(loadCtx, p.K8s, v)
		if err != nil {
			p.mu.Lock()
			valid := p.genMatchesLocked(v.Name, startEpoch, startGen)
			if valid && errors.Is(err, errNoToken) {
				delete(p.cache, v.Name)
				p.recordTokenMissLocked(v, err)
			}
			p.mu.Unlock()
			if !valid {
				return nil, errAuthInvalidated
			}
			return nil, err
		}
		p.mu.Lock()
		if !p.genMatchesLocked(v.Name, startEpoch, startGen) {
			p.mu.Unlock()
			return nil, errAuthInvalidated
		}
		if p.cache == nil || len(p.cache) > maxPodKeyEntries {
			p.cache = map[string]podKey{}
		}
		cloned := slices.Clone(tok)
		p.cache[v.Name] = podKey{
			uid:           v.UID,
			secretName:    v.Status.AuthTokenSecret,
			ownerID:       v.Spec.OwnerID,
			credChangedAt: v.Annotations[vesselspec.CredentialChangedAtAnnotation],
			key:           cloned,
			until:         time.Now().Add(podKeyTTL),
			reloadAfter:   reloadUntil,
		}
		delete(p.tokenMisses, v.Name)
		p.mu.Unlock()
		return cloned, nil
	})
	if err != nil {
		return nil, false, err
	}
	b, _ := res.([]byte)
	return b, len(b) > 0, nil
}

// freshSessionVessel re-reads v directly when the informer's copy runs no chat in pane sessionKey
// (a chat opened a moment ago), verifying full auth identity and caching misses by live ResourceVersion.
func (p *PodKeys) freshSessionVessel(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string) (*poseidonv1alpha1.Vessel, error) {
	if v == nil || sessionKey == v.Name {
		return v, nil
	}
	if _, ok := v.ChatOfSession(sessionKey); ok {
		return v, nil
	}
	if v.ResourceVersion != "" {
		p.mu.Lock()
		knownMiss := p.sessionMisses[v.Name][sessionKey] == v.ResourceVersion
		p.mu.Unlock()
		if knownMiss {
			return v, nil
		}
	}
	var fresh poseidonv1alpha1.Vessel
	if err := p.K8s.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: v.Name}, &fresh); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, errUnknownVessel
		}
		return nil, err
	}
	if vesselspec.ReassignBlocked(&fresh) {
		return nil, errReassignBlocked
	}
	if !authIdentityMatches(&fresh, v) {
		return nil, errAuthInvalidated
	}
	if _, ok := fresh.ChatOfSession(sessionKey); !ok && fresh.ResourceVersion != "" {
		p.mu.Lock()
		if p.sessionMisses == nil || len(p.sessionMisses) >= maxPodKeyEntries {
			p.sessionMisses = map[string]map[string]string{}
		}
		byKey := p.sessionMisses[v.Name]
		if byKey == nil || len(byKey) >= 64 {
			byKey = map[string]string{}
			p.sessionMisses[v.Name] = byKey
		}
		byKey[sessionKey] = fresh.ResourceVersion
		p.mu.Unlock()
	}
	return &fresh, nil
}

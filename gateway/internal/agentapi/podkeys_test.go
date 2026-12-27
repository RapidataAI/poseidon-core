package agentapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func TestPodKeysCachesHitsAndMissesButNotErrors(t *testing.T) {
	tests := []struct {
		name     string
		objs     []client.Object
		apiDown  bool
		want     string
		wantErr  bool
		wantGets int // over two calls: a cached answer costs none the second time
	}{
		{name: "token", objs: []client.Object{ves("v", "v-auth"), sec("v-auth", "tok")}, want: "tok", wantGets: 2},
		{name: "no such vessel", wantGets: 1},
		{name: "no token issued", objs: []client.Object{ves("v", "")}, wantGets: 1},
		{name: "secret deleted", objs: []client.Object{ves("v", "v-auth")}, wantGets: 2},
		{name: "api down", apiDown: true, wantErr: true, wantGets: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gets := 0
			c := k8stest.NewBuilder(tt.objs...).
				WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
					key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					gets++
					if tt.apiDown {
						return errors.New("apiserver down")
					}
					return c.Get(ctx, key, obj, opts...)
				}}).Build()
			p := &PodKeys{K8s: c, Namespace: "poseidon"}
			for range 2 {
				key, err := p.Key(context.Background(), "v")
				if string(key) != tt.want || (err != nil) != tt.wantErr {
					t.Fatalf("Key = %q, %v; want %q, error %v", key, err, tt.want, tt.wantErr)
				}
			}
			if gets != tt.wantGets {
				t.Errorf("%d API reads over two calls, want %d", gets, tt.wantGets)
			}
		})
	}
}

func TestPodKeysBlocksReassignAndInvalidatesInFlightLoad(t *testing.T) {
	ctx := context.Background()

	// Blocked vessel yields nil without reading the Secret.
	blocked := ves("v-blocked", "v-blocked-auth")
	blocked.Annotations = map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"}
	p := &PodKeys{K8s: k8stest.NewClient(blocked, sec("v-blocked-auth", "tok")), Namespace: "poseidon"}
	if key, err := p.Key(ctx, "v-blocked"); err != nil || key != nil {
		t.Fatalf("blocked Key = %q, %v; want nil, nil", key, err)
	}

	// Pre-warmed cache evicts immediately on Invalidate, and an in-flight load invalidated mid-flight
	// must discard its result rather than repopulating the cache with the stale token.
	started := make(chan struct{})
	release := make(chan struct{})
	gateOnce := false
	c := k8stest.NewBuilder(ves("v", "v-auth"), sec("v-auth", "old-tok")).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
			key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "v-auth" && !gateOnce {
				gateOnce = true
				close(started)
				<-release
			}
			return c.Get(ctx, key, obj, opts...)
		}}).Build()
	p2 := &PodKeys{K8s: c, Namespace: "poseidon"}
	resCh := make(chan []byte, 1)
	go func() {
		k, _ := p2.Key(ctx, "v")
		resCh <- k
	}()
	<-started
	p2.Invalidate("v")
	close(release)
	if got := <-resCh; got != nil {
		t.Fatalf("in-flight load after Invalidate returned %q; want nil", got)
	}
	if _, ok := p2.cache["v"]; ok {
		t.Fatalf("stale key repopulated cache after Invalidate")
	}
}

func TestHotMiddlewareCachesAndEnforcesSecurityInvariants(t *testing.T) {
	liveVessel := ves("v-hot", "v-hot-auth")
	liveVessel.UID = types.UID("uid-1")
	liveVessel.ResourceVersion = "10"
	liveVessel.Spec.OwnerID, liveVessel.Spec.OwnerEmail = "alice@example.com", "alice@example.com"
	informerVessel := liveVessel.DeepCopy()

	var liveGets, informerGets atomic.Int32
	liveClient := k8stest.NewBuilder(liveVessel, sec("v-hot-auth", "tok-1")).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
			key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			liveGets.Add(1)
			return c.Get(ctx, key, obj, opts...)
		}}).Build()
	informerClient := k8stest.NewBuilder(informerVessel).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
			key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			informerGets.Add(1)
			return c.Get(ctx, key, obj, opts...)
		}}).Build()

	keys := &PodKeys{K8s: liveClient, Vessels: informerClient, Namespace: "poseidon"}
	auth := &Authenticator{K8s: liveClient, Keys: keys, Namespace: "poseidon"}
	handler := auth.HotMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if VesselFromContext(r.Context()) == nil {
			http.Error(w, "missing vessel", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	call := func(tok string) int {
		r := httptest.NewRequest(http.MethodPost, "/agent/status", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set(VesselHeader, "v-hot")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}

	// Steady state: 1st call does 1 live Secret GET; 2nd does 0 live GETs.
	if code := call("tok-1"); code != http.StatusOK {
		t.Fatalf("first call = %d, want 200", code)
	}
	if liveGets.Load() != 1 {
		t.Fatalf("liveGets after 1st call = %d, want 1 (Secret only)", liveGets.Load())
	}
	if code := call("tok-1"); code != http.StatusOK {
		t.Fatalf("second call = %d, want 200", code)
	}
	if liveGets.Load() != 1 {
		t.Fatalf("liveGets after 2nd call = %d, want 1 (0 apiserver GETs on steady hit)", liveGets.Load())
	}

	// Token rotation: wrong token triggers 1 live Secret reload, rate-limited on repeats.
	var s corev1.Secret
	if err := liveClient.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "v-hot-auth"}, &s); err != nil {
		t.Fatal(err)
	}
	s.Data["token"] = []byte("tok-2")
	if err := liveClient.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	if code := call("tok-2"); code != http.StatusOK {
		t.Fatalf("rotated token call = %d, want 200", code)
	}
	getsAfterRotate := liveGets.Load()
	// A concurrent caller entering reloadToken during cooldown after A's flight completed still gets tok-2 with 0 extra GETs.
	epoch, gen := keys.currentGen("v-hot")
	if gotTok, ok, err := keys.reloadToken(context.Background(), informerVessel, epoch, gen); err != nil || !ok || string(gotTok) != "tok-2" {
		t.Fatalf("post-reload cooldown reloadToken = (%q, %v, %v), want (tok-2, true, nil)", gotTok, ok, err)
	}
	if liveGets.Load() != getsAfterRotate {
		t.Fatalf("post-reload cooldown triggered extra live GET: %d -> %d", getsAfterRotate, liveGets.Load())
	}
	if code := call("bad-token"); code != http.StatusUnauthorized {
		t.Fatalf("bad token = %d, want 401", code)
	}
	// Rate-limited reload prevents hammering apiserver on consecutive bad tokens.
	getsAfterFirstBad := liveGets.Load()
	if code := call("bad-token-2"); code != http.StatusUnauthorized {
		t.Fatalf("second bad token = %d, want 401", code)
	}
	if liveGets.Load() != getsAfterFirstBad || getsAfterFirstBad != getsAfterRotate {
		t.Fatalf("bad tokens triggered unthrottled reload: rotate=%d bad1=%d bad2=%d", getsAfterRotate, getsAfterFirstBad, liveGets.Load())
	}

	// Deleted Secret on mismatch-triggered reload evicts the old cached token immediately.
	keys.mu.Lock()
	e := keys.cache["v-hot"]
	e.reloadAfter = time.Time{}
	keys.cache["v-hot"] = e
	keys.mu.Unlock()
	if err := liveClient.Delete(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v-hot-auth"}}); err != nil {
		t.Fatal(err)
	}
	if code := call("wrong-triggers-reload"); code != http.StatusUnauthorized {
		t.Fatalf("mismatch reload on deleted secret = %d, want 401", code)
	}
	if code := call("tok-2"); code != http.StatusUnauthorized {
		t.Fatalf("old cached token after deleted secret reload = %d, want 401", code)
	}
	if err := liveClient.Create(context.Background(), sec("v-hot-auth", "tok-2")); err != nil {
		t.Fatal(err)
	}
	keys.Invalidate("v-hot")
	if code := call("tok-2"); code != http.StatusOK {
		t.Fatalf("re-created secret call = %d, want 200", code)
	}

	// Invalidate forces live Vessel read even after the 5s window when no live read set minRV yet.
	var lv poseidonv1alpha1.Vessel
	if err := liveClient.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "v-hot"}, &lv); err != nil {
		t.Fatal(err)
	}
	lv.Annotations[vesselspec.NeedsOwnerCredentialAnnotation] = "true"
	if err := liveClient.Update(context.Background(), &lv); err != nil {
		t.Fatal(err)
	}
	keys.Invalidate("v-hot")
	keys.mu.Lock()
	fl := keys.forceLiveUntil["v-hot"]
	fl.until = time.Now().Add(-time.Second)
	keys.forceLiveUntil["v-hot"] = fl
	keys.mu.Unlock()
	if code := call("tok-2"); code != http.StatusUnauthorized {
		t.Fatalf("after Invalidate + elapsed 5s window with unset minRV: got %d, want 401", code)
	}

	// Clearing the block on live + informer catch-up clears the fence and restores 0-GET steady state.
	delete(lv.Annotations, vesselspec.NeedsOwnerCredentialAnnotation)
	if err := liveClient.Update(context.Background(), &lv); err != nil {
		t.Fatal(err)
	}
	// Live read records minRV (12); while informer stays at RV (10), elapsed window still reads live.
	if code := call("tok-2"); code != http.StatusOK {
		t.Fatalf("after unblocking live: got %d, want 200", code)
	}
	keys.mu.Lock()
	fl = keys.forceLiveUntil["v-hot"]
	fl.until = time.Now().Add(-time.Second)
	keys.forceLiveUntil["v-hot"] = fl
	keys.mu.Unlock()
	getsBeforeLag := liveGets.Load()
	if code := call("tok-2"); code != http.StatusOK {
		t.Fatalf("informer lagging behind minRV: got %d, want 200", code)
	}
	if liveGets.Load() == getsBeforeLag {
		t.Fatal("expected live Vessel GET while informer RV < minRV")
	}
	// Once informer catches up to RV >= minRV, fence clears and subsequent call costs 0 live GETs.
	var iv poseidonv1alpha1.Vessel
	if err := informerClient.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "v-hot"}, &iv); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := informerClient.Update(context.Background(), &iv); err != nil {
			t.Fatal(err)
		}
	}
	getsBeforeCatchup := liveGets.Load()
	if code := call("tok-2"); code != http.StatusOK {
		t.Fatalf("after informer catch-up: got %d, want 200", code)
	}
	if liveGets.Load() != getsBeforeCatchup {
		t.Fatalf("expected 0 live GETs after informer catch-up, got %d", liveGets.Load()-getsBeforeCatchup)
	}
	keys.mu.Lock()
	_, stillFenced := keys.forceLiveUntil["v-hot"]
	keys.mu.Unlock()
	if stillFenced {
		t.Fatal("forceLiveUntil entry was not cleared after informer catch-up")
	}

	// Informer-side block refuses immediately.
	iv.Annotations[vesselspec.NeedsOwnerCredentialAnnotation] = "true"
	if err := informerClient.Update(context.Background(), &iv); err != nil {
		t.Fatal(err)
	}
	if code := call("tok-2"); code != http.StatusUnauthorized {
		t.Fatalf("informer ReassignBlocked: got %d, want 401", code)
	}

	// Overflow of forceLiveUntil switches permanently to global live reads: a credential-blocked
	// live Vessel with unchanged Secret and stale unblocked informer stays rejected indefinitely,
	// including while a concurrent Invalidate is mid-prune.
	delete(iv.Annotations, vesselspec.NeedsOwnerCredentialAnnotation)
	if err := informerClient.Update(context.Background(), &iv); err != nil {
		t.Fatal(err)
	}
	lv.Annotations[vesselspec.NeedsOwnerCredentialAnnotation] = "true"
	if err := liveClient.Update(context.Background(), &lv); err != nil {
		t.Fatal(err)
	}
	prevCap := maxForceLiveEntries
	maxForceLiveEntries = 2
	t.Cleanup(func() { maxForceLiveEntries = prevCap })
	// Deleted vessels absent from informer are pruned without tripping forceLiveAll.
	keys.Invalidate("v-hot")
	keys.Invalidate("v-already-gone")
	keys.Invalidate("v-also-gone")
	keys.mu.Lock()
	trippedByDeleted := keys.forceLiveAll
	keys.mu.Unlock()
	if trippedByDeleted {
		t.Fatal("deleted vessels absent from informer should be pruned instead of tripping forceLiveAll")
	}

	// Deterministic mid-prune race: pause Invalidate's unlocked informer prune on v-pause-prune,
	// start HotMiddleware auth on v-target while prune is paused, and verify fence already blocks.
	pruneStarted := make(chan struct{})
	pruneRelease := make(chan struct{})
	secretStarted := make(chan struct{})
	secretRelease := make(chan struct{})
	var pausePruneOnce, pauseSecretOnce atomic.Bool
	targetLive := ves("v-target", "v-target-auth")
	targetLive.Annotations[vesselspec.NeedsOwnerCredentialAnnotation] = "true"
	targetStale := ves("v-target", "v-target-auth")
	raceLive := k8stest.NewBuilder(targetLive, sec("v-target-auth", "tok-t")).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
			key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "v-target-auth" && pauseSecretOnce.CompareAndSwap(false, true) {
				close(secretStarted)
				<-secretRelease
			}
			return c.Get(ctx, key, obj, opts...)
		}}).Build()
	raceInf := k8stest.NewBuilder(targetStale, ves("v-fill-1", "a"), ves("v-fill-2", "b")).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
			key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "v-fill-1" && pausePruneOnce.CompareAndSwap(false, true) {
				close(pruneStarted)
				<-pruneRelease
			}
			return c.Get(ctx, key, obj, opts...)
		}}).Build()
	raceKeys := &PodKeys{K8s: raceLive, Vessels: raceInf, Namespace: "poseidon"}
	raceAuth := &Authenticator{K8s: raceLive, Keys: raceKeys, Namespace: "poseidon"}
	raceH := raceAuth.HotMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	raceKeys.Invalidate("v-fill-1")
	raceKeys.Invalidate("v-fill-2")
	invDone := make(chan struct{})
	go func() {
		raceKeys.Invalidate("v-target")
		close(invDone)
	}()
	<-pruneStarted
	authDone := make(chan int, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/agent/status", nil)
		r.Header.Set("Authorization", "Bearer tok-t")
		r.Header.Set(VesselHeader, "v-target")
		w := httptest.NewRecorder()
		raceH.ServeHTTP(w, r)
		authDone <- w.Code
	}()
	select {
	case code := <-authDone:
		close(pruneRelease)
		<-invDone
		if code != http.StatusUnauthorized {
			t.Fatalf("auth during mid-prune Invalidate = %d, want 401", code)
		}
	case <-secretStarted:
		close(pruneRelease)
		<-invDone
		close(secretRelease)
		t.Fatalf("auth bypassed fence during mid-prune Invalidate (status=%d)", <-authDone)
	}

	// Present informer vessels fill the cap and trip persistent forceLiveAll.
	for _, name := range []string{"v-other-1", "v-other-2"} {
		if err := informerClient.Create(context.Background(), ves(name, name+"-auth")); err != nil {
			t.Fatal(err)
		}
	}
	keys.Invalidate("v-hot")
	keys.Invalidate("v-other-1")
	keys.Invalidate("v-other-2")
	keys.mu.Lock()
	overflowed := keys.forceLiveAll && len(keys.forceLiveUntil) == 0
	keys.mu.Unlock()
	if !overflowed {
		t.Fatal("expected forceLiveAll=true and empty forceLiveUntil after overflow")
	}
	if code := call("tok-2"); code != http.StatusUnauthorized {
		t.Fatalf("after forceLiveAll overflow with stale informer: got %d, want 401", code)
	}
}

func TestPodKeysFreshSessionVesselAndRace(t *testing.T) {
	ctx := context.Background()
	stale := ves("v-sess", "v-sess-auth")
	stale.UID = types.UID("uid-a")
	stale.ResourceVersion = "1"
	fresh := stale.DeepCopy()
	fresh.ResourceVersion = "2"
	fresh.Annotations[chatsession.SessionAnnotationPrefix+"chat-1"] = "spaces/X|threads/Y"

	var liveGets atomic.Int32
	liveClient := k8stest.NewBuilder(fresh, sec("v-sess-auth", "tok")).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
			key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			liveGets.Add(1)
			return c.Get(ctx, key, obj, opts...)
		}}).Build()
	keys := &PodKeys{K8s: liveClient, Vessels: k8stest.NewClient(stale), Namespace: "poseidon"}

	// Informer lag falls back to live Vessel and finds the newly-annotated session.
	got, err := keys.freshSessionVessel(ctx, stale, "chat-1")
	if err != nil {
		t.Fatalf("freshSessionVessel(chat-1): %v", err)
	}
	if _, _, tagged := sessionChatPair(got, "chat-1"); !tagged {
		t.Fatalf("freshSessionVessel did not return tagged session: %v", got.Annotations)
	}

	// Steady-state bogus sessionKey caches the miss keyed by matching RV.
	caughtUp := fresh.DeepCopy()
	getsBeforeMiss := liveGets.Load()
	if _, err := keys.freshSessionVessel(ctx, caughtUp, "chat-missing"); err != nil {
		t.Fatalf("first missing session: %v", err)
	}
	if _, err := keys.freshSessionVessel(ctx, caughtUp, "chat-missing"); err != nil {
		t.Fatalf("second missing session: %v", err)
	}
	if liveGets.Load() != getsBeforeMiss+1 {
		t.Fatalf("missing session liveGets = %d, want 1 (cached per RV)", liveGets.Load()-getsBeforeMiss)
	}

	// UID or owner mismatch on live Vessel must be rejected.
	wrongUID := stale.DeepCopy()
	wrongUID.UID = types.UID("uid-other")
	if _, err := keys.freshSessionVessel(ctx, wrongUID, "chat-1"); !errors.Is(err, errAuthInvalidated) {
		t.Fatalf("UID mismatch err = %v, want errAuthInvalidated", err)
	}
	wrongOwner := stale.DeepCopy()
	wrongOwner.Spec.OwnerID, wrongOwner.Spec.OwnerEmail = "other@example.com", "other@example.com"
	if _, err := keys.freshSessionVessel(ctx, wrongOwner, "chat-1"); !errors.Is(err, errAuthInvalidated) {
		t.Fatalf("owner mismatch err = %v, want errAuthInvalidated", err)
	}

	// Concurrent stress test under -race: HotMiddleware, Key, and Invalidate together.
	auth := &Authenticator{K8s: liveClient, Keys: keys, Namespace: "poseidon"}
	h := auth.HotMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 25 {
				r := httptest.NewRequest(http.MethodPost, "/agent/status", nil)
				r.Header.Set("Authorization", "Bearer tok")
				r.Header.Set(VesselHeader, "v-sess")
				h.ServeHTTP(httptest.NewRecorder(), r)
				_, _ = keys.Key(ctx, "v-sess")
				if i%7 == 0 {
					keys.Invalidate("v-sess")
				}
			}
		})
	}
	wg.Wait()
}

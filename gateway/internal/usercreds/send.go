package usercreds

import (
	"context"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

var sendClient = &http.Client{
	Timeout: 3 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Send sends req to kind's API host with the key a vessel owned by userID mounts as its bearer
// (moduleapi.AgentPoint.Send); a request for any other host is refused before the key is read.
func (s *Store) Send(ctx context.Context, kind, userID string, req *http.Request) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	k, kerr := s.Kind(kind)
	host := k.Host
	if kerr != nil || host == "" || req == nil || req.URL == nil || req.URL.Scheme != "https" || req.URL.Host != host ||
		req.URL.Opaque != "" || req.URL.User != nil || (req.Host != "" && req.Host != host) {
		target := "<nil>"
		if req != nil && req.URL != nil {
			target = req.URL.Redacted()
		}
		return nil, fmt.Errorf("usercreds: a %s key is sent only to https://%s, not %s", kind, host, target)
	}
	if userID == "" {
		return nil, moduleapi.ErrNoCredentials
	}
	// Strip caller context values (including httptrace.ClientTrace callbacks) before any
	// credentialed K8s or outbound HTTP call while keeping cancellation/deadlines.
	cleanCtx := ctxutil.WithoutValues(ctx)
	ref, ok, err := s.AgentKeyRef(cleanCtx, kind, userID)
	if err != nil {
		return nil, err
	}
	if !ok || len(ref.EnvMapping) != 1 {
		return nil, moduleapi.ErrNoCredentials
	}
	var secret corev1.Secret
	if err := s.k8s.Get(cleanCtx, client.ObjectKey{Namespace: s.namespace, Name: ref.SecretRef}, &secret); err != nil {
		return nil, fmt.Errorf("usercreds: get secret %s: %w", ref.SecretRef, err)
	}
	var key []byte
	for dataKey := range ref.EnvMapping {
		key = secret.Data[dataKey]
	}
	if len(key) == 0 {
		return nil, moduleapi.ErrNoCredentials
	}
	outReq := req.Clone(cleanCtx)
	if outReq.Header == nil {
		outReq.Header = make(http.Header)
	}
	outReq.Header.Set("Authorization", "Bearer "+string(key))
	resp, err := sendClient.Do(outReq)
	if resp != nil && resp.Request != nil {
		sanitized := resp.Request.Clone(ctx)
		if sanitized.Header != nil {
			sanitized.Header.Del("Authorization")
		}
		resp.Request = sanitized
	}
	return resp, err
}

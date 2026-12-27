/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// authTokenSecretKey is the data key inside the per-Vessel auth Secret. The
// gateway middleware reads this key when validating the bearer token.
const authTokenSecretKey = "token"

// authTokenSecretName is the deterministic name of the auth Secret for a
// given Vessel. Keyed on the Vessel name so each pod has its own token and
// compromise is bounded to one session.
func authTokenSecretName(vesselName string) string {
	return vesselName + "-auth"
}

// ensureAuthTokenSecret creates the per-Vessel auth Secret on first use and
// stamps Status.AuthTokenSecret with its name. Idempotent: returns silently
// if the Secret already exists.
//
// The Secret holds a 32-byte random hex token under data["token"]; the
// gateway middleware reads it to validate `Authorization: Bearer …` headers
// on agent-initiated calls (e.g. POST /agent/events). The token is
// mounted into the pod as POSEIDON_AUTH_TOKEN via buildInteractivePod.
//
// We use a Secret rather than embedding the token in the Vessel CR so the
// raw value never appears in `kubectl get vessel -o yaml` output and so it
// can be rotated by deleting the Secret (next reconcile recreates it).
func (r *VesselReconciler) ensureAuthTokenSecret(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	log := logf.FromContext(ctx)
	name := authTokenSecretName(vessel.Name)

	var existing corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: vessel.Namespace, Name: name}, &existing)
	switch {
	case err == nil:
		// Already exists; just make sure the status reflects the name.
		if vessel.Status.AuthTokenSecret != name {
			vessel.Status.AuthTokenSecret = name
			if err := r.Status().Update(ctx, vessel); err != nil {
				return fmt.Errorf("update vessel status with auth secret name: %w", err)
			}
		}
		return nil
	case !errors.IsNotFound(err):
		return fmt.Errorf("get auth secret %s: %w", name, err)
	}

	// Generate 32 random bytes → 64-char hex token. Plenty of entropy for a
	// bearer credential and small enough to ship in an env var without
	// trimming concerns.
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("generate auth token: %w", err)
	}
	token := hex.EncodeToString(buf)

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: vessel.Namespace,
			Labels: map[string]string{
				vesselLabel:           vessel.Name,
				"poseidon.codes/kind": "agent-auth",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{authTokenSecretKey: []byte(token)},
	}
	if err := controllerutil.SetControllerReference(vessel, secret, r.Scheme); err != nil {
		return fmt.Errorf("set owner on auth secret: %w", err)
	}
	if err := r.Create(ctx, secret); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("create auth secret %s: %w", name, err)
	}
	log.Info("created agent auth secret", "vessel", vessel.Name, "secret", name)

	vessel.Status.AuthTokenSecret = name
	if err := r.Status().Update(ctx, vessel); err != nil {
		return fmt.Errorf("update vessel status with auth secret name: %w", err)
	}
	return nil
}

const (
	promptSecretKey       = "prompt"
	promptImagesSecretKey = "images"
)

// promptSecretName keeps the opening prompt out of the pod spec, which `view` on the namespace can read.
func promptSecretName(vesselName string) string {
	return vesselName + "-prompt"
}

func promptSecretData(vessel *poseidonv1alpha1.Vessel) map[string][]byte {
	data := map[string][]byte{}
	if vessel.Spec.Prompt != "" {
		data[promptSecretKey] = []byte(vessel.Spec.Prompt)
	}
	if len(vessel.Spec.PromptImages) > 0 {
		if b, err := json.Marshal(vessel.Spec.PromptImages); err == nil {
			data[promptImagesSecretKey] = b
		}
	}
	return data
}

// ensurePromptSecret replaces one left by an earlier Vessel of the same name, so a resumed vessel never boots on
// its predecessor's prompt.
func (r *VesselReconciler) ensurePromptSecret(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	data := promptSecretData(vessel)
	if len(data) == 0 {
		return nil
	}
	name := promptSecretName(vessel.Name)
	var existing corev1.Secret
	switch err := r.Get(ctx, client.ObjectKey{Namespace: vessel.Namespace, Name: name}, &existing); {
	case err == nil:
		if maps.EqualFunc(existing.Data, data, bytes.Equal) && metav1.IsControlledBy(&existing, vessel) {
			return nil
		}
		if err := r.Delete(ctx, &existing); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete stale prompt secret %s: %w", name, err)
		}
	case !errors.IsNotFound(err):
		return fmt.Errorf("get prompt secret %s: %w", name, err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: vessel.Namespace,
			Labels: map[string]string{
				vesselLabel:           vessel.Name,
				"poseidon.codes/kind": "agent-prompt",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	if err := controllerutil.SetControllerReference(vessel, secret, r.Scheme); err != nil {
		return fmt.Errorf("set owner on prompt secret: %w", err)
	}
	if err := r.Create(ctx, secret); err != nil {
		return fmt.Errorf("create prompt secret %s: %w", name, err)
	}
	return nil
}

// promptEnv reads the opening prompt and its images from the vessel's prompt Secret.
func promptEnv(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	data := promptSecretData(vessel)
	var env []corev1.EnvVar
	for _, kv := range []struct{ env, key string }{
		{"POSEIDON_INITIAL_PROMPT", promptSecretKey},
		{"POSEIDON_INITIAL_IMAGES", promptImagesSecretKey},
	} {
		if _, ok := data[kv.key]; !ok {
			continue
		}
		env = append(env, corev1.EnvVar{Name: kv.env, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: promptSecretName(vessel.Name)},
				Key:                  kv.key,
			},
		}})
	}
	return env
}

// agentAuthEnv wires callback credentials into the agent pod; nil when GatewayServiceURL is empty.
func (r *VesselReconciler) agentAuthEnv(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	if r.Callbacks.GatewayServiceURL == "" || vessel.Status.AuthTokenSecret == "" {
		return nil
	}
	return []corev1.EnvVar{
		{Name: "POSEIDON_VESSEL_NAME", Value: vessel.Name},
		{Name: gatewayURLEnvVar, Value: r.Callbacks.GatewayServiceURL},
		{
			Name: "POSEIDON_AUTH_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: vessel.Status.AuthTokenSecret,
					},
					Key: authTokenSecretKey,
				},
			},
		},
	}
}

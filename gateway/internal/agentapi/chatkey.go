package agentapi

import poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"

// ChatSourceKey resolves the chats row (source, external key) a vessel's session writes
// into; ok is false for a vessel with no chat (CLI or GitHub spawned).
func ChatSourceKey(v *poseidonv1alpha1.Vessel, sessionKey string) (source, externalKey string, ok bool) {
	return chatSourceKey(v, sessionKey)
}

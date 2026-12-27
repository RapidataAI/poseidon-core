package chatstore

import (
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

// ResolveTarget maps a recorded chat to the Vessel + per-chat session key its
// live turns flow through, so a client can send to the right place. hostVessel
// is the chat row's vessel.
//
//   - A chat opened as an extra session on a vessel keys its external_key on its
//     public id ("cht_…"); its host is the stored hostVessel and the session key is
//     the external key.
//   - A plain dashboard chat keys its external_key on its own vessel name (no
//     stored host needed; the external key IS the vessel).
//   - Any other source (a chat channel, VCS, CLI) isn't addressable → empty vessel,
//     read-only transcript.
//
// Every client that addresses a chat must agree on where a turn lands, so this
// resolution is shared rather than mirrored.
func ResolveTarget(source, externalKey, hostVessel string) (vessel, sessionKey string) {
	if source != SourceDashboard || externalKey == "" {
		return "", ""
	}
	if ids.IsChat(externalKey) {
		return hostVessel, externalKey
	}
	if hostVessel != "" {
		return hostVessel, ""
	}
	return externalKey, ""
}

// labelMax caps a display label. A chat row is one line in a sidebar; an opening
// prompt is not.
const labelMax = 80

// Label tidies a single display-label candidate (a title or a preview): collapse
// to the first line so a multi-line opening prompt doesn't blow out the row, and
// cap the length. Empty in, empty out.
func Label(s string) string {
	t := strings.TrimSpace(s)
	if i := strings.IndexAny(t, "\r\n"); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	if len(t) > labelMax {
		t = strings.TrimSpace(t[:labelMax]) + "…"
	}
	return t
}
